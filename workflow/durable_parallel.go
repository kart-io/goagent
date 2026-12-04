package workflow

import (
	"context"
	"errors"
	"maps"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
)

// Inputs are frozen before dispatch. Outputs and Failures are committed
// independently in the parent run's snapshot while its lock remains held, so
// recovery within one attempt never reruns a settled branch. Failed marks an
// attempt that ended without meeting Completion; the next invocation starts a
// new attempt that keeps Outputs and reruns everything else. Only the
// coordinator saves.
type parallelCheckpoint struct {
	Inputs   map[string]json.RawMessage      `json:"inputs"`
	Outputs  map[string]json.RawMessage      `json:"outputs"`
	Failures map[string]core.FailureArtifact `json:"failures,omitempty"`
	Attempt  int                             `json:"attempt"`
	Failed   bool                            `json:"failed,omitempty"`
}

func (cp *parallelCheckpoint) clone() *parallelCheckpoint {
	next := *cp
	next.Outputs = maps.Clone(cp.Outputs)
	next.Failures = maps.Clone(cp.Failures)
	return &next
}

func validateParallel[T any](cfg ParallelConfig[T], cp *parallelCheckpoint) error {
	if err := validateParallelStructure(cfg, cp); err != nil {
		return err
	}
	for name, data := range cp.Inputs {
		var input T
		if err := json.Unmarshal(data, &input); err != nil {
			return agentErrors.Wrap(err, agentErrors.CodeStateValidation, "并行输入与业务类型不匹配").WithComponent("workflow").WithOperation("validate_parallel").WithContext("branch", name)
		}
	}
	for name, data := range cp.Outputs {
		var output T
		if err := json.Unmarshal(data, &output); err != nil {
			return agentErrors.Wrap(err, agentErrors.CodeStateValidation, "并行输出与业务类型不匹配").WithComponent("workflow").WithOperation("validate_parallel").WithContext("branch", name)
		}
	}
	return nil
}

// validateParallelStructure 仅验证原始 JSON，不调用宿主业务反序列化。
func validateParallelStructure[T any](cfg ParallelConfig[T], cp *parallelCheckpoint) error {
	if len(cp.Inputs) != len(cfg.Branches) || cp.Outputs == nil || cp.Attempt < 1 {
		return agentErrors.Newf(agentErrors.CodeStateValidation, "corrupt parallel checkpoint").WithComponent("workflow").WithOperation("validate_parallel")
	}
	allowed := map[string]bool{}
	for _, branch := range cfg.Branches {
		allowed[branch.Name] = true
		if !json.Valid(cp.Inputs[branch.Name]) {
			return agentErrors.Newf(agentErrors.CodeStateValidation, "invalid checkpoint input for branch %q", branch.Name).WithComponent("workflow").WithOperation("validate_parallel")
		}
	}
	for name, data := range cp.Outputs {
		if !allowed[name] || !json.Valid(data) {
			return agentErrors.Newf(agentErrors.CodeStateValidation, "invalid checkpoint output for branch %q", name).WithComponent("workflow").WithOperation("validate_parallel")
		}
	}
	for name, failure := range cp.Failures {
		_, done := cp.Outputs[name]
		if !allowed[name] || done || failure.Branch != name || failure.Code == "" || failure.Attempt < 1 || failure.Attempt > cp.Attempt {
			return agentErrors.Newf(agentErrors.CodeStateValidation, "invalid checkpoint failure for branch %q", name).WithComponent("workflow").WithOperation("validate_parallel")
		}
	}
	return nil
}

