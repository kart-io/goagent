package multiagent

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

// customAgent 是不经 builder.Build 的成员：任意执行内核只要返回 *builder.AgentOutput 即可接入。
func customAgent(text string, calls *int) AgentFactory {
	return func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
		return tools.OwnedRunnable[any, *builder.AgentOutput]{
			Runnable: core.NewRunnableFunc(func(context.Context, any) (*builder.AgentOutput, error) {
				*calls++
				return &builder.AgentOutput{Result: text, Timestamp: time.Now()}, nil
			}),
			Close: func(context.Context) error { return nil },
		}, nil
	}
}

func TestCustomAgentAsStep(t *testing.T) {
	for _, mode := range modes {
		t.Run(mode.name, func(t *testing.T) {
			var drafts, reviews int
			draft, err := testStep("draft", customAgent("退款已受理，三天内到账", &drafts), nil)
			require.NoError(t, err)
			review, err := testStep("review", customAgent("PASS", &reviews), nil)
			require.NoError(t, err)
			g, err := Sequential(workflow.Config{}, draft, review)
			require.NoError(t, err)

			out, _, err := execute(t, g, mode.durable, testConversation{Input: "客户询问退款进度"})
			require.NoError(t, err)
			require.Len(t, out.Turns, 2)
			require.Equal(t, []int{1, 1}, []int{drafts, reviews})
		})
	}
}

func TestCustomAgentAsHandoffMember(t *testing.T) {
	var calls int
	handoffs, err := HandoffTools(Member{Name: "refund", Description: "处理退款", Version: "v1", Factory: customAgent("已登记退款", &calls)})
	require.NoError(t, err)
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(handoffs[0]))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{handoffs[0].Name(): {Danger: interfaces.DangerLow}}})
	require.NoError(t, err)
	client := mocks.NewScriptedClient(
		mocks.ToolCallReply("交接", mocks.ToolCall("c1", handoffs[0].Name(), `{"goal":{"objective":"登记退款"}}`)),
		mocks.TextReply("结束", "退款已登记"),
	)
	agent, err := builder.Build(t.Context(), builder.Spec{Client: client, Tools: d.Tools(), Loop: builder.LoopConfig{MaxIterations: 4}})
	require.NoError(t, err)

	out, err := agent.AsRunnable().Invoke(memoryBudget(t), "请为客户办理退款")
	require.NoError(t, err)
	require.Equal(t, "退款已登记", out.Result)
	require.Equal(t, 1, calls)
	requests := client.Requests()
	messages := requests[len(requests)-1].Messages
	require.Contains(t, messages[len(messages)-1].Content, "已登记退款")
}
