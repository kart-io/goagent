package multiagent

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	hostexec "github.com/kart-io/goagent/execution"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/memory"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

// graphScope 绑定宿主的图会话与会话日志。
func graphScope(t *testing.T, store session.Store) context.Context {
	t.Helper()
	scope, err := hostexec.NewScope(hostexec.Config{RunID: "run-1", SessionID: "图会话", SessionLog: store,
		BudgetConfig: &budget.Config{Version: "v1", MaxModelRequests: 20, MaxToolCalls: 20}})
	require.NoError(t, err)
	ctx, cancel, err := scope.Bind(context.Background())
	require.NoError(t, err)
	t.Cleanup(cancel)
	return ctx
}

// joinBranches 是拼接字符串的并行节点。
func joinBranches(t *testing.T, name string, steps ...Step[string]) Step[string] {
	t.Helper()
	p, err := ParallelStep(name, ParallelConfig[string]{Steps: steps, Clone: strings.Clone,
		Merge: func(_ context.Context, _ string, results []workflow.BranchResult[string]) (string, error) {
			var b strings.Builder
			for _, r := range results {
				if r.Err != nil {
					return "", r.Err
				}
				b.WriteString(r.Value)
			}
			return b.String(), nil
		}})
	require.NoError(t, err)
	return p
}

// 节点不声明会话时各用独立会话：看不到前面节点的对话，并行分支不写冲突，也不写入图会话。
func TestAgentStepDefaultsToOwnSession(t *testing.T) {
	for name, build := range map[string]func(t *testing.T, a, b Step[string]) (*workflow.Graph[string], error){
		"顺序": func(_ *testing.T, a, b Step[string]) (*workflow.Graph[string], error) {
			return Sequential(workflow.Config{}, a, b)
		},
		"并行": func(t *testing.T, a, b Step[string]) (*workflow.Graph[string], error) {
			return Sequential(workflow.Config{MaxConcurrency: 2}, joinBranches(t, "并行处理", a, b))
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, model, store := &sessions{}, &memberModel{}, session.NewMemoryStore()
			step := func(name string) Step[string] {
				out, err := AgentStep(name, s.scripted(model.client(), "", nil), IsolationPolicy{},
					func(string) (any, error) { return name + "的任务", nil },
					func(in string, _ *builder.AgentOutput) (string, error) { return in + name, nil })
				require.NoError(t, err)
				return out
			}
			g, err := build(t, step("退款"), step("审计"))
			out, err := invokeGraph(graphScope(t, store), t, g, err, "")
			require.NoError(t, err)
			require.Equal(t, "退款审计", out)
			require.ElementsMatch(t, []string{"退款的任务\n", "审计的任务\n"}, model.reqs)
			_, err = store.Read(context.Background(), "图会话", 0)
			require.ErrorIs(t, err, session.ErrSessionNotFound)
		})
	}
}

// 持久图的节点会话由执行键与节点名算出：恢复后不变，各节点不同；ctx 没有会话时不生成。
func TestAgentStepSessionStableOnRecovery(t *testing.T) {
	seen := map[string][]string{}
	fail := true
	step := func(name string) Step[string] {
		var s sessions
		out, err := AgentStep(name, s.fake(func(ctx context.Context, _ any) (any, error) {
			seen[name] = append(seen[name], execscope.SessionID(ctx))
			if name == "审计" && fail {
				fail = false
				return nil, errors.New("审计服务暂不可用")
			}
			return name, nil
		}), IsolationPolicy{}, func(in string) (any, error) { return in, nil },
			func(in string, _ *builder.AgentOutput) (string, error) { return in + name, nil })
		require.NoError(t, err)
		return out
	}
	g, err := Sequential(workflow.Config{}, step("退款"), step("审计"))
	require.NoError(t, err)
	fs, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	d, err := g.CompileDurable(t.Context(), workflow.DurableConfig{Store: fs, Version: "v1"})
	require.NoError(t, err)
	ctx := execscope.WithSessionID(t.Context(), "图会话")
	_, err = d.Run(ctx, "工单-1", "", "")
	require.Error(t, err)
	_, err = d.Run(ctx, "工单-1", "", "")
	require.NoError(t, err)
	require.Len(t, seen["退款"], 1)
	require.Len(t, seen["审计"], 2)
	require.Equal(t, seen["审计"][0], seen["审计"][1])
	require.NotEqual(t, seen["退款"][0], seen["审计"][0])
	require.NotContains(t, []string{"", "图会话"}, seen["审计"][0])

	_, err = d.Run(t.Context(), "工单-2", "", "")
	require.NoError(t, err)
	require.Empty(t, seen["退款"][1], "ctx 没有会话时保持原样")
}

