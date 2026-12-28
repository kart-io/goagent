package workflow

import (
	"context"
	"fmt"

	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

// Adapt explicitly maps a Runnable's input and final output to graph state.
// Intermediate events pass through; intermediate typed data is not implicitly
// converted. Output mapping runs only after a valid, completed node stream.
// The node input is marked session.InputOriginUpstream; wrap the runnable in
// InheritInputOrigin when the input is the graph caller's own.
func Adapt[S, I, O any](runnable core.Runnable[I, O], input func(S) (I, error), output func(S, O) (S, error)) (*core.StreamRunnable[S, S], error) {
	return adapt(runnable, input, output, nil)
}

// AdaptStream maps intermediate chunks explicitly, including typed Data. These
// are previews only: graph routing and durable state use the validated final
// output. The mapper must not mutate input state or return Done; it may map or
// preserve Event metadata. Replayed nodes may emit previews again.
func AdaptStream[S, I, O any](runnable core.Runnable[I, O], input func(S) (I, error), output func(S, O) (S, error), intermediate func(S, core.StreamChunk[O]) (core.StreamChunk[S], error)) (*core.StreamRunnable[S, S], error) {
	if intermediate == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "workflow AdaptStream requires an intermediate mapping")
	}
	return adapt(runnable, input, output, intermediate)
}

// InheritInputOrigin declares that a node's input mapping forwards the graph
// caller's own input unchanged, so Adapt and AdaptStream keep the origin bound
// to the caller's context instead of marking the input as upstream output. Use
// it for entry nodes that receive the end user's words. A graph that itself
// runs on upstream output still reports upstream; this includes a graph run
// inside a non-first step of another graph, unless that step binds an origin
// with session.WithInputOrigin before running it.
//
// The framework cannot check the declaration: do not use it on a node whose
// input includes other nodes' output, including one re-entered by a loop. A
// host resuming a durable graph must bind the same origin again. The wrapper
// must be passed directly to Adapt or AdaptStream; elsewhere it does not change
// the origin. Wrapping twice is the same as wrapping once.
func InheritInputOrigin[I, O any](runnable core.Runnable[I, O]) core.Runnable[I, O] {
	if wrapped, ok := runnable.(inheritOrigin[I, O]); ok {
		return wrapped
	}
	return inheritOrigin[I, O]{runnable}
}

type inheritOrigin[I, O any] struct{ core.Runnable[I, O] }

func adapt[S, I, O any](runnable core.Runnable[I, O], input func(S) (I, error), output func(S, O) (S, error), intermediate func(S, core.StreamChunk[O]) (core.StreamChunk[S], error)) (*core.StreamRunnable[S, S], error) {
	wrapped, inherit := runnable.(inheritOrigin[I, O])
	if inherit {
		runnable = wrapped.Runnable
	}
	if isNil(runnable) || input == nil || output == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "workflow Adapt requires a runnable and both state mappings")
	}
	mode := core.StreamModeSteps
	if capability, ok := runnable.(core.StreamCapability); ok {
		mode = capability.StreamMode()
	}
	return core.NewStreamRunnable(mode, func(ctx context.Context, state S, emit func(core.StreamChunk[S]) error) error {
		in, err := input(state)
		if err != nil {
			return fmt.Errorf("workflow input mapping: %w", err)
		}
		nodeCtx := session.WithInputOrigin(ctx, session.InputOriginUpstream)
		if inherit {
			nodeCtx = execscope.WithInheritedInputOrigin(ctx)
		}
		final, err := consumeNode(nodeCtx, runnable, in, func(chunk core.StreamChunk[O]) error {
			if intermediate != nil {
				mapped, err := intermediate(state, chunk)
				if err != nil {
					return fmt.Errorf("workflow intermediate mapping: %w", err)
				}
				if mapped.Done {
					return agentErrors.Newf(agentErrors.KindInternal, "workflow intermediate mapping cannot finalize a node")
				}
				return emit(mapped)
			}
			if chunk.Event == nil {
				return nil
			}
			return emit(core.StreamChunk[S]{Event: chunk.Event})
		})
		if err != nil {
			return err
		}
		result, err := output(state, final)
		if err != nil {
			return fmt.Errorf("workflow output mapping: %w", err)
		}
		return emit(core.StreamChunk[S]{Done: true, Data: result})
	}), nil
}
