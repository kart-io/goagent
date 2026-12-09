package core

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

// 组合原语只附加上下文，阶段错误的分类、可重试性与公开文本必须原样透出。
func TestComposedRunnablesPreserveStageErrorClassification(t *testing.T) {
	inners := []struct {
		name string
		err  error
	}{
		{"rate_limited", agentErrors.New(agentErrors.KindRateLimited, "quota")},
		{"permission_denied", agentErrors.New(agentErrors.KindPermissionDenied, "no access")},
		{"unavailable", agentErrors.New(agentErrors.KindUnavailable, "upstream down")},
		{"not_found", agentErrors.New(agentErrors.KindNotFound, "missing doc")},
		{"deadline", context.DeadlineExceeded},
		{"plain", errors.New("boom")},
	}
	paths := []struct {
		name string
		run  func(ctx context.Context, stageErr error) error
	}{
		{"pipe/invoke/first", func(ctx context.Context, e error) error {
			_, err := NewRunnablePipe[string, string, string](failing(e), identity()).Invoke(ctx, "x")
			return err
		}},
		{"pipe/invoke/second", func(ctx context.Context, e error) error {
			_, err := NewRunnablePipe[string, string, string](identity(), failing(e)).Invoke(ctx, "x")
			return err
		}},
		{"pipe/stream/first", func(ctx context.Context, e error) error {
			return streamErr(NewRunnablePipe[string, string, string](failing(e), identity()).Stream(ctx, "x"))
		}},
		{"pipe/stream/second", func(ctx context.Context, e error) error {
			return streamErr(NewRunnablePipe[string, string, string](identity(), streamRefusing[string](e)).Stream(ctx, "x"))
		}},
		{"sequence/invoke", func(ctx context.Context, e error) error {
			_, err := NewRunnableSequence(identityAny(), failingAny(e)).Invoke(ctx, "x")
			return err
		}},
		{"sequence/stream/middle", func(ctx context.Context, e error) error {
			return streamErr(NewRunnableSequence(failingAny(e), identityAny()).Stream(ctx, "x"))
		}},
		{"sequence/stream/last", func(ctx context.Context, e error) error {
			return streamErr(NewRunnableSequence(identityAny(), streamRefusing[any](e)).Stream(ctx, "x"))
		}},
	}
	for _, p := range paths {
		for _, in := range inners {
			t.Run(p.name+"/"+in.name, func(t *testing.T) {
				err := p.run(context.Background(), in.err)
				require.Error(t, err)
				assert.ErrorIs(t, err, in.err)
				assert.Equal(t, agentErrors.KindOf(in.err), agentErrors.KindOf(err), "Kind")
				assert.Equal(t, agentErrors.IsRetryable(in.err), agentErrors.IsRetryable(err), "Retryable")
				assert.Equal(t, agentErrors.IsFault(in.err), agentErrors.IsFault(err), "Fault")
				assert.Equal(t, agentErrors.PublicMessage(in.err), agentErrors.PublicMessage(err), "PublicMessage")
			})
		}
	}
}

func failing(err error) Runnable[string, string] {
	return NewRunnableFunc(func(context.Context, string) (string, error) { return "", err })
}

func identity() Runnable[string, string] {
	return NewRunnableFunc(func(_ context.Context, s string) (string, error) { return s, nil })
}

func failingAny(err error) Runnable[any, any] {
	return NewRunnableFunc(func(context.Context, any) (any, error) { return nil, err })
}

func identityAny() Runnable[any, any] {
	return NewRunnableFunc(func(_ context.Context, v any) (any, error) { return v, nil })
}

// streamRefuser 的 Stream 同步返回错误，覆盖组合原语对下游 Stream 启动失败的包装。
type streamRefuser[T any] struct {
	*RunnableFunc[T, T]
	err error
}

func (r streamRefuser[T]) Stream(context.Context, T) (<-chan StreamChunk[T], error) {
	return nil, r.err
}

func streamRefusing[T any](err error) Runnable[T, T] {
	return streamRefuser[T]{RunnableFunc: NewRunnableFunc(func(_ context.Context, v T) (T, error) { return v, nil }), err: err}
}

// streamErr 返回同步错误或流中第一个错误块。
func streamErr[T any](ch <-chan StreamChunk[T], err error) error {
	if err != nil {
		return err
	}
	var first error
	for chunk := range ch {
		if chunk.Error != nil && first == nil {
			first = chunk.Error
		}
	}
	if first == nil {
		return fmt.Errorf("流未返回错误")
	}
	return first
}
