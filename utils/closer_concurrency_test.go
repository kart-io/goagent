package utils

import (
	"errors"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"
)

type countingCloser struct {
	n   atomic.Int32
	err error
}

func (c *countingCloser) Close() error {
	c.n.Add(1)
	return c.err
}

func TestMultiCloserConcurrentAddAndIdempotentClose(t *testing.T) {
	mc := NewMultiCloser()
	closers := make([]*countingCloser, 32)
	var wg sync.WaitGroup
	for i := range closers {
		closers[i] = &countingCloser{}
		wg.Add(1)
		go func() {
			defer wg.Done()
			mc.Add(closers[i])
		}()
	}
	wg.Wait()
	require.NoError(t, mc.Close())
	require.NoError(t, mc.Close(), "重复 Close 返回 nil")
	for i, c := range closers {
		require.Equal(t, int32(1), c.n.Load(), "第 %d 个资源只关闭一次", i)
	}
}

func TestMultiCloserCloseErrorReturnedOnce(t *testing.T) {
	failed := &countingCloser{err: errors.New("关闭失败")}
	mc := NewMultiCloser(failed)
	require.ErrorContains(t, mc.Close(), "关闭失败")
	require.NoError(t, mc.Close(), "错误只在第一次 Close 返回")
	require.Equal(t, int32(1), failed.n.Load())
}

func TestMultiCloserAddAfterCloseClosesImmediately(t *testing.T) {
	mc := NewMultiCloser()
	require.NoError(t, mc.Close())
	late := &countingCloser{err: errors.New("迟到资源关闭失败")}
	mc.Add(late)
	require.Equal(t, int32(1), late.n.Load(), "Close 之后加入的资源立即关闭，不会泄漏")
}
