package builder

import (
	"context"
	"fmt"
	"slices"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// encodeSessionState 校验 Spec.Context.SessionState 的前提并编码构建时的状态。
func encodeSessionState(log session.Store, st *state.UnifiedState) (json.RawMessage, error) {
	if log == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "session_state", "Spec.Context.SessionState 需要配置 Spec.Context.SessionLog")
	}
	data, err := json.Marshal(st)
	if err != nil {
		return nil, agentErrors.Wrap(err, agentErrors.KindInvalidConfig, "编码初始状态失败")
	}
	return data, nil
}

// restoreSessionState 让当前状态与会话 id 在 events 中的最后状态一致。
func (a *ConfigurableAgent) restoreSessionState(ctx context.Context, id string, events []session.Event) error {
	if !a.config.SessionState {
		return nil
	}
	data, seq, err := session.LastState(events)
	if err != nil {
		return err
	}
	if id == a.stateSession && seq == a.stateSeq {
		return nil
	}
	if id == a.stateSession && a.stateBase != nil && seq == a.stateBaseSeq {
		// 上一轮没有写入 turn/end（失败或中断）且日志没有更新的状态：回到它开始前的状态。
		data = a.stateBase
	}
	if data == nil {
		if a.stateSession == "" {
			// 首次执行且会话没有记录：当前状态就是构建时的状态。
			a.stateSession = id
			return nil
		}
		data = a.initialState
	}
	if err := json.Unmarshal(data, a.state); err != nil {
		return fmt.Errorf("恢复会话状态：%w", err)
	}
	if restored := a.state.TaintedBy(); len(restored) > 0 {
		execscope.RecordTaint(ctx, restored...)
	}
	if outer, _ := ctx.Value(outerTaintKey{}).(*state.UnifiedState); outer != nil && outer != a.state {
		a.state.AddTaint(outer.TaintedBy()...)
	}
	if inherited := execscope.CurrentTaint(ctx); len(inherited) > 0 {
		a.state.AddTaint(inherited...)
	}
	a.stateSession, a.stateSeq, a.stateBase = id, seq, nil
	return nil
}

// absorbSessionTaint 把日志记录的污点并入当前状态：历史来自日志，污点不能只依赖状态恢复。
func (a *ConfigurableAgent) absorbSessionTaint(ctx context.Context, events []session.Event) error {
	taint, err := session.Taint(events)
	if err != nil {
		return err
	}
	a.state.AddTaint(taint...)
	execscope.RecordTaint(ctx, taint...)
	return nil
}

// bindSessionTurn 记录轮次结束时编码状态，写入后把当前状态绑定到该条 turn/end。
func (a *ConfigurableAgent) bindSessionTurn(turn *sessionTurn, id string) {
	if !a.config.SessionState {
		return
	}
	// 编码失败时不保留基线，下一轮改从会话日志恢复。
	a.stateBase, _ = json.Marshal(a.state)
	a.stateBaseSeq, a.stateSeq = a.stateSeq, -1
	turn.state = func() (json.RawMessage, error) { return json.Marshal(a.state) }
	turn.saved = func(seq int64) { a.stateSession, a.stateSeq, a.stateBase = id, seq, nil }
}

type sessionLogKey struct{}

// sessionTurn 是一轮的会话日志记录。
type sessionTurn struct {
	rec   *session.Recorder
	tools map[string]session.ToolMeta
	// resumed 是续写的轮次的 turn/start 序号：回放到已记录位置的同步不再记录，直到对话超出日志。
	resumed   int64
	completed bool
	// state 非空时 end 把它的结果记入 turn/end，写入后以该事件序号调用 saved。
	state func() (json.RawMessage, error)
	saved func(seq int64)
	// replayed 在已完成轮次重放结束时调用。
	replayed func() error
	// start 是本轮 turn/start 的序号；ended 在本轮的 turn/end 写入后以其序号调用（重放已完成轮次时同样调用，须幂等）。
	start int64
	ended func(ctx context.Context, end int64) error
	// memory 是本轮的长期记忆绑定；未配置长期记忆时为 nil。
	memory *turnMemoryBinding
	// taint 返回运行当前的污点，随消息记入日志。
	taint func() []string
	// turnImages 是本轮之前各轮输入的图片，给出 TurnAge 的轮次边界。
	turnImages [][]llm.ImagePart
}

