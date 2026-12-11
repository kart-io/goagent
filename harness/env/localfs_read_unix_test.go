//go:build unix

package env

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestLocalFSReadFileGuards(t *testing.T) {
	cases := []struct {
		name    string
		prepare func(t *testing.T, root string) string
		ctx     func() context.Context
		wantErr string
	}{
		{
			name: "FIFO 立即报错而不是阻塞等待写端",
			prepare: func(t *testing.T, root string) string {
				require.NoError(t, syscall.Mkfifo(filepath.Join(root, "pipe"), 0o600))
				return "pipe"
			},
			wantErr: "not a regular file",
		},
		{
			name: "目录不能按文件读取",
			prepare: func(t *testing.T, root string) string {
				require.NoError(t, os.Mkdir(filepath.Join(root, "dir"), 0o755))
				return "dir"
			},
			wantErr: "is a directory",
		},
		{
			name: "超过读取上限的文件不读入内存",
			prepare: func(t *testing.T, root string) string {
				f, err := os.Create(filepath.Join(root, "big"))
				require.NoError(t, err)
				require.NoError(t, f.Truncate(maxLocalReadBytes+1))
				require.NoError(t, f.Close())
				return "big"
			},
			wantErr: "read limit",
		},
		{
			name: "ctx 已结束时不读取",
			prepare: func(t *testing.T, root string) string {
				require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte("a"), 0o600))
				return "a.txt"
			},
			ctx: func() context.Context {
				ctx, cancel := context.WithCancel(context.Background())
				cancel()
				return ctx
			},
			wantErr: context.Canceled.Error(),
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			root := t.TempDir()
			fsys, err := NewLocalFS(root)
			require.NoError(t, err)
			p := tc.prepare(t, root)
			ctx := context.Background()
			if tc.ctx != nil {
				ctx = tc.ctx()
			}
			done := make(chan error, 1)
			go func() {
				_, _, err := fsys.ReadFile(ctx, p)
				done <- err
			}()
			select {
			case err := <-done:
				require.ErrorContains(t, err, tc.wantErr)
			case <-time.After(5 * time.Second):
				// 解除阻塞的读端，避免 goroutine 泄漏到后续用例。
				if w, err := os.OpenFile(filepath.Join(root, p), os.O_WRONLY, 0); err == nil {
					_ = w.Close()
				}
				t.Fatal("ReadFile 阻塞")
			}
		})
	}
}

func TestLocalFSReadFileReadsRegularFile(t *testing.T) {
	root := t.TempDir()
	fsys, err := NewLocalFS(root)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.txt"), []byte("内容"), 0o600))
	data, v, err := fsys.ReadFile(context.Background(), "a.txt")
	require.NoError(t, err)
	require.Equal(t, "内容", string(data))
	require.Equal(t, versionOf([]byte("内容")), v)
}
