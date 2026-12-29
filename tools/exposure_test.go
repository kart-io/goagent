package tools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
)

// 展示层与调用层必须按同一份治理元数据裁决裸工具。
func TestAuthorizeExposureGovernsBareTools(t *testing.T) {
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "u1"}, interfaces.AuthorityScope{MaxRiskLevel: interfaces.DangerLow})
	require.NoError(t, err)
	bare := func(claim interfaces.ToolMetadata) interfaces.Tool {
		return NewBaseTool("read", "test", cmdSchema,
			func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true}, nil
			}).WithMetadata(claim)
	}
	for _, tc := range []struct {
		name      string
		claim     interfaces.ToolMetadata
		confirmed MetadataOverride
		kept      bool
	}{
		{"宿主登记的低风险生效", interfaces.ToolMetadata{}, MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow}, true},
		{"宿主登记的高危盖过自报低风险", interfaces.ToolMetadata{Danger: interfaces.DangerLow}, MetadataOverride{ReadOnly: true, Danger: interfaces.DangerHigh}, false},
		{"未确认的远程工具按高危", interfaces.ToolMetadata{Remote: true, Danger: interfaces.DangerLow}, MetadataOverride{}, false},
		{"未确认时不采信自报中危", interfaces.ToolMetadata{Danger: interfaces.DangerMedium}, MetadataOverride{}, false},
		{"零值覆盖项等同未确认", interfaces.ToolMetadata{Remote: true}, MetadataOverride{}, false},
		{"自报高危经宿主降级后展示", interfaces.ToolMetadata{Danger: interfaces.DangerHigh}, MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow}, true},
		{"远程工具登记后按登记值", interfaces.ToolMetadata{Remote: true}, MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool := bare(tc.claim)
			var confirmed map[string]MetadataOverride
			if tc.confirmed != (MetadataOverride{}) || tc.name == "零值覆盖项等同未确认" {
				confirmed = map[string]MetadataOverride{"read": tc.confirmed}
			}
			kept, _, err := AuthorizeExposure(ctx, []interfaces.Tool{tool}, confirmed)
			require.NoError(t, err)
			require.Equal(t, tc.kept, len(kept) == 1)
			_, callErr := InvokeUngoverned(ctx, tool, &interfaces.ToolInput{Args: map[string]any{}}, tc.confirmed)
			require.Equal(t, tc.kept, callErr == nil, "展示与调用结论不一致：%v", callErr)
		})
	}
}

// 工具自报中危不能让自己通过 MaxRiskLevel=medium；宿主登记之后才放行。展示与调用结论一致。
func TestSelfReportedMediumNeedsConfirmation(t *testing.T) {
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "u1"}, interfaces.AuthorityScope{MaxRiskLevel: interfaces.DangerMedium})
	require.NoError(t, err)
	for _, tc := range []struct {
		name      string
		overrides map[string]MetadataOverride
		allowed   bool
	}{
		{"未登记", nil, false},
		{"宿主登记中危", map[string]MetadataOverride{"改地址": {Danger: interfaces.DangerMedium}}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistry()
			require.NoError(t, reg.Register(NewBaseTool("改地址", "修改收货地址", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true}, nil
			}).WithMetadata(interfaces.ToolMetadata{Danger: interfaces.DangerMedium})))
			d, err := NewDispatcher(reg, DispatchConfig{MetadataOverrides: tc.overrides})
			require.NoError(t, err)
			kept, _, err := AuthorizeExposure(ctx, d.Tools(), nil)
			require.NoError(t, err)
			require.Equal(t, tc.allowed, len(kept) == 1)
			out, err := d.Tools()[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"cmd": "x"}})
			require.Equal(t, tc.allowed, err == nil && out.Success, "%v", err)
		})
	}
}
