package middleware

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
)

type recordingCache struct {
	mu   sync.Mutex
	sets []string
}

func (c *recordingCache) Get(context.Context, string) (any, error) {
	return nil, errors.New("未命中")
}

func (c *recordingCache) Set(_ context.Context, key string, _ any, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sets = append(c.sets, key)
	return nil
}

func TestCachingSkipsUnkeyableArgs(t *testing.T) {
	tests := []struct {
		name    string
		keyFunc func(string, map[string]any) string
		args    map[string]any
	}{
		{name: "默认键函数遇到无法序列化的参数", args: map[string]any{"ch": make(chan int)}},
		{name: "自定义键函数返回空键", keyFunc: func(string, map[string]any) string { return "" }, args: map[string]any{"q": "x"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := &recordingCache{}
			opts := []CachingOption{WithResultCache(store)}
			if tt.keyFunc != nil {
				opts = append(opts, WithCacheKeyFunc(tt.keyFunc))
			}
			calls := 0
			wrapped := Caching(append(opts, WithReadOnlyTools("test_tool", "lookup"))...)(newReadOnlyMockTool(), func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				calls++
				return &interfaces.ToolOutput{Success: true, Result: "结果"}, nil
			})
			for range 3 {
				out, err := wrapped(cacheCtx(), &interfaces.ToolInput{Args: tt.args})
				require.NoError(t, err)
				require.Equal(t, "结果", out.Result)
			}
			require.Equal(t, 3, calls, "无法生成键时每次都应真实调用")
			require.Empty(t, store.sets, "无法生成键时不得写入缓存")
		})
	}
}

// 非法字节序列化后都变成 U+FFFD，不同参数会得到同一个键并拿到别人的结果。
func TestCachingSkipsInvalidUTF8Args(t *testing.T) {
	require.Empty(t, defaultCacheKeyFunc("查询", map[string]any{"q": "订单\xe4"}))
	require.Empty(t, defaultCacheKeyFunc("查询", map[string]any{"条件": []any{map[string]any{"订单\xe5": 1}}}))
	require.NotEmpty(t, defaultCacheKeyFunc("查询", map[string]any{"q": "订单"}))
}

func TestCachingPassesNilInputThrough(t *testing.T) {
	calls := 0
	next := func(_ context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		calls++
		require.Nil(t, input)
		return &interfaces.ToolOutput{Success: true}, nil
	}
	wrapped := Caching(WithReadOnlyTools("test_tool"))(newReadOnlyMockTool(), next)
	require.NotPanics(t, func() {
		_, err := wrapped(context.Background(), nil)
		require.NoError(t, err)
	})
	require.Equal(t, 1, calls)
}