func runDurableParallel[T any](ctx context.Context, input T, cfg ParallelConfig[T], limit int, cp *parallelCheckpoint, save func(*parallelCheckpoint) error, emitEvent func(*core.StreamEvent) error) (result T, err error) {
	if cp == nil {
		cp = &parallelCheckpoint{Inputs: map[string]json.RawMessage{}, Outputs: map[string]json.RawMessage{}, Attempt: 1}
		// All cloning and serialization happens before any branch effect can start.
		for _, b := range cfg.Branches {
			if err = ctx.Err(); err != nil {
				return result, err
			}
			data, e := json.Marshal(cfg.Clone(input))
			if e != nil {
				return result, e
			}
			cp.Inputs[b.Name] = data
		}
		if err = save(cp); err != nil {
			return result, err
		}
	}
	if err = validateParallel(cfg, cp); err != nil {
		return result, err
	}
	if cp.Failed {
		// 上一次尝试未达成完成条件：保留成功分支，失败与被取消的分支在新尝试中重跑。
		next := cp.clone()
		next.Failures, next.Failed = nil, false
		next.Attempt++
		if err = save(next); err != nil {
			return result, err
		}
		cp = next
	}
	t := newTally(cfg.Completion, len(cfg.Branches))
	t.ok, t.failed = len(cp.Outputs), len(cp.Failures)
	pending := make([]int, 0, len(cfg.Branches))
	for i, b := range cfg.Branches {
		_, ok := cp.Outputs[b.Name]
		_, failed := cp.Failures[b.Name]
		if !ok && !failed {
			pending = append(pending, i)
		}
	}
	emit := stickyEmit(emitEvent)
	inputs := cp.Inputs
	live := map[int]error{}
	var waits []error
	run := func(workCtx context.Context, i int) (json.RawMessage, error) {
		b := cfg.Branches[i]
		// Use a source runner for panic/cancellation handling, just like normal nodes.
		var runErr error
		runner := core.NewStreamRunnable(core.StreamModeFinal, func(ctx context.Context, _ T, done func(core.StreamChunk[json.RawMessage]) error) error {
			var in T
			if runErr = json.Unmarshal(inputs[b.Name], &in); runErr != nil {
				return runErr
			}
			out, e := b.Run(ctx, in)
			if e != nil {
				runErr = e
				return e
			}
			data, e := json.Marshal(out)
			if e != nil {
				runErr = e
				return e
			}
			return done(core.StreamChunk[json.RawMessage]{Done: true, Data: data})
		})
		key := graphDigest([]string{DurableKey(ctx), "branch", b.Name})
		var zero T
		branchCtx, endBranch := observe.Start(durable.WithExecutionKey(workCtx, key), observe.Event{Type: "branch", Path: b.Name, OperationKey: key})
		out, e := runner.Invoke(branchCtx, zero)
		if runErr != nil {
			// Invoke 在 context 已取消时会把取消错误并入，分类须看分支自己的错误。
			e = runErr
		}
		endBranch(e, false)
		return out, e
	}
	started := func(i int) error {
		return emit(&core.StreamEvent{Type: "branch_start", Step: cfg.Branches[i].Name})
	}
	// Settled siblings are saved even after another branch fails. The parent
	// context, not the canceled work context, controls storage availability.
	finished := func(i int, data json.RawMessage, e error, kind branchKind) error {
		name := cfg.Branches[i].Name
		var r BranchResult[T]
		next := cp.clone()
		switch kind {
		case branchSucceeded:
			next.Outputs[name] = data
		case branchFailed:
			r = failedResult[T](i, name, e, cp.Attempt)
			live[i] = r.Err
			if next.Failures == nil {
				next.Failures = map[string]core.FailureArtifact{}
			}
			next.Failures[name] = *r.Failure
		case branchWaiting:
			// 等待不是失败：不计入成败，不落盘，等全部结束后汇总。
			waits = append(waits, branchError(name, e))
			return nil
		case branchAborted:
			return emit(endEvent(name, canceledResult[T](i, name, cp.Attempt)))
		}
		if err := save(next); err != nil {
			return err
		}
		cp = next
		return emit(endEvent(name, r))
	}
	if err = coordinate(ctx, limit, pending, t, run, started, finished); err != nil {
		return result, err
	}
	if err = ctx.Err(); err != nil {
		return result, err
	}
	results := make([]BranchResult[T], len(cfg.Branches))
	for i, b := range cfg.Branches {
		if data, ok := cp.Outputs[b.Name]; ok {
			results[i] = BranchResult[T]{Index: i}
			if err = json.Unmarshal(data, &results[i].Value); err != nil {
				return result, err
			}
		} else if failure, ok := cp.Failures[b.Name]; ok {
			e := live[i]
			if e == nil {
				e = branchError(b.Name, failure.Err())
			}
			results[i] = BranchResult[T]{Index: i, Err: e, Failure: &failure}
		} else {
			results[i] = canceledResult[T](i, b.Name, cp.Attempt)
		}
	}
	switch {
	case t.succeeded():
		// Merge may repeat if it fails or its output checkpoint is lost. It must be pure.
		return cfg.Merge(ctx, input, results)
	case len(waits) > 0 && !t.unreachable():
		return result, errors.Join(waits...)
	}
	next := cp.clone()
	next.Failed = true
	if err = save(next); err != nil {
		return result, err
	}
	return result, failureError(results)
}
