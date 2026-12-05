package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"strings"
	"sync"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

const planFormat = "goagent-plan-v1"

// StepOutput is what a StepExecutor reports for a successful step. Output is
// passed to the acceptance probe and kept in PlanResult; ArtifactRefs are
// appended to the step's ArtifactRefs.
type StepOutput struct {
	Output       json.RawMessage `json:"output,omitempty"`
	ArtifactRefs []string        `json:"artifact_refs,omitempty"`
}

// StepExecutor runs one plan step. step.Attempt is the attempt being run,
// counting from 1. ctx carries the step's durable execution key, so effects
// journaled inside replay when the step is resumed.
type StepExecutor interface {
	ExecuteStep(ctx context.Context, step state.PlanStep) (StepOutput, error)
}

// StepExecutorFunc adapts a function to StepExecutor.
type StepExecutorFunc func(ctx context.Context, step state.PlanStep) (StepOutput, error)

// ExecuteStep calls f.
func (f StepExecutorFunc) ExecuteStep(ctx context.Context, step state.PlanStep) (StepOutput, error) {
	return f(ctx, step)
}

// StepFailure describes a failed step handed to a Replanner. Scope lists, in
// plan order, the IDs the replacement will replace: the failed step and all
// of its descendants.
type StepFailure struct {
	Step    state.PlanStep       `json:"step"`
	Failure core.FailureArtifact `json:"failure"`
	Scope   []string             `json:"scope"`
}

// Replanner proposes the steps that replace failure.Scope; steps is the whole
// current plan. The result goes through state.PlanWorkspace.Replan, so it
// cannot change steps outside the scope.
type Replanner func(ctx context.Context, failure StepFailure, steps []state.PlanStep) ([]state.PlanStep, error)

// PlanConfig configures a PlanExecutor.
type PlanConfig struct {
	// Executor runs each step. Required.
	Executor StepExecutor
	// Replanner is called for a failed step while fewer than MaxReplans
	// replans have been made. Required when MaxReplans > 0.
	Replanner Replanner
	// Probe, when set, verifies every successful step: Passed completes it,
	// Failed and Inconclusive move it to needs_review. Without a probe a
	// successful step is completed.
	Probe interfaces.ExternalAcceptanceProbe
	// MaxReplans bounds the replans of one plan run; 0 disables replanning.
	// It is part of the durable intent.
	MaxReplans int
	// MaxConcurrency bounds the ready steps run at once; 0 means 1.
	MaxConcurrency int
	// Policy is the durable policy of every step and replan operation. Agent
	// steps that journal inner effects should declare Resumable. A step or
	// replan interrupted while running (cancellation, timeout or crash) may
	// already have taken effect, so durable reruns it only with
	// RetryInterrupted and MaxAttempts above its attempts, or after Reconcile
	// confirms the effect is absent; under the zero Policy the next Run
	// returns the ErrOperationAttention error again.
	Policy durable.OperationPolicy
	// State, when set, is the unified state the steps' tools write, such as
	// the one bound to the agent the Executor runs. A run that completes
	// every step stops with PlanWritebackIncomplete while a cell in
	// State.Anchor().RequiredWrites was not written through the tool
	// Dispatcher's writeback gate: the cell is missing, or its
	// Provenance.ReceiptRef does not name an immutable receipt cell in
	// state.WritebackScope whose Target is that cell and whose CallID matches
	// the cell's. Without State the
	// check is skipped.
	State *state.UnifiedState
}

// PlanResult is the state of a plan when Run returns.
type PlanResult struct {
	Steps []state.PlanStep
	// Outputs holds the output of every completed step and of every step
	// awaiting review, so the reviewer can inspect it. A review that does not
	// complete the step drops its output.
	Outputs map[string]StepOutput
	Replans int
}

// PlanStopReason tells why a plan run stopped before every step completed.
type PlanStopReason string

