package workflow

import (
	"context"
	"errors"
	"slices"

	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

// Branch is one named function inside an explicit parallel fork/join.
type Branch[T any] struct {
	Name string
	Run  Node[T]
}

// ParallelConfig requires explicit input isolation and a deterministic join.
// Clone must deep copy all fields that branches may mutate; for immutable value
// states it can return its input. Completion decides overall success; its zero
// value requires every branch to succeed and cancels the rest on the first
// failure. Merge runs only when the node succeeds, and receives one result per
// branch in registration order, including failed and canceled ones, so a
// partial failure must be written into its output by Merge. A durable graph's
// plan digest covers branch names and any non-zero Completion, so changing
// Completion rejects old checkpoints. A host that accepts judging the saved
// branch results under the new policy declares a MigrationCompatible rule
// (pin FromPlan to the old digest); branches without a saved result then rerun,
// so their external effects must be idempotent.
type ParallelConfig[T any] struct {
	Branches   []Branch[T]
	Clone      func(T) T
	Merge      func(context.Context, T, []BranchResult[T]) (T, error)
	Completion Completion
}

// AddParallel registers one graph node whose branches run with bounded workers.
// Branches must honor cancellation; the node waits for all started workers
// before returning, including on failure.
func (g *Graph[T]) AddParallel(name string, config ParallelConfig[T]) error {
	if g == nil || g.nodes == nil {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "use workflow.NewGraph to initialize the builder")
	}
	if len(config.Branches) == 0 || config.Clone == nil || config.Merge == nil {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "parallel node %q requires branches, Clone and Merge", name)
	}
	if err := config.Completion.validate(len(config.Branches)); err != nil {
		return err
	}
	names := map[string]bool{}
	for _, branch := range config.Branches {
		if !validName(branch.Name) || names[branch.Name] || branch.Run == nil {
			return agentErrors.Newf(agentErrors.KindInvalidConfig, "invalid or duplicate parallel branch %q", branch.Name)
		}
		names[branch.Name] = true
	}
	config.Branches = slices.Clone(config.Branches)
	limit := g.config.MaxConcurrency
	err := g.addRunner(name, func(ctx context.Context, in T, emit func(core.StreamChunk[T]) error) (T, error) {
		return runParallel(ctx, in, config, limit, emit)
	})
	if err == nil {
		g.parallel[name] = config
	}
	return err
}

func runParallel[T any](ctx context.Context, in T, config ParallelConfig[T], limit int, emitChunk func(core.StreamChunk[T]) error) (result T, err error) {
	// Clone before starting any worker so cloning cannot race branch mutations.
	inputs := make([]T, len(config.Branches))
	for i := range inputs {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		inputs[i] = config.Clone(in)
	}
	baseTaint := execscope.InheritedTaint(ctx)
	emit := stickyEmit(func(e *core.StreamEvent) error { return emitChunk(core.StreamChunk[T]{Event: e}) })
	results := make([]BranchResult[T], len(inputs))
	branchTaints := make([][]string, len(inputs))
	ran := make([]bool, len(inputs))
	var waits []error
	// 未汇合就返回（等待、失败、取消）时，已落定与等待分支的污点仍须交回外层；被取消的分支按约定忽略。
	var settledTaint []string
	merged := false
	defer func() {
		if !merged {
			execscope.RecordTaint(ctx, execscope.MergeTaint(baseTaint, settledTaint)...)
		}
	}()
	type branchOutput struct {
		value T
		taint []string
	}
	run := func(ctx context.Context, index int) (branchOutput, error) {
		branch := config.Branches[index]
		// 每个分支从同一份只读基线出发、持独立 recorder，运行期互不串染污点。
		bCtx, bRec := execscope.WithIsolatedTaintRecorder(execscope.WithInheritedTaint(ctx, baseTaint))
		// StreamRunnable's synchronous Invoke protects the worker from user panics.
		var runErr error
		runner := core.NewStreamRunnable(core.StreamModeFinal, func(ctx context.Context, in T, done func(core.StreamChunk[T]) error) error {
			out, err := branch.Run(ctx, in)
			if err != nil {
				runErr = err
				return err
			}
			return done(core.StreamChunk[T]{Done: true, Data: out})
		})
		branchCtx, endBranch := observe.Start(bCtx, observe.Event{Type: "branch", Path: branch.Name})
		out, err := runner.Invoke(branchCtx, inputs[index])
		if runErr != nil {
			// Invoke 在 context 已取消时会把取消错误并入，分类须看分支自己的错误。
			err = runErr
		} else if err == nil {
			// 取消后才返回的分支按中止归类，不计入 Completion。
			err = ctx.Err()
		}
		endBranch(err, false)
		return branchOutput{value: out, taint: bRec.Labels()}, err
	}
	started := func(index int) error {
		return emit(&core.StreamEvent{Type: "branch_start", Step: config.Branches[index].Name})
	}
	finished := func(index int, out branchOutput, err error, kind branchKind) error {
		name := config.Branches[index].Name
		ran[index] = true
		if kind != branchAborted {
			settledTaint = execscope.MergeTaint(settledTaint, out.taint)
		}
		switch kind {
		case branchSucceeded:
			results[index] = BranchResult[T]{Index: index, Value: out.value}
			branchTaints[index] = out.taint
		case branchFailed:
			results[index] = failedResult[T](index, name, err, 1)
			branchTaints[index] = out.taint
		case branchWaiting:
			// 暂停不是结束，与持久路径一致，不发 branch_end。
			waits = append(waits, branchError(name, err))
			results[index] = canceledResult[T](index, name, 1)
			return nil
		case branchAborted:
			results[index] = canceledResult[T](index, name, 1)
		}
		return emit(endEvent(name, results[index]))
	}
	t := newTally(config.Completion, len(inputs))
	pending := make([]int, len(inputs))
	for i := range pending {
		pending[i] = i
	}
	if err := coordinate(ctx, limit, pending, t, run, started, finished); err != nil {
		return result, err
	}
	if err := ctx.Err(); err != nil {
		return result, err
	}
	for i, branch := range config.Branches {
		if !ran[i] {
			results[i] = canceledResult[T](i, branch.Name, 1)
		}
	}
	collected := execscope.MergeTaint(append([][]string{baseTaint}, branchTaints...)...)
	switch {
	case t.succeeded():
		mergeCtx, mergeRec := execscope.WithIsolatedTaintRecorder(execscope.WithInheritedTaint(ctx, collected))
		out, err := config.Merge(mergeCtx, in, results)
		merged = true
		execscope.RecordTaint(ctx, execscope.MergeTaint(collected, mergeRec.Labels())...)
		return out, err
	case len(waits) > 0 && !t.unreachable():
		return result, errors.Join(waits...)
	default:
		return result, failureError(results, nil)
	}
}