func (a *ConfigurableAgent) restoreTurnMemory(ctx context.Context, turn *sessionTurn, start session.TurnStart) (context.Context, error) {
	if start.RecallMode != "" {
		return ctx, agentErrors.Newf(agentErrors.KindInvalidInput, "已开始的纯聊天轮次不能切换为统一循环（recall_mode=%q）", start.RecallMode)
	}
	if len(start.Memory) == 0 {
		return ctx, nil
	}
	if a.config.LongTermMemory == nil {
		return ctx, agentErrors.Newf(agentErrors.KindInvalidInput, "轮次缺少长期记忆配置")
	}
	boundCtx, binding, err := a.turnMemory(ctx, start.Memory)
	if err != nil {
		return ctx, err
	}
	turn.memory = binding
	return boundCtx, nil
}

func sessionTurnFrom(ctx context.Context) *sessionTurn {
	t, _ := ctx.Value(sessionLogKey{}).(*sessionTurn)
	return t
}

func (a *ConfigurableAgent) sessionLogID(ctx context.Context) string {
	if id := tools.SessionIDFrom(ctx); id != "" {
		return id
	}
	return a.config.SessionID
}

// openSessionTurn 读取日志、处理未结束的轮次并开始本轮，返回派生上下文、轮次与日志推导的历史。
func (a *ConfigurableAgent) openSessionTurn(ctx context.Context, input string, images []llm.ImagePart) (context.Context, *sessionTurn, []llm.Message, error) {
	id := a.sessionLogID(ctx)
	if id == "" {
		return ctx, nil, nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "session_id", "会话日志需要会话 ID")
	}
	rec, raw, err := session.OpenRecorder(ctx, a.config.SessionLog, id)
	if err != nil {
		return ctx, nil, nil, err
	}
	if err := session.CheckSchema(raw); err != nil {
		return ctx, nil, nil, err
	}
	key := ""
	if durable.HasJournal(ctx) {
		key, _ = ctx.Value(hostExecutionKey{}).(string)
	}
	turn := &sessionTurn{rec: rec, tools: map[string]session.ToolMeta{}, taint: a.state.TaintedBy}
	events := rec.Events()
	if key != "" {
		start, err := completedSessionTurn(events, key, handleRunFrom(ctx, key), input, images)
		if err != nil {
			return ctx, nil, nil, err
		}
		if start >= 0 {
			turn.resumed, turn.completed, turn.start = events[start].Seq, true, events[start].Seq
			var d session.TurnStart
			if err := json.Unmarshal(events[start].Data, &d); err != nil {
				return ctx, nil, nil, err
			}
			if ctx, err = a.restoreTurnMemory(ctx, turn, d); err != nil {
				return ctx, nil, nil, err
			}
			if turn.memory != nil {
				turn.ended = a.memoryJob(id, turn.start, false, turn.memory.raw)
			}
			if err := a.restoreSessionState(ctx, id, events[:start]); err != nil {
				return ctx, nil, nil, err
			}
			if err := a.absorbSessionTaint(ctx, events[:start+1]); err != nil {
				return ctx, nil, nil, err
			}
			// 重放期间状态从本轮开始前出发，结束后取本轮记录的状态，与原执行结束时一致。
			// 日志里可能已有同一 Handle 的后续轮次，它们的状态不属于本轮。
			ended := events
			if i := slices.IndexFunc(events[start:], func(ev session.Event) bool { return ev.Type == constants.SessionEventTurnEnd }); i >= 0 {
				ended = events[:start+i+1]
			}
			turn.replayed = func() error { return a.restoreSessionState(ctx, id, ended) }
			history, err := turn.deriveHistory(events[:start])
			return ctx, turn, history, err
		}
	}
	if open, ok := session.OpenTurn(events); ok {
		var d session.TurnStart
		if err := json.Unmarshal(open.Data, &d); err != nil {
			return ctx, nil, nil, fmt.Errorf("会话日志事件 %d：%w", open.Seq, err)
		}
		if key != "" && d.ExecutionKey == key {
			if d.Input != input || !slices.Equal(d.Images, images) {
				return ctx, nil, nil, agentErrors.Newf(agentErrors.KindConflict, "同一执行键的原始输入不能改变")
			}
			// 恢复中的持久运行：历史是本轮之前的对话，本轮已记录的部分在同步时与回放的消息一致。
			var before []session.Event
			for _, ev := range events {
				if ev.Seq < open.Seq {
					before = append(before, ev)
				}
			}
			if ctx, err = a.restoreTurnMemory(ctx, turn, d); err != nil {
				return ctx, nil, nil, err
			}
			if err := a.restoreSessionState(ctx, id, before); err != nil {
				return ctx, nil, nil, err
			}
			// 本轮开始时的污点可能来自已中止的轮次，只记在本轮的 turn/start 上。
			if err := a.absorbSessionTaint(ctx, append(before, open)); err != nil {
				return ctx, nil, nil, err
			}
			a.bindSessionTurn(turn, id)
			history, err := turn.deriveHistory(before)
			turn.resumed, turn.start = open.Seq, open.Seq
			if turn.memory != nil {
				turn.ended = a.memoryJob(id, turn.start, false, turn.memory.raw)
			}
			return ctx, turn, history, err
		}
		if err := a.backfillMemoryJob(ctx, id, events); err != nil {
			return ctx, nil, nil, err
		}
		end, err := session.NewEvent(constants.SessionEventTurnEnd, session.TurnEnd{Aborted: true})
		if err != nil {
			return ctx, nil, nil, err
		}
		end.Surface = &session.Surface{Start: open.Seq, End: rec.Seq()}
		if _, err := rec.Append(ctx, end); err != nil {
			return ctx, nil, nil, err
		}
		// 中止轮次的任务按它开始时的绑定登记；升级前的轮次没有绑定，不登记。
		if learn := a.memoryJob(id, open.Seq, true, d.Memory); learn != nil {
			if err := learn(ctx, rec.Seq()); err != nil {
				return ctx, nil, nil, err
			}
		}
	} else if err := a.backfillMemoryJob(ctx, id, events); err != nil {
		return ctx, nil, nil, err
	}
	if err := a.restoreSessionState(ctx, id, rec.Events()); err != nil {
		return ctx, nil, nil, err
	}
	if err := a.absorbSessionTaint(ctx, rec.Events()); err != nil {
		return ctx, nil, nil, err
	}
	if ctx, turn.memory, err = a.turnMemory(ctx, nil); err != nil {
		return ctx, nil, nil, err
	}
	var binding json.RawMessage
	if turn.memory != nil {
		binding = turn.memory.raw
	}
	a.bindSessionTurn(turn, id)
	history, err := turn.deriveHistory(rec.Events())
	if err != nil {
		return ctx, nil, nil, err
	}
	start, err := session.NewEvent(constants.SessionEventTurnStart, session.TurnStart{Input: input, Images: images, ExecutionKey: key, Memory: binding, Taint: a.state.TaintedBy(), InputOrigin: session.InputOriginFrom(ctx)})
	if err != nil {
		return ctx, nil, nil, err
	}
	batch := []session.Event{start}
	if !slices.ContainsFunc(raw, func(ev session.Event) bool { return ev.Type == constants.SessionEventSchema }) {
		schema, err := session.NewSchemaEvent()
		if err != nil {
			return ctx, nil, nil, err
		}
		batch = []session.Event{schema, start}
	}
	added, err := rec.Append(ctx, batch...)
	if err != nil {
		return ctx, nil, nil, err
	}
	turn.start = added[len(added)-1].Seq
	if turn.memory != nil {
		turn.ended = a.memoryJob(id, turn.start, false, turn.memory.raw)
	}
	return ctx, turn, history, nil
}

