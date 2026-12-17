package core

import "context"

// Runnable defines a unified executable interface with single-result
// (Invoke) and streaming (Stream) execution.
//
// Type parameters:
//   - I: the input type
//   - O: the output type
type Runnable[I, O any] interface {
	// Invoke executes a single input and returns the output.
	Invoke(ctx context.Context, input I) (O, error)

	// Stream executes in streaming mode and returns an output channel. The
	// caller is responsible for reading and handling results from the channel.
	Stream(ctx context.Context, input I) (<-chan StreamChunk[O], error)
}

// StreamChunk is a chunk of streaming output.
type StreamChunk[T any] struct {
	Data  T            // data
	Error error        // error, if any
	Done  bool         // whether the stream is finished
	Event *StreamEvent // optional incremental event; Data is the final result only when Done is set and Error is nil
}

// =============================================================================
// Panic Recovery for Plugin Isolation
// =============================================================================

// safeInvoke 捕获 fn 的 panic 并转换为 *agentErrors.PanicError（经 ctx 上的 PanicHook 观测），
// 这是隔离第三方插件 panic 的关键。
func safeInvoke[I, O any](fn func(context.Context, I) (O, error), ctx context.Context, input I) (output O, err error) {
	defer func() {
		if r := recover(); r != nil {
			var zero O
			output = zero
			err = panicToError(ctx, "runnable", "invoke", r)
		}
	}()

	return fn(ctx, input)
}

// RunnableFunc is a function-based Runnable.
//
// It wraps an ordinary function as a Runnable.
type RunnableFunc[I, O any] struct {
	fn func(context.Context, I) (O, error)
}

// NewRunnableFunc creates a function-based Runnable.
func NewRunnableFunc[I, O any](fn func(context.Context, I) (O, error)) *RunnableFunc[I, O] {
	return &RunnableFunc[I, O]{fn: fn}
}

// Invoke executes the function.
func (f *RunnableFunc[I, O]) Invoke(ctx context.Context, input I) (O, error) {
	// 执行函数（带 panic 保护 - 这是保护第三方插件的关键）
	return safeInvoke(f.fn, ctx, input)
}

// Stream executes in streaming mode (default implementation: wraps the result
// in a single chunk).
func (f *RunnableFunc[I, O]) Stream(ctx context.Context, input I) (<-chan StreamChunk[O], error) {
	outChan := make(chan StreamChunk[O], 1)

	go func() {
		defer close(outChan)

		output, err := f.Invoke(ctx, input)
		outChan <- StreamChunk[O]{
			Data:  output,
			Error: err,
			Done:  true,
		}
	}()

	return outChan, nil
}
