package middleware

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

func TestRuntimeErrorGateMiddlewareClassification(t *testing.T) {
	handler := func(context.Context, *MiddlewareRequest) (*MiddlewareResponse, error) {
		return &MiddlewareResponse{}, nil
	}
	_, err := NewMiddlewareChain(handler).Execute(context.Background(), nil)
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput))
	for _, before := range []bool{true, false} {
		mw := NewMiddlewareFunc("空对象", func(_ context.Context, r *MiddlewareRequest) (*MiddlewareRequest, error) {
			if before {
				return nil, nil
			}
			return r, nil
		}, func(context.Context, *MiddlewareResponse) (*MiddlewareResponse, error) { return nil, nil }, nil)
		_, err := NewMiddlewareChain(handler).Use(mw).Execute(context.Background(), &MiddlewareRequest{})
		require.True(t, agentErrors.IsKind(err, agentErrors.KindInternal))
	}
}

func TestReviewRT04RecoveryObjects(t *testing.T) {
	for _, stage := range []string{"before", "handler", "after"} {
		t.Run(stage, func(t *testing.T) {
			failure := errors.New("可恢复")
			mw := NewMiddlewareFunc("恢复", func(_ context.Context, r *MiddlewareRequest) (*MiddlewareRequest, error) {
				if stage == "before" {
					return nil, failure
				}
				return r, nil
			}, func(_ context.Context, r *MiddlewareResponse) (*MiddlewareResponse, error) {
				if stage == "after" {
					return nil, failure
				}
				return r, nil
			}, func(ctx context.Context, err error) error {
				r, ok := RequestFromContext(ctx)
				require.True(t, ok)
				require.Equal(t, "请求", r.Input)
				return nil
			})
			handler := func(_ context.Context, r *MiddlewareRequest) (*MiddlewareResponse, error) {
				require.NotNil(t, r)
				resp := &MiddlewareResponse{Output: r.Input}
				if stage == "handler" {
					return resp, failure
				}
				return resp, nil
			}
			r, err := NewMiddlewareChain(handler).Use(mw).Execute(context.Background(), &MiddlewareRequest{Input: "请求"})
			require.NoError(t, err)
			require.NotNil(t, r)
			require.Equal(t, "请求", r.Output)
		})
	}
}
