package middleware

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/url"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

type describedMockTool struct {
	mockTool
	meta interfaces.ToolMetadata
}

func (d *describedMockTool) Descriptor() interfaces.ToolMetadata { return d.meta }

// newReadOnlyMockTool 返回声明只读的模拟工具，缓存只对这类工具生效。
func newReadOnlyMockTool() *describedMockTool {
	return &describedMockTool{mockTool: *newMockTool(), meta: interfaces.ToolMetadata{ReadOnly: true}}
}

// cacheCtx 带会话 ID，使调用具备缓存作用域。
func cacheCtx() context.Context { return tools.WithSessionID(context.Background(), "cache-session") }

// 缓存只服务宿主确认只读、且能确定作用域（会话或调用者）的调用；写工具和无主调用每次都真正执行。
func TestCachingSkipsWritesAndUnscopedCalls(t *testing.T) {
	readOnly := &describedMockTool{mockTool: mockTool{name: "lookup"}, meta: interfaces.ToolMetadata{ReadOnly: true}}
	cases := []struct {
		name    string
		tool    interfaces.Tool
		session string
		caller  string
		calls   int
	}{
		{name: "只读且有会话命中缓存", tool: readOnly, session: "s1", calls: 1},
		{name: "只读且有调用者命中缓存", tool: readOnly, caller: "alice", calls: 1},
		{name: "无会话无调用者不缓存", tool: readOnly, calls: 2},
		{name: "宿主未确认不缓存", tool: &mockTool{name: "update"}, session: "s1", calls: 2},
		{name: "仅自报只读不缓存", tool: &describedMockTool{mockTool: mockTool{name: "claimed"}, meta: interfaces.ToolMetadata{ReadOnly: true}}, session: "s1", calls: 2},
		{name: "幂等写工具也不缓存", tool: &describedMockTool{mockTool: mockTool{name: "upsert"}, meta: interfaces.ToolMetadata{Idempotent: true}}, session: "s1", calls: 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			invoke := NewCachingMiddleware(WithReadOnlyTools("lookup")).Wrap(tc.tool, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				calls++
				return &interfaces.ToolOutput{Success: true, Result: "r"}, nil
			})
			ctx := context.Background()
			if tc.session != "" {
				ctx = tools.WithSessionID(ctx, tc.session)
			}
			for range 2 {
				out, err := invoke(ctx, &interfaces.ToolInput{CallerID: tc.caller, Args: map[string]any{"q": "x"}})
				require.NoError(t, err)
				require.True(t, out.Success)
			}
			require.Equal(t, tc.calls, calls)
		})
	}
}

// 工具错误写日志前脱敏 URL 中的凭据与查询串，返回给调用方的仍是原错误。
func TestToolLoggingRedactsErrorURL(t *testing.T) {
	var buf bytes.Buffer
	cause := &url.Error{Op: "Get", URL: "https://user:pass@example.com/a?token=secret", Err: errors.New("dial failed")}
	invoke := NewLoggingMiddleware(WithContextLogger(slog.New(slog.NewTextHandler(&buf, nil)))).Wrap(newMockTool(), func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return nil, cause
	})
	_, err := invoke(context.Background(), &interfaces.ToolInput{})
	require.ErrorIs(t, err, cause)
	require.Contains(t, buf.String(), "example.com")
	require.NotContains(t, buf.String(), "secret")
	require.NotContains(t, buf.String(), "pass@")
}
