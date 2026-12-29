package multiagent

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/kart-io/goagent/core"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

// IsolatedStep wraps step so that each visit runs through IsolateMember: the
// authority is ParentScope ∩ policy.RoleScope ∩ scopeOf(state), step.Name is
// appended to the delegation chain of the caller's Principal if there is one,
// and grants and environment are released once the node's stream has closed. A cleanup error fails the node.
//
// scopeOf may be nil. It must be pure, because it runs again on recovery; an
// empty scope adds no restriction. A ParallelStep is rejected: wrap its branches
// instead. Isolation does not copy the graph state.
//
// A node paused by durable.Await also exits: the environment is released, and
// IsolateEnv runs again on resume. An environment that must survive the pause
// has to be keyed by workflow.DurableKey(ctx), which is stable within one visit.
func IsolatedStep[T any](step Step[T], policy IsolationPolicy, scopeOf func(T) (interfaces.AuthorityScope, error)) (Step[T], error) {
	if err := checkStep(step); err != nil {
		return Step[T]{}, err
	}
	if step.parallel != nil {
		return Step[T]{}, agentErrors.Newf(agentErrors.KindInvalidConfig, "IsolatedStep 不能包装 ParallelStep %q，请分别包装各分支", step.Name)
	}
	name := step.Name
	appendChain := !step.isolated
	declareSession := step.agent && appendChain
	policy.RoleScope = policy.RoleScope.Clone()
	run, mode := step.Run, core.StreamModeSteps
	if capability, ok := run.(core.StreamCapability); ok {
		mode = capability.StreamMode()
	}
	step.Run = &isolatedRunnable[T]{mode: mode, visit: func(ctx context.Context, in T, emit func(core.StreamChunk[T])) (final core.StreamChunk[T], err error) {
		var delegated interfaces.AuthorityScope
		if scopeOf != nil {
			if delegated, err = scopeOf(in); err != nil {
				return final, fmt.Errorf("IsolatedStep 计算委托范围: %w", err)
			}
		}
		if id := execscope.SessionID(ctx); declareSession && id != "" {
			// 默认仍沿用调用方会话；标为待定后，节点 Agent 自己声明的会话优先，不再报会话冲突。
			ctx = execscope.WithDelegatedSession(ctx, id)
		}
		childCtx, cleanup, err := isolateMember(ctx, name, policy, delegated, appendChain)
		if err != nil {
			return final, err
		}
		defer func() { err = errors.Join(err, cleanup(ctx)) }()
		return collectStream(childCtx, run, in, emit)
	}}
	step.isolated = true
	return step, nil
}

// isolatedRunnable 执行一次隔离访问，清理结束后才给出最终块。它不用 core.StreamRunnable：
// 后者在 ctx 结束后丢弃结果，而节点的副作用此时已经生效，丢弃会让持久图恢复时重跑节点。
type isolatedRunnable[T any] struct {
	mode  core.StreamMode
	visit func(context.Context, T, func(core.StreamChunk[T])) (core.StreamChunk[T], error)
}

func (r *isolatedRunnable[T]) StreamMode() core.StreamMode { return r.mode }

func (r *isolatedRunnable[T]) run(ctx context.Context, in T, emit func(core.StreamChunk[T])) (final core.StreamChunk[T], err error) {
	if err = ctx.Err(); err != nil {
		return final, err
	}
	_, err = core.CallSafely(ctx, "multiagent", "isolated_step", func() (err error) {
		final, err = r.visit(ctx, in, emit)
		return err
	})
	if err != nil {
		return core.StreamChunk[T]{}, err
	}
	return final, nil
}

func (r *isolatedRunnable[T]) Invoke(ctx context.Context, in T) (T, error) {
	final, err := r.run(ctx, in, func(core.StreamChunk[T]) {})
	return final.Data, err
}

func (r *isolatedRunnable[T]) Stream(ctx context.Context, in T) (<-chan core.StreamChunk[T], error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	output := make(chan core.StreamChunk[T], 1)
	go func() {
		defer close(output)
		final, err := r.run(ctx, in, func(chunk core.StreamChunk[T]) {
			select {
			case output <- chunk:
			case <-ctx.Done():
			}
		})
		if err != nil {
			final = core.StreamChunk[T]{Done: true, Error: err}
		}
		select {
		case output <- final:
			return
		case <-ctx.Done():
		}
		// 调用方可能已不再读取：让出缓冲位给最终块。只有本 goroutine 写入，不会阻塞。
		select {
		case <-output:
		default:
		}
		output <- final
	}()
	return output, nil
}

// collectStream 转发 run 的中间块并返回最终块。出错后取消节点并读到流关闭，保证调用方的清理在节点结束之后执行；
// 节点已给出唯一且无错误的最终块时，即使 ctx 已结束也照常返回。
func collectStream[T any](ctx context.Context, run core.Runnable[T, T], in T, emit func(core.StreamChunk[T])) (final core.StreamChunk[T], err error) {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	chunks, err := run.Stream(runCtx, in)
	if err != nil {
		return final, err
	}
	if chunks == nil {
		return final, agentErrors.New(agentErrors.KindInternal, "节点返回了 nil 流")
	}
	for chunk := range chunks {
		switch {
		case err != nil:
			continue
		case chunk.Error != nil:
			err = chunk.Error
		case final.Done:
			err = agentErrors.New(agentErrors.KindInternal, "最终块之后不能继续发送事件")
		case chunk.Done:
			final = chunk
		default:
			emit(chunk)
		}
		if err != nil {
			cancel()
		}
	}
	if err == nil && !final.Done {
		if err = ctx.Err(); err == nil {
			err = io.ErrUnexpectedEOF
		}
	}
	return final, err
}
