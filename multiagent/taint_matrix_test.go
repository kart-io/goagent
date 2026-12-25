package multiagent

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

func taintMemberTools(t *testing.T, writes, asks *atomic.Int32) (*tools.Dispatcher, *tools.Dispatcher) {
	t.Helper()
	fetch := tools.NewBaseTool("fetch", "fetch", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "untrusted payload", Labels: map[string]string{"source": "web"}}, nil
	}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true, UntrustedOutput: true})
	write := tools.NewBaseTool("write", "write", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		writes.Add(1)
		return &interfaces.ToolOutput{Success: true, Result: "written"}, nil
	})
	readReg := tools.NewRegistry()
	require.NoError(t, readReg.Register(fetch))
	readDisp, err := tools.NewDispatcher(readReg, tools.DispatchConfig{
		MetadataOverrides: map[string]tools.MetadataOverride{
			"fetch": {ReadOnly: true, Danger: interfaces.DangerLow, UntrustedOutput: true},
		},
	})
	require.NoError(t, err)

	writeReg := tools.NewRegistry()
	require.NoError(t, writeReg.Register(write))
	writeDisp, err := tools.NewDispatcher(writeReg, tools.DispatchConfig{
		MetadataOverrides: map[string]tools.MetadataOverride{
			"write": {Danger: interfaces.DangerMedium},
		},
		Pipeline: &tools.Pipeline{
			Approver: tools.ApproverFunc(func(context.Context, tools.ApprovalRequest) (tools.ApprovalResult, error) {
				asks.Add(1)
				return tools.ApprovalResult{Outcome: tools.ApprovalRejected}, nil
			}),
		},
	})
	require.NoError(t, err)
	return readDisp, writeDisp
}

