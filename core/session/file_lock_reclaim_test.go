package session

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gofrs/flock"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
)

func TestFileStoreDeleteRemovesLockFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 不能删除仍被打开的锁文件，Delete 保留它")
	}
	ctx := context.Background()
	s, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	ev := Event{Type: constants.SessionEventTurnStart, Data: json.RawMessage(`{"input":"一"}`)}
	_, err = s.Append(ctx, "a", 0, ev)
	require.NoError(t, err)
	require.FileExists(t, s.path("a")+".lock")

	require.NoError(t, s.Delete(ctx, "a"))
	require.NoFileExists(t, s.path("a")+".lock")
	require.NoError(t, s.Delete(ctx, "missing"))

	_, err = s.Append(ctx, "a", 0, ev)
	require.NoError(t, err)
}

// 锁文件被删并由新持有者重建后，原等锁者须等新持有者释放；复核本身由 TestLockCurrent 覆盖。
func TestLockFileWaiterOnRemovedFileRetries(t *testing.T) {
	// 高负载下 B 可能晚于 Remove 才打开锁文件，进而在新文件上先拿到锁并使 C 永久等待；
	// 带超时让该时序以失败而非 10 分钟挂起暴露。
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	path := filepath.Join(t.TempDir(), "x.jsonl.lock")

	unlockA, err := lockFile(ctx, path)
	require.NoError(t, err)
	bDone := make(chan func() error, 1)
	go func() {
		unlock, err := lockFile(ctx, path)
		assert.NoError(t, err)
		bDone <- unlock
	}()
	time.Sleep(50 * time.Millisecond) // 让 B 打开旧文件并进入轮询

	require.NoError(t, os.Remove(path))
	unlockC, err := lockFile(ctx, path)
	require.NoError(t, err)
	require.NoError(t, unlockA())

	select {
	case <-bDone:
		t.Fatal("C 持有新锁文件时 B 不应拿到锁")
	case <-time.After(100 * time.Millisecond):
	}
	require.NoError(t, unlockC())
	select {
	case unlockB := <-bDone:
		require.NoError(t, unlockB())
	case <-time.After(2 * time.Second):
		t.Fatal("C 释放后 B 应拿到锁")
	}
}

func TestLockCurrent(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(t *testing.T, path string)
		want   bool
	}{
		{"文件未变", func(*testing.T, string) {}, true},
		{"已删除", func(t *testing.T, path string) { require.NoError(t, os.Remove(path)) }, false},
		{"删除后重建", func(t *testing.T, path string) {
			require.NoError(t, os.Remove(path))
			require.NoError(t, os.WriteFile(path, nil, 0o600))
		}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "x.jsonl.lock")
			lock := flock.New(path)
			ok, err := lock.TryLock()
			require.NoError(t, err)
			require.True(t, ok)
			defer lock.Close()

			tt.mutate(t, path)
			got, err := lockCurrent(lock, path)
			require.NoError(t, err)
			require.Equal(t, tt.want, got)
		})
	}
}

// Delete 与 Append 交错：不丢写、不报错，最终序号与成功的 Append 数一致。
func TestFileStoreConcurrentDeleteAppend(t *testing.T) {
	ctx := context.Background()
	s, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	ev := Event{Type: constants.SessionEventTurnStart, Data: json.RawMessage(`{"input":"一"}`)}

	var wg sync.WaitGroup
	stop := make(chan struct{})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				assert.NoError(t, s.Delete(ctx, "a"))
				time.Sleep(time.Millisecond)
			}
		}
	}()

	var ok atomic.Int32
	var appenders sync.WaitGroup
	for w := 0; w < 4; w++ {
		appenders.Add(1)
		go func() {
			defer appenders.Done()
			for i := 0; i < 30; i++ {
				got, err := s.Read(ctx, "a", 0)
				if err != nil && !errors.Is(err, ErrSessionNotFound) {
					assert.NoError(t, err)
					return
				}
				expected := LastSeq(got)
				// 读与追加之间会话可能被删或被追加，序号冲突是合法结果，其余错误不是。
				last, err := s.Append(ctx, "a", expected, ev)
				if err != nil {
					assert.ErrorIs(t, err, ErrSessionConflict)
					continue
				}
				assert.Equal(t, expected+1, last)
				ok.Add(1)
			}
		}()
	}
	appenders.Wait()
	close(stop)
	wg.Wait()

	require.Positive(t, ok.Load(), "没有任何追加成功")
	require.NoError(t, s.Delete(ctx, "a"))
	require.NoFileExists(t, s.path("a"))
	if runtime.GOOS != "windows" {
		require.NoFileExists(t, s.path("a")+".lock")
	}
}
