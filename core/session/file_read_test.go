package session

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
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