const (
	// PlanNeedsReview means steps wait in needs_review for Review.
	PlanNeedsReview PlanStopReason = "needs_review"
	// PlanStepFailed means a failed step could not be replanned: replanning
	// is disabled or used up, or the step is downstream of a needs_review step.
	PlanStepFailed PlanStopReason = "step_failed"
	// PlanReplanFailed means the Replanner failed or proposed an invalid plan.
	PlanReplanFailed PlanStopReason = "replan_failed"
	// PlanBudget means a step or the Replanner hit a budget stop; Err matches
	// the budget sentinel.
	PlanBudget PlanStopReason = "budget"
	// PlanWritebackIncomplete means every step completed, but a cell in
	// PlanConfig.State's GoalAnchor.RequiredWrites was not written through
	// the writeback gate. StepID is empty.
	PlanWritebackIncomplete PlanStopReason = "writeback_incomplete"
)

// PlanStoppedError reports a plan run that stopped before every step
// completed. StepID names the step that stopped it and Err, when set, the
// cause; the plan state is in the PlanResult returned with it.
type PlanStoppedError struct {
	Reason PlanStopReason
	StepID string
	Err    error
}

func (e *PlanStoppedError) Error() string {
	if e.StepID == "" {
		if e.Err == nil {
			return fmt.Sprintf("计划停止（%s）", e.Reason)
		}
		return fmt.Sprintf("计划停止（%s）：%v", e.Reason, e.Err)
	}
	if e.Err == nil {
		return fmt.Sprintf("计划在步骤 %q 处停止（%s）", e.StepID, e.Reason)
	}
	return fmt.Sprintf("计划在步骤 %q 处停止（%s）：%v", e.StepID, e.Reason, e.Err)
}

func (e *PlanStoppedError) Unwrap() error { return e.Err }

// PlanExecutor runs a plan DAG: each round it runs the ready steps, records
// their outcomes, and hands failed steps to the Replanner. Steps run with the
// isolate policy: one step's failure does not cancel the others.
//
// When ctx carries a durable journal (durable.WithJournal plus an execution
// key), every step runs as durable operation plan/step/<generation>/<id>/<attempt>
// and every replan as plan/replan/<n>/<try>, and the plan state is checkpointed
// after each round, so a resumed run returns completed steps without running
// them again. The checkpoint is locked for the whole Run.
//
// A PlanExecutor is safe for concurrent use; Run and Review are serialized.
type PlanExecutor struct {
	cfg     PlanConfig
	initial []state.PlanStep
	planID  string
	mu      sync.Mutex
	memory  *planState
}

// planState 是计划的全部可恢复状态，也是检查点内容。
type planState struct {
	MaxReplans int                             `json:"max_replans"`
	Plan       string                          `json:"plan"`
	Replans    int                             `json:"replans"`
	Workspace  *state.PlanWorkspace            `json:"workspace"`
	Outputs    map[string]StepOutput           `json:"outputs,omitempty"`
	Failures   map[string]core.FailureArtifact `json:"failures,omitempty"`
	// Born 记录步骤进入计划时的重规划序号，用于 durable 键：重规划可复用被替换步骤的 ID。
	Born map[string]int `json:"born,omitempty"`
	// ReplanTry 是本次重规划因预算停止的次数，进入 durable 键：解冻后换新键重新调用 Replanner。
	ReplanTry int `json:"replan_try,omitempty"`
}

func planConfigError(format string, args ...any) error {
	return agentErrors.Newf(agentErrors.CodeInvalidConfig, format, args...).WithComponent("workflow").WithOperation("plan")
}

