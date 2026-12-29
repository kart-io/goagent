package core

import (
	"context"
	"errors"
	"io"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// StreamMode describes the actual output capability; time to first token cannot
// be inferred from the method name Stream.
type StreamMode string

const (
	StreamModeFinal  StreamMode = "final"
	StreamModeSteps  StreamMode = "steps"
	StreamModeTokens StreamMode = "tokens"
)

// StreamEvent holds business events across Runnables; Data still uses the
// existing generic output type. Usage is a cumulative snapshot; consumers
// should not add multiple snapshots together.
type StreamEvent struct {
	Type    string                       `json:"type"`
	Delta   string                       `json:"delta,omitempty"`
	Step    string                       `json:"step,omitempty"`
	Tool    string                       `json:"tool,omitempty"`
	Sources []interfaces.RetrievalSource `json:"sources,omitempty"`
	Usage   *interfaces.TokenUsage       `json:"usage,omitzero"`
	// Failure describes a failed or canceled parallel branch on branch_end.
	Failure *FailureArtifact `json:"failure,omitzero"`
}

// StreamCapability lets callers explicitly distinguish final chunks, step
// streams, and native text deltas.
type StreamCapability interface{ StreamMode() StreamMode }

// StreamSource must call emit serially and stop emitting before it returns. On
// success it commits exactly one Done chunk; errors propagate through the
// return value. After ctx ends, emit returns ctx.Err() for intermediate chunks
// but still accepts the Done chunk: a source whose work has already completed
// may commit it and return nil. Any other error from emit must be returned.
type StreamSource[I, O any] func(context.Context, I, func(StreamChunk[O]) error) error

// StreamRunnable provides Invoke and Stream from a single execution source. The final chunk is emitted only after both the source and
// the final validators succeed, so no successful terminal chunk appears after
// an error. Once the source has committed its final chunk and returned nil, a
// later cancellation does not discard the result; callers that must stop on
// cancellation check their own ctx.
type StreamRunnable[I, O any] struct {
	source          StreamSource[I, O]
	mode            StreamMode
	description     func() any
	finalValidators []func(context.Context, O) error
}

// NewStreamRunnable creates a StreamRunnable backed by source with the given StreamMode.
func NewStreamRunnable[I, O any](mode StreamMode, source StreamSource[I, O]) *StreamRunnable[I, O] {
	return &StreamRunnable[I, O]{source: source, mode: mode}
}

// StreamMode returns the streaming granularity declared by this runnable.
func (r *StreamRunnable[I, O]) StreamMode() StreamMode { return r.mode }

func (r *StreamRunnable[I, O]) run(ctx context.Context, input I, send func(StreamChunk[O]) error) (final StreamChunk[O], err error) {
	if err = ctx.Err(); err != nil {
		return final, err
	}
	if r.source == nil {
		return final, agentErrors.Newf(agentErrors.KindInvalidConfig, "流式执行源未配置")
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			err = panicToError(ctx, "stream_runnable", "run", recovered)
		}
		if err != nil {
			final = StreamChunk[O]{}
		}
	}()
	finished := false
	// 只记执行源违反约定的错误；取消造成的发送失败不记，执行源仍可提交已完成的结果。
	var emitErr error
	err = r.source(ctx, input, func(chunk StreamChunk[O]) error {
		switch {
		case emitErr != nil:
		case chunk.Error != nil:
			emitErr = chunk.Error
		case finished:
			emitErr = agentErrors.Newf(agentErrors.KindInternal, "最终块之后不能继续发送事件")
		case chunk.Done:
			final, finished = chunk, true
		default:
			if err := ctx.Err(); err != nil {
				return err
			}
			return send(chunk)
		}
		return emitErr
	})
	if err == nil && emitErr == nil && finished {
		for _, validate := range r.finalValidators {
			if validate == nil {
				return final, agentErrors.Newf(agentErrors.KindInvalidConfig, "最终验收器不能为空")
			}
			if err = validate(ctx, final.Data); err != nil {
				return final, err
			}
		}
		return final, nil
	}
	// 只有执行源报错时保留其具体类型，兼容现有调用方。
	for _, additional := range []error{emitErr, ctx.Err()} {
		if additional != nil && !errors.Is(err, additional) {
			if err == nil {
				err = additional
			} else {
				err = errors.Join(err, additional)
			}
		}
	}
	if err == nil {
		err = io.ErrUnexpectedEOF
	}
	return final, err
}

// Invoke executes the stream source to completion and returns the final output.
func (r *StreamRunnable[I, O]) Invoke(ctx context.Context, input I) (O, error) {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	final, err := r.run(ctx, input, func(StreamChunk[O]) error { return nil })
	return final.Data, err
}

// Stream starts the stream source asynchronously and emits incremental chunks until completion or error.
// The terminal chunk is delivered even after ctx ends; an unread intermediate
// chunk may be dropped to make room for it.
func (r *StreamRunnable[I, O]) Stream(ctx context.Context, input I) (<-chan StreamChunk[O], error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if r.source == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "流式执行源未配置")
	}
	output := make(chan StreamChunk[O], 1)
	go func() {
		defer close(output)
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		send := func(chunk StreamChunk[O]) error {
			select {
			case output <- chunk:
				return nil
			case <-ctx.Done():
				return ctx.Err()
			}
		}
		final, err := r.run(ctx, input, send)
		if err != nil {
			final = StreamChunk[O]{Done: true, Error: err}
		}
		select {
		case output <- final:
			return
		case <-ctx.Done():
		}
		// 调用方可能已不再读取：让出缓冲位给终止块。只有本 goroutine 写入，不会阻塞。
		select {
		case <-output:
		default:
		}
		output <- final
	}()
	return output, nil
}

// WithDescription attaches an optional read-only description factory without changing Runnable.
func (r *StreamRunnable[I, O]) WithDescription(describe func() any) *StreamRunnable[I, O] {
	copy := *r
	copy.description = describe
	return &copy
}

// Description returns a fresh metadata value, if supplied by the compiler.
func (r *StreamRunnable[I, O]) Description() any {
	if r.description == nil {
		return nil
	}
	return r.description()
}

// WithFinalValidator appends validators that run before a successful terminal
// result is published.
// Validation must be read-only and safe to call repeatedly; it does not roll
// back external effects that have already run.
func (r *StreamRunnable[I, O]) WithFinalValidator(validators ...func(context.Context, O) error) *StreamRunnable[I, O] {
	copy := *r
	copy.finalValidators = append(append([]func(context.Context, O) error(nil), r.finalValidators...), validators...)
	return &copy
}
