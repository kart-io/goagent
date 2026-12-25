package memory

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

// D-11：已取消或超时的 ctx 不应继续写入内存 Store。
func TestStoreWriteHonorsContextCancellation(t *testing.T) {
	s := New()
	ctx := context.Background()
	require.NoError(t, s.Put(ctx, []string{"ns"}, "k1", "v1"))

	canceled, cancel := context.WithCancel(ctx)
	cancel()

	require.ErrorIs(t, s.Put(canceled, []string{"ns"}, "k2", "v2"), context.Canceled)
	_, err := s.Get(ctx, []string{"ns"}, "k2")
	require.Error(t, err, "取消后 Put 不得写入")

	require.ErrorIs(t, s.PutWithMetadata(canceled, []string{"ns"}, "k1", "v1-new", map[string]any{"a": 1}), context.Canceled)
	got, err := s.Get(ctx, []string{"ns"}, "k1")
	require.NoError(t, err)
	require.Equal(t, "v1", got.Value, "取消后 PutWithMetadata 不得覆写")

	require.ErrorIs(t, s.Delete(canceled, []string{"ns"}, "k1"), context.Canceled)
	_, err = s.Get(ctx, []string{"ns"}, "k1")
	require.NoError(t, err, "取消后 Delete 不得删除")

	require.ErrorIs(t, s.Clear(canceled, []string{"ns"}), context.Canceled)
	_, err = s.Get(ctx, []string{"ns"}, "k1")
	require.NoError(t, err, "取消后 Clear 不得清空")
}