// NewPlanExecutor validates cfg and the initial plan. Initial steps may not be
// running, awaiting_approval or failed, and with cfg.State set every
// RequiredWrites entry needs a non-empty Scope and Key.
func NewPlanExecutor(cfg PlanConfig, steps []state.PlanStep) (*PlanExecutor, error) {
	switch {
	case cfg.Executor == nil:
		return nil, planConfigError("计划执行器需要 Executor")
	case cfg.MaxReplans < 0 || cfg.MaxConcurrency < 0:
		return nil, planConfigError("MaxReplans 与 MaxConcurrency 不能为负")
	case cfg.MaxReplans > 0 && cfg.Replanner == nil:
		return nil, planConfigError("MaxReplans > 0 需要 Replanner")
	}
	if cfg.State != nil {
		// 空坐标永远等不到回执，在构造时报错，不拖到计划跑完才以 writeback_incomplete 暴露。
		for _, ref := range cfg.State.Anchor().RequiredWrites {
			if strings.TrimSpace(ref.Scope) == "" || strings.TrimSpace(ref.Key) == "" {
				return nil, planConfigError("RequiredWrites 含空的 Scope 或 Key：%q", ref.String())
			}
		}
	}
	if cfg.MaxConcurrency == 0 {
		cfg.MaxConcurrency = 1
	}
	ws := state.NewPlanWorkspace()
	if err := ws.SetSteps(steps); err != nil {
		return nil, err
	}
	initial := ws.Steps()
	for _, s := range initial {
		if s.Status == state.StepRunning || s.Status == state.StepAwaitingApproval || s.Status == state.StepFailed {
			return nil, planConfigError("初始计划步骤 %q 不能处于 %s", s.ID, s.Status)
		}
	}
	data, err := json.Marshal(initial)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(data)
	return &PlanExecutor{cfg: cfg, initial: initial, planID: hex.EncodeToString(sum[:])}, nil
}

func (e *PlanExecutor) fresh() *planState {
	ws := state.NewPlanWorkspace()
	_ = ws.SetSteps(e.initial) // 构造时已校验
	ws.SyncBlocked()
	return &planState{MaxReplans: e.cfg.MaxReplans, Plan: e.planID, Workspace: ws,
		Outputs: map[string]StepOutput{}, Failures: map[string]core.FailureArtifact{}, Born: map[string]int{}}
}

// Run runs the plan until every step completes or no step is ready. It
// returns the plan state, and a *PlanStoppedError when steps remain
// unfinished. An interruption (a durable wait, an operation needing host
// attention, cancellation or timeout of ctx, or an acceptance probe error) is
// returned as is and leaves the interrupted steps unchanged. With a durable
// journal a step or replan that is itself canceled or times out is also an
// interruption, and whether the next Run reruns it follows Policy (see
// PlanConfig.Policy); without one it counts as failed. If ctx is already done, Run returns a nil result and
// ctx.Err().
func (e *PlanExecutor) Run(ctx context.Context) (*PlanResult, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	var result *PlanResult
	err := e.transaction(ctx, func(st *planState) error {
		err := e.run(ctx, st, func() error { return e.save(ctx, st) })
		result = st.result()
		return err
	})
	return result, err
}

// Review records a review of needs_review step stepID (see
// state.PlanWorkspace.Review) and unblocks its downstream steps; the next Run
// continues from there. rec.Next must be completed, pending, ready or failed;
// a failed step is then replanned like any other failure.
func (e *PlanExecutor) Review(ctx context.Context, stepID string, rec state.ReviewRecord) error {
	switch rec.Next {
	case state.StepCompleted, state.StepPending, state.StepReady, state.StepFailed:
	default:
		return agentErrors.Newf(agentErrors.CodeStateValidation, "计划复核只能把步骤改为 completed、pending、ready 或 failed").WithComponent("workflow").WithOperation("plan_review")
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.transaction(ctx, func(st *planState) error {
		step, ok := st.step(stepID)
		if err := st.Workspace.Review(stepID, rec); err != nil {
			return err
		}
		if rec.Next != state.StepCompleted {
			delete(st.Outputs, stepID)
		}
		if ok && rec.Next == state.StepFailed {
			st.Failures[stepID] = core.FailureArtifact{Branch: stepID, Code: string(agentErrors.CodeInvalidOutput), Message: "复核未通过：" + rec.Conclusion, Attempt: step.Attempt}
		}
		st.Workspace.SyncBlocked()
		return e.save(ctx, st)
	})
}

// transaction 取出计划状态交给 fn：有 durable 日志时在检查点锁内加载与保存，否则用内存状态。
func (e *PlanExecutor) transaction(ctx context.Context, fn func(*planState) error) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	if !durable.HasJournal(ctx) {
		if e.memory == nil {
			e.memory = e.fresh()
		}
		return fn(e.memory)
	}
	store, id := durable.JournalStore(ctx), planStorageID(ctx)
	unlock, err := store.Lock(ctx, id)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	st := e.fresh()
	s, err := store.Load(ctx, id)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return err
	case s == nil || s.RunID != id || s.Version != planFormat || json.Unmarshal(s.Data, st) != nil || st.Workspace == nil:
		return agentErrors.Newf(agentErrors.CodeStateValidation, "无效的计划检查点").WithComponent("workflow").WithOperation("plan")
	case st.MaxReplans != e.cfg.MaxReplans || st.Plan != e.planID:
		return agentErrors.Wrap(agentErrors.ErrOperationIntentChanged, agentErrors.CodeConflict, "计划或 MaxReplans 与检查点不一致").WithComponent("workflow").WithOperation("plan")
	}
	st.fill()
	return fn(st)
}

