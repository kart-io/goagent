package core

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
)

// sourcePanicSite 是 panic 发生处，用于断言调用栈指向这里。
func sourcePanicSite() { panic("源 panic") }

func requirePanicError(t *testing.T, err error, value any, site string) *agentErrors.PanicError {
	t.Helper()
	var panicErr *agentErrors.PanicError
	require.ErrorAs(t, err, &panicErr)
	require.Equal(t, value, panicErr.Value)
	require.Contains(t, string(panicErr.Stack), site)
	require.Equal(t, "panic", observe.ErrorKind(err))
	return panicErr
}

func streamFinalError[O any](t *testing.T, r Runnable[int, O]) error {
	t.Helper()
	stream, err := r.Stream(context.Background(), 1)
	require.NoError(t, err)
	var last StreamChunk[O]
	for chunk := range stream {
		last = chunk
	}
	require.True(t, last.Done)
	return last.Error
}

func TestSafeInvokePanicIsPanicError(t *testing.T) {
	_, err := safeInvoke(func(context.Context, int) (int, error) {
		sourcePanicSite()
		return 0, nil
	}, context.Background(), 1)
	requirePanicError(t, err, "源 panic", "core.sourcePanicSite")
	// 默认 handler 仍返回 *errors.Error，PanicError 作为其 cause
	var agentErr *agentErrors.Error
	require.ErrorAs(t, err, &agentErr)
	require.Equal(t, agentErrors.KindInternal, agentErr.Kind)
}

func TestStreamRunnableSourcePanicIsPanicError(t *testing.T) {
	r := NewStreamRunnable(StreamModeFinal, func(context.Context, int, func(StreamChunk[int]) error) error {
		sourcePanicSite()
		return nil
	})

	_, err := r.Invoke(context.Background(), 1)
	requirePanicError(t, err, "源 panic", "core.sourcePanicSite")
	requirePanicError(t, streamFinalError(t, r), "源 panic", "core.sourcePanicSite")
}

func TestCustomPanicHandlerKeepsPanicError(t *testing.T) {
	original := GlobalPanicHandlerRegistry().GetHandler()
	t.Cleanup(func() { SetGlobalPanicHandler(original) })

	source := NewStreamRunnable(StreamModeFinal, func(context.Context, int, func(StreamChunk[int]) error) error {
		sourcePanicSite()
		return nil
	})
	invoke := func() error {
		_, err := safeInvoke(func(context.Context, int) (int, error) {
			sourcePanicSite()
			return 0, nil
		}, context.Background(), 1)
		return err
	}
	runInvoke := func() error {
		_, err := source.Invoke(context.Background(), 1)
		return err
	}

	t.Run("handler 返回自定义错误", func(t *testing.T) {
		handler := NewMockPanicHandler()
		SetGlobalPanicHandler(handler)
		for _, call := range []func() error{invoke, runInvoke} {
			err := call()
			requirePanicError(t, err, "源 panic", "core.sourcePanicSite")
			require.Equal(t, "mock panic: 源 panic", err.Error())
		}
		require.Equal(t, 2, handler.CallCount())
		for _, c := range handler.GetCalls() {
			require.Equal(t, "源 panic", c.PanicValue)
			require.Contains(t, c.StackTrace, "core.sourcePanicSite")
		}
	})

	t.Run("handler 返回包装后的领域错误", func(t *testing.T) {
		domainErr := errors.New("领域错误")
		handler := NewMockPanicHandler()
		handler.errorToReturn = fmt.Errorf("包装: %w", domainErr)
		SetGlobalPanicHandler(handler)
		err := invoke()
		requirePanicError(t, err, "源 panic", "core.sourcePanicSite")
		require.ErrorIs(t, err, domainErr)
	})

	t.Run("handler 返回 nil", func(t *testing.T) {
		SetGlobalPanicHandler(nilPanicHandler{})
		requirePanicError(t, invoke(), "源 panic", "core.sourcePanicSite")
		requirePanicError(t, runInvoke(), "源 panic", "core.sourcePanicSite")
	})
}

type nilPanicHandler struct{}

func (nilPanicHandler) HandlePanic(context.Context, string, string, interface{}, string) error {
	return nil
}
