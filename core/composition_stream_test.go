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

type externalStreamRunnable struct {
	*RunnableFunc[any, any]
	stream func(context.Context, any) (<-chan StreamChunk[any], error)
}

func (r externalStreamRunnable) Stream(ctx context.Context, in any) (<-chan StreamChunk[any], error) {
	return r.stream(ctx, in)
}

func compositionIdentity() *RunnableFunc[any, any] {
	return NewRunnableFunc(func(_ context.Context, in any) (any, error) { return in, nil })
}

func compositions(last Runnable[any, any]) map[string]Runnable[any, any] {
	return map[string]Runnable[any, any]{"pipe": NewRunnablePipe[any, any, any](compositionIdentity(), last), "sequence": NewRunnableSequence(compositionIdentity(), last)}
}

func TestCompositionRejectsMalformedStreams(t *testing.T) {
	failure := errors.New("late failure")
	cases := map[string][]StreamChunk[any]{
		"missing":    {{Data: "partial"}},
		"duplicate":  {{Done: true, Data: "final"}, {Done: true}},
		"late error": {{Done: true, Data: "final"}, {Error: failure}},
		"late event": {{Done: true, Data: "final"}, {Data: "late"}},
	}
	for scenario, chunks := range cases {
		t.Run(scenario, func(t *testing.T) {
			downstream := externalStreamRunnable{RunnableFunc: compositionIdentity(), stream: func(context.Context, any) (<-chan StreamChunk[any], error) {
				ch := make(chan StreamChunk[any], len(chunks))
				for _, chunk := range chunks {
					ch <- chunk
				}
				close(ch)
				return ch, nil
			}}
			for name, r := range compositions(downstream) {
				t.Run(name, func(t *testing.T) {
					stream, err := r.Stream(context.Background(), "input")
					require.NoError(t, err)
					var terminal []StreamChunk[any]
					for chunk := range stream {
						if chunk.Done || chunk.Error != nil {
							terminal = append(terminal, chunk)
						}
					}
					require.Len(t, terminal, 1)
					require.True(t, terminal[0].Done)
					require.Error(t, terminal[0].Error)
					if scenario == "missing" {
						require.ErrorIs(t, terminal[0].Error, io.ErrUnexpectedEOF)
					}
					if scenario == "late error" {
						require.ErrorIs(t, terminal[0].Error, failure)
					}
				})
			}
		})
	}
}

func TestEmptySequenceStreamsIdentity(t *testing.T) {
	stream, err := NewRunnableSequence().Stream(context.Background(), "identity")
	require.NoError(t, err)
	var chunks []StreamChunk[any]
	for chunk := range stream {
		chunks = append(chunks, chunk)
	}
	require.Equal(t, []StreamChunk[any]{{Data: "identity", Done: true}}, chunks)
}

func TestCompositionCancellationStopsDownstream(t *testing.T) {
	for _, name := range []string{"pipe", "sequence"} {
		t.Run(name, func(t *testing.T) {
			stopped := make(chan struct{})
			downstream := NewStreamRunnable(StreamModeTokens, func(ctx context.Context, in any, emit func(StreamChunk[any]) error) error {
				defer close(stopped)
				for {
					if err := emit(StreamChunk[any]{Data: in}); err != nil {
						return err
					}
				}
			})
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			stream, err := compositions(downstream)[name].Stream(ctx, 1)
			require.NoError(t, err)
			<-stream
			cancel()
			select {
			case <-stopped:
			case <-time.After(time.Second):
				t.Fatal("producer stuck after cancel")
			}
			for range stream {
			}
		})
	}
}

func TestCompositionBatchUsesConfiguredConcurrencyAndPreservesPartialResults(t *testing.T) {
	// Batch now executes each input through Invoke, bounded by parent MaxConcurrency.
	// Unlike stage-wide child Batch, failures preserve ordered partial results and
	// return the first observed error without preventing other inputs from running.
	failure := errors.New("bad input")
	for _, name := range []string{"pipe", "sequence"} {
		t.Run(name, func(t *testing.T) {
			var active, maxActive atomic.Int32
			downstream := NewRunnableFunc(func(_ context.Context, in any) (any, error) {
				n := active.Add(1)
				defer active.Add(-1)
				for old := maxActive.Load(); n > old; old = maxActive.Load() {
					if maxActive.CompareAndSwap(old, n) {
						break
					}
				}
				time.Sleep(time.Millisecond)
				if in == 2 {
					return nil, failure
				}
				return in, nil
			})
			r := compositions(downstream)[name].WithConfig(RunnableConfig{MaxConcurrency: 1})
			out, err := r.Batch(context.Background(), []any{1, 2, 3})
			require.ErrorIs(t, err, failure)
			require.Equal(t, []any{1, nil, 3}, out)
			require.EqualValues(t, 1, maxActive.Load())
		})
	}
}

