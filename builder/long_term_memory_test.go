package builder

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/memory"
	"github.com/kart-io/goagent/tools"
)

func newTestMemory(t *testing.T, ctx context.Context, contents ...string) (*memory.Memory, []string) {
	t.Helper()
	fs, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	m, err := memory.New(memory.Config{Durable: fs})
	require.NoError(t, err)
	var ids []string
	for _, c := range contents {
		r, err := m.Remember(ctx, memory.Record{Content: c, Importance: 0.8})
		require.NoError(t, err)
		ids = append(ids, r.ID)
	}
	return m, ids
}

func recallIn(msgs []llm.Message) (llm.Message, bool) {
	for _, msg := range msgs {
		if msg.Role == constants.RoleUser && strings.HasPrefix(msg.Content, memory.RecallPrefix) {
			return msg, true
		}
	}
	return llm.Message{}, false
}

func TestLongTermMemoryRecallsAndEnqueues(t *testing.T) {
	log := session.NewMemoryStore()
	ctx := memory.WithNamespace(context.Background(), "t1", "alice")
	m, _ := newTestMemory(t, ctx, "用户喜欢喝美式咖啡")

	_, err := Build(context.Background(), allowBare(Spec{Client: newScriptModel(), Tools: []interfaces.Tool{plainTool()}, Context: ContextConfig{LongTermMemory: m}}))
	require.Error(t, err, "长期记忆需要会话日志")

	model := newScriptModel(callTool("c1", "lookup"), answer("推荐美式"), failing(errors.New("模型不可用")), answer("好的"))
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: []interfaces.Tool{plainTool()}, Identity: IdentityConfig{SessionID: "s"}, Loop: LoopConfig{MaxIterations: 2}, Context: ContextConfig{SessionLog: log, LongTermMemory: m, TrustedSources: []ContextSource{ContextSourceMemory}}}))
	require.NoError(t, err)

	_, err = agent.AsRunnable().Invoke(ctx, "推荐一杯咖啡")
	require.NoError(t, err)
	for i := range 2 {
		msgs := model.request(i).Messages
		recall := msgs[len(msgs)-1]
		require.True(t, strings.HasPrefix(recall.Content, memory.RecallPrefix), "第 %d 步的召回块在请求末尾（没有运行上下文）", i)
		require.Equal(t, constants.RoleUser, recall.Role, "召回内容不作为 system 指令")
		require.Contains(t, recall.Content, "美式咖啡")
	}
	require.Equal(t, "推荐一杯咖啡", model.request(0).Messages[len(model.request(0).Messages)-2].Content, "召回块在本轮输入之后")

	events, err := log.Read(ctx, "s", 0)
	require.NoError(t, err)
	history, err := session.DeriveMessages(events)
	require.NoError(t, err)
	_, found := recallIn(history)
	require.False(t, found, "召回块不进入会话历史")
	for _, ev := range events {
		require.NotContains(t, string(ev.Data), "美式咖啡", "会话日志中没有召回正文")
	}

	start := events[0].Seq
	for _, ev := range events {
		if ev.Type == constants.SessionEventTurnStart {
			start = ev.Seq
			var d session.TurnStart
			require.NoError(t, json.Unmarshal(ev.Data, &d))
			require.JSONEq(t, `{"write":["t1","alice"],"read":[["t1","alice"]],"scope":"0","seq":1}`, string(d.Memory), "轮次绑定记入 turn/start，含作用域与提交序号")
			break
		}
	}
	job, ok, err := m.Job(ctx, "s/"+strconv.FormatInt(start, 10))
	require.NoError(t, err)
	require.True(t, ok, "轮次结束后登记抽取任务")
	require.Equal(t, []string{"t1", "alice"}, job.Namespace)
	require.Equal(t, "0", job.Scope, "任务绑定轮次开始时的作用域")
	require.False(t, job.Aborted)

	_, err = agent.AsRunnable().Invoke(ctx, "第二个问题")
	require.Error(t, err)
	_, err = agent.AsRunnable().Invoke(ctx, "第三个问题")
	require.NoError(t, err)
	jobs := 0
	aborted := false
	events, err = log.Read(ctx, "s", 0)
	require.NoError(t, err)
	for _, ev := range events {
		if ev.Type != constants.SessionEventTurnStart {
			continue
		}
		if j, ok, err := m.Job(ctx, "s/"+strconv.FormatInt(ev.Seq, 10)); err == nil && ok {
			jobs++
			aborted = aborted || j.Aborted
		}
	}
	require.Equal(t, 3, jobs, "失败的轮次在下一轮开始时以中止登记")
	require.True(t, aborted)

	_, err = agent.AsRunnable().Invoke(context.Background(), "没有命名空间")
	require.Error(t, err, "没有命名空间时拒绝读写长期记忆")
}

