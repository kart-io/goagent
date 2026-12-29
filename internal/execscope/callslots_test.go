package execscope

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// 序号只在前一次成功，或失败后换了意图时前进；意图被拒后停在原序号，直到原意图成功。
func TestCallSlotsAdvance(t *testing.T) {
	type call struct {
		intent  string
		outcome CallOutcome
		index   int
	}
	for name, calls := range map[string][]call{
		"成功后同参再调用新序号": {{"查杭州天气", CallSucceeded, 0}, {"查杭州天气", CallSucceeded, 1}},
		"失败后同参沿用原序号":  {{"查杭州天气", CallFailed, 0}, {"查杭州天气", CallSucceeded, 0}, {"查杭州天气", CallSucceeded, 1}},
		"失败后换参前进":     {{"查杭州天气", CallFailed, 0}, {"查上海天气", CallSucceeded, 1}},
		"被拒后换参不越过原记录": {{"查上海天气", CallRefused, 0}, {"查北京天气", CallRefused, 0}, {"查杭州天气", CallSucceeded, 0}, {"查上海天气", CallSucceeded, 1}},
		"被拒后普通失败仍不前进": {{"查上海天气", CallRefused, 0}, {"查杭州天气", CallFailed, 0}, {"查上海天气", CallFailed, 0}},
	} {
		t.Run(name, func(t *testing.T) {
			slots := CallSlotsFrom(WithCallSlots(context.Background()))
			for i, c := range calls {
				index, release, ok := slots.Claim("天气", c.intent)
				require.True(t, ok)
				require.Equal(t, c.index, index, "第 %d 次调用", i+1)
				release(c.outcome)
			}
		})
	}
}

// 同名并发调用被拒绝，不同名互不影响；内层操作使用自己的序号表。
func TestCallSlotsScope(t *testing.T) {
	require.Nil(t, CallSlotsFrom(context.Background()))
	ctx := WithCallSlots(context.Background())
	slots := CallSlotsFrom(ctx)
	_, release, ok := slots.Claim("天气", "查杭州天气")
	require.True(t, ok)
	_, _, ok = slots.Claim("天气", "查杭州天气")
	require.False(t, ok)
	_, _, ok = slots.Claim("订单", "查订单 42")
	require.True(t, ok)
	release(CallSucceeded)

	index, _, ok := CallSlotsFrom(WithCallSlots(ctx)).Claim("天气", "查杭州天气")
	require.True(t, ok)
	require.Zero(t, index)
	index, _, ok = slots.Claim("天气", "查杭州天气")
	require.True(t, ok)
	require.Equal(t, 1, index)
}