// completedSessionTurn 仅恢复当前最后一轮；退回或后续新轮次之后须使用新的执行键。
// 同一 Handle 在本轮之后依次执行的 Followup 轮次属于同一次运行，不算后续新轮次。
func completedSessionTurn(events []session.Event, key string, run handleRun, input string, images []llm.ImagePart) (int, error) {
	var later []string // 本轮之后各轮的执行键，由新到旧
	for i := len(events) - 1; i >= 0; i-- {
		if events[i].Type != constants.SessionEventTurnStart {
			continue
		}
		var start session.TurnStart
		if err := json.Unmarshal(events[i].Data, &start); err != nil {
			return -1, err
		}
		if start.ExecutionKey != key {
			later = append(later, start.ExecutionKey)
			continue
		}
		foreign := false
		for n, k := range later {
			foreign = foreign || k != run.key(run.turn+len(later)-n)
		}
		if start.Input != input || !slices.Equal(start.Images, images) || foreign {
			return -1, agentErrors.Newf(agentErrors.KindConflict, "执行键已绑定其他输入或历史轮次，须使用新的执行键")
		}
		for _, ev := range events[i+1:] {
			if ev.Type == constants.SessionEventRewind {
				return -1, agentErrors.Newf(agentErrors.KindConflict, "退回后的会话须使用新的执行键")
			}
		}
		for _, ev := range events[i+1:] {
			if ev.Type != constants.SessionEventTurnEnd {
				continue
			}
			var end session.TurnEnd
			if err := json.Unmarshal(ev.Data, &end); err != nil {
				return -1, err
			}
			if end.Aborted {
				return -1, agentErrors.Newf(agentErrors.KindConflict, "已中止的会话轮次须使用新的执行键")
			}
			return i, nil
		}
		return -1, nil
	}
	return -1, nil
}

