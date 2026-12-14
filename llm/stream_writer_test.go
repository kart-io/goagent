package llm

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestStreamWriterIdempotentCloseAndStreamReaderReadAllDeltas(t *testing.T) {
	ch := make(chan *StreamChunk, 4)
	w := NewStreamWriter(ch)
	require.NoError(t, w.Write(context.Background(), "hello "))
	require.NoError(t, w.Write(context.Background(), "world"))
	require.NoError(t, w.Close())
	// 重复 Close 幂等不 panic；关闭后 Write 返回错误不 panic。
	require.NoError(t, w.Close())
	require.Error(t, w.Write(context.Background(), "late"))

	reader := NewStreamReader(ch)
	got, err := reader.ReadAll(context.Background())
	require.NoError(t, err)
	require.Equal(t, "hello world", got)
}