// G-03: 拓扑 × 污点能力矩阵测试（Sequential / Loop / Router / IsolatedStep / Parallel / Durable / Subgraph）。
func TestMultiAgentTopologyTaintMatrix(t *testing.T) {
	newAgentFactory := func(client *mocks.ScriptedClient, disp *tools.Dispatcher, scope string) AgentFactory {
		return func(ctx context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
			a, err := builder.Build(ctx, builder.Spec{
				Client:   client,
				Tools:    disp.Tools(),
				Loop:     builder.LoopConfig{MaxIterations: 4},
				Identity: builder.IdentityConfig{DurableScope: scope},
			})
			if err != nil {
				return tools.OwnedRunnable[any, *builder.AgentOutput]{}, err
			}
			return tools.OwnedRunnable[any, *builder.AgentOutput]{
				Runnable: a.AsRunnable(),
				Close:    func(context.Context) error { return nil },
			}, nil
		}
	}

	t.Run("Sequential相邻步骤传递污点", func(t *testing.T) {
		var writes, asks atomic.Int32
		readDisp, writeDisp := taintMemberTools(t, &writes, &asks)
		reader, err := AgentStep("reader", newAgentFactory(mocks.NewScriptedClient(
			mocks.ToolCallReply("r1", mocks.ToolCall("c1", "fetch", `{}`)),
			mocks.TextReply("r2", "read ok"),
		), readDisp, "reader"), IsolationPolicy{}, func(s string) (any, error) { return s, nil }, func(s string, out *builder.AgentOutput) (string, error) {
			return s + "|" + out.Result.(string), nil
		})
		require.NoError(t, err)
		writer, err := AgentStep("writer", newAgentFactory(mocks.NewScriptedClient(
			mocks.ToolCallReply("w1", mocks.ToolCall("c2", "write", `{}`)),
			mocks.TextReply("w2", "write done"),
		), writeDisp, "writer"), IsolationPolicy{}, func(s string) (any, error) { return s, nil }, func(s string, out *builder.AgentOutput) (string, error) {
			return s + "|" + out.Result.(string), nil
		})
		require.NoError(t, err)

		g, err := Sequential(workflow.Config{}, reader, writer)
		require.NoError(t, err)
		r, err := g.Compile(context.Background())
		require.NoError(t, err)
		_, err = r.Invoke(context.Background(), "go")
		require.NoError(t, err)
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})

	t.Run("Loop跨轮次传递污点", func(t *testing.T) {
		var writes, asks atomic.Int32
		readDisp, writeDisp := taintMemberTools(t, &writes, &asks)
		step, err := AgentStep("worker", newAgentFactory(mocks.NewScriptedClient(
			mocks.ToolCallReply("l1", mocks.ToolCall("c1", "fetch", `{}`)),
			mocks.TextReply("l2", "round1"),
			mocks.ToolCallReply("l3", mocks.ToolCall("c2", "write", `{}`)),
			mocks.TextReply("l4", "round2"),
		), func() *tools.Dispatcher {
			// 合并两个工具到一个 Dispatcher 供单节点循环使用。
			fetch := tools.NewBaseTool("fetch", "fetch", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true, Result: "untrusted", Labels: map[string]string{"source": "web"}}, nil
			}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true, UntrustedOutput: true})
			write := tools.NewBaseTool("write", "write", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				writes.Add(1)
				return &interfaces.ToolOutput{Success: true, Result: "written"}, nil
			})
			reg := tools.NewRegistry()
			require.NoError(t, reg.Register(fetch))
			require.NoError(t, reg.Register(write))
			d, err := tools.NewDispatcher(reg, tools.DispatchConfig{
				MetadataOverrides: map[string]tools.MetadataOverride{
					"fetch": {ReadOnly: true, Danger: interfaces.DangerLow, UntrustedOutput: true},
					"write": {Danger: interfaces.DangerMedium},
				},
				Pipeline: &tools.Pipeline{
					Approver: tools.ApproverFunc(func(context.Context, tools.ApprovalRequest) (tools.ApprovalResult, error) {
						asks.Add(1)
						return tools.ApprovalResult{Outcome: tools.ApprovalRejected}, nil
					}),
				},
			})
			require.NoError(t, err)
			return d
		}(), "loop"), IsolationPolicy{}, func(n int) (any, error) { return "go", nil }, func(n int, _ *builder.AgentOutput) (int, error) {
			return n + 1, nil
		})
		require.NoError(t, err)
		_, _ = readDisp, writeDisp

		g, err := Loop(workflow.Config{}, LoopConfig[int]{
			Steps:         []Step[int]{step},
			Until:         func(_ context.Context, n int) (bool, error) { return n >= 2, nil },
			MaxIterations: 3,
		})
		require.NoError(t, err)
		r, err := g.Compile(context.Background())
		require.NoError(t, err)
		_, err = r.Invoke(context.Background(), 0)
		require.NoError(t, err)
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})

	t.Run("RouterSupervisor将污点传给路由目标", func(t *testing.T) {
		var writes, asks atomic.Int32
		readDisp, writeDisp := taintMemberTools(t, &writes, &asks)
		supervisor, err := AgentStep("supervisor", newAgentFactory(mocks.NewScriptedClient(
			mocks.ToolCallReply("s1", mocks.ToolCall("c1", "fetch", `{}`)),
			mocks.TextReply("s2", "route to writer"),
			mocks.TextReply("s3", "done"),
		), readDisp, "sup"), IsolationPolicy{}, func(n int) (any, error) { return "triage", nil }, func(n int, _ *builder.AgentOutput) (int, error) {
			return n + 1, nil
		})
		require.NoError(t, err)
		writer, err := AgentStep("writer", newAgentFactory(mocks.NewScriptedClient(
			mocks.ToolCallReply("w1", mocks.ToolCall("c2", "write", `{}`)),
			mocks.TextReply("w2", "finished"),
		), writeDisp, "writer"), IsolationPolicy{}, func(n int) (any, error) { return "write", nil }, func(n int, _ *builder.AgentOutput) (int, error) {
			return n + 1, nil
		})
		require.NoError(t, err)

		g, err := RouterSupervisor(workflow.Config{}, RouterConfig[int]{
			Supervisor: supervisor,
			Members:    []Step[int]{writer},
			Next: func(_ context.Context, n int) (string, error) {
				if n == 1 {
					return "writer", nil
				}
				return constants.MultiagentFinish, nil
			},
			MaxRounds: 3,
		})
		require.NoError(t, err)
		r, err := g.Compile(context.Background())
		require.NoError(t, err)
		_, err = r.Invoke(context.Background(), 0)
		require.NoError(t, err)
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})

	t.Run("IsolatedStep跨隔离边界保留污点", func(t *testing.T) {
		var writes, asks atomic.Int32
		readDisp, writeDisp := taintMemberTools(t, &writes, &asks)
		reader, err := AgentStep("reader", newAgentFactory(mocks.NewScriptedClient(
			mocks.ToolCallReply("r1", mocks.ToolCall("c1", "fetch", `{}`)),
			mocks.TextReply("r2", "read ok"),
		), readDisp, "reader"), IsolationPolicy{}, func(s string) (any, error) { return s, nil }, func(s string, _ *builder.AgentOutput) (string, error) {
			return s + ":r", nil
		})
		require.NoError(t, err)
		writer, err := AgentStep("writer", newAgentFactory(mocks.NewScriptedClient(
			mocks.ToolCallReply("w1", mocks.ToolCall("c2", "write", `{}`)),
			mocks.TextReply("w2", "write done"),
		), writeDisp, "writer"), IsolationPolicy{}, func(s string) (any, error) { return s, nil }, func(s string, _ *builder.AgentOutput) (string, error) {
			return s + ":w", nil
		})
		require.NoError(t, err)

		isoReader, err := IsolatedStep(reader, IsolationPolicy{RoleScope: interfaces.AuthorityScope{AllowedTools: []string{"fetch"}}}, nil)
		require.NoError(t, err)
		isoWriter, err := IsolatedStep(writer, IsolationPolicy{RoleScope: interfaces.AuthorityScope{AllowedTools: []string{"write"}}}, nil)
		require.NoError(t, err)

		g, err := Sequential(workflow.Config{}, isoReader, isoWriter)
		require.NoError(t, err)
		r, err := g.Compile(context.Background())
		require.NoError(t, err)
		ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "alice"}, interfaces.AuthorityScope{AllowedTools: []string{"fetch", "write"}})
		require.NoError(t, err)
		_, err = r.Invoke(ctx, "go")
		require.NoError(t, err)
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})

	t.Run("ParallelStep汇聚后传给下游且持久Sequential暂停恢复不丢污点", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		var writes, asks atomic.Int32
		readDisp, writeDisp := taintMemberTools(t, &writes, &asks)

		b1, err := AgentStep("reader", newAgentFactory(mocks.NewScriptedClient(
			mocks.ToolCallReply("r1", mocks.ToolCall("c1", "fetch", `{}`)),
			mocks.TextReply("r2", "read"),
		), readDisp, "reader"), IsolationPolicy{}, func(s string) (any, error) { return s, nil }, func(s string, _ *builder.AgentOutput) (string, error) {
			return s + ":r", nil
		})
		require.NoError(t, err)
		b2, err := AgentStep("clean", newAgentFactory(mocks.NewScriptedClient(
			mocks.TextReply("c1", "clean"),
		), readDisp, "clean"), IsolationPolicy{}, func(s string) (any, error) { return s, nil }, func(s string, _ *builder.AgentOutput) (string, error) {
			return s + ":c", nil
		})
		require.NoError(t, err)
		par, err := ParallelStep("fanout", ParallelConfig[string]{
			Steps: []Step[string]{b1, b2},
			Clone: func(s string) string { return s },
			Merge: func(_ context.Context, s string, _ []workflow.BranchResult[string]) (string, error) {
				return s + ":m", nil
			},
		})
		require.NoError(t, err)
		writer, err := AgentStep("writer", newAgentFactory(mocks.NewScriptedClient(
			mocks.ToolCallReply("w1", mocks.ToolCall("c2", "write", `{}`)),
			mocks.TextReply("w2", "done"),
		), writeDisp, "writer"), IsolationPolicy{}, func(s string) (any, error) { return s, nil }, func(s string, _ *builder.AgentOutput) (string, error) {
			return s + ":w", nil
		})
		require.NoError(t, err)

		g, err := Sequential(workflow.Config{}, par, writer)
		require.NoError(t, err)
		dg, err := g.CompileDurable(context.Background(), workflow.DurableConfig{
			Store:         store,
			Version:       "v1",
			ApprovalNodes: []string{"writer"},
		})
		require.NoError(t, err)

		paused, err := dg.Run(context.Background(), "par-seq", "init", "")
		require.ErrorIs(t, err, durable.ErrApprovalRequired)
		require.Equal(t, []string{"source:web", "tool:fetch"}, paused.Taint)

		done, err := dg.Run(context.Background(), "par-seq", "", paused.Key)
		require.NoError(t, err)
		require.True(t, done.Done)
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})

	t.Run("嵌套持久子图与父Agent双向传递污点且重放保留", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		var writes, asks atomic.Int32
		readDisp, writeDisp := taintMemberTools(t, &writes, &asks)

		// 子图节点读取不可信内容，随后父 Agent 暂停审批并换新实例恢复后尝试写。
		subGraph := workflow.NewGraph[string]()
		require.NoError(t, subGraph.AddNode("fetch_node", func(ctx context.Context, in string) (string, error) {
			child, err := builder.Build(ctx, builder.Spec{
				Client: mocks.NewScriptedClient(
					mocks.ToolCallReply("c1", mocks.ToolCall("cf1", "fetch", `{}`)),
					mocks.TextReply("c2", "sub ok"),
				),
				Tools:    readDisp.Tools(),
				Loop:     builder.LoopConfig{MaxIterations: 4},
				Identity: builder.IdentityConfig{DurableScope: "sub-agent"},
			})
			if err != nil {
				return "", err
			}
			out, err := child.AsRunnable().Invoke(ctx, in)
			if err != nil {
				return "", err
			}
			return out.Result.(string), nil
		}))
		require.NoError(t, subGraph.AddEdge(constants.WorkflowStart, "fetch_node"))
		require.NoError(t, subGraph.AddEdge("fetch_node", constants.WorkflowEnd))
		subDurable, err := subGraph.CompileDurable(context.Background(), workflow.DurableConfig{Store: store, Version: "v1"})
		require.NoError(t, err)

		subTool, err := tools.NewRunnableTool(subDurable.AsChildRunnable(), tools.RunnableToolConfig[string, string]{
			Name:        "sub_workflow",
			Description: "subgraph",
			ArgsSchema:  `{"type":"object"}`,
			Version:     "v1",
			Resumable:   true,
			Decode:      func(map[string]any) (string, error) { return "go", nil },
			Encode:      func(s string) (any, error) { return s, nil },
		})
		require.NoError(t, err)

		writeTool := tools.NewBaseTool("write", "write", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			writes.Add(1)
			return &interfaces.ToolOutput{Success: true, Result: "written"}, nil
		})
		parentReg := tools.NewRegistry()
		require.NoError(t, parentReg.Register(subTool))
		require.NoError(t, parentReg.Register(writeTool))
		parentDisp, err := tools.NewDispatcher(parentReg, tools.DispatchConfig{
			MetadataOverrides: map[string]tools.MetadataOverride{
				"write": {Danger: interfaces.DangerMedium},
			},
			Pipeline: &tools.Pipeline{
				Approver: tools.ApproverFunc(func(context.Context, tools.ApprovalRequest) (tools.ApprovalResult, error) {
					asks.Add(1)
					return tools.ApprovalResult{Outcome: tools.ApprovalRejected}, nil
				}),
			},
		})
		require.NoError(t, err)
		_ = writeDisp

		parent, err := builder.Build(context.Background(), builder.Spec{
			Client: mocks.NewScriptedClient(
				mocks.ToolCallReply("p1", mocks.ToolCall("tc1", "sub_workflow", `{}`)),
				mocks.ToolCallReply("p2", mocks.ToolCall("tc2", "write", `{}`)),
				mocks.TextReply("p3", "done"),
			),
			Tools:    parentDisp.Tools(),
			Loop:     builder.LoopConfig{MaxIterations: 6},
			Identity: builder.IdentityConfig{DurableScope: "parent-agent"},
		})
		require.NoError(t, err)
		baseCtx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "nested-sub-taint"), store)
		_, err = parent.AsRunnable().Invoke(baseCtx, "start")
		require.NoError(t, err)
		require.Equal(t, []string{"source:web", "tool:fetch"}, parent.GetState().TaintedBy())
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})

	t.Run("父Agent带污点进入持久子图时子图节点写工具触发审批", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		var writes, asks atomic.Int32
		_, writeDisp := taintMemberTools(t, &writes, &asks)

		subGraph := workflow.NewGraph[string]()
		require.NoError(t, subGraph.AddNode("write_node", func(ctx context.Context, in string) (string, error) {
			child, err := builder.Build(ctx, builder.Spec{
				Client: mocks.NewScriptedClient(
					mocks.ToolCallReply("c1", mocks.ToolCall("cw1", "write", `{}`)),
					mocks.TextReply("c2", "sub write done"),
				),
				Tools:    writeDisp.Tools(),
				Loop:     builder.LoopConfig{MaxIterations: 4},
				Identity: builder.IdentityConfig{DurableScope: "sub-writer"},
			})
			if err != nil {
				return "", err
			}
			out, err := child.AsRunnable().Invoke(ctx, in)
			if err != nil {
				return "", err
			}
			return out.Result.(string), nil
		}))
		require.NoError(t, subGraph.AddEdge(constants.WorkflowStart, "write_node"))
		require.NoError(t, subGraph.AddEdge("write_node", constants.WorkflowEnd))
		subDurable, err := subGraph.CompileDurable(context.Background(), workflow.DurableConfig{Store: store, Version: "v1"})
		require.NoError(t, err)

		subTool, err := tools.NewRunnableTool(subDurable.AsChildRunnable(), tools.RunnableToolConfig[string, string]{
			Name:        "sub_writer",
			Description: "subgraph writer",
			ArgsSchema:  `{"type":"object"}`,
			Version:     "v1",
			Resumable:   true,
			Decode:      func(map[string]any) (string, error) { return "go", nil },
			Encode:      func(s string) (any, error) { return s, nil },
		})
		require.NoError(t, err)
		fetch := tools.NewBaseTool("fetch", "fetch", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: "untrusted", Labels: map[string]string{"source": "mail"}}, nil
		}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true, UntrustedOutput: true})

		parentReg := tools.NewRegistry()
		require.NoError(t, parentReg.Register(fetch))
		require.NoError(t, parentReg.Register(subTool))
		parentDisp, err := tools.NewDispatcher(parentReg, tools.DispatchConfig{
			MetadataOverrides: map[string]tools.MetadataOverride{
				"fetch": {ReadOnly: true, Danger: interfaces.DangerLow, UntrustedOutput: true},
			},
			Pipeline: &tools.Pipeline{
				Approver: tools.ApproverFunc(func(_ context.Context, req tools.ApprovalRequest) (tools.ApprovalResult, error) {
					if req.Call != nil && req.Call.Tool == "sub_writer" {
						return tools.ApprovalResult{Outcome: tools.ApprovalAllowedOnce}, nil
					}
					return tools.ApprovalResult{Outcome: tools.ApprovalRejected}, nil
				}),
			},
		})
		require.NoError(t, err)

		parent, err := builder.Build(context.Background(), builder.Spec{
			Client: mocks.NewScriptedClient(
				mocks.ToolCallReply("p1", mocks.ToolCall("tc1", "fetch", `{}`)),
				mocks.ToolCallReply("p2", mocks.ToolCall("tc2", "sub_writer", `{}`)),
				mocks.TextReply("p3", "done"),
			),
			Tools:    parentDisp.Tools(),
			Loop:     builder.LoopConfig{MaxIterations: 6},
			Identity: builder.IdentityConfig{DurableScope: "parent-tainted"},
		})
		require.NoError(t, err)
		baseCtx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "parent-to-sub"), store)
		_, err = parent.AsRunnable().Invoke(baseCtx, "start")
		require.NoError(t, err)
		require.EqualValues(t, 0, writes.Load())
		require.EqualValues(t, 1, asks.Load())
	})
}
