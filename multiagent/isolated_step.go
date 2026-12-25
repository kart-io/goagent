package multiagent

import (
	"context"
	"errors"
	"fmt"

	"github.com/kart-io/goagent/core"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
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
	policy.RoleScope = policy.RoleScope.Clone()
	run, mode := step.Run, core.StreamModeSteps
	if capability, ok := run.(core.StreamCapability); ok {
		mode = capability.StreamMode()
	}
	step.Run = core.NewStreamRunnable(mode, func(ctx context.Context, in T, emit func(core.StreamChunk[T]) error) (err error) {
		var delegated interfaces.AuthorityScope
		if scopeOf != nil {
			if delegated, err = scopeOf(in); err != nil {
				return fmt.Errorf("IsolatedStep 计算委托范围: %w", err)
			}
		}
		childCtx, cleanup, err := isolateMember(ctx, name, policy, delegated, appendChain)
		if err != nil {
			return err
		}
		defer func() { err = errors.Join(err, cleanup(ctx)) }()
		return forwardStream(childCtx, run, in, emit)
	})
	step.isolated = true
	return step, nil
}

// forwardStream 转发 run 的流，出错后取消节点并读到流关闭，保证调用方的清理在节点结束之后执行。
func forwardStream[T any](ctx context.Context, run core.Runnable[T, T], in T, emit func(core.StreamChunk[T]) error) error {
	runCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	chunks, err := run.Stream(runCtx, in)
	if err != nil {
		return err
	}
	if chunks == nil {
		return agentErrors.New(agentErrors.KindInternal, "节点返回了 nil 流")
	}
	var failure error
	for chunk := range chunks {
		if failure != nil {
			continue
		}
		if failure = chunk.Error; failure == nil {
			failure = emit(chunk)
		}
		if failure != nil {
			cancel()
		}
	}
	return failure
}