func planStorageID(ctx context.Context) string {
	return "goagent/plan/" + durable.ChildKey(durable.ExecutionKey(ctx), "plan")
}

// save 写入检查点；没有 durable 日志时状态已在内存里。
func (e *PlanExecutor) save(ctx context.Context, st *planState) error {
	if !durable.HasJournal(ctx) {
		return nil
	}
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	id := planStorageID(ctx)
	// 步骤效果已经生效，取消后仍要记下，避免恢复时重跑。
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), constants.DurableCompletionSaveTimeout)
	defer cancel()
	return durable.JournalStore(ctx).Save(saveCtx, id, &durable.Snapshot{RunID: id, Version: planFormat, Data: data})
}

func (st *planState) fill() {
	if st.Outputs == nil {
		st.Outputs = map[string]StepOutput{}
	}
	if st.Failures == nil {
		st.Failures = map[string]core.FailureArtifact{}
	}
	if st.Born == nil {
		st.Born = map[string]int{}
	}
}

func (st *planState) step(id string) (state.PlanStep, bool) {
	for _, s := range st.Workspace.Steps() {
		if s.ID == id {
			return s, true
		}
	}
	return state.PlanStep{}, false
}

func (st *planState) result() *PlanResult {
	out := make(map[string]StepOutput, len(st.Outputs))
	for id, o := range st.Outputs {
		o.Output = append(json.RawMessage(nil), o.Output...)
		o.ArtifactRefs = append([]string(nil), o.ArtifactRefs...)
		out[id] = o
	}
	return &PlanResult{Steps: st.Workspace.Steps(), Outputs: out, Replans: st.Replans}
}

// stepOutcome 是一个步骤本轮的结果，回到调度协程后按批次顺序写入台账。
type stepOutcome struct {
	output    StepOutput
	err       error
	interrupt bool
	status    state.StepStatus
	reason    string
	receipt   string
}

func (e *PlanExecutor) run(ctx context.Context, st *planState, save func() error) error {
	for {
		if err := e.replan(ctx, st, save); err != nil {
			return err
		}
		st.Workspace.SyncBlocked()
		ready := st.Workspace.ReadySteps()
		if len(ready) == 0 {
			if err := stopReason(st); err != nil {
				return err
			}
			return e.checkRequiredWrites()
		}
		outcomes := make([]stepOutcome, len(ready))
		pending := make([]int, len(ready))
		for i := range pending {
			pending[i] = i
		}
		t := newTally(Completion{Mode: CompleteAll, OnBranchError: BranchIsolate}, len(ready))
		if err := coordinate(ctx, e.cfg.MaxConcurrency, pending, t,
			func(workCtx context.Context, i int) (stepOutcome, error) {
				o := e.execute(workCtx, st, ready[i])
				return o, nil
			},
			func(int) error { return nil },
			func(i int, o stepOutcome, _ error, _ branchKind) error { outcomes[i] = o; return nil },
		); err != nil {
			return err
		}
		var interrupts []error
		var budget *PlanStoppedError
		for i, s := range ready {
			o := outcomes[i]
			if o.interrupt || (o.status == "" && o.err == nil) {
				// 未派发（调用方已取消）或被中断的步骤保持原状，下次 Run 用同一键续跑。
				if o.err == nil {
					o.err = ctx.Err()
				}
				interrupts = append(interrupts, o.err)
				continue
			}
			if err := st.apply(s, o); err != nil {
				return err
			}
			if budget == nil && o.status == state.StepFailed && agentErrors.IsBudgetStop(o.err) {
				budget = &PlanStoppedError{Reason: PlanBudget, StepID: s.ID, Err: o.err}
			}
		}
		if err := save(); err != nil {
			return err
		}
		if len(interrupts) > 0 {
			return errors.Join(interrupts...)
		}
		if budget != nil {
			return budget
		}
	}
}

