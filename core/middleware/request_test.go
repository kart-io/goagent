package middleware

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

func TestNilRequestIsRejectedBeforeMiddleware(t *testing.T) {
	h := func(context.Context, *MiddlewareRequest) (*MiddlewareResponse, error) { return nil, nil }
	for name, mw := range map[string]Middleware{"日志": NewLoggingMiddleware(func(string) {}), "计时": NewTimingMiddleware()} {
		t.Run(name, func(t *testing.T) {
			_, err := NewMiddlewareChain(h).Use(mw).Execute(context.Background(), nil)
			require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
		})
	}
}