// 中止轮次的任务按它开始时的绑定登记，不随下一轮的命名空间改变。
func TestLongTermMemoryAbortedTurnUsesStartBinding(t *testing.T) {
	log := session.NewMemoryStore()
	alice := memory.WithNamespace(context.Background(), "t1", "alice")
	bob := memory.WithNamespace(context.Background(), "t1", "bob")
	m, _ := newTestMemory(t, alice)
	model := newScriptModel(failing(errors.New("模型不可用")), answer("好的"))
	agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Tools: []interfaces.Tool{plainTool()}, Identity: IdentityConfig{SessionID: "s"}, Context: ContextConfig{SessionLog: log, LongTermMemory: m}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(alice, "第一轮")
	require.Error(t, err)
	_, err = agent.AsRunnable().Invoke(bob, "第二轮")
	require.NoError(t, err)
	var first int64
	for _, ev := range sessionEvents(t, log, "s") {
		if ev.Type == constants.SessionEventTurnStart {
			first = ev.Seq
			break
		}
	}
	job, ok, err := m.Job(alice, "s/"+strconv.FormatInt(first, 10))
	require.NoError(t, err)
	require.True(t, ok)
	require.Equal(t, []string{"t1", "alice"}, job.Namespace)
	require.True(t, job.Aborted)
}

// memory_save 写入轮次绑定的写命名空间。
func TestLongTermMemoryToolsUseTurnBinding(t *testing.T) {
	ctx := memory.WithNamespace(context.Background(), "t1", "alice")
	m, _ := newTestMemory(t, ctx)
	model := newScriptModel(callToolWith("c1", constants.ToolMemorySave, `{"content":"用户住在杭州"}`), answer("记住了"))
	agent, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Tools: m.Tools(), Identity: IdentityConfig{SessionID: "s"}, Context: ContextConfig{SessionLog: session.NewMemoryStore(), LongTermMemory: m}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(ctx, "记住我住在杭州")
	require.NoError(t, err)
	got, err := m.Recall(ctx, memory.Query{Text: "杭州"})
	require.NoError(t, err)
	require.Len(t, got, 1)
	require.Equal(t, "用户住在杭州", got[0].Content)
}

// crashOn 在第一次保存内容含 match（操作 ID）的快照时报错，模拟进程在该操作提交前中断。
type crashOn struct {
	durable.Store
	match   string
	crashed bool
}

func (s *crashOn) Save(ctx context.Context, name string, v *durable.Snapshot) error {
	if !s.crashed && strings.Contains(string(v.Data), s.match) {
		s.crashed = true
		return errors.New("crash")
	}
	return s.Store.Save(ctx, name, v)
}

