package interfaces

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type plainTool struct{}

func (plainTool) Name() string        { return "plain" }
func (plainTool) Description() string { return "plain" }
func (plainTool) ArgsSchema() string  { return `{"type":"object"}` }
func (plainTool) Invoke(context.Context, *ToolInput) (*ToolOutput, error) {
	return &ToolOutput{Success: true}, nil
}

type describedTool struct {
	plainTool
	meta ToolMetadata
}

func (t describedTool) Descriptor() ToolMetadata { return t.meta }

func TestDescribeTool(t *testing.T) {
	meta := ToolMetadata{Version: "v2", ReadOnly: true, ConcurrentSafe: true, Danger: DangerLow, Timeout: 5 * time.Second}
	for _, tc := range []struct {
		name string
		tool Tool
		want ToolMetadata
	}{
		{"nil", nil, ToolMetadata{}},
		{"未声明元数据为零值", plainTool{}, ToolMetadata{}},
		{"返回声明的元数据", describedTool{meta: meta}, meta},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, DescribeTool(tc.tool))
		})
	}
}