// 前面的节点读过共享记忆后，后面节点的模型不得改写私有记忆，恢复后同样；内部标记不出现在授权请求与图快照中。
func TestAgentStepSharedMemoryBlocksLaterWrites(t *testing.T) {
	private, shared := []string{"客户", "张三"}, []string{"客户", "公共知识"}
	bind := func(ns ...[]string) IsolationPolicy {
		return IsolationPolicy{IsolateEnv: func(ctx context.Context) (context.Context, func(context.Context) error, error) {
			return memory.WithSharedNamespaces(ctx, ns...), nil, nil
		}}
	}
	sequential := func(ctx context.Context, t *testing.T, read, _, write Step[string]) error {
		g, err := Sequential(workflow.Config{}, read, write)
		_, err = invokeGraph(ctx, t, g, err, "")
		return err
	}
	for _, tc := range []struct {
		name    string
		granted bool
		run     func(ctx context.Context, t *testing.T, read, plain, write Step[string]) error
	}{
		{"顺序", true, sequential},
		{"未授权共享", false, sequential},
		{"并行合并之后", true, func(ctx context.Context, t *testing.T, read, plain, write Step[string]) error {
			g, err := Sequential(workflow.Config{MaxConcurrency: 2}, joinBranches(t, "并行处理", read, plain), write)
			_, err = invokeGraph(ctx, t, g, err, "")
			return err
		}},
		{"审批后恢复", true, func(ctx context.Context, t *testing.T, read, _, write Step[string]) error {
			fs, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			controller, err := budget.NewDurable(budget.Config{RootKey: "run-1", Version: "v1", MaxModelRequests: 20, MaxToolCalls: 20}, fs)
			require.NoError(t, err)
			ctx = budget.WithController(ctx, controller)
			g, err := Sequential(workflow.Config{}, read, write)
			require.NoError(t, err)
			d, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: fs, Version: "v1", ApprovalNodes: []string{write.Name}})
			require.NoError(t, err)
			_, err = d.Run(ctx, "工单-1", "", "")
			require.ErrorIs(t, err, durable.ErrApprovalRequired)
			snap, err := d.Snapshot(ctx, "工单-1")
			require.NoError(t, err)
			require.Empty(t, snap.Taint)
			_, err = d.Run(ctx, "工单-1", "", snap.Key)
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := session.NewMemoryStore()
			fs, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			m, err := memory.New(memory.Config{Durable: fs, Sessions: store})
			require.NoError(t, err)
			ctx := memory.WithNamespace(graphScope(t, store), private...)

			var s sessions
			step := func(name string, policy IsolationPolicy, client llm.Client, configure func(*builder.Spec)) Step[string] {
				out, err := AgentStep(name, s.scripted(client, name, func(spec *builder.Spec) {
					spec.Context.LongTermMemory = m
					if configure != nil {
						configure(spec)
					}
				}), policy, func(string) (any, error) { return name + "的任务", nil },
					func(in string, _ *builder.AgentOutput) (string, error) { return in + name, nil })
				require.NoError(t, err)
				return out
			}
			policy := IsolationPolicy{}
			if tc.granted {
				policy = bind(shared)
			}
			var taints [][]string
			writer := mocks.NewScriptedClient(
				mocks.ToolCallReply("w1", mocks.ToolCall("c1", constants.ToolMemorySave, `{"content":"张三常驻杭州"}`)),
				mocks.TextReply("w2", "已处理"))
			err = tc.run(ctx, t,
				step("查公共知识", policy, (&memberModel{}).client(), nil),
				step("查订单", IsolationPolicy{}, (&memberModel{}).client(), nil),
				step("更新档案", IsolationPolicy{}, writer, withTools(t, tools.DispatchConfig{
					Authorization: interfaces.AuthorizationFunc(func(_ context.Context, r interfaces.AuthRequest) (interfaces.AuthResult, error) {
						taints = append(taints, r.TaintedBy)
						return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
					}),
				}, m.Tools()...)))
			require.NotEmpty(t, taints)
			for _, taint := range taints {
				require.Empty(t, taint, "只授权、未读到内容，不应算作受污染")
			}
			if tc.granted {
				require.ErrorContains(t, err, "共享记忆")
			} else {
				require.NoError(t, err)
			}
		})
	}
}