// apply 把一个步骤的结果写入台账与输出表。
func (st *planState) apply(s state.PlanStep, o stepOutcome) error {
	ws := st.Workspace
	if err := ws.MarkStatus(s.ID, state.StepRunning, nil, ""); err != nil {
		return err
	}
	var refs []string
	msg := ""
	switch o.status {
	case state.StepCompleted:
		refs = append(append(refs, o.output.ArtifactRefs...), receiptRefs(o.receipt)...)
		st.Outputs[s.ID] = o.output
		delete(st.Failures, s.ID)
	case state.StepNeedsReview:
		refs = append(append(refs, o.output.ArtifactRefs...), receiptRefs(o.receipt)...)
		st.Outputs[s.ID] = o.output
		msg = o.reason
	case state.StepFailed:
		failure := core.NewFailureArtifact(s.ID, o.err, s.Attempt+1)
		st.Failures[s.ID] = failure
		msg = failure.Message
	}
	return ws.MarkStatus(s.ID, o.status, refs, msg)
}

func receiptRefs(ref string) []string {
	if ref == "" {
		return nil
	}
	return []string{ref}
}

// execute 以 durable 操作运行一个步骤，再交给验收探针判定。
func (e *PlanExecutor) execute(ctx context.Context, st *planState, step state.PlanStep) (out stepOutcome) {
	defer func() {
		if r := recover(); r != nil {
			out = stepOutcome{status: state.StepFailed, err: agentErrors.NewPanicError("plan step "+step.ID, r)}
		}
	}()
	step.Attempt++
	opID := fmt.Sprintf("plan/step/%d/%s/%d", st.Born[step.ID], step.ID, step.Attempt)
	input, err := json.Marshal(step)
	if err != nil {
		return stepOutcome{status: state.StepFailed, err: err}
	}
	record, err := durable.Do(ctx, opID, input, e.cfg.Policy, func(opCtx context.Context) (json.RawMessage, error) {
		o, err := e.cfg.Executor.ExecuteStep(opCtx, step.Clone())
		if err != nil {
			return nil, err
		}
		return json.Marshal(o)
	})
	if err != nil {
		if interrupted(ctx, err, opID) {
			return stepOutcome{interrupt: true, err: err}
		}
		return stepOutcome{status: state.StepFailed, err: err}
	}
	var o StepOutput
	if err = json.Unmarshal(record.Value, &o); err != nil {
		return stepOutcome{status: state.StepFailed, err: err}
	}
	if e.cfg.Probe == nil {
		return stepOutcome{output: o, status: state.StepCompleted}
	}
	principal, _ := interfaces.PrincipalFrom(ctx)
	var output any
	if len(o.Output) > 0 {
		output = o.Output
	}
	res, err := e.cfg.Probe.Probe(ctx, interfaces.AcceptanceRequest{
		Principal:   principal,
		RunID:       observe.RunIDFromContext(ctx),
		OutcomeKey:  opID,
		Output:      output,
		ReceiptRefs: append([]string(nil), o.ArtifactRefs...),
		Metadata:    map[string]any{"verification": step.Verification, "expected_outputs": append([]string(nil), step.ExpectedOutputs...)},
	})
	switch {
	case err != nil:
		// 探针只读外部状态：出错时步骤保持原状，下次 Run 回放步骤结果后重新验收。
		return stepOutcome{interrupt: true, err: err}
	case res.Status == interfaces.AcceptancePassed:
		return stepOutcome{output: o, status: state.StepCompleted, receipt: res.ReceiptRef}
	case res.Status == interfaces.AcceptanceFailed:
		return stepOutcome{output: o, status: state.StepNeedsReview, reason: "验收未通过：" + res.Reason, receipt: res.ReceiptRef}
	case res.Status == interfaces.AcceptanceInconclusive:
		return stepOutcome{output: o, status: state.StepNeedsReview, reason: "验收无结论：" + res.Reason, receipt: res.ReceiptRef}
	default:
		return stepOutcome{interrupt: true, err: agentErrors.Newf(agentErrors.CodeInvalidOutput, "验收探针返回未知状态 %q", res.Status).WithComponent("workflow").WithOperation("plan_probe")}
	}
}

