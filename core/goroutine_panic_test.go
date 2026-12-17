package core

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/testing/panictest"
)

// Generator 在 ToChannel 的 goroutine 中 panic 时进程不得退出：已产生的数据照常送达，随后是 PanicError 块。
func TestToChannelGeneratorPanicDoesNotKillProcess(t *testing.T) {
	panictest.Run(t, func(t *testing.T) {
		gen := Generator[int](func(yield func(int, error) bool) {
			if yield(1, nil) {
				panic("generator boom")
			}
		})
		var chunks []StreamChunk[int]
		for chunk := range ToChannel(context.Background(), gen, 1) {
			chunks = append(chunks, chunk)
		}
		require.Len(t, chunks, 2)
		require.Equal(t, 1, chunks[0].Data)
		requirePanicError(t, chunks[1].Error, "generator boom", "TestToChannelGeneratorPanicDoesNotKillProcess")
	})
}
