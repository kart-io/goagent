package multiagent

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/budget"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

// record 是单元测试用的类型化状态：Log 记录执行过的 Step，N 供路由读取。
type record struct {
	Log []string
	N   int
}

// mark 返回把自身名字追加到 Log 的 Step。
func mark(name string) Step[record] {
	return Step[record]{Name: name, Run: core.NewRunnableFunc(func(_ context.Context, r record) (record, error) {
		r.Log = append(append([]string(nil), r.Log...), name)
		r.N++
		return r, nil
	})}
}

func cloneRecord(r record) record { r.Log = append([]string(nil), r.Log...); return r }

// sessions 统计会话的创建与关闭次数。
type sessions struct{ opened, closed atomic.Int32 }

// fake 返回不调用模型的会话工厂：answer 根据输入计算 Result。
func (s *sessions) fake(answer func(context.Context, any) (any, error)) AgentFactory {
	return func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
		s.opened.Add(1)
		return tools.OwnedRunnable[any, *builder.AgentOutput]{
			Runnable: core.NewRunnableFunc(func(ctx context.Context, in any) (*builder.AgentOutput, error) {
				result, err := answer(ctx, in)
				if err != nil {
					return nil, err
				}
				return &builder.AgentOutput{Result: result}, nil
			}),
			Close: func(context.Context) error { s.closed.Add(1); return nil },
		}, nil
	}
}

// scripted 返回真实 Builder 驱动的会话工厂；同一角色的 ScriptedClient 在各次会话之间共享以保留脚本进度。
func (s *sessions) scripted(client llm.Client, scope string, configure func(*builder.AgentBuilder) *builder.AgentBuilder) AgentFactory {
	return func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
		b := builder.NewSimpleBuilder(client)
		if scope != "" {
			b = b.WithDurableScope(scope)
		}
		if configure != nil {
			b = configure(b)
		}
		agent, err := b.Build()
		if err != nil {
			return tools.OwnedRunnable[any, *builder.AgentOutput]{}, err
		}
		s.opened.Add(1)
		return tools.OwnedRunnable[any, *builder.AgentOutput]{
			Runnable: agent.AsRunnable(),
			Close:    func(ctx context.Context) error { s.closed.Add(1); return agent.Shutdown(ctx) },
		}, nil
	}
}

// withTools 把工具经独立 Dispatcher 包装后交给 Agent，满足持久接入契约。
func withTools(t *testing.T, cfg tools.DispatchConfig, list ...interfaces.Tool) func(*builder.AgentBuilder) *builder.AgentBuilder {
	t.Helper()
	reg := tools.NewRegistry()
	for _, tool := range list {
		require.NoError(t, reg.Register(tool))
	}
	d, err := tools.NewDispatcher(reg, cfg)
	require.NoError(t, err)
	return func(b *builder.AgentBuilder) *builder.AgentBuilder {
		return b.WithTools(d.Tools()...).WithMaxIterations(4)
	}
}

// countingTool 返回计数的只读查询工具。
func countingTool(t *testing.T, name, result string, calls *atomic.Int32) interfaces.Tool {
	t.Helper()
	tool, err := tools.NewFunctionToolBuilder(name).WithDescription("查询 " + name).
		WithArgsSchema(`{"type":"object","properties":{}}`).
		WithFunction(func(context.Context, map[string]interface{}) (interface{}, error) {
			calls.Add(1)
			return result, nil
		}).Build()
	require.NoError(t, err)
	return tool
}

// testTurn / testConversation are test-only state fixtures used by existing
// workflow/durable scenario tests after TextStep/Conversation were removed from
// the exported multiagent API.
type testTurn struct {
	Agent  string
	Output string
}

type testConversation struct {
	Input string
	Turns []testTurn
}

func renderTurns(c testConversation, k int) string {
	turns := c.Turns
	if k > 0 && len(turns) > k {
		turns = turns[len(turns)-k:]
	}
	var b strings.Builder
	b.WriteString(c.Input)
	for _, t := range turns {
		b.WriteString("\n[")
		b.WriteString(t.Agent)
		b.WriteString("]: ")
		b.WriteString(t.Output)
	}
	return b.String()
}

func memoryBudget(t *testing.T) context.Context {
	t.Helper()
	c, err := budget.New(budget.Config{RootKey: t.Name(), Version: "v1", MaxModelRequests: 20, MaxAgentCalls: constants.DefaultMaxAgentCalls})
	require.NoError(t, err)
	return budget.WithController(context.Background(), c)
}

func testStep(name string, agent AgentFactory, render func(testConversation) any) (Step[testConversation], error) {
	if render == nil {
		render = func(c testConversation) any { return renderTurns(c, 0) }
	}
	in := func(c testConversation) (any, error) { return render(c), nil }
	out := func(c testConversation, o *builder.AgentOutput) (testConversation, error) {
		text, err := resultText(o.Result)
		if err != nil {
			return c, err
		}
		c.Turns = append(slices.Clip(c.Turns), testTurn{Agent: name, Output: text})
		return c, nil
	}
	return AgentStep(name, agent, in, out)
}

func testCloneConversation(c testConversation) testConversation {
	return testConversation{Input: c.Input, Turns: slices.Clone(c.Turns)}
}

func testMergeTurns(_ context.Context, base testConversation, results []workflow.BranchResult[testConversation]) (testConversation, error) {
	out := testCloneConversation(base)
	n := len(base.Turns)
	for i, r := range results {
		if r.Err != nil {
			if f := r.Failure; f != nil {
				out.Turns = append(out.Turns, testTurn{Agent: f.Branch, Output: fmt.Sprintf("分支失败 [%s]：%s", f.Code, f.Message)})
			} else {
				out.Turns = append(out.Turns, testTurn{Agent: fmt.Sprintf("第 %d 个分支", i+1), Output: "分支失败：" + r.Err.Error()})
			}
			continue
		}
		b := r.Value
		if len(b.Turns) < n || !slices.Equal(b.Turns[:n], base.Turns) {
			return testConversation{}, agentErrors.Newf(agentErrors.CodeInvalidOutput, "第 %d 个分支的记录不以合并前的记录为前缀", i+1)
		}
		out.Turns = append(out.Turns, b.Turns[n:]...)
	}
	return out, nil
}

func testNext(members ...Step[testConversation]) (func(context.Context, testConversation) (string, error), error) {
	names := make(map[string]bool, len(members))
	for _, m := range members {
		names[m.Name] = true
	}
	return func(_ context.Context, c testConversation) (string, error) {
		if len(c.Turns) == 0 {
			return "", fmt.Errorf("%w：记录为空", agentErrors.ErrInvalidRoute)
		}
		line, _, _ := strings.Cut(c.Turns[len(c.Turns)-1].Output, "\n")
		line = strings.TrimSpace(line)
		if line == "" || (line != constants.MultiagentFinish && !names[line]) {
			return "", fmt.Errorf("%w：%q 无效", agentErrors.ErrInvalidRoute, line)
		}
		return line, nil
	}, nil
}