// interrupted 报告 err 是否只是中断：等待、取消、超时，或需要宿主处理但不是 opID 自身记下的执行失败。
// 有日志时步骤自身取消或超时也算中断，与 durable 回放该记录时的结论一致；无日志时副作用无从核对，记为失败交给 Replan。
// 中断的步骤保持原状，下次 Run 以同一键重新进入。
func interrupted(ctx context.Context, err error, opID string) bool {
	if durable.Waits(err) != nil || ctx.Err() != nil {
		return true
	}
	if durable.HasJournal(ctx) && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
		return true
	}
	var opErr *durable.OperationError
	if errors.As(err, &opErr) && opErr.ID == opID && opErr.Kind == "execution" {
		return false
	}
	return errors.Is(err, agentErrors.ErrOperationAttention)
}

// replan 依次为可重规划的失败步骤请求新计划。
func (e *PlanExecutor) replan(ctx context.Context, st *planState, save func() error) error {
	for _, s := range st.Workspace.Steps() {
		if s.Status != state.StepFailed || st.Replans >= e.cfg.MaxReplans {
			continue
		}
		scope, err := st.Workspace.ReplanScope(s.ID)
		if agentErrors.IsCode(err, agentErrors.CodeConflict) {
			continue // 处于 needs_review 下游，等复核
		}
		if err != nil {
			return err
		}
		failure := StepFailure{Step: s, Failure: st.failure(s), Scope: scope}
		steps := st.Workspace.Steps()
		opID := fmt.Sprintf("plan/replan/%d/%d", st.Replans, st.ReplanTry)
		// 只将失败信息与计划拓扑结构纳入持久意图，避免其他步骤的独立 Review
		// 改变无关步骤的状态/复核记录后导致挂起或中断的 replan 无法恢复。
		type stepStructure struct {
			ID        string   `json:"id"`
			DependsOn []string `json:"depends_on,omitempty"`
		}
		structure := make([]stepStructure, len(steps))
		for i, step := range steps {
			structure[i] = stepStructure{ID: step.ID, DependsOn: step.DependsOn}
		}
		input, err := json.Marshal(map[string]any{"failure": failure, "structure": structure})
		if err != nil {
			return err
		}
		record, err := durable.Do(ctx, opID, input, e.cfg.Policy, func(opCtx context.Context) (out json.RawMessage, err error) {
			defer func() {
				if r := recover(); r != nil {
					err = agentErrors.NewPanicError("replanner", r)
				}
			}()
			next, err := e.cfg.Replanner(opCtx, failure, steps)
			if err != nil {
				return nil, err
			}
			if err = st.Workspace.Clone().Replan(s.ID, next); err != nil {
				return nil, err
			}
			return json.Marshal(next)
		})
		var next []state.PlanStep
		if err == nil {
			err = json.Unmarshal(record.Value, &next)
		}
		if err == nil {
			err = st.Workspace.Replan(s.ID, next)
		}
		switch {
		case err == nil:
		case agentErrors.IsBudgetStop(err):
			// 失败记录回放时已丢失预算分类，换键后解冻再跑才会重新调用 Replanner。
			st.ReplanTry++
			if e := save(); e != nil {
				err = errors.Join(err, e)
			}
			return &PlanStoppedError{Reason: PlanBudget, StepID: s.ID, Err: err}
		case interrupted(ctx, err, opID):
			return err
		default:
			return &PlanStoppedError{Reason: PlanReplanFailed, StepID: s.ID, Err: err}
		}
		st.Replans, st.ReplanTry = st.Replans+1, 0
		for _, id := range scope {
			delete(st.Failures, id)
			delete(st.Born, id)
		}
		for _, n := range next {
			st.Born[n.ID] = st.Replans
		}
		if err = save(); err != nil {
			return err
		}
	}
	return nil
}

