package middleware

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

// 宿主回调返回的已分类错误经中间件后分类、可重试性与公开文本不变。
func TestAdvancedMiddlewaresPreserveCallbackErrorClassification(t *testing.T) {
	inners := []error{
		agentErrors.New(agentErrors.KindPermissionDenied, "token revoked"),
		agentErrors.New(agentErrors.KindInvalidInput, "bad field"),
		agentErrors.New(agentErrors.KindUnavailable, "auth server down"),
	}
	cases := []struct {
		name string
		run  func(error) error
	}{
		{"authentication", func(e error) error {
			_, err := NewAuthenticationMiddleware(func(context.Context, *MiddlewareRequest) (bool, error) { return false, e }).
				OnBefore(context.Background(), &MiddlewareRequest{})
			return err
		}},
		{"validation", func(e error) error {
			_, err := NewValidationMiddleware(func(*MiddlewareRequest) error { return e }).
				OnBefore(context.Background(), &MiddlewareRequest{})
			return err
		}},
		{"input transform", func(e error) error {
			_, err := NewTransformMiddleware(func(any) (any, error) { return nil, e }, nil).
				OnBefore(context.Background(), &MiddlewareRequest{})
			return err
		}},
		{"output transform", func(e error) error {
			_, err := NewTransformMiddleware(nil, func(any) (any, error) { return nil, e }).
				OnAfter(context.Background(), &MiddlewareResponse{})
			return err
		}},
	}
	for _, c := range cases {
		for _, inner := range inners {
			t.Run(c.name+"/"+string(agentErrors.KindOf(inner)), func(t *testing.T) {
				err := c.run(inner)
				require.ErrorIs(t, err, inner)
				assert.Equal(t, agentErrors.KindOf(inner), agentErrors.KindOf(err))
				assert.Equal(t, agentErrors.IsRetryable(inner), agentErrors.IsRetryable(err))
				assert.Equal(t, agentErrors.PublicMessage(inner), agentErrors.PublicMessage(err))
			})
		}
	}
}