// 持久运行在第二次模型请求前中断；恢复前遗忘了召回中的记录：已完成的步骤按意图回放，恢复后的请求不含被遗忘的内容，
// 持久日志中只有引用。
func TestLongTermMemoryDurableResumeDropsForgotten(t *testing.T) {
	store := session.NewMemoryStore()
	ns := memory.WithNamespace(context.Background(), "t1", "alice")
	m, ids := newTestMemory(t, ns, "用户喜欢喝美式咖啡")
	crash := &crashOn{match: "model/turn/1"}
	run := func(ctx context.Context, model *scriptModel) (*AgentOutput, error) {
		dispatched, err := dispatcherTools(tools.DispatchConfig{}, plainTool())
		require.NoError(t, err)
		agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: dispatched, Identity: IdentityConfig{SessionID: "s", DurableScope: "memory"}, Loop: LoopConfig{MaxIterations: 4}, Context: ContextConfig{SessionLog: store, LongTermMemory: m}}))
		require.NoError(t, err)
		crash.Store = session.DurableStore(store, "s")
		return agent.AsRunnable().Invoke(durable.WithJournal(durable.WithExecutionKey(ctx, "run-1"), crash), "推荐一杯咖啡")
	}
	first := newScriptModel(callTool("c1", "lookup"), answer("推荐美式"))
	_, err := run(ns, first)
	require.ErrorContains(t, err, "crash")
	_, found := recallIn(first.request(0).Messages)
	require.True(t, found, "首次执行的请求带召回块")

	_, err = run(memory.WithNamespace(context.Background(), "t1", "bob"), newScriptModel(answer("x")))
	require.ErrorIs(t, err, memory.ErrMemoryNamespaceChanged, "恢复时换了命名空间")

	require.NoError(t, m.Forget(ns, ids[0]))
	resumed := newScriptModel(answer("推荐美式"))
	out, err := run(ns, resumed)
	require.NoError(t, err, "第 0 步的意图不因召回内容被删除而改变")
	require.Equal(t, "推荐美式", out.Result)
	require.Equal(t, 1, resumed.count(), "第 0 步从日志回放")
	recall, found := recallIn(resumed.request(0).Messages)
	require.True(t, found)
	require.Equal(t, memory.RecallPrefix, recall.Content, "被遗忘的记录不再发给模型，只留召回标题")

	for _, ev := range sessionEvents(t, store, "s") {
		require.NotContains(t, string(ev.Data), "美式咖啡", "会话日志与持久日志都没有召回正文")
	}
}

// 与 TestLongTermMemoryDurableResumeDropsForgotten 相同的场景，只多一个 Request 钩子：恢复前遗忘了召回中的记录。
// 钩子只增删或移动消息时意图不变，恢复成功；改写召回正文时正文进入意图，恢复报意图冲突。
func TestLongTermMemoryRequestHookOnRecallResume(t *testing.T) {
	isRecall := func(msg llm.Message) bool {
		return msg.Role == constants.RoleUser && strings.HasPrefix(msg.Content, memory.RecallPrefix)
	}
	for _, c := range []struct {
		name     string
		hook     RequestHook
		conflict bool
	}{
		{"开头插入消息", func(_ context.Context, req *ModelRequest) error {
			req.Request.Messages = append([]llm.Message{llm.SystemMessage("审阅提示")}, req.Request.Messages...)
			return nil
		}, false},
		{"改写", func(_ context.Context, req *ModelRequest) error {
			for i, msg := range req.Request.Messages {
				if isRecall(msg) {
					req.Request.Messages[i].Content = msg.Content + "\n（已审阅）"
				}
			}
			return nil
		}, true},
		{"移到开头", func(_ context.Context, req *ModelRequest) error {
			var recall, rest []llm.Message
			for _, msg := range req.Request.Messages {
				if isRecall(msg) {
					recall = append(recall, msg)
				} else {
					rest = append(rest, msg)
				}
			}
			req.Request.Messages = append(recall, rest...)
			return nil
		}, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			store := session.NewMemoryStore()
			ns := memory.WithNamespace(context.Background(), "t1", "alice")
			m, ids := newTestMemory(t, ns, "用户喜欢喝美式咖啡")
			crash := &crashOn{match: "model/turn/1"}
			run := func(model *scriptModel) error {
				dispatched, err := dispatcherTools(tools.DispatchConfig{}, plainTool())
				require.NoError(t, err)
				agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: dispatched, Identity: IdentityConfig{SessionID: "s", DurableScope: "memory"}, Loop: LoopConfig{MaxIterations: 4}, Context: ContextConfig{SessionLog: store, LongTermMemory: m}, Hooks: HooksConfig{RequestHooks: []HookRule[RequestHook]{{Spec: testSpec("request", ""), Hook: c.hook}}}}))
				require.NoError(t, err)
				crash.Store = session.DurableStore(store, "s")
				_, err = agent.AsRunnable().Invoke(durable.WithJournal(durable.WithExecutionKey(ns, "run-1"), crash), "推荐一杯咖啡")
				return err
			}
			first := newScriptModel(callTool("c1", "lookup"), answer("推荐美式"))
			require.ErrorContains(t, run(first), "crash")
			_, found := recallIn(first.request(0).Messages)
			require.True(t, found)

			require.NoError(t, m.Forget(ns, ids[0]))
			resumed := newScriptModel(answer("推荐美式"))
			err := run(resumed)
			if !c.conflict {
				require.NoError(t, err, "钩子只造成位移，意图不变")
				require.Equal(t, 1, resumed.count(), "第 0 步从日志回放")
				return
			}
			require.True(t, agentErrors.IsKind(err, agentErrors.KindConflict), "意图冲突：%v", err)
			require.ErrorContains(t, err, "intent")
			require.Zero(t, resumed.count(), "意图不一致时不重发已完成的步骤")
		})
	}
}

