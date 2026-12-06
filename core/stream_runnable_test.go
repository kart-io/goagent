package core

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestStreamRunnableExecutionContract(t *testing.T) {
	var calls atomic.Int32
	source := NewStreamRunnable(StreamModeTokens, func(ctx context.Context, input int, emit func(StreamChunk[int]) error) error {
		calls.Add(1)
		if err := emit(StreamChunk[int]{Event: &StreamEvent{Type: "text", Delta: "片段"}}); err != nil {
			return err
		}
		return emit(StreamChunk[int]{Done: true, Data: input * 2})
	})
	r := source.WithConfig(RunnableConfig{MaxConcurrency: 2})
	output, err := r.Invoke(context.Background(), 3)
	require.NoError(t, err)
	require.Equal(t, 6, output)
	stream, err := r.Stream(context.Background(), 4)
	require.NoError(t, err)
	var chunks []StreamChunk[int]
	for c := range stream {
		chunks = append(chunks, c)
	}
	require.Len(t, chunks, 2)
	require.Equal(t, "片段", chunks[0].Event.Delta)
	require.True(t, chunks[1].Done)
	require.Equal(t, 8, chunks[1].Data)
	batch, err := r.Batch(context.Background(), []int{1, 2, 3})
	require.NoError(t, err)
	require.Equal(t, []int{2, 4, 6}, batch)
	pipe := r.Pipe(NewRunnableFunc(func(ctx context.Context, input int) (any, error) { return input + 1, nil }))
	outputAny, err := pipe.Invoke(context.Background(), 5)
	require.NoError(t, err)
	require.Equal(t, 11, outputAny)
	require.EqualValues(t, 6, calls.Load())
	require.Equal(t, StreamModeTokens, r.(StreamCapability).StreamMode())
}

func TestStreamRunnableRejectsFalseSuccess(t *testing.T) {
	failure := errors.New("执行失败")
	for _, scenario := range []string{"无最终块", "完成后失败", "重复完成", "块内错误", "忽略发送错误", "panic"} {
		t.Run(scenario, func(t *testing.T) {
			r := NewStreamRunnable(StreamModeFinal, func(ctx context.Context, input int, emit func(StreamChunk[int]) error) error {
				switch scenario {
				case "无最终块":
					return nil
				case "完成后失败":
					_ = emit(StreamChunk[int]{Done: true, Data: 1})
					return failure
				case "重复完成":
					_ = emit(StreamChunk[int]{Done: true})
					return emit(StreamChunk[int]{Done: true})
				case "块内错误":
					return emit(StreamChunk[int]{Error: failure})
				case "忽略发送错误":
					_ = emit(StreamChunk[int]{Error: failure})
					_ = emit(StreamChunk[int]{Done: true})
					return nil
				default:
					panic("执行崩溃")
				}
			})
			stream, err := r.Stream(context.Background(), 0)
			require.NoError(t, err)
			var chunks []StreamChunk[int]
			for c := range stream {
				chunks = append(chunks, c)
			}
			require.Len(t, chunks, 1)
			require.True(t, chunks[0].Done)
			require.Error(t, chunks[0].Error)
			if scenario == "无最终块" {
				require.ErrorIs(t, chunks[0].Error, io.ErrUnexpectedEOF)
			}
		})
	}
}

func TestStreamRunnableCancellationStopsProducer(t *testing.T) {
	stopped := make(chan struct{})
	r := NewStreamRunnable(StreamModeTokens, func(ctx context.Context, input int, emit func(StreamChunk[int]) error) error {
		defer close(stopped)
		for {
			if err := emit(StreamChunk[int]{Data: 1}); err != nil {
				return err
			}
		}
	})
	ctx, cancel := context.WithCancel(context.Background())
	stream, err := r.Stream(ctx, 0)
	require.NoError(t, err)
	<-stream
	cancel()
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("取消后生产者未退出")
	}
	for range stream {
	}
	_, err = r.Invoke(ctx, 0)
	require.ErrorIs(t, err, context.Canceled)
}

func TestFinalValidatorSurvivesConfiguration(t *testing.T) {
	reject := errors.New("最终值不满足验收条件")
	source := NewStreamRunnable(StreamModeFinal, func(_ context.Context, in int, emit func(StreamChunk[int]) error) error {
		return emit(StreamChunk[int]{Done: true, Data: in})
	})
	checked := source.WithFinalValidator(func(_ context.Context, out int) error {
		if out != 1 {
			return reject
		}
		return nil
	})
	r := checked.WithConfig(RunnableConfig{MaxConcurrency: 2})
	stream, err := r.Stream(context.Background(), 2)
	require.NoError(t, err)
	failed := false
	for chunk := range stream {
		require.False(t, chunk.Done && chunk.Error == nil)
		if chunk.Error != nil {
			require.ErrorIs(t, chunk.Error, reject)
			failed = true
		}
	}
	require.True(t, failed)
	out, err := source.Invoke(context.Background(), 2)
	require.NoError(t, err)
	require.Equal(t, 2, out)
}
