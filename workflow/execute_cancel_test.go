package workflow

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core"
)

// 中间块因取消发不出去时，节点随后给出的最终块仍要接受；emit 自身的失败不能被最终块掩盖。
func TestConsumeNodeAcceptsFinalAfterEmitFailure(t *testing.T) {
	run := func(cancelOnEmit bool, failure error) (string, error) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		node := core.NewStreamRunnable(core.StreamModeSteps, func(_ context.Context, _ string, emit func(core.StreamChunk[string]) error) error {
			_ = emit(core.StreamChunk[string]{Event: &core.StreamEvent{Type: "进度"}})
			return emit(core.StreamChunk[string]{Done: true, Data: "退款已受理"})
		})
		return consumeNode(ctx, node, "申请退款", func(core.StreamChunk[string]) error {
			if cancelOnEmit {
				cancel()
			}
			return failure
		})
	}
	for range 50 {
		out, err := run(true, context.Canceled)
		require.NoError(t, err)
		require.Equal(t, "退款已受理", out)
		_, err = run(false, context.Canceled)
		require.ErrorIs(t, err, context.Canceled)
	}
	mapping := errors.New("状态映射失败")
	_, err := run(true, mapping)
	require.ErrorIs(t, err, mapping)
}