func TestRecallIntentDependsOnlyOnJournal(t *testing.T) {
	history := []llm.Message{llm.UserMessage("问题")}
	ctxMsg := llm.SystemMessage("运行上下文")
	with := func(text string) []llm.Message {
		msgs := append([]llm.Message{}, history...)
		if text != "" {
			msgs = append(msgs, llm.UserMessage(text))
		}
		return append(msgs, ctxMsg)
	}
	a := recallIntent(with("召回 A"), recallSlot{text: "召回 A", placeholder: "P", index: 1})
	b := recallIntent(with("召回 B"), recallSlot{text: "召回 B", placeholder: "P", index: 1})
	gone := recallIntent(with(""), recallSlot{placeholder: "P", index: 1})
	require.Equal(t, a, b, "同一子集配不同正文，意图相同")
	require.Equal(t, a, gone, "恢复时召回消息消失，意图不变")
	require.Equal(t, []llm.Message{history[0], llm.UserMessage("P"), ctxMsg}, a)
	require.Equal(t, with(""), recallIntent(with(""), recallSlot{index: 1}), "子集为空时没有占位消息")
}

// 召回消息先按位置、再按正文识别：同文用户原文不被误删，钩子造成的位移不导致误删，被改写的召回留在意图里。
func TestRecallIntentLocatesRecall(t *testing.T) {
	for _, tc := range []struct {
		name string
		msgs []llm.Message
		slot recallSlot
		want []llm.Message
	}{
		{
			"召回正文与用户原文相同",
			[]llm.Message{llm.UserMessage("同文"), llm.UserMessage("同文"), llm.SystemMessage("上下文")},
			recallSlot{text: "同文", placeholder: "P", index: 1},
			[]llm.Message{llm.UserMessage("同文"), llm.UserMessage("P"), llm.SystemMessage("上下文")},
		},
		{
			"召回消息在末尾",
			[]llm.Message{llm.UserMessage("问题"), llm.UserMessage("召回")},
			recallSlot{text: "召回", index: 1},
			[]llm.Message{llm.UserMessage("问题")},
		},
		{
			"无召回正文时保留同文用户消息",
			[]llm.Message{llm.UserMessage("同文"), llm.UserMessage("同文")},
			recallSlot{placeholder: "P", index: 1},
			[]llm.Message{llm.UserMessage("同文"), llm.UserMessage("P"), llm.UserMessage("同文")},
		},
		{
			"位置处是召回时优先按位置，不取靠后的同文消息",
			[]llm.Message{llm.UserMessage("同文"), llm.UserMessage("同文")},
			recallSlot{text: "同文", placeholder: "P", index: 0},
			[]llm.Message{llm.UserMessage("P"), llm.UserMessage("同文")},
		},
		{
			"钩子在召回前插入消息时按正文找回",
			[]llm.Message{llm.SystemMessage("钩子"), llm.UserMessage("问题"), llm.UserMessage("召回"), llm.SystemMessage("上下文")},
			recallSlot{text: "召回", placeholder: "P", index: 1},
			[]llm.Message{llm.SystemMessage("钩子"), llm.UserMessage("问题"), llm.UserMessage("P"), llm.SystemMessage("上下文")},
		},
		{
			"召回被改写时保留正文",
			[]llm.Message{llm.UserMessage("问题"), llm.UserMessage("召回（已审阅）")},
			recallSlot{text: "召回", placeholder: "P", index: 1},
			[]llm.Message{llm.UserMessage("问题"), llm.UserMessage("P"), llm.UserMessage("召回（已审阅）")},
		},
		{
			"位置越界时不删除",
			[]llm.Message{llm.UserMessage("问题")},
			recallSlot{text: "召回", index: 5},
			[]llm.Message{llm.UserMessage("问题")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, recallIntent(tc.msgs, tc.slot))
		})
	}
}

