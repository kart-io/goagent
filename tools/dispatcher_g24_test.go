package tools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// G-24：持久上下文中调用非只读工具缺少 CallID 时必须拒绝，避免多次写调用共用同一个父幂等键。
func TestG24DurableNonReadOnlyToolRequiresCallID(t *testing.T) {
	var writeRuns, readRuns int
	writeTool := NewBaseTool("write_op", "write", idSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		writeRuns++
		return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
	})
	readTool := NewBaseTool("read_op", "read", idSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		readRuns++
		return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
	})
	d := argDispatcher(t, DispatchConfig{
		MetadataOverrides: map[string]MetadataOverride{
			"write_op": {Danger: interfaces.DangerLow, ReadOnly: false},
			"read_op":  {Danger: interfaces.DangerLow, ReadOnly: true},
		},
	}, writeTool, readTool)

	ctx := journalCtx(t)

	// 非只读工具在持久上下文中缺 CallID 被拒绝且不执行。
	_, err := d.Invoke(ctx, ToolRequest{Name: "write_op", Input: &interfaces.ToolInput{Args: map[string]any{"id": "a"}}})
	require.Error(t, err)
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), err)
	require.Zero(t, writeRuns)

	// 带 CallID 时正常执行。
	out, err := d.Invoke(ctx, ToolRequest{Name: "write_op", Input: callInput("a", "c1")})
	require.NoError(t, err)
	require.True(t, out.Success)
	require.Equal(t, 1, writeRuns)

	// 宿主确认 ReadOnly 的只读工具即使不带 CallID 也可在持久上下文中执行。
	out, err = d.Invoke(ctx, ToolRequest{Name: "read_op", Input: &interfaces.ToolInput{Args: map[string]any{"id": "a"}}})
	require.NoError(t, err)
	require.True(t, out.Success)
	require.Equal(t, 1, readRuns)
}
