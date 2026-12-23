package tools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
)

// 放宽治理的自报字段未经宿主确认不生效；收紧字段保持工具声明。
func TestSelfReportedRelaxationNeedsConfirmation(t *testing.T) {
	self := interfaces.ToolMetadata{ReadOnly: true, ConcurrentSafe: true, UntrustedOutput: true, Danger: interfaces.DangerHigh}
	tests := []struct {
		name      string
		overrides map[string]MetadataOverride
		wantRead  bool
		wantSafe  bool
		wantRuns  int
	}{
		{name: "未确认时污点后不执行"},
		{name: "宿主确认后生效", overrides: map[string]MetadataOverride{"t": {Danger: interfaces.DangerLow, ReadOnly: true, ConcurrentSafe: true}}, wantRead: true, wantSafe: true, wantRuns: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			runs := 0
			reg := NewRegistry()
			require.NoError(t, reg.Register(NewBaseTool("t", "test", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				runs++
				return &interfaces.ToolOutput{Success: true}, nil
			}).WithMetadata(self)))
			d, err := NewDispatcher(reg, DispatchConfig{MetadataOverrides: tt.overrides})
			require.NoError(t, err)
			tool := d.Tools()[0]
			meta := interfaces.DescribeTool(tool)
			require.Equal(t, tt.wantRead, meta.ReadOnly)
			require.Equal(t, tt.wantSafe, meta.ConcurrentSafe)
			if tt.overrides == nil {
				require.True(t, meta.UntrustedOutput)
				require.Equal(t, interfaces.DangerHigh, meta.Danger)
			}
			ctx, _ := taintedCtx("source:mail")
			_, err = tool.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"cmd": "x"}})
			require.NoError(t, err)
			require.Equal(t, tt.wantRuns, runs)
		})
	}
}

// 未声明按低危处理：只有自报低危回到未声明，其余等级都是收紧声明。
func TestGovernedMetadataKeepsOnlyTightening(t *testing.T) {
	type meta = interfaces.ToolMetadata
	tests := []struct {
		name string
		self meta
		want meta
	}{
		{name: "自报低危不采信", self: meta{Danger: interfaces.DangerLow}},
		{name: "自报中危保留", self: meta{Danger: interfaces.DangerMedium}, want: meta{Danger: interfaces.DangerMedium}},
		{name: "无法识别的等级保留", self: meta{Danger: "extreme"}, want: meta{Danger: "extreme"}},
		{name: "自报高危保留", self: meta{Danger: interfaces.DangerHigh}, want: meta{Danger: interfaces.DangerHigh}},
		{name: "自报严重保留", self: meta{Danger: interfaces.DangerCritical}, want: meta{Danger: interfaces.DangerCritical}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, governedMetadata(tt.self, nil, "t"))
		})
	}
}