// flakyLTM 的前 fails 次登记失败。
type flakyLTM struct {
	*minimalLTM
	fails int
}

func (m *flakyLTM) EnqueueTurn(ctx context.Context, job interfaces.MemoryTurnJob) error {
	if m.fails > 0 {
		m.fails--
		return errors.New("记忆队列不可用")
	}
	return m.minimalLTM.EnqueueTurn(ctx, job)
}

// 轮次已写 turn/end 而登记失败时，下一轮补登；已登记的不重复，过期或被退回的不补，补登失败不挡住新一轮。
func TestLongTermMemoryBackfillsLostEnqueue(t *testing.T) {
	run := func(t *testing.T, log session.Store, ltm interfaces.LongTermMemory, inputs ...string) []error {
		t.Helper()
		var steps []step
		for range inputs {
			steps = append(steps, answer("好的"))
		}
		a, err := Build(context.Background(), Spec{Client: newScriptModel(steps...), Identity: IdentityConfig{SessionID: "s"}, Context: ContextConfig{SessionLog: log, LongTermMemory: ltm}})
		require.NoError(t, err)
		var errs []error
		for _, input := range inputs {
			_, err := a.AsRunnable().Invoke(context.Background(), input)
			errs = append(errs, err)
		}
		return errs
	}
	starts := func(t *testing.T, log session.Store) (seqs []int64) {
		t.Helper()
		for _, ev := range sessionEvents(t, log, "s") {
			if ev.Type == constants.SessionEventTurnStart {
				seqs = append(seqs, ev.Seq)
			}
		}
		return seqs
	}
	from := func(ltm *minimalLTM) (seqs []int64) {
		for _, job := range ltm.enqueued {
			seqs = append(seqs, job.From)
		}
		return seqs
	}
	t.Run("同一实例", func(t *testing.T) {
		log, ltm := session.NewMemoryStore(), &flakyLTM{minimalLTM: newMinimalLTM("租户一", "小林"), fails: 1}
		errs := run(t, log, ltm, "记住：我对花生过敏", "你好", "再见")
		require.ErrorContains(t, errs[0], "记忆队列不可用")
		require.NoError(t, errs[1])
		require.NoError(t, errs[2])
		require.Equal(t, starts(t, log), from(ltm.minimalLTM), "三轮各登记一次")
		require.False(t, ltm.enqueued[0].Aborted)
	})
	t.Run("重启后的实例", func(t *testing.T) {
		log, ltm := session.NewMemoryStore(), &flakyLTM{minimalLTM: newMinimalLTM("租户一", "小林"), fails: 1}
		require.Error(t, run(t, log, ltm, "记住：我对花生过敏")[0])
		require.NoError(t, run(t, log, ltm, "你好")[0])
		require.Equal(t, starts(t, log), from(ltm.minimalLTM))
	})
	t.Run("补登仍失败", func(t *testing.T) {
		log, ltm := session.NewMemoryStore(), &flakyLTM{minimalLTM: newMinimalLTM("租户一", "小林"), fails: 2}
		errs := run(t, log, ltm, "记住：我对花生过敏", "你好")
		require.Error(t, errs[0])
		require.NoError(t, errs[1])
		require.Equal(t, starts(t, log)[1:], from(ltm.minimalLTM))
	})
	t.Run("连续多轮失败后恢复", func(t *testing.T) {
		// 第一轮登记失败；第二轮补登失败、自身登记也失败；第三轮开始前两轮都要补上。
		inputs := []string{"记住：我对花生过敏", "记住：我住在杭州", "你好", "再见"}
		log, ltm := session.NewMemoryStore(), &flakyLTM{minimalLTM: newMinimalLTM("租户一", "小林"), fails: 3}
		errs := run(t, log, ltm, inputs...)
		require.Error(t, errs[0])
		require.Error(t, errs[1])
		require.NoError(t, errs[2])
		require.NoError(t, errs[3])
		require.Equal(t, starts(t, log), from(ltm.minimalLTM), "每轮各登记一次，按对话顺序")

		log, ltm = session.NewMemoryStore(), &flakyLTM{minimalLTM: newMinimalLTM("租户一", "小林"), fails: 3}
		for _, input := range inputs[:2] {
			require.Error(t, run(t, log, ltm, input)[0])
		}
		require.NoError(t, run(t, log, ltm, inputs[2])[0])
		require.Equal(t, starts(t, log), from(ltm.minimalLTM), "每轮换新实例时同样补上")
	})
	t.Run("积压超过一次上限时分轮补完", func(t *testing.T) {
		const outage = memoryBackfillTurns + 2
		// 首轮只有自身登记失败，之后每轮补登与自身登记各失败一次。
		log, ltm := session.NewMemoryStore(), &flakyLTM{minimalLTM: newMinimalLTM("租户一", "小林"), fails: 2*outage - 1}
		inputs := make([]string, outage+2)
		for i := range inputs {
			inputs[i] = fmt.Sprintf("第 %d 件事", i+1)
		}
		run(t, log, ltm, inputs...)
		require.ElementsMatch(t, starts(t, log), from(ltm.minimalLTM), "每轮恰好登记一次")
	})
	t.Run("过期或已退回", func(t *testing.T) {
		for name, prepare := range map[string]func(context.Context, *testing.T, session.Store) context.Context{
			"过期": func(ctx context.Context, _ *testing.T, _ session.Store) context.Context {
				return execscope.With(ctx, laterClock{})
			},
			"已退回": func(ctx context.Context, t *testing.T, log session.Store) context.Context {
				t.Helper()
				events := sessionEvents(t, log, "s")
				_, err := session.Rewind(ctx, log, "s", 0, events[len(events)-1].Seq)
				require.NoError(t, err)
				return ctx
			},
		} {
			t.Run(name, func(t *testing.T) {
				log, ltm := session.NewMemoryStore(), &flakyLTM{minimalLTM: newMinimalLTM("租户一", "小林"), fails: 1}
				require.Error(t, run(t, log, ltm, "记住：我对花生过敏")[0])
				ctx := prepare(context.Background(), t, log)
				a, err := Build(context.Background(), Spec{Client: newScriptModel(answer("好的")), Identity: IdentityConfig{SessionID: "s"}, Context: ContextConfig{SessionLog: log, LongTermMemory: ltm}})
				require.NoError(t, err)
				_, err = a.AsRunnable().Invoke(ctx, "你好")
				require.NoError(t, err)
				require.Len(t, ltm.enqueued, 1, "只登记新的一轮")
			})
		}
	})
}

// laterClock 是比当前晚两天的作用域时钟。
type laterClock struct{}

func (laterClock) Clock() interfaces.Clock { return laterClock{} }
func (laterClock) Now() time.Time          { return time.Now().Add(48 * time.Hour) }