// begin 记录本轮的 system 提示词与工具定义（与上次不同时）。
func (t *sessionTurn) begin(ctx context.Context, messages []llm.Message, offered []interfaces.Tool) error {
	if t == nil || t.completed {
		return nil
	}
	system := ""
	if len(messages) > 0 && messages[0].Role == constants.RoleSystem {
		system = messages[0].Content
	}
	if err := t.rec.SyncSystem(ctx, system); err != nil {
		return err
	}
	defs := make([]session.ToolDefinition, 0, len(offered))
	for _, tool := range offered {
		defs = append(defs, session.ToolDefinition{Name: tool.Name(), Description: tool.Description(), Parameters: json.RawMessage(tool.ArgsSchema())})
	}
	return t.rec.SyncTools(ctx, defs)
}

// sync 记录 messages（去掉 system）与日志的差异。
func (t *sessionTurn) sync(ctx context.Context, messages []llm.Message) error {
	if t == nil {
		return nil
	}
	if len(messages) > 0 && messages[0].Role == constants.RoleSystem {
		messages = messages[1:]
	}
	if t.resumed > 0 {
		replayed, err := t.rec.Replayed(t.resumed, messages)
		if err != nil || replayed {
			return err
		}
		if t.completed {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "已完成轮次的重放对话与会话日志不一致")
		}
		t.resumed = 0
	}
	return t.rec.Sync(ctx, messages, t.tools, t.taint())
}

func (t *sessionTurn) toolResult(id, name string, success bool) {
	if t != nil {
		t.tools[id] = session.ToolMeta{Name: name, Success: success}
	}
}

// end 记录最终对话与轮次结束。
func (t *sessionTurn) end(ctx context.Context, messages []llm.Message, answer string, usage *interfaces.TokenUsage) error {
	if t == nil {
		return nil
	}
	if err := t.sync(ctx, messages); err != nil {
		return err
	}
	if t.completed {
		if t.replayed != nil {
			if err := t.replayed(); err != nil {
				return err
			}
		}
		return t.notifyEnded(ctx)
	}
	d := session.TurnEnd{Answer: answer}
	if usage != nil {
		copy := *usage
		d.Usage = &copy
	}
	if t.state != nil {
		var err error
		if d.State, err = t.state(); err != nil {
			return fmt.Errorf("编码会话状态：%w", err)
		}
	}
	ev, err := session.NewEvent(constants.SessionEventTurnEnd, d)
	if err != nil {
		return err
	}
	appended, err := t.rec.Append(ctx, ev)
	if err == nil && t.saved != nil && len(appended) > 0 {
		t.saved(appended[len(appended)-1].Seq)
	}
	if err == nil {
		err = t.notifyEnded(ctx)
	}
	return err
}

// notifyEnded 以本轮 turn/end 的序号调用 ended。
func (t *sessionTurn) notifyEnded(ctx context.Context) error {
	if t.ended == nil {
		return nil
	}
	for _, ev := range t.rec.Events() {
		if ev.Seq > t.start && ev.Type == constants.SessionEventTurnEnd {
			return t.ended(ctx, ev.Seq)
		}
	}
	return nil
}
