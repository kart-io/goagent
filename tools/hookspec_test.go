package tools

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestBuildHookGraph(t *testing.T) {
	tests := []struct {
		name    string
		specs   []HookSpec
		wantErr string
		order   map[HookStage][]string
	}{
		{
			name: "按优先级排序且同优先级保持注册顺序",
			specs: []HookSpec{
				{Name: "c", Stage: StagePreTool, Priority: 10},
				{Name: "a", Stage: StagePreTool},
				{Name: "b", Stage: StagePreTool},
				{Name: "z", Stage: StagePreTool, Priority: -1},
				{Name: "post", Stage: StagePostTool},
			},
			order: map[HookStage][]string{
				StagePreTool:  {"z", "a", "b", "c"},
				StagePostTool: {"post"},
				StagePreStep:  {},
			},
		},
		{
			name:    "名字为空",
			specs:   []HookSpec{{Stage: StagePreTool}},
			wantErr: "must be non-empty",
		},
		{
			name:    "名字带首尾空白",
			specs:   []HookSpec{{Name: " a", Stage: StagePreTool}},
			wantErr: "must be non-empty",
		},
		{
			name:    "名字跨阶段重复",
			specs:   []HookSpec{{Name: "a", Stage: StagePreTool}, {Name: "a", Stage: StagePostTool}},
			wantErr: `"a" is registered more than once`,
		},
		{
			name:    "未知阶段",
			specs:   []HookSpec{{Name: "a"}},
			wantErr: "unknown stage",
		},
		{
			name: "同阶段写同一处",
			specs: []HookSpec{
				{Name: "a", Stage: StagePreStep, Writes: []string{"messages"}},
				{Name: "b", Stage: StagePreStep, Writes: []string{"tools", "messages"}},
			},
			wantErr: `hooks "a" and "b" both write "messages"`,
		},
		{
			name: "不同阶段写同一处允许",
			specs: []HookSpec{
				{Name: "a", Stage: StagePreStep, Writes: []string{"messages"}},
				{Name: "b", Stage: StagePreModel, Writes: []string{"messages"}},
			},
			order: map[HookStage][]string{StagePreStep: {"a"}, StagePreModel: {"b"}},
		},
		{
			name:    "PostTool 声明 FailClosed",
			specs:   []HookSpec{{Name: "a", Stage: StagePostTool, FailurePolicy: FailClosed}},
			wantErr: `does not support failure policy "fail_closed"`,
		},
		{
			name:    "PreStep 声明 Escalate",
			specs:   []HookSpec{{Name: "a", Stage: StagePreStep, FailurePolicy: FailEscalate}},
			wantErr: "does not support failure policy",
		},
		{
			name:    "PreModel 声明 monitor",
			specs:   []HookSpec{{Name: "a", Stage: StagePreModel, Mode: HookMonitor}},
			wantErr: `does not support mode "monitor"`,
		},
		{
			name:    "PostModel 声明 monitor",
			specs:   []HookSpec{{Name: "a", Stage: StagePostModel, Mode: HookMonitor}},
			wantErr: `stage post_model does not support mode "monitor"`,
		},
		{
			name:    "PostModel 声明 FailClosed",
			specs:   []HookSpec{{Name: "a", Stage: StagePostModel, FailurePolicy: FailClosed}},
			wantErr: `stage post_model does not support failure policy "fail_closed"`,
		},
		{
			name:  "PostModel 可声明 FailOpen 并按 Priority 排序",
			specs: []HookSpec{{Name: "b", Stage: StagePostModel, Priority: 2}, {Name: "a", Stage: StagePostModel, Priority: 1, FailurePolicy: FailOpen}},
			order: map[HookStage][]string{StagePostModel: {"a", "b"}},
		},
		{
			name:    "ToolSelect 声明 soft",
			specs:   []HookSpec{{Name: "a", Stage: StageToolSelect, Mode: HookSoft}},
			wantErr: `does not support mode "soft"`,
		},
		{
			name: "PreTool 可用全部模式与失败策略",
			specs: []HookSpec{
				{Name: "m", Stage: StagePreTool, Mode: HookMonitor, FailurePolicy: FailOpen},
				{Name: "s", Stage: StagePreTool, Mode: HookSoft, FailurePolicy: FailClosed},
				{Name: "e", Stage: StagePreTool, FailurePolicy: FailEscalate},
			},
			order: map[HookStage][]string{StagePreTool: {"m", "s", "e"}},
		},
		{
			name: "多处错误一并报告",
			specs: []HookSpec{
				{Name: "", Stage: StagePreTool},
				{Name: "p", Stage: StagePostTool, FailurePolicy: FailClosed},
			},
			wantErr: "fail_closed",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g, err := BuildHookGraph(tt.specs)
			if tt.wantErr != "" {
				require.ErrorContains(t, err, tt.wantErr)
				return
			}
			require.NoError(t, err)
			for stage, want := range tt.order {
				require.Equal(t, want, g.Order(stage), stage)
			}
		})
	}
}

func TestBuildHookGraphDoesNotReorderInput(t *testing.T) {
	specs := []HookSpec{{Name: "b", Stage: StagePreTool, Priority: 1}, {Name: "a", Stage: StagePreTool}}
	_, err := BuildHookGraph(specs)
	require.NoError(t, err)
	require.Equal(t, "b", specs[0].Name)
}

func TestHookSpecWithStage(t *testing.T) {
	tests := []struct {
		name    string
		spec    HookSpec
		wantErr bool
	}{
		{name: "空阶段由注册点补齐", spec: HookSpec{Name: "a"}},
		{name: "阶段一致", spec: HookSpec{Name: "a", Stage: StagePreTool}},
		{name: "阶段冲突", spec: HookSpec{Name: "a", Stage: StagePostTool}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := tt.spec.WithStage(StagePreTool)
			if tt.wantErr {
				require.ErrorContains(t, err, "registered at")
				return
			}
			require.NoError(t, err)
			require.Equal(t, StagePreTool, got.Stage)
		})
	}
}
