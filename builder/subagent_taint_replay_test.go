package builder

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

// G-15: 子 Agent 工具读过不可信内容后，父持久运行中断并换新 Agent 实例恢复，
// 子工具从日志回放时必须把子级全部污点来源恢复到父状态，后续写工具须经审批。
func TestSubAgentToolTaintSurvivesDurableReplay(t *testing.T) {
	t.Run("子Agent多来源污点在父运行审批暂停换实例恢复后保留", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)

		var childRuns, writeRuns, writeAsks atomic.Int32
		fetch := tools.NewBaseTool("fetch", "fetch", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: "untrusted web page", Labels: map[string]string{"source": "web"}}, nil
		}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true, UntrustedOutput: true})
		docs := documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) {
			return []*interfaces.Document{{ID: "d1", PageContent: "external doc"}}, nil
		})
		childReg := tools.NewRegistry()
		require.NoError(t, childReg.Register(fetch))
		childDisp, err := tools.NewDispatcher(childReg, tools.DispatchConfig{
			MetadataOverrides: map[string]tools.MetadataOverride{
				"fetch": {ReadOnly: true, Danger: interfaces.DangerLow, UntrustedOutput: true},
			},
		})
		require.NoError(t, err)

		childTool, err := tools.NewRunnableToolFactory(func(ctx context.Context) (tools.OwnedRunnable[any, *AgentOutput], error) {
			childRuns.Add(1)
			child, err := Build(ctx, Spec{
				Client: mocks.NewScriptedClient(
					mocks.ToolCallReply("c1", mocks.ToolCall("cf1", "fetch", `{}`)),
					mocks.TextReply("c2", "child summary"),
				),
				Tools:     childDisp.Tools(),
				Retriever: docs,
				Retrieval: RetrievalConfig{MaxDocuments: 2, MaxContextRunes: 1000},
				Loop:      LoopConfig{MaxIterations: 4},
				Identity:  IdentityConfig{DurableScope: "child-scope"},
			})
			if err != nil {
				return tools.OwnedRunnable[any, *AgentOutput]{}, err
			}
			return tools.OwnedRunnable[any, *AgentOutput]{
				Runnable: child.AsRunnable(),
				Close:    func(context.Context) error { return nil },
			}, nil
		}, tools.RunnableToolConfig[any, *AgentOutput]{
			Name:        "researcher",
			Description: "child agent",
			ArgsSchema:  `{"type":"object","properties":{"q":{"type":"string"}}}`,
			Version:     "v1",
			Decode:      func(args map[string]any) (any, error) { q, _ := args["q"].(string); return q, nil },
			Encode:      func(out *AgentOutput) (any, error) { return out.Result, nil },
		})
		require.NoError(t, err)

		gate := tools.NewBaseTool("gate", "pause for host", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: "resumed"}, nil
		})
		write := tools.NewBaseTool("write", "write", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			writeRuns.Add(1)
			return &interfaces.ToolOutput{Success: true, Result: "written"}, nil
		})

		parentReg := tools.NewRegistry()
		require.NoError(t, parentReg.Register(childTool))
		require.NoError(t, parentReg.Register(gate))
		require.NoError(t, parentReg.Register(write))
		parentDisp, err := tools.NewDispatcher(parentReg, tools.DispatchConfig{
			MetadataOverrides: map[string]tools.MetadataOverride{
				"gate":  {ReadOnly: true, Danger: interfaces.DangerLow},
				"write": {Danger: interfaces.DangerMedium},
			},
			Pipeline: &tools.Pipeline{
				Pre: []tools.PreRule{{
					Spec: tools.HookSpec{Name: "pause_gate"},
					Hook: func(_ context.Context, c *tools.Call) (tools.PreDecision, error) {
						if c.Tool == "gate" {
							return tools.PreDecision{Kind: tools.PreAsk, Feedback: "pause before write"}, nil
						}
						return tools.PreDecision{Kind: tools.PreAllow}, nil
					},
				}},
				Approver: tools.ApproverFunc(func(ctx context.Context, req tools.ApprovalRequest) (tools.ApprovalResult, error) {
					if req.Call != nil && req.Call.Tool == "gate" {
						if _, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("continue"), json.RawMessage(`{}`), nil); err != nil {
							return tools.ApprovalResult{}, err
						}
						return tools.ApprovalResult{Outcome: tools.ApprovalAllowedOnce}, nil
					}
					if req.Call != nil && req.Call.Tool == "write" {
						writeAsks.Add(1)
					}
					return tools.ApprovalResult{Outcome: tools.ApprovalRejected}, nil
				}),
			},
		})
		require.NoError(t, err)

		newParent := func(client *mocks.ScriptedClient) *ConfigurableAgent {
			agent, err := Build(context.Background(), Spec{
				Client:   client,
				Tools:    parentDisp.Tools(),
				Loop:     LoopConfig{MaxIterations: 6},
				Identity: IdentityConfig{DurableScope: "parent-scope"},
			})
			require.NoError(t, err)
			return agent
		}

		// 首次运行：调用 researcher 后在 gate 处因 Await 暂停。
		parent1 := newParent(mocks.NewScriptedClient(
			mocks.ToolCallReply("p1", mocks.ToolCall("tc-sub", "researcher", `{"q":"news"}`)),
			mocks.ToolCallReply("p2", mocks.ToolCall("tc-gate", "gate", `{}`)),
		))
		baseCtx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "g15-run"), store)
		_, err = parent1.AsRunnable().Invoke(baseCtx, "start")
		waits := durable.Waits(err)
		require.Len(t, waits, 1, "期望在 gate 处暂停，实际 err=%v", err)
		require.EqualValues(t, 1, childRuns.Load())
		require.Equal(t, []string{"source:retrieval", "source:web", "tool:fetch"}, parent1.GetState().TaintedBy())

		// 换全新 Parent 实例恢复：researcher 从日志回放，gate 续跑后模型调用 write。
		parent2 := newParent(mocks.NewScriptedClient(
			mocks.ToolCallReply("p3", mocks.ToolCall("tc-write", "write", `{}`)),
			mocks.TextReply("p4", "done"),
		))
		path := waits[0].Path
		resumeCtx := durable.WithResume(baseCtx, path[len(path)-1].Key, `"ok"`)
		_, err = parent2.AsRunnable().Invoke(resumeCtx, "start")
		require.NoError(t, err)
		require.EqualValues(t, 1, childRuns.Load(), "researcher 应从持久日志回放而不重跑")
		require.Equal(t, []string{"source:retrieval", "source:web", "tool:fetch"}, parent2.GetState().TaintedBy())
		require.EqualValues(t, 0, writeRuns.Load(), "有污点时写工具未经批准不得执行")
		require.EqualValues(t, 1, writeAsks.Load(), "恢复后调用写工具必须触发污点审批")
	})

	t.Run("并发兄弟子Agent互不串染污点", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)

		fetch := tools.NewBaseTool("fetch", "fetch", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: "page", Labels: map[string]string{"source": "web"}}, nil
		}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true, UntrustedOutput: true})
		cReg := tools.NewRegistry()
		require.NoError(t, cReg.Register(fetch))
		cDisp, err := tools.NewDispatcher(cReg, tools.DispatchConfig{
			MetadataOverrides: map[string]tools.MetadataOverride{
				"fetch": {ReadOnly: true, Danger: interfaces.DangerLow, UntrustedOutput: true},
			},
		})
		require.NoError(t, err)

		makeSub := func(name string, tainted bool) interfaces.Tool {
			tool, err := tools.NewRunnableToolFactory(func(ctx context.Context) (tools.OwnedRunnable[any, *AgentOutput], error) {
				var client *mocks.ScriptedClient
				var subTools []interfaces.Tool
				if tainted {
					client = mocks.NewScriptedClient(
						mocks.ToolCallReply("t1", mocks.ToolCall("cf", "fetch", `{}`)),
						mocks.TextReply("t2", "tainted-out"),
					)
					subTools = cDisp.Tools()
				} else {
					client = mocks.NewScriptedClient(mocks.TextReply("c1", "clean-out"))
				}
				sub, err := Build(ctx, Spec{
					Client:   client,
					Tools:    subTools,
					Loop:     LoopConfig{MaxIterations: 4},
					Identity: IdentityConfig{DurableScope: name},
				})
				if err != nil {
					return tools.OwnedRunnable[any, *AgentOutput]{}, err
				}
				return tools.OwnedRunnable[any, *AgentOutput]{
					Runnable: sub.AsRunnable(),
					Close:    func(context.Context) error { return nil },
				}, nil
			}, tools.RunnableToolConfig[any, *AgentOutput]{
				Name:            name,
				Description:     name,
				ArgsSchema:      `{"type":"object"}`,
				Version:         "v1",
				ConcurrentCalls: true,
				Decode:          func(map[string]any) (any, error) { return "go", nil },
				Encode:          func(out *AgentOutput) (any, error) { return out.Result, nil },
			})
			require.NoError(t, err)
			return tool
		}

		pReg := tools.NewRegistry()
		require.NoError(t, pReg.Register(makeSub("clean_sub", false)))
		require.NoError(t, pReg.Register(makeSub("tainted_sub", true)))
		pDisp, err := tools.NewDispatcher(pReg, tools.DispatchConfig{
			MaxConcurrency: 2,
			MetadataOverrides: map[string]tools.MetadataOverride{
				"clean_sub":   {ReadOnly: true, Danger: interfaces.DangerLow, ConcurrentSafe: true},
				"tainted_sub": {ReadOnly: true, Danger: interfaces.DangerLow, ConcurrentSafe: true},
			},
		})
		require.NoError(t, err)

		parent, err := Build(context.Background(), Spec{
			Client: mocks.NewScriptedClient(
				mocks.ToolCallReply("p1", mocks.ToolCall("c-clean", "clean_sub", `{}`), mocks.ToolCall("c-tainted", "tainted_sub", `{}`)),
				mocks.TextReply("p2", "done"),
			),
			Tools:    pDisp.Tools(),
			Loop:     LoopConfig{MaxIterations: 4, ParallelToolCalls: 2},
			Identity: IdentityConfig{DurableScope: "parallel-parent"},
		})
		require.NoError(t, err)
		baseCtx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "parallel-run"), store)
		_, err = parent.AsRunnable().Invoke(baseCtx, "go")
		require.NoError(t, err)
		require.Equal(t, []string{"source:web", "tool:fetch"}, parent.GetState().TaintedBy())

		// 单独回放 clean_sub 与 tainted_sub 的日志条目，验证污点只挂在 tainted_sub 上。
		toolKey := durable.ChildKey("parallel-run", "agent/parallel-parent")
		uClean := state.NewUnifiedState(state.GoalAnchor{})
		_, err = pDisp.Invoke(durable.WithJournal(durable.WithExecutionKey(state.WithUnifiedState(context.Background(), uClean), toolKey), store), tools.ToolRequest{
			Name:  "clean_sub",
			Input: &interfaces.ToolInput{CallID: "turn/0/call/c-clean", Args: map[string]any{}},
		})
		require.NoError(t, err)
		require.Empty(t, uClean.TaintedBy(), "clean_sub 的日志不应被并发的 tainted_sub 污染")

		uTainted := state.NewUnifiedState(state.GoalAnchor{})
		_, err = pDisp.Invoke(durable.WithJournal(durable.WithExecutionKey(state.WithUnifiedState(context.Background(), uTainted), toolKey), store), tools.ToolRequest{
			Name:  "tainted_sub",
			Input: &interfaces.ToolInput{CallID: "turn/0/call/c-tainted", Args: map[string]any{}},
		})
		require.NoError(t, err)
		require.Equal(t, []string{"source:web", "tool:fetch"}, uTainted.TaintedBy())
	})

	t.Run("三级嵌套重放后最外层仍保留最内层污点", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)

		var leafRuns, midRuns atomic.Int32
		fetch := tools.NewBaseTool("fetch", "fetch", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: "leaf page", Labels: map[string]string{"source": "web"}}, nil
		}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true, UntrustedOutput: true})
		leafReg := tools.NewRegistry()
		require.NoError(t, leafReg.Register(fetch))
		leafDisp, err := tools.NewDispatcher(leafReg, tools.DispatchConfig{
			MetadataOverrides: map[string]tools.MetadataOverride{
				"fetch": {ReadOnly: true, Danger: interfaces.DangerLow, UntrustedOutput: true},
			},
		})
		require.NoError(t, err)

		leafTool, err := tools.NewRunnableToolFactory(func(ctx context.Context) (tools.OwnedRunnable[any, *AgentOutput], error) {
			leafRuns.Add(1)
			leaf, err := Build(ctx, Spec{
				Client: mocks.NewScriptedClient(
					mocks.ToolCallReply("l1", mocks.ToolCall("cl1", "fetch", `{}`)),
					mocks.TextReply("l2", "leaf done"),
				),
				Tools:    leafDisp.Tools(),
				Loop:     LoopConfig{MaxIterations: 4},
				Identity: IdentityConfig{DurableScope: "leaf-scope"},
			})
			if err != nil {
				return tools.OwnedRunnable[any, *AgentOutput]{}, err
			}
			return tools.OwnedRunnable[any, *AgentOutput]{
				Runnable: leaf.AsRunnable(),
				Close:    func(context.Context) error { return nil },
			}, nil
		}, tools.RunnableToolConfig[any, *AgentOutput]{
			Name:        "leaf",
			Description: "leaf",
			ArgsSchema:  `{"type":"object"}`,
			Version:     "v1",
			Decode:      func(map[string]any) (any, error) { return "go", nil },
			Encode:      func(out *AgentOutput) (any, error) { return out.Result, nil },
		})
		require.NoError(t, err)

		midReg := tools.NewRegistry()
		require.NoError(t, midReg.Register(leafTool))
		midDisp, err := tools.NewDispatcher(midReg, tools.DispatchConfig{})
		require.NoError(t, err)

		midTool, err := tools.NewRunnableToolFactory(func(ctx context.Context) (tools.OwnedRunnable[any, *AgentOutput], error) {
			midRuns.Add(1)
			mid, err := Build(ctx, Spec{
				Client: mocks.NewScriptedClient(
					mocks.ToolCallReply("m1", mocks.ToolCall("cm1", "leaf", `{}`)),
					mocks.TextReply("m2", "mid done"),
				),
				Tools:    midDisp.Tools(),
				Loop:     LoopConfig{MaxIterations: 4},
				Identity: IdentityConfig{DurableScope: "mid-scope"},
			})
			if err != nil {
				return tools.OwnedRunnable[any, *AgentOutput]{}, err
			}
			return tools.OwnedRunnable[any, *AgentOutput]{
				Runnable: mid.AsRunnable(),
				Close:    func(context.Context) error { return nil },
			}, nil
		}, tools.RunnableToolConfig[any, *AgentOutput]{
			Name:        "mid",
			Description: "mid",
			ArgsSchema:  `{"type":"object"}`,
			Version:     "v1",
			Decode:      func(map[string]any) (any, error) { return "go", nil },
			Encode:      func(out *AgentOutput) (any, error) { return out.Result, nil },
		})
		require.NoError(t, err)

		gate := tools.NewBaseTool("gate", "gate", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
		})
		rootReg := tools.NewRegistry()
		require.NoError(t, rootReg.Register(midTool))
		require.NoError(t, rootReg.Register(gate))
		rootDisp, err := tools.NewDispatcher(rootReg, tools.DispatchConfig{
			MetadataOverrides: map[string]tools.MetadataOverride{
				"gate": {ReadOnly: true, Danger: interfaces.DangerLow},
			},
			Pipeline: &tools.Pipeline{
				Pre: []tools.PreRule{{
					Spec: tools.HookSpec{Name: "pause_gate"},
					Hook: func(_ context.Context, c *tools.Call) (tools.PreDecision, error) {
						if c.Tool == "gate" {
							return tools.PreDecision{Kind: tools.PreAsk, Feedback: "pause"}, nil
						}
						return tools.PreDecision{Kind: tools.PreAllow}, nil
					},
				}},
				Approver: tools.ApproverFunc(func(ctx context.Context, req tools.ApprovalRequest) (tools.ApprovalResult, error) {
					if req.Call != nil && req.Call.Tool == "gate" {
						if _, err := durable.Await(ctx, durable.WaitToken[json.RawMessage]("root-continue"), json.RawMessage(`{}`), nil); err != nil {
							return tools.ApprovalResult{}, err
						}
						return tools.ApprovalResult{Outcome: tools.ApprovalAllowedOnce}, nil
					}
					return tools.ApprovalResult{Outcome: tools.ApprovalRejected}, nil
				}),
			},
		})
		require.NoError(t, err)

		newRoot := func(client *mocks.ScriptedClient) *ConfigurableAgent {
			a, err := Build(context.Background(), Spec{
				Client:   client,
				Tools:    rootDisp.Tools(),
				Loop:     LoopConfig{MaxIterations: 6},
				Identity: IdentityConfig{DurableScope: "root-scope"},
			})
			require.NoError(t, err)
			return a
		}

		baseCtx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "root-run"), store)
		root1 := newRoot(mocks.NewScriptedClient(
			mocks.ToolCallReply("r1", mocks.ToolCall("cr1", "mid", `{}`)),
			mocks.ToolCallReply("r2", mocks.ToolCall("cr2", "gate", `{}`)),
		))
		_, err = root1.AsRunnable().Invoke(baseCtx, "go")
		waits := durable.Waits(err)
		require.Len(t, waits, 1, "err=%v", err)
		require.EqualValues(t, 1, leafRuns.Load())
		require.EqualValues(t, 1, midRuns.Load())
		require.Equal(t, []string{"source:web", "tool:fetch"}, root1.GetState().TaintedBy())

		root2 := newRoot(mocks.NewScriptedClient(mocks.TextReply("r3", "done")))
		path := waits[0].Path
		_, err = root2.AsRunnable().Invoke(durable.WithResume(baseCtx, path[len(path)-1].Key, `"ok"`), "go")
		require.NoError(t, err)
		require.EqualValues(t, 1, leafRuns.Load(), "leaf 不应重跑")
		require.EqualValues(t, 1, midRuns.Load(), "mid 应从日志回放")
		require.Equal(t, []string{"source:web", "tool:fetch"}, root2.GetState().TaintedBy())
	})
}
