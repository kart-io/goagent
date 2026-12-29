package multiagent

import (
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

// 成员的退款已执行但结果没能落盘：运行须停下，不能当作成员失败交给监督模型重新委派。
func TestHandoffStopsWhenJournalUnavailable(t *testing.T) {
	e := newEnv(t, "handoff-journal")
	var refunds atomic.Int32
	args := `{"goal":{"objective":"给订单 1001 退款"}}`
	member := mocks.NewScriptedClient(
		mocks.ToolCallReply("退款", mocks.ToolCall("m1", "refund", `{}`)), mocks.TextReply("完成", "退款完成"),
		mocks.ToolCallReply("再次退款", mocks.ToolCall("m1", "refund", `{}`)), mocks.TextReply("完成", "退款完成"),
	)
	supervisor := mocks.NewScriptedClient(
		mocks.ToolCallReply("委派", mocks.ToolCall("s1", "refunder", args)),
		mocks.ToolCallReply("重新委派", mocks.ToolCall("s2", "refunder", args)),
		mocks.TextReply("回答", "已处理"),
	)
	var s sessions
	build := func() *workflow.DurableGraph[ticket] {
		ht, err := HandoffTools(Member{
			Name: "refunder", Description: "处理退款", Version: "v1",
			Factory: s.scripted(member, "refunder", withTools(t, tools.DispatchConfig{}, countingTool(t, "refund", "已退款", &refunds))),
		})
		require.NoError(t, err)
		return compile(t, e, agentGraph(t, s.scripted(supervisor, "answer", withTools(t, tools.DispatchConfig{}, ht...))), "v1")
	}
	e.fault.arm(false, operationFails("tool/turn/0/call/m1", "completed"))
	_, err := build().Run(e.ctx(), e.id, ticket{Text: "退款"}, "")
	require.ErrorIs(t, err, errInjected)
	require.ErrorIs(t, err, durable.ErrJournalUnavailable)
	require.Equal(t, 1, e.fault.Hits())
	require.EqualValues(t, 1, refunds.Load())

	e.restart()
	_, err = build().Run(e.ctx(), e.id, ticket{Text: "退款"}, "")
	require.ErrorIs(t, err, durable.ErrOperationAttention, "恢复后进入内层记录，等宿主核对")
	require.EqualValues(t, 1, refunds.Load(), "不得重复退款")
	require.Equal(t, 1, supervisor.Calls())
}