func TestCompositionAlreadyCanceledSkipsExecution(t *testing.T) {
	var calls atomic.Int32
	upstream := NewRunnableFunc(func(_ context.Context, in any) (any, error) { calls.Add(1); return in, nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	for name, r := range map[string]Runnable[any, any]{"empty": NewRunnableSequence(), "pipe": NewRunnablePipe[any, any, any](upstream, upstream), "sequence": NewRunnableSequence(upstream)} {
		t.Run(name, func(t *testing.T) {
			_, err := r.Invoke(ctx, 1)
			require.ErrorIs(t, err, context.Canceled)
			stream, err := r.Stream(ctx, 1)
			require.ErrorIs(t, err, context.Canceled)
			require.Nil(t, stream)
		})
	}
	require.Zero(t, calls.Load())
}

func TestCompositionUpstreamFailureSkipsDownstream(t *testing.T) {
	failure := errors.New("upstream")
	upstream := NewRunnableFunc(func(context.Context, any) (any, error) { return nil, failure })
	var calls atomic.Int32
	downstream := NewStreamRunnable(StreamModeFinal, func(_ context.Context, in any, emit func(StreamChunk[any]) error) error {
		calls.Add(1)
		return emit(StreamChunk[any]{Done: true, Data: in})
	})
	for name, r := range map[string]Runnable[any, any]{"pipe": NewRunnablePipe[any, any, any](upstream, downstream), "sequence": NewRunnableSequence(upstream, downstream)} {
		t.Run(name, func(t *testing.T) {
			stream, err := r.Stream(context.Background(), 1)
			require.NoError(t, err)
			var chunks []StreamChunk[any]
			for c := range stream {
				chunks = append(chunks, c)
			}
			require.Len(t, chunks, 1)
			require.True(t, chunks[0].Done)
			require.ErrorIs(t, chunks[0].Error, failure)
		})
	}
	require.Zero(t, calls.Load())
}

func TestCompositionStreamsOnlyLastStage(t *testing.T) {
	for _, name := range []string{"pipe", "sequence"} {
		t.Run(name, func(t *testing.T) {
			upstream := externalStreamRunnable{RunnableFunc: NewRunnableFunc(func(_ context.Context, in any) (any, error) { return in.(int) + 1, nil }), stream: func(context.Context, any) (<-chan StreamChunk[any], error) {
				return nil, errors.New("upstream must Invoke")
			}}
			downstream := externalStreamRunnable{RunnableFunc: NewRunnableFunc(func(context.Context, any) (any, error) { return nil, errors.New("last stage must Stream") }), stream: func(ctx context.Context, in any) (<-chan StreamChunk[any], error) {
				r := NewStreamRunnable(StreamModeTokens, func(_ context.Context, in any, emit func(StreamChunk[any]) error) error {
					if err := emit(StreamChunk[any]{Event: &StreamEvent{Type: "text", Delta: "delta"}}); err != nil {
						return err
					}
					return emit(StreamChunk[any]{Data: in.(int) * 2, Done: true})
				})
				return r.Stream(ctx, in)
			}}
			var r Runnable[any, any]
			if name == "pipe" {
				r = NewRunnablePipe[any, any, any](upstream, downstream)
			} else {
				r = NewRunnableSequence(upstream, downstream)
			}
			stream, err := r.Stream(context.Background(), 3)
			require.NoError(t, err)
			var chunks []StreamChunk[any]
			for c := range stream {
				chunks = append(chunks, c)
			}
			require.Len(t, chunks, 2)
			require.Equal(t, "delta", chunks[0].Event.Delta)
			require.Equal(t, 8, chunks[1].Data)
			require.True(t, chunks[1].Done)
			require.NoError(t, chunks[1].Error)
		})
	}
}
