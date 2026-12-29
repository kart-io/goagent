package session

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
)

func newFileStore(t *testing.T) *FileStore {
	t.Helper()
	s, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	return s
}

func TestFileStoreListDuringDelete(t *testing.T) {
	ctx := context.Background()
	s := newFileStore(t)
	_, err := s.Append(ctx, "保留", 0, userEvent(t, "保留"))
	require.NoError(t, err)
	ev := userEvent(t, "删除")
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for _, id := range []string{"甲", "乙", "丙", "丁"} {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				_, _ = s.Append(ctx, id, 0, ev)
				_ = s.Delete(ctx, id)
			}
		})
	}
	var listErr error
	var ids []string
	for end := time.Now().Add(time.Second); time.Now().Before(end) && listErr == nil; {
		ids, listErr = s.List(ctx)
	}
	close(stop)
	wg.Wait()
	require.NoError(t, listErr)
	require.Contains(t, ids, "保留")
}

// tornReaderAt 把第 at 次读取拆成 split 前后两段，两段之间调用 hook，模拟读取途中文件被另一写入者修复。
type tornReaderAt struct {
	io.ReaderAt
	at    int
	split int64
	hook  func()
	reads int
}

func (r *tornReaderAt) ReadAt(p []byte, off int64) (int, error) {
	r.reads++
	if r.reads != r.at {
		return r.ReaderAt.ReadAt(p, off)
	}
	head := min(max(r.split-off, 0), int64(len(p)))
	n, err := r.ReaderAt.ReadAt(p[:head], off)
	if err != nil {
		return n, err
	}
	r.hook()
	m, err := r.ReaderAt.ReadAt(p[head:], off+head)
	return n + m, err
}

// 读到半截尾行时另一写入者截断并从同一偏移重写，不能把新旧内容拼成一行。
func TestFileStoreReadDuringTornTailRepair(t *testing.T) {
	const kept = `[{"seq":2,"type":"tool/res`
	for at := 1; at <= 3; at++ {
		t.Run(fmt.Sprintf("第%d次读取", at), func(t *testing.T) {
			ctx := context.Background()
			s := newFileStore(t)
			_, err := s.Append(ctx, "s", 0, userEvent(t, "一"))
			require.NoError(t, err)
			info, err := os.Stat(s.path("s"))
			require.NoError(t, err)
			f, err := os.OpenFile(s.path("s"), os.O_RDWR|os.O_APPEND, 0)
			require.NoError(t, err)
			defer func() { _ = f.Close() }()
			_, err = f.WriteString(kept + `ult","data":{"message":{"content":"` + strings.Repeat("很长的工具输出", 50))
			require.NoError(t, err)
			torn, err := f.Stat()
			require.NoError(t, err)

			r, err := stableTail(&tornReaderAt{ReaderAt: f, at: at, split: info.Size() + int64(len(kept)), hook: func() {
				_, err := s.Append(ctx, "s", 1, userEvent(t, "二"))
				require.NoError(t, err)
			}}, 0, torn.Size())
			require.NoError(t, err)
			events, _, _, err := scan(r, 0, "s")
			require.NoError(t, err)
			for _, ev := range events {
				require.Equal(t, constants.SessionEventUserMessage, ev.Type)
			}
		})
	}
}