// stopReason 在没有就绪步骤时给出结论：全部完成返回 nil，否则先报失败步骤，再报待复核步骤。
func stopReason(st *planState) error {
	var review string
	for _, s := range st.Workspace.Steps() {
		switch s.Status {
		case state.StepFailed:
			return &PlanStoppedError{Reason: PlanStepFailed, StepID: s.ID, Err: st.failure(s).Err()}
		case state.StepNeedsReview:
			if review == "" {
				review = s.ID
			}
		}
	}
	if review != "" {
		return &PlanStoppedError{Reason: PlanNeedsReview, StepID: review}
	}
	for _, s := range st.Workspace.Steps() {
		if s.Status != state.StepCompleted {
			return agentErrors.Newf(agentErrors.CodeInternal, "计划步骤 %q 处于 %s，无法继续", s.ID, s.Status).WithComponent("workflow").WithOperation("plan")
		}
	}
	return nil
}

// checkRequiredWrites 在全部步骤完成后确认目标要求的写入都经写回门禁落地。
func (e *PlanExecutor) checkRequiredWrites() error {
	if e.cfg.State == nil || e.cfg.State.Mechanical == nil {
		return nil
	}
	var missing []string
	for _, ref := range e.cfg.State.Anchor().RequiredWrites {
		if !gateWritten(e.cfg.State.Mechanical, ref) {
			missing = append(missing, ref.String())
		}
	}
	if len(missing) == 0 {
		return nil
	}
	return &PlanStoppedError{Reason: PlanWritebackIncomplete, Err: agentErrors.Newf(agentErrors.CodeStateValidation, "必需写入 %s 未经写回门禁完成", strings.Join(missing, "、")).
		WithComponent("workflow").
		WithOperation("plan")}
}

// gateWritten 要求 ReceiptRef 指向真实存在、以 ref 为目标且与 Cell 同一次调用产生的回执；
// 只填了 ReceiptRef，或带着旧 ReceiptRef 被其他路径覆盖的 Cell 都不算门禁写入。
func gateWritten(ms *state.MechanicalState, ref state.CellRef) bool {
	cell, ok := ms.GetCell(ref)
	if !ok {
		return false
	}
	key, ok := strings.CutPrefix(cell.Provenance.ReceiptRef, state.WritebackScope+"/")
	if !ok {
		return false
	}
	rc, ok := ms.GetCell(state.CellRef{Scope: state.WritebackScope, Key: key})
	if !ok || !rc.Immutable {
		return false
	}
	data, err := json.Marshal(rc.Value)
	if err != nil {
		return false
	}
	var receipt state.WritebackReceipt
	return json.Unmarshal(data, &receipt) == nil && receipt.Target == ref && receipt.CallID == cell.Provenance.CallID
}

func (st *planState) failure(s state.PlanStep) core.FailureArtifact {
	if f, ok := st.Failures[s.ID]; ok {
		return f
	}
	return core.FailureArtifact{Branch: s.ID, Code: string(agentErrors.CodeInternal), Message: s.Error, Attempt: s.Attempt}
}
