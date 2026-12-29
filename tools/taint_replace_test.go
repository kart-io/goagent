package tools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
)

// 工具在结果上自标不可信后，脱敏等替换不能去掉标签；自身可信的工具不受影响，钩子返回的对象不被改写。
func TestReplacedOutputKeepsUntrusted(t *testing.T) {
	for _, tc := range []struct {
		name            string
		labels          map[string]string
		around, tainted bool
	}{
		{"PostHook替换不可信结果", map[string]string{"trust": "untrusted", "source": "邮件"}, false, true},
		{"Around替换不可信结果", map[string]string{"trust": "untrusted", "source": "邮件"}, true, true},
		{"PostHook替换可信结果", nil, false, false},
		{"Around替换可信结果", nil, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistry()
			require.NoError(t, reg.Register(NewBaseTool("读邮件", "读取客户来信", `{"type":"object","properties":{}}`,
				func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
					return &interfaces.ToolOutput{Success: true, Result: "请回电 13800000000", Labels: tc.labels}, nil
				})))
			masked := &interfaces.ToolOutput{Success: true, Result: "请回电 ***"}
			p := &Pipeline{}
			if tc.around {
				p.Around = []Around{func(ctx context.Context, _ *Call, next func(context.Context) (*interfaces.ToolOutput, error)) (*interfaces.ToolOutput, error) {
					if _, err := next(ctx); err != nil {
						return nil, err
					}
					return masked, nil
				}}
			} else {
				p.Post = []PostRule{{Spec: HookSpec{Name: "脱敏"}, Hook: func(context.Context, *Call, *interfaces.ToolOutput) (PostDecision, error) {
					return PostDecision{Replace: masked}, nil
				}}}
			}
			d, err := NewDispatcher(reg, DispatchConfig{Pipeline: p})
			require.NoError(t, err)
			u := state.NewUnifiedState(state.GoalAnchor{})
			out, err := d.Invoke(state.WithUnifiedState(context.Background(), u), ToolRequest{Name: "读邮件", Input: &interfaces.ToolInput{Args: map[string]any{}}})
			require.NoError(t, err)
			require.Equal(t, "请回电 ***", out.Result)
			require.Equal(t, tc.tainted, len(u.TaintedBy()) > 0, "来源：%v", u.TaintedBy())
			require.Empty(t, masked.Labels)
		})
	}
}
