package multiagent

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

func testCompaction(t *testing.T) *contextpolicy.Compaction {
	t.Helper()
	c, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{
		MaxTokens:  60,
		KeepTokens: 20,
		Estimate:   func(m llm.Message) int { return len([]rune(m.Content)) },
	})
	require.NoError(t, err)
	return c
}

func containsSummary(messages []llm.Message) bool {
	for _, m := range messages {
		if contextpolicy.IsSummary(m) {
			return true
		}
	}
	return false
}

// K-01: 能力 × 拓扑矩阵测试——零工具 Agent 配置 Spec.Compaction 在全部拓扑入口下均生效。
func TestTopologyCompactionMatrix(t *testing.T) {
	longPrompt := "秘密编号 42，" + strings.Repeat("详", 35)
	longReply := strings.Repeat("答", 35)

	seedSession := func(t *testing.T, id string) session.Store {
		t.Helper()
		log := session.NewMemoryStore()
		seedClient := mocks.NewScriptedClient(mocks.TextReply("种子轮", longReply))
		seedAgent, err := builder.Build(context.Background(), builder.Spec{
			Client:   seedClient,
			Identity: builder.IdentityConfig{SessionID: id},
			Context:  builder.ContextConfig{SessionLog: log},
		})
		require.NoError(t, err)
		_, err = seedAgent.AsRunnable().Invoke(context.Background(), longPrompt)
		require.NoError(t, err)
		return log
	}

	assertCompacted := func(t *testing.T, reqs []llm.CompletionRequest) {
		t.Helper()
		require.NotEmpty(t, reqs)
		last := reqs[len(reqs)-1].Messages
		require.True(t, containsSummary(last), "请求应包含压缩摘要")
		for _, m := range last {
			require.NotContains(t, m.Content, "秘密编号", "被压缩的历史原文不应再发送给模型")
		}
	}

	newZeroToolCompacting := func(t *testing.T, client llm.Client, log session.Store, sid, scope string) *builder.ConfigurableAgent {
		t.Helper()
		a, err := builder.Build(context.Background(), builder.Spec{
			Client:     client,
			Compaction: testCompaction(t),
			Identity:   builder.IdentityConfig{SessionID: sid, DurableScope: scope},
			Context:    builder.ContextConfig{SessionLog: log},
		})
		require.NoError(t, err)
		return a
	}

	owned := func(a *builder.ConfigurableAgent) tools.OwnedRunnable[any, *builder.AgentOutput] {
		return tools.OwnedRunnable[any, *builder.AgentOutput]{
			Runnable: a.AsRunnable(),
			Close:    func(context.Context) error { return nil },
		}
	}

	strInput := func(s string) (any, error) { return s, nil }
	strOutput := func(_ string, out *builder.AgentOutput) (string, error) { return out.Result.(string), nil }

	t.Run("Invoke", func(t *testing.T) {
		log := seedSession(t, "s-invoke")
		client := mocks.NewScriptedClient(mocks.TextReply("回答", "ok-invoke"))
		a := newZeroToolCompacting(t, client, log, "s-invoke", "invoke")
		out, err := a.AsRunnable().Invoke(context.Background(), "继续")
		require.NoError(t, err)
		require.Equal(t, "ok-invoke", out.Result)
		assertCompacted(t, client.Requests())
	})

	t.Run("Stream", func(t *testing.T) {
		log := seedSession(t, "s-stream")
		client := mocks.NewScriptedClient(mocks.TextReply("回答", "ok-stream"))
		a := newZeroToolCompacting(t, client, log, "s-stream", "stream")
		ch, err := a.AsRunnable().Stream(context.Background(), "继续")
		require.NoError(t, err)
		var out *builder.AgentOutput
		for chunk := range ch {
			require.NoError(t, chunk.Error)
			if chunk.Done {
				out = chunk.Data
			}
		}
		require.NotNil(t, out)
		require.Equal(t, "ok-stream", out.Result)
		assertCompacted(t, client.Requests())
	})

	t.Run("Handle", func(t *testing.T) {
		log := seedSession(t, "s-handle")
		client := mocks.NewScriptedClient(mocks.TextReply("回答", "ok-handle"))
		a := newZeroToolCompacting(t, client, log, "s-handle", "handle")
		out, err := a.Start(context.Background(), "继续").Wait(context.Background())
		require.NoError(t, err)
		require.Equal(t, "ok-handle", out.Result)
		assertCompacted(t, client.Requests())
	})

	t.Run("Sequential", func(t *testing.T) {
		log := seedSession(t, "s-seq")
		client := mocks.NewScriptedClient(mocks.TextReply("回答", "ok-seq"))
		step, err := AgentStep("worker", func(ctx context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			a := newZeroToolCompacting(t, client, log, "s-seq", "seq")
			return owned(a), nil
		}, IsolationPolicy{}, strInput, strOutput)
		require.NoError(t, err)
		g, err := Sequential(workflow.Config{}, step)
		require.NoError(t, err)
		r, err := g.Compile(context.Background())
		require.NoError(t, err)
		out, err := r.Invoke(context.Background(), "继续")
		require.NoError(t, err)
		require.Equal(t, "ok-seq", out)
		assertCompacted(t, client.Requests())
	})

	t.Run("Loop", func(t *testing.T) {
		log := seedSession(t, "s-loop")
		client := mocks.NewScriptedClient(mocks.TextReply("回答", "ok-loop"))
		step, err := AgentStep("worker", func(ctx context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			a := newZeroToolCompacting(t, client, log, "s-loop", "loop")
			return owned(a), nil
		}, IsolationPolicy{}, strInput, strOutput)
		require.NoError(t, err)
		g, err := Loop(workflow.Config{}, LoopConfig[string]{
			Steps:         []Step[string]{step},
			Until:         func(context.Context, string) (bool, error) { return true, nil },
			MaxIterations: 1,
		})
		require.NoError(t, err)
		r, err := g.Compile(context.Background())
		require.NoError(t, err)
		out, err := r.Invoke(context.Background(), "继续")
		require.NoError(t, err)
		require.Equal(t, "ok-loop", out)
		assertCompacted(t, client.Requests())
	})

	t.Run("Router", func(t *testing.T) {
		supLog := seedSession(t, "s-router-sup")
		memLog := seedSession(t, "s-router-mem")
		supClient := mocks.NewScriptedClient(mocks.TextReply("分流", "route"), mocks.TextReply("完成", "ok-router"))
		memClient := mocks.NewScriptedClient(mocks.TextReply("成员", "ok-member"))
		supervisor, err := AgentStep("supervisor", func(ctx context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			a := newZeroToolCompacting(t, supClient, supLog, "s-router-sup", "router-sup")
			return owned(a), nil
		}, IsolationPolicy{}, strInput, strOutput)
		require.NoError(t, err)
		member, err := AgentStep("worker", func(ctx context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			a := newZeroToolCompacting(t, memClient, memLog, "s-router-mem", "router-mem")
			return owned(a), nil
		}, IsolationPolicy{}, strInput, strOutput)
		require.NoError(t, err)
		g, err := RouterSupervisor(workflow.Config{}, RouterConfig[string]{
			Supervisor: supervisor,
			Members:    []Step[string]{member},
			Next: func(_ context.Context, s string) (string, error) {
				if s == "route" {
					return "worker", nil
				}
				return constants.MultiagentFinish, nil
			},
			MaxRounds: 3,
		})
		require.NoError(t, err)
		r, err := g.Compile(context.Background())
		require.NoError(t, err)
		out, err := r.Invoke(context.Background(), "继续")
		require.NoError(t, err)
		require.Equal(t, "ok-router", out)
		assertCompacted(t, supClient.Requests())
		assertCompacted(t, memClient.Requests())
	})

	t.Run("Parallel", func(t *testing.T) {
		logA := seedSession(t, "s-par-a")
		logB := seedSession(t, "s-par-b")
		clientA := mocks.NewScriptedClient(mocks.TextReply("A", "ok-a"))
		clientB := mocks.NewScriptedClient(mocks.TextReply("B", "ok-b"))
		stepA, err := AgentStep("a", func(ctx context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			a := newZeroToolCompacting(t, clientA, logA, "s-par-a", "par-a")
			return owned(a), nil
		}, IsolationPolicy{}, strInput, strOutput)
		require.NoError(t, err)
		stepB, err := AgentStep("b", func(ctx context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			a := newZeroToolCompacting(t, clientB, logB, "s-par-b", "par-b")
			return owned(a), nil
		}, IsolationPolicy{}, strInput, strOutput)
		require.NoError(t, err)
		par, err := ParallelStep("fanout", ParallelConfig[string]{
			Steps: []Step[string]{stepA, stepB},
			Clone: func(s string) string { return s },
			Merge: func(_ context.Context, _ string, results []workflow.BranchResult[string]) (string, error) {
				return results[0].Value + "+" + results[1].Value, nil
			},
		})
		require.NoError(t, err)
		g, err := Sequential(workflow.Config{}, par)
		require.NoError(t, err)
		r, err := g.Compile(context.Background())
		require.NoError(t, err)
		out, err := r.Invoke(context.Background(), "继续")
		require.NoError(t, err)
		require.Equal(t, "ok-a+ok-b", out)
		assertCompacted(t, clientA.Requests())
		assertCompacted(t, clientB.Requests())
	})

	t.Run("HandoffTools", func(t *testing.T) {
		// HandoffTools 每次调用开启隔离的新会话；零工具成员通过 TurnStopping 续跑触发同一轮内压缩。
		memberClient := mocks.NewScriptedClient(
			mocks.TextReply("成员初稿", "秘密编号 42，"+strings.Repeat("稿", 40)),
			mocks.TextReply("成员定稿", "ok-member"),
		)
		hts, err := HandoffTools(Member{
			Name:        "member",
			Description: "处理成员任务",
			Version:     "v1",
			Factory: func(ctx context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
				a, err := builder.Build(ctx, builder.Spec{
					Client:     memberClient,
					Compaction: testCompaction(t),
					Loop:       builder.LoopConfig{MaxIterations: 3},
					Identity:   builder.IdentityConfig{DurableScope: "handoff-member"},
					Hooks: builder.HooksConfig{
						TurnStopping: []builder.HookRule[builder.TurnStoppingHook]{{
							Spec: tools.HookSpec{Name: "revise", Version: "v1", Owner: "test"},
							Hook: func(_ context.Context, s *builder.Stopping) (string, error) {
								if s.Blocked == 0 {
									return "请精简定稿", nil
								}
								return "", nil
							},
						}},
					},
				})
				if err != nil {
					return tools.OwnedRunnable[any, *builder.AgentOutput]{}, err
				}
				return owned(a), nil
			},
		})
		require.NoError(t, err)
		parentClient := mocks.NewScriptedClient(
			mocks.ToolCallReply("委派", mocks.ToolCall("c1", hts[0].Name(), `{"goal":{"objective":"总结"}}`)),
			mocks.TextReply("汇总", "ok-parent"),
		)
		reg := tools.NewRegistry()
		for _, ht := range hts {
			require.NoError(t, reg.Register(ht))
		}
		disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
		require.NoError(t, err)
		parentLog := seedSession(t, "s-handoff-parent")
		parent, err := builder.Build(context.Background(), builder.Spec{
			Client:     parentClient,
			Tools:      disp.Tools(),
			Compaction: testCompaction(t),
			Loop:       builder.LoopConfig{MaxIterations: 3},
			Identity:   builder.IdentityConfig{SessionID: "s-handoff-parent", DurableScope: "handoff-parent"},
			Context:    builder.ContextConfig{SessionLog: parentLog},
		})
		require.NoError(t, err)
		b, err := budget.New(budget.Config{RootKey: "handoff-compact", Version: "v1", MaxModelRequests: 10})
		require.NoError(t, err)
		out, err := parent.AsRunnable().Invoke(budget.WithController(context.Background(), b), "请委派处理")
		require.NoError(t, err)
		require.Equal(t, "ok-parent", out.Result)
		assertCompacted(t, parentClient.Requests())
		assertCompacted(t, memberClient.Requests())
	})

	t.Run("DurableGraph", func(t *testing.T) {
		log := seedSession(t, "s-durable")
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		client := mocks.NewScriptedClient(mocks.TextReply("持久", "ok-durable"))
		buildGraph := func(c llm.Client) *workflow.DurableGraph[string] {
			step, err := AgentStep("worker", func(ctx context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
				a := newZeroToolCompacting(t, c, log, "s-durable", "durable-worker")
				return owned(a), nil
			}, IsolationPolicy{}, strInput, strOutput)
			require.NoError(t, err)
			g, err := Sequential(workflow.Config{}, step)
			require.NoError(t, err)
			dg, err := g.CompileDurable(context.Background(), workflow.DurableConfig{
				Store:   store,
				Version: "v1",
			})
			require.NoError(t, err)
			return dg
		}
		snap, err := buildGraph(client).Run(context.Background(), "run-compact-1", "继续", "")
		require.NoError(t, err)
		require.True(t, snap.Done)
		require.Equal(t, "ok-durable", snap.State)
		assertCompacted(t, client.Requests())

		// 重放不重复调用模型。
		replayClient := mocks.NewScriptedClient()
		snap2, err := buildGraph(replayClient).Run(context.Background(), "run-compact-1", "继续", "")
		require.NoError(t, err)
		require.True(t, snap2.Done)
		require.Equal(t, "ok-durable", snap2.State)
		require.Empty(t, replayClient.Requests())
	})
}
