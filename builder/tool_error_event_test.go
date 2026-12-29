package builder

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// collectErrorEvent 读完事件流并返回唯一的 error 事件。
func collectErrorEvent(t *testing.T, events <-chan AgentEvent) AgentEvent {
	t.Helper()
	var failures []AgentEvent
	for e := range events {
		require.NotEqual(t, "done", e.Type)
		if e.Type == "error" {
			failures = append(failures, e)
		}
	}
	require.Len(t, failures, 1)
	return failures[0]
}

// 工具执行失败时，终态 error 事件带上失败的工具名。
func TestStreamToolFailureEventCarriesTool(t *testing.T) {
	for _, tc := range []struct {
		name  string
		limit int
	}{{"原生顺序执行", 1}, {"原生并发执行", 4}} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &concurrencyProbe{}
			model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: probeCalls("1", "bad", "2")}})
			a, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: probeTools(t, probe, 4), Loop: LoopConfig{ParallelToolCalls: tc.limit, MaxIterations: 3}}))
			require.NoError(t, err)
			events, err := a.ExecuteStream(context.Background(), "q")
			require.NoError(t, err)
			e := collectErrorEvent(t, events)
			require.ErrorContains(t, e.Error, "执行失败")
			require.Equal(t, "probe", e.Tool)
		})
	}
	t.Run("非工具失败不带工具名", func(t *testing.T) {
		model := nativeModel([]*llm.StreamChunk{{Delta: "partial"}})
		a, err := Build(context.Background(), allowBare(Spec{Loop: LoopConfig{Unbounded: true}, Client: model, Tools: []interfaces.Tool{NewMockTool("lookup", "ok")}}))
		require.NoError(t, err)
		events, err := a.ExecuteStream(context.Background(), "q")
		require.NoError(t, err)
		require.Empty(t, collectErrorEvent(t, events).Tool)
	})
}

// 并发批次提前返回时，error 事件的 Tool 是真正失败或等待的工具，不是排在前面已成功的那个。
func TestStreamParallelFailureNamesFailedTool(t *testing.T) {
	const schema = `{"type":"object"}`
	bare := map[string]interfaces.Tool{}
	add := func(name string, err error) {
		bare[name] = tools.NewBaseTool(name, "测试工具", schema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			if err != nil {
				return nil, err
			}
			return &interfaces.ToolOutput{Success: true, Result: "已完成"}, nil
		})
	}
	add("查订单", nil)
	add("等审批", &durable.WaitError{Path: []durable.WaitStep{{Key: "经理"}}})
	add("查物流", errors.New("物流接口不可用"))
	add("核对甲", fmt.Errorf("甲：%w", durable.ErrOperationAttention))
	add("核对乙", fmt.Errorf("乙：%w", durable.ErrOperationAttention))
	for _, tc := range []struct {
		name  string
		calls []string
		want  string
	}{
		{"成功在前等待在后", []string{"查订单", "等审批"}, "等审批"},
		{"等待在前失败在后", []string{"等审批", "查物流"}, "查物流"},
		{"成功在前多个待核对", []string{"查订单", "核对甲", "核对乙"}, "核对甲"},
		{"成功在前失败在后", []string{"查订单", "查物流"}, "查物流"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := Spec{ToolOverrides: map[string]tools.MetadataOverride{}, Loop: LoopConfig{MaxIterations: 3, ParallelToolCalls: 4}}
			var calls []llm.ToolCall
			for i, name := range tc.calls {
				spec.Tools = append(spec.Tools, bare[name])
				spec.ToolOverrides[name] = tools.MetadataOverride{ReadOnly: true, ConcurrentSafe: true, Danger: interfaces.DangerLow}
				calls = append(calls, nativeCall(fmt.Sprintf("c%d", i), name, "{}"))
			}
			spec.Client = nativeModel(toolCalls(calls...))
			a, err := Build(context.Background(), spec)
			require.NoError(t, err)
			events, err := a.ExecuteStream(context.Background(), "处理退款")
			require.NoError(t, err)
			require.Equal(t, tc.want, collectErrorEvent(t, events).Tool)
		})
	}
}
