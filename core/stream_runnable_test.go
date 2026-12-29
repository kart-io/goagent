package core

import (
	"context"
	"errors"
	"io"
	"sync/atomic"
	"testing"
	"testing/synctest"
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
	r := source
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
	require.EqualValues(t, 2, calls.Load())
	require.Equal(t, StreamModeTokens, r.StreamMode())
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

func TestFinalValidatorRejectsInvalidResult(t *testing.T) {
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
	stream, err := checked.Stream(context.Background(), 2)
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

// 执行源已给出最终块、副作用已生效时，随后的取消不能把结果换成取消错误。
func TestStreamRunnableKeepsFinalOnLateCancel(t *testing.T) {
	for name, source := range map[string]func(cancel func(), emit func(StreamChunk[string]) error) error{
		"给出最终块后取消": func(cancel func(), emit func(StreamChunk[string]) error) error {
			err := emit(StreamChunk[string]{Done: true, Data: "退款已受理"})
			cancel()
			return err
		},
		"取消后给出最终块": func(cancel func(), emit func(StreamChunk[string]) error) error {
			cancel()
			return emit(StreamChunk[string]{Done: true, Data: "退款已受理"})
		},
		"中间块因取消发送失败": func(cancel func(), emit func(StreamChunk[string]) error) error {
			cancel()
			if err := emit(StreamChunk[string]{Event: &StreamEvent{Type: "text"}}); !errors.Is(err, context.Canceled) {
				return errors.New("取消后中间块应返回取消错误")
			}
			return emit(StreamChunk[string]{Done: true, Data: "退款已受理"})
		},
	} {
		t.Run(name, func(t *testing.T) {
			run := func(cancel func()) *StreamRunnable[int, string] {
				return NewStreamRunnable(StreamModeSteps, func(_ context.Context, _ int, emit func(StreamChunk[string]) error) error {
					return source(cancel, emit)
				})
			}
			ctx, cancel := context.WithCancel(context.Background())
			out, err := run(cancel).Invoke(ctx, 0)
			require.NoError(t, err)
			require.Equal(t, "退款已受理", out)

			for range 50 { // 终止块若靠 select 随机选择发送，单次运行可能碰巧通过
				ctx, cancel = context.WithCancel(context.Background())
				stream, err := run(cancel).Stream(ctx, 0)
				require.NoError(t, err)
				var last StreamChunk[string]
				for chunk := range stream {
					last = chunk
				}
				require.True(t, last.Done)
				require.NoError(t, last.Error)
				require.Equal(t, "退款已受理", last.Data)
			}
		})
	}
}

// 没有最终块、协议出错或校验未通过时，取消不能变成成功。
func TestStreamRunnableLateCancelStillFails(t *testing.T) {
	final := StreamChunk[string]{Done: true, Data: "退款已受理"}
	invoke := func(source func(emit func(StreamChunk[string]) error) error, validators ...func(context.Context, string) error) (string, error) {
		ctx, cancel := context.WithCancel(context.Background())
		return NewStreamRunnable(StreamModeSteps, func(_ context.Context, _ int, emit func(StreamChunk[string]) error) error {
			cancel()
			return source(emit)
		}).WithFinalValidator(validators...).Invoke(ctx, 0)
	}
	_, err := invoke(func(func(StreamChunk[string]) error) error { return nil })
	require.ErrorIs(t, err, context.Canceled)
	require.NotErrorIs(t, err, io.ErrUnexpectedEOF)

	failure := errors.New("清理失败")
	out, err := invoke(func(emit func(StreamChunk[string]) error) error { _ = emit(final); return failure })
	require.ErrorIs(t, err, failure)
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, out)

	_, err = invoke(func(emit func(StreamChunk[string]) error) error { _ = emit(final); _ = emit(final); return nil })
	require.ErrorContains(t, err, "最终块之后不能继续发送事件")

	out, err = invoke(func(emit func(StreamChunk[string]) error) error { return emit(final) },
		func(ctx context.Context, _ string) error { return ctx.Err() })
	require.ErrorIs(t, err, context.Canceled)
	require.Empty(t, out)
}

// 调用方取消后不再读取时，执行 goroutine 仍要结束并留下终止块。
func TestStreamRunnableFinishesWithoutReader(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		stream, err := NewStreamRunnable(StreamModeSteps, func(_ context.Context, _ int, emit func(StreamChunk[string]) error) error {
			for {
				if err := emit(StreamChunk[string]{Event: &StreamEvent{Type: "text"}}); err != nil {
					return err
				}
			}
		}).Stream(ctx, 0)
		require.NoError(t, err)
		synctest.Wait()
		cancel()
		synctest.Wait()
		last := <-stream
		require.True(t, last.Done)
		require.ErrorIs(t, last.Error, context.Canceled)
		_, open := <-stream
		require.False(t, open)
	})
}
