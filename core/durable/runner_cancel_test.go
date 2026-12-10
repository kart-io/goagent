package durable

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

// 步骤已成功返回后调用方取消：完成态仍要落盘，恢复时不再重跑该步骤。
func TestRunnerSavesCompletedStepAfterCancel(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	calls := map[string]int{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	runner := &Runner{Store: store, Version: "v1", Steps: []Step{
		{Name: "effect", Run: func(context.Context, StepInput) (json.RawMessage, error) {
			calls["effect"]++
			cancel()
			return json.RawMessage(`"done"`), nil
		}},
		{Name: "after", Run: func(context.Context, StepInput) (json.RawMessage, error) {
			calls["after"]++
			return json.RawMessage(`"after"`), nil
		}},
	}}
	_, err = runner.Run(ctx, "run", nil, "")
	require.ErrorIs(t, err, context.Canceled)

	done, err := runner.Run(context.Background(), "run", nil, "")
	require.NoError(t, err)
	require.Equal(t, 2, done.Next)
	require.Equal(t, map[string]int{"effect": 1, "after": 1}, calls)
}
