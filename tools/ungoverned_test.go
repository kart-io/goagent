package tools

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/budget"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

// InvokeUngoverned 的直接调用：结果标签与 Dispatcher 一致，工具结果对象不被修改，未绑定 state 时不跟踪污点。
func TestInvokeUngoverned(t *testing.T) {
	toolErr := errors.New("磁盘已满")
	tests := []struct {
		name      string
		meta      interfaces.ToolMetadata
		out       *interfaces.ToolOutput
		err       error
		taint     []string
		noState   bool
		confirmed MetadataOverride
		wantErr   error
		denied    bool
		wantLabel map[string]string
		wantTaint []string
	}{
		{
			name:      "不可信结果打上 trust 与 tool 标签",
			meta:      interfaces.ToolMetadata{UntrustedOutput: true},
			out:       &interfaces.ToolOutput{Success: true, Labels: map[string]string{"source": "web"}},
			wantLabel: map[string]string{"trust": "untrusted", "tool": "t", "source": "web"},
			wantTaint: []string{"source:web", "tool:t"},
		},
		{
			name:      "可信结果原样返回",
			out:       &interfaces.ToolOutput{Success: true, Labels: map[string]string{"source": "web"}},
			wantLabel: map[string]string{"source": "web"},
		},
		{
			name:      "未绑定 state 时不跟踪污点也不拦截",
			meta:      interfaces.ToolMetadata{UntrustedOutput: true},
			out:       &interfaces.ToolOutput{Success: true},
			noState:   true,
			wantLabel: map[string]string{"trust": "untrusted", "tool": "t"},
		},
		{
			name:      "工具报错原样返回且不留污点",
			meta:      interfaces.ToolMetadata{UntrustedOutput: true},
			err:       toolErr,
			wantErr:   toolErr,
			wantTaint: nil,
		},
		{
			name:      "污点后非只读被拒",
			out:       &interfaces.ToolOutput{Success: true},
			taint:     []string{"source:mail"},
			denied:    true,
			wantTaint: []string{"source:mail"},
		},
		{
			name:      "污点后经确认只读放行",
			out:       &interfaces.ToolOutput{Success: true},
			taint:     []string{"source:mail"},
			confirmed: MetadataOverride{ReadOnly: true},
			wantTaint: []string{"source:mail"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var original map[string]string
			if tt.out != nil {
				original = maps.Clone(tt.out.Labels)
			}
			calls := 0
			tool := NewBaseTool("t", "test", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				calls++
				return tt.out, tt.err
			}).WithMetadata(tt.meta)
			ctx, u := taintedCtx(tt.taint...)
			if tt.noState {
				ctx = context.Background()
			}
			out, err := InvokeUngoverned(ctx, tool, &interfaces.ToolInput{}, tt.confirmed)
			switch {
			case tt.denied:
				require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), "期望 PermissionDenied，实际 %v", err)
				require.Zero(t, calls, "被拒时不执行工具")
			case tt.wantErr != nil:
				require.ErrorIs(t, err, tt.wantErr)
			default:
				require.NoError(t, err)
				require.Equal(t, tt.wantLabel, out.Labels)
				if tt.out != nil {
					require.Equal(t, original, tt.out.Labels, "工具自己的结果对象不被修改")
				}
			}
			require.Equal(t, tt.wantTaint, u.TaintedBy())
		})
	}
}

// 调用前检查：作用域（含过期与 Remote 的从严元数据）和污点拒绝都发生在扣预算和执行工具之前。
func TestInvokeUngovernedChecksBeforeBudget(t *testing.T) {
	now := time.Unix(1000, 0)
	tests := []struct {
		name      string
		meta      interfaces.ToolMetadata
		confirmed MetadataOverride
		scope     *interfaces.AuthorityScope
		taint     []string
		denied    bool
	}{
		{name: "作用域允许时执行并扣一次预算", scope: &interfaces.AuthorityScope{AllowedTools: []string{"t"}}},
		{name: "黑名单拒绝", scope: &interfaces.AuthorityScope{DeniedTools: []string{"t"}}, denied: true},
		{name: "作用域已过期", scope: &interfaces.AuthorityScope{ExpiresAtUnix: now.Unix()}, denied: true},
		{name: "风险超限", meta: interfaces.ToolMetadata{Danger: interfaces.DangerHigh}, scope: &interfaces.AuthorityScope{MaxRiskLevel: interfaces.DangerLow}, denied: true},
		{name: "Remote 自报低风险仍按高风险拒绝", meta: interfaces.ToolMetadata{Remote: true, Danger: interfaces.DangerLow}, scope: &interfaces.AuthorityScope{MaxRiskLevel: interfaces.DangerLow}, denied: true},
		{name: "污点后非只读拒绝", taint: []string{"source:mail"}, denied: true},
		{name: "污点后经确认只读照常执行", confirmed: MetadataOverride{ReadOnly: true}, taint: []string{"source:mail"}},
		{name: "污点后自报只读未经确认被拒", meta: interfaces.ToolMetadata{ReadOnly: true}, taint: []string{"source:mail"}, denied: true},
		{name: "污点后 Remote 自报只读不被采信", meta: interfaces.ToolMetadata{Remote: true, ReadOnly: true}, taint: []string{"source:mail"}, denied: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			calls := 0
			tool := NewBaseTool("t", "test", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				calls++
				return &interfaces.ToolOutput{Success: true}, nil
			}).WithMetadata(tt.meta)
			ctx, _ := taintedCtx(tt.taint...)
			ctx = execscope.With(ctx, clockView{clk: fixedClock{now: now}})
			if tt.scope != nil {
				var err error
				ctx, err = interfaces.BindAuthority(ctx, interfaces.Principal{Subject: "u1"}, *tt.scope)
				require.NoError(t, err)
			}
			c, err := budget.New(budget.Config{RootKey: "root", Version: "v1", MaxModelRequests: 1, MaxToolCalls: 5})
			require.NoError(t, err)
			ctx = budget.WithController(ctx, c)

			_, err = InvokeUngoverned(ctx, tool, &interfaces.ToolInput{}, tt.confirmed)
			snap, serr := c.Snapshot(ctx)
			require.NoError(t, serr)
			if tt.denied {
				require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), "期望 PermissionDenied，实际 %v", err)
				require.Zero(t, calls, "被拒时不执行工具")
				require.Zero(t, snap.ReservedToolCalls, "被拒时不扣预算")
				return
			}
			require.NoError(t, err)
			require.Equal(t, 1, calls)
			require.Equal(t, 1, snap.ReservedToolCalls)
		})
	}
}
