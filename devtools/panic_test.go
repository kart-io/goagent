package devtools

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/testing/panictest"
)

type panicWriter struct{}

func (panicWriter) Write([]byte) (int, error) { panic("writer boom") }

// 宿主 Writer 在录制 goroutine 中 panic 时进程不得退出，Close 返回可识别的 PanicError。
func TestRecorderWriterPanicDoesNotKillProcess(t *testing.T) {
	panictest.Run(t, func(t *testing.T) {
		r, err := NewRecorder(RecorderConfig{Writer: panicWriter{}})
		require.NoError(t, err)
		r.Observe(context.Background(), observe.Event{Type: "node_start"})
		err = r.Close(context.Background())
		var p *agentErrors.PanicError
		require.True(t, errors.As(err, &p), "应返回 PanicError：%v", err)
		require.Equal(t, "writer boom", p.Value)
	})
}

// Recorder 自己按 Path 打开的文件，在 Writer panic 后也要关闭，不能泄漏句柄。
func TestRecorderClosesOwnedFileWhenWriterPanics(t *testing.T) {
	panictest.Run(t, func(t *testing.T) {
		r, err := NewRecorder(RecorderConfig{Path: filepath.Join(t.TempDir(), "events.jsonl")})
		require.NoError(t, err)
		f, ok := r.owned.(*os.File)
		require.True(t, ok)
		// 写出协程只在收到事件后读取 writer，Observe 的发送先于读取，替换不构成竞争。
		r.writer = panicWriter{}
		r.Observe(context.Background(), observe.Event{Type: "node_start"})

		var p *agentErrors.PanicError
		require.True(t, errors.As(r.Close(context.Background()), &p))
		_, err = f.Write([]byte("x"))
		require.ErrorIs(t, err, os.ErrClosed)
	})
}
