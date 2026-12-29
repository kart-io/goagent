package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder/contextpolicy"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// 裸工具只有经宿主确认只读才能装配，自报值不算数。
func TestSpecBareToolGovernance(t *testing.T) {
	bare := tools.NewBaseTool("w", "w", `{"type":"object"}`, nil).WithMetadata(interfaces.ToolMetadata{ReadOnly: true})
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewBaseTool("d", "d", `{"type":"object"}`, nil)))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)
	readOnly := tools.MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow}
	tests := []struct {
		name      string
		tools     []interfaces.Tool
		overrides map[string]tools.MetadataOverride
		wantErr   string
	}{
		{name: "自报只读未确认", tools: []interfaces.Tool{bare}, wantErr: "未经宿主确认只读"},
		{name: "确认非只读", tools: []interfaces.Tool{bare}, overrides: map[string]tools.MetadataOverride{"w": {}}, wantErr: "未经宿主确认只读"},
		{name: "确认只读", tools: []interfaces.Tool{bare}, overrides: map[string]tools.MetadataOverride{"w": readOnly}},
		{name: "风险等级无效", tools: []interfaces.Tool{bare}, overrides: map[string]tools.MetadataOverride{"w": {ReadOnly: true, Danger: "x"}}, wantErr: "无效"},
		{name: "拼错的工具名", tools: []interfaces.Tool{bare}, overrides: map[string]tools.MetadataOverride{"w": readOnly, "typo": readOnly}, wantErr: `"typo" 没有对应的裸工具`},
		{name: "覆盖 Dispatcher 工具", tools: d.Tools(), overrides: map[string]tools.MetadataOverride{"d": readOnly}, wantErr: `"d" 没有对应的裸工具`},
		{name: "Dispatcher 写工具无需确认", tools: d.Tools()},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Build(context.Background(), Spec{Client: nativeModel(bareAnswerTurn()), Tools: tt.tools, ToolOverrides: tt.overrides})
			if tt.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "err=%v", err)
			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}

// 裸工具是否并发只看宿主确认，自报的 ConcurrentSafe 不算数。
func TestBareToolConcurrencyNeedsConfirmation(t *testing.T) {
	declared := interfaces.ToolMetadata{ConcurrentSafe: true}
	set := []interfaces.Tool{
		tools.NewBaseTool("a", "a", `{"type":"object"}`, nil).WithMetadata(declared),
		tools.NewBaseTool("b", "b", `{"type":"object"}`, nil).WithMetadata(declared),
	}
	tests := []struct {
		name     string
		override tools.MetadataOverride
		want     bool
	}{
		{name: "仅确认只读", override: tools.MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow}},
		{name: "确认可并发", override: tools.MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow, ConcurrentSafe: true}, want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			agent, err := Build(context.Background(), Spec{
				Client: nativeModel(bareAnswerTurn()), Tools: set, Loop: LoopConfig{ParallelToolCalls: 2},
				ToolOverrides: map[string]tools.MetadataOverride{"a": tt.override, "b": tt.override},
			})
			require.NoError(t, err)
			require.Equal(t, tt.want, agent.concurrentCalls([]ToolCall{{ID: "1", Name: "a"}, {ID: "2", Name: "b"}}))
		})
	}
}

// 类型化 nil 的工具与 nil 一样报配置错误；ReturnDirectTools 与 Offloads 的校验不得解引用它。
func TestBuildRejectsTypedNilTool(t *testing.T) {
	offload := newOffload(t, contextpolicy.OffloadConfig{Store: contextpolicy.NewMemoryStore(), MaxToolResultRunes: 3})
	for name, spec := range map[string]Spec{
		"只有工具": {},
		"直接返回": {Loop: LoopConfig{ReturnDirectTools: []string{"查订单"}}},
		"结果外置": {Context: ContextConfig{Offloads: []*contextpolicy.Offload{offload}}},
	} {
		t.Run(name, func(t *testing.T) {
			spec.Client, spec.Tools, spec.Loop.MaxIterations = nativeModel(finalAnswer("答案")), []interfaces.Tool{(*tools.BaseTool)(nil)}, 2
			require.NotPanics(t, func() {
				_, err := Build(context.Background(), spec)
				require.ErrorContains(t, err, "第 0 个工具不能为 nil")
			})
		})
	}
}
