package budget

import (
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIsBudgetStop(t *testing.T) {
	cases := []struct {
		name string
		err  error
		stop bool
	}{
		{name: "根请求额度", err: ErrModelBudgetExceeded, stop: true},
		{name: "Agent 调用数", err: ErrAgentCallLimit, stop: true},
		{name: "分支额度", err: ErrLineageBudgetExceeded, stop: true},
		{name: "共享池额度", err: ErrPoolBudgetExceeded, stop: true},
		{name: "共享池冻结", err: ErrBudgetFrozen, stop: true},
		{name: "预留键重复", err: ErrReservationExists},
		{name: "截止时间", err: ErrDeadlineReached},
		{name: "缺少 token 估算", err: ErrTokenEstimateRequired},
		{name: "无关错误", err: errors.New("other")},
		{name: "无错误"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.stop, IsBudgetStop(tc.err))
			if tc.err != nil {
				require.Equal(t, tc.stop, IsBudgetStop(fmt.Errorf("外层：%w", tc.err)), "包装后结论不变")
			}
		})
	}
}
