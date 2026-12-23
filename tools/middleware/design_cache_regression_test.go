package middleware

import (
	"bytes"
	"context"
	"runtime"
	"runtime/pprof"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/cache"
	"github.com/kart-io/goagent/interfaces"
)

func TestDesignCachePreservesCompleteOutput(t *testing.T) {
	ctx := cacheCtx()
	borrowed := cache.NewSimpleCache(0)
	defer borrowed.Close()
	runs := 0
	type resultMap map[string][]string
	wrapped := Caching(WithReadOnlyTools("test_tool", "lookup"), WithResultCache(borrowed))(newReadOnlyMockTool(), func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		runs++
		return &interfaces.ToolOutput{Success: true, Result: resultMap{"evidence": {"原始结果"}}, Metadata: map[string]any{"nested": map[string]string{"value": "原始元数据"}}, AdditionalContext: []string{"补充证据"}, Labels: map[string]string{"source": "test"}}, nil
	})
	in := &interfaces.ToolInput{Args: map[string]any{"query": "相同请求"}}
	first, err := wrapped(ctx, in)
	require.NoError(t, err)
	first.Result.(resultMap)["evidence"][0] = "被修改的结果"
	first.Metadata["nested"].(map[string]string)["value"] = "被修改的元数据"
	first.AdditionalContext[0] = "被修改的上下文"
	first.Labels["source"] = "modified"
	second, err := wrapped(ctx, in)
	require.NoError(t, err)
	require.Equal(t, 1, runs)
	require.Equal(t, resultMap{"evidence": {"原始结果"}}, second.Result)
	require.Equal(t, map[string]string{"value": "原始元数据"}, second.Metadata["nested"])
	require.Equal(t, []string{"补充证据"}, second.AdditionalContext)
	require.Equal(t, map[string]string{"source": "test"}, second.Labels)
	second.Result.(resultMap)["evidence"][0] = "再次修改"
	third, err := wrapped(ctx, in)
	require.NoError(t, err)
	require.Equal(t, resultMap{"evidence": {"原始结果"}}, third.Result)
}

func TestDesignInjectedCacheDoesNotLeakDefaultWorker(t *testing.T) {
	count := func() int {
		var b bytes.Buffer
		require.NoError(t, pprof.Lookup("goroutine").WriteTo(&b, 2))
		return strings.Count(b.String(), "cache.(*SimpleCache).cleanup(")
	}
	before := count()
	for range 20 {
		_ = NewCachingMiddleware(WithReadOnlyTools("test_tool", "lookup"), WithResultCache(cache.NewNoOpCache()))
	}
	runtime.GC()
	for range 50 {
		runtime.Gosched()
	}
	require.LessOrEqual(t, count(), before, "注入缓存不得额外创建无法关闭的默认清理协程")
}

func TestDesignSharedCacheInvalidEntriesAreMisses(t *testing.T) {
	for _, bad := range []any{"其他组件的值", (*interfaces.ToolOutput)(nil), &interfaces.ToolOutput{Success: true, Result: func() {}}} {
		c := cache.NewSimpleCache(0)
		defer c.Close()
		require.NoError(t, c.Set(cacheCtx(), "shared", bad, 0))
		calls := 0
		wrapped := Caching(WithReadOnlyTools("test_tool", "lookup"), WithResultCache(c), WithCacheKeyFunc(func(string, map[string]any) string { return "shared" }))(newReadOnlyMockTool(), func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			calls++
			return &interfaces.ToolOutput{Success: true, Result: "新结果"}, nil
		})
		require.NotPanics(t, func() {
			out, err := wrapped(cacheCtx(), &interfaces.ToolInput{Args: map[string]any{}})
			require.NoError(t, err)
			require.Equal(t, "新结果", out.Result)
		})
		require.Equal(t, 1, calls, "不可用缓存值必须降级为真实调用")
	}
}

func TestDesignCacheWriteFailureDoesNotClaimStored(t *testing.T) {
	wrapped := Caching(WithReadOnlyTools("test_tool", "lookup"), WithResultCache(cache.NewNoOpCache()))(newReadOnlyMockTool(), func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "真实结果"}, nil
	})
	out, err := wrapped(cacheCtx(), &interfaces.ToolInput{Args: map[string]any{}})
	require.NoError(t, err)
	require.Equal(t, "真实结果", out.Result)
	require.NotEqual(t, true, out.Metadata["cache_stored"])
}

func TestDesignCacheRejectsNilToolOutput(t *testing.T) {
	wrapped := Caching(WithReadOnlyTools("test_tool", "lookup"))(newReadOnlyMockTool(), func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) { return nil, nil })
	require.NotPanics(t, func() {
		_, err := wrapped(cacheCtx(), &interfaces.ToolInput{Args: map[string]any{}})
		require.Error(t, err)
	})
}
