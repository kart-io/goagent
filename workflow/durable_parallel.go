package workflow

import (
	"context"
	"errors"
	"maps"
	"slices"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

// Inputs are frozen before dispatch. Outputs and Failures are committed
// independently in the parent run's snapshot while its lock remains held, so
// recovery within one attempt never reruns a settled branch. Failed marks an
// attempt that ended without meeting Completion; the next invocation starts a
// new attempt that keeps Outputs and reruns everything else. Only the
// coordinator saves.
type parallelCheckpoint struct {
	Inputs       map[string]json.RawMessage      `json:"inputs"`
	Outputs      map[string]json.RawMessage      `json:"outputs"`
	Failures     map[string]core.FailureArtifact `json:"failures,omitempty"`
	BranchTaints map[string][]string             `json:"branch_taints,omitempty"`
	Attempt      int                             `json:"attempt"`
	Failed       bool                            `json:"failed,omitempty"`
}

func (cp *parallelCheckpoint) clone() *parallelCheckpoint {
	next := *cp
	next.Outputs = maps.Clone(cp.Outputs)
	next.Failures = maps.Clone(cp.Failures)
	if len(cp.BranchTaints) > 0 {
		next.BranchTaints = make(map[string][]string, len(cp.BranchTaints))
		for k, v := range cp.BranchTaints {
			next.BranchTaints[k] = slices.Clone(v)
		}
	}
	return &next
}

func validateParallel[T any](cfg ParallelConfig[T], cp *parallelCheckpoint) error {
	if err := validateParallelStructure(cfg, cp); err != nil {
		return err
	}
	for name, data := range cp.Inputs {
		var input T
		if err := json.Unmarshal(data, &input); err != nil {
			return agentErrors.Wrapf(err, agentErrors.KindInvalidInput, "并行输入 %q 与业务类型不匹配", name)
		}
	}
	for name, data := range cp.Outputs {
		var output T
		if err := json.Unmarshal(data, &output); err != nil {
			return agentErrors.Wrapf(err, agentErrors.KindInvalidInput, "并行输出 %q 与业务类型不匹配", name)
		}
	}
	return nil
}

// validateParallelStructure 仅验证原始 JSON，不调用宿主业务反序列化。
func validateParallelStructure[T any](cfg ParallelConfig[T], cp *parallelCheckpoint) error {
	if len(cp.Inputs) != len(cfg.Branches) || cp.Outputs == nil || cp.Attempt < 1 {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "corrupt parallel checkpoint")
	}
	allowed := map[string]bool{}
	for _, branch := range cfg.Branches {
		allowed[branch.Name] = true
		if !json.Valid(cp.Inputs[branch.Name]) {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "invalid checkpoint input for branch %q", branch.Name)
		}
	}
	for name, data := range cp.Outputs {
		if !allowed[name] || !json.Valid(data) {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "invalid checkpoint output for branch %q", name)
		}
	}
	for name, failure := range cp.Failures {
		_, done := cp.Outputs[name]
		if !allowed[name] || done || failure.Branch != name || failure.Code == "" || failure.Attempt < 1 || failure.Attempt > cp.Attempt {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "invalid checkpoint failure for branch %q", name)
		}
	}
	for name := range cp.BranchTaints {
		if !allowed[name] {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "invalid checkpoint taint for branch %q", name)
		}
	}
	return nil
}

