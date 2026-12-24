package multiagent

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

type runIDCollector struct{ events []observe.Event }

func (c *runIDCollector) Observe(_ context.Context, e observe.Event) {
	c.events = append(c.events, e)
}

// D-02: 持久子图内嵌 Agent 时不得覆盖父级根 RunID；顶层持久图带根预算时沿用预算 RootKey。
func TestDurableGraphNodeAgentRootRunID(t *testing.T) {
	t.Run("父Agent经持久子图工具调用子Agent", func(t *testing.T) {
		cases := []struct {
			name       string
			withObs    bool
			withHook   bool
			withBudget bool
			parentID   string
			childID    string
		}{
			{name: "启用观察者", withObs: true},
			{name: "绑定用量钩子", withHook: true},
			{name: "绑定根预算", withBudget: true},
			{name: "父子均设AgentID", parentID: "parent-agent", childID: "child-agent"},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				store, err := durable.NewFileStore(t.TempDir())
				require.NoError(t, err)
				budgetStore, err := durable.NewFileStore(t.TempDir())
				require.NoError(t, err)

				g := workflow.NewGraph[string]()
				require.NoError(t, g.AddNode("worker", func(ctx context.Context, in string) (string, error) {
					child, err := builder.Build(ctx, builder.Spec{
						Client: mocks.NewScriptedClient(mocks.TextReply("c1", "child:"+in)),
						Loop:   builder.LoopConfig{Unbounded: true},
						Identity: builder.IdentityConfig{
							AgentID:      tc.childID,
							DurableScope: "child-node",
						},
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
				require.NoError(t, g.AddEdge(constants.WorkflowStart, "worker"))
				require.NoError(t, g.AddEdge("worker", constants.WorkflowEnd))
				compiled, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: store, Version: "v1"})
				require.NoError(t, err)

				subTool, err := tools.NewRunnableTool(compiled.AsChildRunnable(), tools.RunnableToolConfig[string, string]{
					Name:        "run_subgraph",
					Description: "durable subgraph",
					ArgsSchema:  `{"type":"object","properties":{"q":{"type":"string"}}}`,
					Version:     "v1",
					Resumable:   true,
					Decode:      func(args map[string]any) (string, error) { q, _ := args["q"].(string); return q, nil },
					Encode:      func(out string) (any, error) { return out, nil },
				})
				require.NoError(t, err)

				reg := tools.NewRegistry()
				require.NoError(t, reg.Register(subTool))
				disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
				require.NoError(t, err)

				parent, err := builder.Build(context.Background(), builder.Spec{
					Client: mocks.NewScriptedClient(
						mocks.ToolCallReply("p1", mocks.ToolCall("c1", "run_subgraph", `{"q":"hello"}`)),
						mocks.TextReply("p2", "all done"),
					),
					Tools: disp.Tools(),
					Loop:  builder.LoopConfig{MaxIterations: 4},
					Identity: builder.IdentityConfig{
						AgentID:      tc.parentID,
						DurableScope: "parent-root",
					},
				})
				require.NoError(t, err)

				ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "parent-exec"), store)
				var sink *runIDCollector
				if tc.withObs {
					sink = &runIDCollector{}
					ctx = observe.WithObserver(ctx, sink)
				}
				var hookRecords int
				if tc.withHook {
					ctx = budget.WithUsageHook(ctx, func(context.Context, budget.UsageEvent) { hookRecords++ })
				}
				if tc.withBudget {
					ctrl, err := budget.NewDurable(budget.Config{RootKey: "budget-root", Version: "v1", MaxModelRequests: 10, MaxToolCalls: 10, MaxAgentCalls: 10}, budgetStore)
					require.NoError(t, err)
					ctx = budget.WithController(ctx, ctrl)
				}

				out, err := parent.AsRunnable().Invoke(ctx, "start")
				require.NoError(t, err)
				require.Equal(t, "all done", out.Result)
				if tc.withHook {
					require.GreaterOrEqual(t, hookRecords, 2)
				}
				if sink != nil {
					require.NotEmpty(t, sink.events)
					rootRunID := sink.events[0].RunID
					require.NotEmpty(t, rootRunID)
					for _, ev := range sink.events {
						require.Equal(t, rootRunID, ev.RunID, "所有嵌套事件应保持同一个根 RunID")
					}
				}
			})
		}
	})

	t.Run("顶层持久图RunID与根预算RootKey不同时节点Agent不冲突", func(t *testing.T) {
		store, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		budgetStore, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)

		g := workflow.NewGraph[string]()
		require.NoError(t, g.AddNode("agent", func(ctx context.Context, in string) (string, error) {
			a, err := builder.Build(ctx, builder.Spec{
				Client:   mocks.NewScriptedClient(mocks.TextReply("a1", "ok:"+in)),
				Loop:     builder.LoopConfig{Unbounded: true},
				Identity: builder.IdentityConfig{AgentID: "node-agent", DurableScope: "node-agent"},
			})
			if err != nil {
				return "", err
			}
			out, err := a.AsRunnable().Invoke(ctx, in)
			if err != nil {
				return "", err
			}
			return out.Result.(string), nil
		}))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "agent"))
		require.NoError(t, g.AddEdge("agent", constants.WorkflowEnd))
		compiled, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: store, Version: "v1"})
		require.NoError(t, err)

		ctrl, err := budget.NewDurable(budget.Config{RootKey: "budget-root", Version: "v1", MaxModelRequests: 10}, budgetStore)
		require.NoError(t, err)
		ctx := budget.WithController(context.Background(), ctrl)

		snap, err := compiled.Run(ctx, "graph-run-123", "ping", "")
		require.NoError(t, err)
		require.True(t, snap.Done)
		require.Equal(t, "ok:ping", snap.State)
	})
}
