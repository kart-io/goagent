package core

import (
	"context"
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

func TestStreamRunnableSourcePanicIsPanicError(t *testing.T) {
	rec := &hookRecorder{}
	ctx := WithPanicHook(context.Background(), rec.hook)
	r := NewStreamRunnable(StreamModeFinal, func(context.Context, int, func(StreamChunk[int]) error) error {
		sourcePanicSite()
		return nil
	})

	_, err := r.Invoke(ctx, 1)
	requirePanicError(t, err, "源 panic", "core.sourcePanicSite")
	require.Len(t, rec.snapshot(), 1)
	requirePanicError(t, streamFinalError(t, r), "源 panic", "core.sourcePanicSite")
}

func TestStreamRunnableStreamPanicNotifiesHook(t *testing.T) {
	rec := &hookRecorder{}
	r := NewStreamRunnable(StreamModeFinal, func(context.Context, int, func(StreamChunk[int]) error) error {
		sourcePanicSite()
		return nil
	})
	stream, err := r.Stream(WithPanicHook(context.Background(), rec.hook), 1)
	require.NoError(t, err)
	var last StreamChunk[int]
	for chunk := range stream {
		last = chunk
	}
	requirePanicError(t, last.Error, "源 panic", "core.sourcePanicSite")
	reports := rec.snapshot()
	require.Len(t, reports, 1)
	require.Equal(t, "stream_runnable", reports[0].Component)
}
