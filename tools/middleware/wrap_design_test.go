package middleware_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/tools/middleware"
)

func TestDesignMiddlewareObjectUsesWrap(t *testing.T) {
	tool := &mockToolForWrapper{name: "cache_object"}
	ctx := tools.WithSessionID(context.Background(), "s")
	wrapped := middleware.Wrap(tool, middleware.NewCachingMiddleware(middleware.WithReadOnlyTools("cache_object")).Wrap)
	in := &interfaces.ToolInput{Args: map[string]any{"value": "同一请求"}}
	_, err := wrapped.Invoke(ctx, in)
	require.NoError(t, err)
	out, err := wrapped.Invoke(ctx, in)
	require.NoError(t, err)
	require.EqualValues(t, 1, tool.callCount.Load(), "传入提供Wrap的中间件对象应真正启用缓存")
	require.Equal(t, true, out.Metadata["cache_hit"])
}

func TestDesignNilMiddlewareFailsAtAssembly(t *testing.T) {
	require.Panics(t, func() {
		middleware.Wrap(&mockToolForWrapper{name: "invalid"}, nil)
	}, "空函数须在装配时被拒绝")
}

func TestDesignMiddlewareMustReturnInvoker(t *testing.T) {
	require.Panics(t, func() {
		middleware.Wrap(&mockToolForWrapper{name: "invalid"}, func(interfaces.Tool, middleware.ToolInvoker) middleware.ToolInvoker { return nil })
	}, "函数返回空调用器须在装配时被拒绝")
}