func runDurableParallel[T any](ctx context.Context, input T, cfg ParallelConfig[T], limit int, cp *parallelCheckpoint, save func(context.Context, *parallelCheckpoint) error, emitEvent func(*core.StreamEvent) error) (result T, err error) {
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
		if err = save(ctx, cp); err != nil {
			return result, err
		}
	}
	if err = validateParallel(cfg, cp); err != nil {
		return result, err
	}
	if cp.Failed {
		// 上一次尝试未达成完成条件：保留成功分支及其污点，失败与被取消的分支在新尝试中重跑。
		next := cp.clone()
		for name := range next.Failures {
			delete(next.BranchTaints, name)
		}
		if len(next.BranchTaints) == 0 {
			next.BranchTaints = nil
		}
		next.Failures, next.Failed = nil, false
		next.Attempt++
		if err = save(ctx, next); err != nil {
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
	baseTaint := execscope.InheritedTaint(ctx)
	emit := stickyEmit(emitEvent)
	inputs := cp.Inputs
	live := map[int]error{}
	var waits []error
	// 未汇合就返回（等待、失败、取消、落盘失败）时，已落定与等待分支的污点仍须交回外层；
	// 等待分支恢复时靠它还原，被取消的分支按约定忽略。
	var settledTaint []string
	merged := false
	defer func() {
		if merged {
			return
		}
		for _, bt := range cp.BranchTaints {
			settledTaint = execscope.MergeTaint(settledTaint, bt)
		}
		execscope.RecordTaint(ctx, execscope.MergeTaint(baseTaint, settledTaint)...)
	}()
	type durableBranchOut struct {
		data  json.RawMessage
		taint []string
	}
	run := func(workCtx context.Context, i int) (durableBranchOut, error) {
		b := cfg.Branches[i]
		// 每个分支持独立 recorder 与只读入站基线，运行期互不串染污点。
		bCtx, bRec := execscope.WithIsolatedTaintRecorder(execscope.WithInheritedTaint(workCtx, baseTaint))
		// Use a source runner for panic/cancellation handling, just like normal nodes.
		var runErr error
		// 分支成功后 ctx 才结束时，流式执行层会丢弃结果；在这里留下结果以便照常落盘。
		var returned json.RawMessage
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
			returned = data
			return done(core.StreamChunk[json.RawMessage]{Done: true, Data: data})
		})
		key := graphDigest([]string{DurableKey(ctx), "branch", b.Name})
		var zero T
		branchCtx, endBranch := observe.Start(durable.WithExecutionKey(bCtx, key), observe.Event{Type: "branch", Path: b.Name, OperationKey: key})
		out, e := runner.Invoke(branchCtx, zero)
		switch {
		case runErr != nil:
			// Invoke 在 context 已取消时会把取消错误并入，分类须看分支自己的错误。
			e = runErr
		case e != nil && returned != nil && (ctx.Err() != nil || (cfg.Completion.Mode == CompleteAll && workCtx.Err() != nil) || errors.Is(context.Cause(workCtx), errBranchUnreachable)):
			// 吸收调用方取消，以及兄弟失败使目标不可达触发的取消，避免已生效分支被丢弃并在重试时重复执行；
			// CompleteAny/CompleteQuorum 已够数引起的取消仍按中止处理，保持 Completion 约定。
			out, e = returned, nil
		}
		endBranch(e, false)
		return durableBranchOut{data: out, taint: bRec.Labels()}, e
	}
	started := func(i int) error {
		return emit(&core.StreamEvent{Type: "branch_start", Step: cfg.Branches[i].Name})
	}
	// 已落定的分支副作用已经生效：兄弟分支失败或调用方取消后也要记下结果，否则恢复时会重跑。
	finished := func(i int, out durableBranchOut, e error, kind branchKind) error {
		name := cfg.Branches[i].Name
		var r BranchResult[T]
		if kind != branchAborted {
			settledTaint = execscope.MergeTaint(settledTaint, out.taint)
		}
		next := cp.clone()
		recordBranchTaint := func() {
			if len(out.taint) == 0 {
				return
			}
			if next.BranchTaints == nil {
				next.BranchTaints = map[string][]string{}
			}
			next.BranchTaints[name] = slices.Clone(out.taint)
		}
		switch kind {
		case branchSucceeded:
			next.Outputs[name] = out.data
			recordBranchTaint()
		case branchFailed:
			r = failedResult[T](i, name, e, cp.Attempt)
			live[i] = r.Err
			if next.Failures == nil {
				next.Failures = map[string]core.FailureArtifact{}
			}
			next.Failures[name] = *r.Failure
			recordBranchTaint()
		case branchWaiting:
			// 等待不是失败：不计入成败，不落盘，等全部结束后汇总。
			waits = append(waits, branchError(name, e))
			return nil
		case branchAborted:
			return emit(endEvent(name, canceledResult[T](i, name, cp.Attempt)))
		}
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), constants.DurableCompletionSaveTimeout)
		err := save(saveCtx, next)
		cancel()
		if err != nil {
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
	taintSets := [][]string{baseTaint}
	for i, b := range cfg.Branches {
		if data, ok := cp.Outputs[b.Name]; ok {
			results[i] = BranchResult[T]{Index: i}
			if err = json.Unmarshal(data, &results[i].Value); err != nil {
				return result, err
			}
			if bt := cp.BranchTaints[b.Name]; len(bt) > 0 {
				taintSets = append(taintSets, bt)
			}
		} else if failure, ok := cp.Failures[b.Name]; ok {
			// Merge 一律看工件重建的错误，首次运行与恢复后一致。
			results[i] = BranchResult[T]{Index: i, Err: branchError(b.Name, failure.Err()), Failure: &failure}
			if bt := cp.BranchTaints[b.Name]; len(bt) > 0 {
				taintSets = append(taintSets, bt)
			}
		} else {
			results[i] = canceledResult[T](i, b.Name, cp.Attempt)
		}
	}
	collected := execscope.MergeTaint(taintSets...)
	switch {
	case t.succeeded():
		// Merge may repeat if it fails or its output checkpoint is lost. It must be pure.
		mergeCtx, mergeRec := execscope.WithIsolatedTaintRecorder(execscope.WithInheritedTaint(ctx, collected))
		out, err := cfg.Merge(mergeCtx, input, results)
		merged = true
		execscope.RecordTaint(ctx, execscope.MergeTaint(collected, mergeRec.Labels())...)
		return out, err
	case len(waits) > 0 && !t.unreachable():
		return result, errors.Join(waits...)
	}
	next := cp.clone()
	next.Failed = true
	if err = save(ctx, next); err != nil {
		return result, err
	}
	return result, failureError(results, live)
}
