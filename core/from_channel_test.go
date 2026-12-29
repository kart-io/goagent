package core

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
)

// 增量事件块没有 Data，转换后不应混入零值；错误与最终结果照常送达。
func TestFromChannelSkipsEventChunks(t *testing.T) {
	r := NewStreamRunnable(StreamModeTokens, func(_ context.Context, fail bool, emit func(StreamChunk[string]) error) error {
		for _, d := range []string{"退款", "已受理"} {
			if err := emit(StreamChunk[string]{Event: &StreamEvent{Type: "text", Delta: d}}); err != nil {
				return err
			}
		}
		if fail {
			return errors.New("模型中断")
		}
		return emit(StreamChunk[string]{Done: true, Data: "退款已受理"})
	})
	ch, err := r.Stream(context.Background(), false)
	require.NoError(t, err)
	got, err := Collect(FromChannel(ch))
	require.NoError(t, err)
	require.Equal(t, []string{"退款已受理"}, got)

	ch, err = r.Stream(context.Background(), true)
	require.NoError(t, err)
	got, err = Collect(FromChannel(ch))
	require.ErrorContains(t, err, "模型中断")
	require.Empty(t, got)
}
