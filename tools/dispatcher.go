package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/google/uuid"

	"github.com/kart-io/goagent/codec/json"
	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools/toolargs"
)

// DispatchConfig is immutable after construction. Tools must honor context.
// No implicit retries or background timeout workers.
type DispatchConfig struct {
	// MaxAttempts bounds explicit resume attempts for a journaled CallID.
	// Default 3. No retries occur inside a single Invoke.
	// Tools that do not declare a DurableOperationPolicy rerun failed and
	// interrupted calls on resume; an interrupted call may already have taken
	// effect, so non-idempotent tools (sending email, placing orders, etc.)
	// should declare Reconcile, or leave RetryInterrupted unset and let the
	// host handle them.
	//
	// The default of 3 is kept rather than becoming "0 = no resume": it is
	// recorded in each call's journal, so changing it would fail policy checks
	// on runs already in flight.
	MaxAttempts int `json:"max_attempts"`
	// MaxConcurrency limits execution concurrency; 0 means unlimited (it
	// previously meant 4). Waiting for approval does not hold an execution slot.
	MaxConcurrency int `json:"max_concurrency"`
	// MaxAdmissionConcurrency independently limits validation and pipeline
	// admission concurrency. Zero means unlimited admission; waiting for
	// approval does not occupy an execution slot.
	MaxAdmissionConcurrency int `json:"max_admission_concurrency"`
	// MaxQueued limits the total number of calls blocked waiting across both
	// stages; zero means unlimited. Calls that immediately obtain a free slot
	// do not consume queue quota.
	MaxQueued int `json:"max_queued"`
	// Timeout is the default per-call timeout; 0 means no per-call timeout (it
	// previously meant 30 seconds), negative values are rejected. A positive
	// ToolMetadata.Timeout replaces it, longer or shorter. Validation, authorization, journaling and execution
	// share the clock; admission and both queueing stages pause it, and waiting
	// is bounded only by the host and root budget ctx.
	Timeout time.Duration `json:"timeout"`
	// Authorization decides each call after argument validation and before the
	// journal and pipeline. The request carries the Principal and
	// AuthorityScope bound to ctx by interfaces.BindAuthority
	// (execution.Scope.Bind calls it from Config.Principal), the tool's metadata and the call
	// arguments; the provider must not modify Args. Deny, an error, a panic or
	// an unknown decision aborts the call with ACCESS_DENIED. Ask sends the call
	// to the Pipeline approver together with any hook asks, without offering a
	// session grant; with no Pipeline or approver the call is rejected back to
	// the model. Calls already completed in the journal replay without being
	// asked again. When ReturnArgumentErrors is enabled it also sees calls with
	// invalid arguments, where only Deny takes effect.
	Authorization interfaces.AuthorizationProvider `json:"-"`
	// MetadataOverrides replaces, per tool name, the tool's self-reported
	// Danger, ReadOnly and PermissionScope as a whole; it is the only way to
	// lower the DangerHigh a Remote tool otherwise gets. An unknown tool name
	// or a missing or unknown Danger fails NewDispatcher. Authorization,
	// Descriptor and Governance all see the merged metadata.
	MetadataOverrides map[string]MetadataOverride `json:"metadata_overrides,omitempty"`
	// Bindings declares, per tool name, the arguments filled from and the
	// result fields recorded into the MechanicalState bound to ctx; see
	// ToolBinding. An unknown tool name, a bound field that is not a top-level
	// schema property, or an invalid cell or path fails NewDispatcher. Calls
	// to a bound tool fail with INVALID_CONFIG when ctx has no MechanicalState,
	// or, for output bindings, when the call has no CallID.
	Bindings map[string]ToolBinding `json:"bindings,omitempty"`
	// Writeback declares, per tool name, the writeback gate for calls that
	// write a state object; see WritebackSpec. An unknown or read-only tool,
	// a missing target, payload, schema, idempotency key or undo path, an
	// invalid path or schema, an accepted path outside the tool's input
	// bindings, or an output binding into the target scope or into
	// state.WritebackScope fails NewDispatcher.
	Writeback map[string]WritebackSpec `json:"writeback,omitempty"`
	// OnResult is called synchronously after each result is obtained and
	// before tool_end: first executions, journal replays and argument error
	// results returned to the model all trigger it, so the host can rebuild its
	// own state (such as evidence numbering) after crash recovery. If it returns
	// an error or panics, the call fails, but the journal already written is
	// unchanged and replay triggers it again on resume. The callback is not
	// bound by Timeout.
	//
	// Ordering: sequentially executed calls trigger in call order. Calls run
	// concurrently in the same Builder round are deferred via DeferResults
	// until the whole round ends, then triggered one by one in the order the
	// model gave them, so first execution and resume replay share the same
	// order. When the host calls Invoke concurrently itself, the trigger order
	// is undefined and triggers are concurrent, so the callback must lock; in
	// that case numbering by arrival order cannot be rebuilt, and numbers
	// should be derived from ExecutionKey.
	OnResult func(context.Context, DispatchResult) error `json:"-"`
	// ReturnArgumentErrors only affects the model call path returned by
	// Tools(): argument validation failures and *ArgumentError returned by
	// tools no longer abort, but yield a result with Success=false and an empty
	// Error for the model to correct, journaled as completed. Invoke and
	// AsRunnable are unaffected and still report argument errors as errors.
	// Authorization, timeout, depth and reentrancy errors still abort.
	ReturnArgumentErrors bool `json:"return_argument_errors"`
	// Pipeline runs pre-call hooks, approval, guards, execution wrappers and
	// post-call hooks for calls with valid arguments; nil means execute
	// directly. It targets model behavior (rejections go back to the model for
	// revision); Authorization targets host authorization (denial aborts). The
	// two are complementary.
	Pipeline *Pipeline `json:"-"`
}

// MetadataOverride is the host's registered governance metadata for one tool.
// It replaces the tool's self-reported values as a whole, so it is also the
// only way to clear a self-reported UntrustedOutput.
type MetadataOverride struct {
	Danger          interfaces.DangerLevel `json:"danger_level"`
	ReadOnly        bool                   `json:"read_only,omitzero"`
	PermissionScope string                 `json:"permission_scope,omitempty"`
	UntrustedOutput bool                   `json:"untrusted_output,omitzero"`
}

// DispatchResult is the result of one call passed to OnResult. Args and Output
// are owned by the caller and must not be modified by the callback.
// ExecutionKey, for durable calls with a CallID, is the child key derived from
// the parent key and CallID; it is stable across restarts and can serve as a
// host-side deduplication key.
type DispatchResult struct {
	Name, CallID, ExecutionKey string
	Args                       map[string]any
	// Output is always decoded from the journal for durable calls (numbers as
	// json.Number), so first execution and replay yield the same value.
	Output   *interfaces.ToolOutput
	Replayed bool
	// Writeback is the writeback gate's verdict for calls of a tool declared
	// in DispatchConfig.Writeback; nil otherwise. Replay returns the
	// journaled verdict.
	Writeback *WritebackOutcome
}

// ToolRequest selects a registered tool. Identity and execution metadata must
// come from a trusted host, not arguments generated by a model.
type ToolRequest struct {
	Name  string
	Input *interfaces.ToolInput
}

type dispatchEntry struct {
	tool                      interfaces.Tool
	name, description, schema string
	// modelSchema 是模型可见的 schema：去掉了输入绑定字段；日志意图与参数校验仍用 schema。
	modelSchema string
	resolved    *jsonschema.Resolved
	version     string
	policy      *durable.OperationPolicy
	timeout     time.Duration
	metadata    interfaces.ToolMetadata
	binding     ToolBinding
	writeback   *writebackEntry
}

// Dispatcher snapshots a Registry and provides one execution path for native
// graph nodes and Builder tools. Underlying tools must support concurrent use;
// set MaxConcurrency=1 otherwise. Later Registry changes do not change the set.
type Dispatcher struct {
	entries        map[string]dispatchEntry
	names          []string
	config         DispatchConfig
	slots          chan struct{}
	admissionSlots chan struct{}
	queueMu        sync.Mutex
	queued         int
	writebackLocks keyedLock
}

func NewDispatcher(registry *Registry, cfg DispatchConfig) (dispatcher *Dispatcher, err error) {
	defer func() {
		if v := recover(); v != nil {
			dispatcher = nil
			err = agentErrors.NewPanicError("工具元数据", v)
		}
	}()
	if registry == nil {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "tool registry is required").
			WithComponent("dispatcher").
			WithOperation("initialize")
	}
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = shared.DefaultDispatcherAttempts
	}
	if cfg.MaxConcurrency < 0 || cfg.Timeout < 0 || cfg.MaxAttempts < 1 || cfg.MaxAdmissionConcurrency < 0 || cfg.MaxQueued < 0 || (cfg.Pipeline != nil && cfg.Pipeline.ApprovalTimeout < 0) {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "tool concurrency, timeout and queue limits must not be negative").
			WithComponent("dispatcher").
			WithOperation("initialize")
	}
	if cfg.Pipeline != nil {
		if err := cfg.Pipeline.prepare(); err != nil {
			return nil, err
		}
	}
	d := &Dispatcher{entries: map[string]dispatchEntry{}, config: cfg}
	if cfg.MaxConcurrency > 0 {
		d.slots = make(chan struct{}, cfg.MaxConcurrency)
	}
	if cfg.MaxAdmissionConcurrency > 0 {
		d.admissionSlots = make(chan struct{}, cfg.MaxAdmissionConcurrency)
	}
	for _, tool := range registry.List() {
		if nilTool(tool) {
			return nil, agentErrors.Newf(agentErrors.CodeToolValidation, "nil tool").WithComponent("dispatcher").WithOperation("initialize")
		}
		name := tool.Name()
		if strings.TrimSpace(name) != name || name == "" {
			return nil, agentErrors.Newf(agentErrors.CodeToolValidation, "invalid tool name").
				WithComponent("dispatcher").
				WithOperation("initialize").
				WithContext("tool_name", name)
		}
		if _, ok := d.entries[name]; ok {
			return nil, agentErrors.Newf(agentErrors.CodeToolValidation, "duplicate tool %q", name).
				WithComponent("dispatcher").
				WithOperation("initialize").
				WithContext("tool_name", name)
		}
		raw := tool.ArgsSchema()
		var schema jsonschema.Schema
		if e := json.Unmarshal([]byte(raw), &schema); e != nil {
			return nil, fmt.Errorf("tool %q schema: %w", name, e)
		}
		if schema.Type != "object" {
			return nil, agentErrors.Newf(agentErrors.CodeToolValidation, "tool %q schema must have type object", name).
				WithComponent("dispatcher").
				WithOperation("initialize").
				WithContext("tool_name", name)
		}
		resolved, e := schema.Resolve(nil) // external references have no loader and fail closed
		if e != nil {
			return nil, fmt.Errorf("tool %q schema: %w", name, e)
		}
		meta := governedMetadata(interfaces.DescribeTool(tool), cfg.MetadataOverrides, name)
		entry := dispatchEntry{tool: tool, name: name, description: tool.Description(), schema: raw, modelSchema: raw, resolved: resolved, timeout: cfg.Timeout, metadata: meta}
		if meta.Timeout > 0 {
			entry.timeout = meta.Timeout
		} else if meta.Timeout < 0 {
			return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "tool %q timeout must not be negative", name).
				WithComponent("dispatcher").
				WithOperation("initialize").
				WithContext("tool_name", name)
		}
		entry.version = meta.IntentVersion
		if v, ok := tool.(DurablePolicyProvider); ok {
			policy := v.DurableOperationPolicy()
			if policy.MaxAttempts < 1 {
				return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "tool attempt policy required").
					WithComponent("dispatcher").
					WithOperation("initialize").
					WithContext("tool_name", name)
			}
			entry.policy = &policy
		}
		if meta.Interruptible {
			if entry.policy != nil {
				return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "工具 %q 不能同时声明持久策略与可中断", name).
					WithComponent("dispatcher").
					WithOperation("initialize").
					WithContext("tool_name", name)
			}
			if entry.version == "" {
				return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "可中断工具 %q 必须声明版本", name).
					WithComponent("dispatcher").
					WithOperation("initialize").
					WithContext("tool_name", name)
			}
			// MaxAttempts 为 1：只允许从等待中重入，崩溃留下的 pending 仍交给宿主处理。
			policy := durable.OperationPolicy{Resumable: true, MaxAttempts: 1}
			entry.policy = &policy
		}
		d.entries[name] = entry
		d.names = append(d.names, name)
	}
	slices.Sort(d.names)
	if err := d.checkOverrides(); err != nil {
		return nil, err
	}
	if err := d.checkBindings(); err != nil {
		return nil, err
	}
	if err := d.checkWriteback(); err != nil {
		return nil, err
	}
	return d, nil
}

// governedMetadata 用宿主登记值替换自报的治理元数据；远程工具的自报值不可信，未登记时按最严处理。
func governedMetadata(meta interfaces.ToolMetadata, overrides map[string]MetadataOverride, name string) interfaces.ToolMetadata {
	if o, ok := overrides[name]; ok {
		meta.Danger, meta.ReadOnly, meta.PermissionScope, meta.UntrustedOutput = o.Danger, o.ReadOnly, o.PermissionScope, o.UntrustedOutput
	} else if meta.Remote {
		meta.Danger, meta.ReadOnly, meta.PermissionScope, meta.UntrustedOutput = interfaces.DangerHigh, false, "", true
	}
	return meta
}

var dangerLevels = []interfaces.DangerLevel{interfaces.DangerLow, interfaces.DangerMedium, interfaces.DangerHigh, interfaces.DangerCritical}

func (d *Dispatcher) checkOverrides() error {
	for _, name := range slices.Sorted(maps.Keys(d.config.MetadataOverrides)) {
		var err *agentErrors.AgentError
		switch o := d.config.MetadataOverrides[name]; {
		case d.entries[name].tool == nil:
			err = agentErrors.Newf(agentErrors.CodeInvalidConfig, "元数据覆盖登记了未注册的工具 %q", name)
		case !slices.Contains(dangerLevels, o.Danger):
			err = agentErrors.Newf(agentErrors.CodeInvalidConfig, "工具 %q 的覆盖风险等级 %q 无效", name, o.Danger)
		default:
			continue
		}
		return err.WithComponent("dispatcher").WithOperation("initialize").WithContext("tool_name", name)
	}
	return nil
}

func nilTool(tool interfaces.Tool) bool {
	if tool == nil {
		return true
	}
	v := reflect.ValueOf(tool)
	switch v.Kind() {
	case reflect.Pointer, reflect.Map, reflect.Func, reflect.Slice, reflect.Interface, reflect.Chan:
		return v.IsNil()
	}
	return false
}

// Invoke performs schema and custom validation, optional authorization, bounded
// execution and strict result checking. Caller-owned Args must not be mutated
// concurrently; the underlying tool receives the original Go value types.
func (d *Dispatcher) Invoke(ctx context.Context, req ToolRequest) (out *interfaces.ToolOutput, err error) {
	return d.invoke(ctx, req, func(*core.StreamEvent) error { return nil }, false)
}

// recoverArgs 仅在模型调用路径为真；此时参数错误作为结果返回，其余情况 out 要么成功要么带 error。
func (d *Dispatcher) invoke(ctx context.Context, req ToolRequest, emit func(*core.StreamEvent) error, recoverArgs bool) (out *interfaces.ToolOutput, err error) {
	endTool := func(error, bool) {}
	replayed := false
	var writeback *WritebackOutcome
	releaseWriteback := func() {}
	// 推迟交付时观测交给 deliver 或放弃交付结束，使观测结果与回调结果一致。
	handedOff := false
	defer func() {
		if !handedOff {
			endTool(err, replayed)
		}
	}()
	// 本层返回的错误登记给调用方，外层模型路径不会把它当作外层模型的参数错误。
	caller := ctx
	defer func() { _ = Settle(caller, err) }()
	defer func() {
		if v := recover(); v != nil {
			out = nil
			err = agentErrors.NewPanicError(fmt.Sprintf("工具 %q", req.Name), v)
		}
	}()
	if d == nil {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "dispatcher is required").
			WithComponent("dispatcher").
			WithOperation("invoke").
			WithContext("tool_name", req.Name)
	}
	if err = checkDurableBudget(ctx, req.Name); err != nil {
		return nil, err
	}
	if controller, ok := budget.FromContext(ctx); ok && controller.Configuration().DeadlineUnixMilli > 0 {
		var stop context.CancelFunc
		ctx, stop = budget.Bind(ctx, controller)
		defer stop()
	}
	// 推迟只作用于本层调用，工具内部再经 Dispatcher 的调用照常即时回调。
	var deferred *deferredResult
	ctx, deferred = takeDeferredResult(ctx)
	ctx, err = enterDispatcher(ctx, d)
	if err != nil {
		return nil, err
	}
	// settled 为 nil 表示本路径不恢复参数错误。
	var settled *settledSet
	if recoverArgs {
		ctx, settled = withSettledSet(ctx)
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	ctx, entry, input, err := d.prepareCallInput(ctx, req)
	if err != nil {
		return nil, err
	}
	ctx, endTool = observe.Start(ctx, observe.Event{Type: "tool", Path: req.Name, OperationKey: input.ExecutionKey})
	releaseAdmission, err := d.acquireSlot(ctx, d.admissionSlots)
	if err != nil {
		return nil, err
	}
	defer releaseAdmission()
	// 结果回调使用不含单次超时的 ctx：推迟回调时整轮结束才触发，不应因等待兄弟调用而超时。
	resultCtx := ctx
	if controller, ok := budget.FromContext(ctx); ok && controller.Configuration().DeadlineUnixMilli > 0 {
		resultCtx = caller
	}
	// 单次超时约束校验、授权、日志读写与执行，在管线准入阶段（含等待人工审批）暂停计时。
	var deadline time.Time
	if entry.timeout > 0 {
		deadline = time.Now().Add(entry.timeout)
	}
	vctx, cancel := withCallDeadline(ctx, deadline)
	defer cancel()
	if err = vctx.Err(); err != nil {
		return nil, err
	}
	ms, err := boundState(vctx, entry, input.CallID)
	if err != nil {
		return nil, err
	}
	pinned, argResult, err := validateAndBindInputs(vctx, ms, entry, &input, settled)
	if err != nil {
		return nil, err
	}
	asks, err := d.authorize(vctx, entry, &input)
	if err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	if err = emit(&core.StreamEvent{Type: "tool_start", Tool: req.Name}); err != nil {
		return nil, err
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	// 准入在工具日志之外，终止与取消不留工具记录；审批答复另记为 approval 操作。工具已完成的调用直接回放，不再准入。
	var admitted *admission
	if argResult == nil {
		if admitted, err = d.admitCall(ctx, vctx, ms, entry, input, pinned, asks, &deadline); err != nil {
			return nil, err
		}
	}
	releaseAdmission()
	// 在进入 durable.Do 前等待：排队取消不应留下 pending 操作；日志回放和拒绝不占执行槽位。
	if argResult == nil && admitted != nil && admitted.rejected == nil {
		var releaseExecution func()
		releaseExecution, releaseWriteback, err = d.acquireExecutionResources(ctx, admitted, &deadline)
		if err != nil {
			return nil, err
		}
		defer releaseExecution()
		defer releaseWriteback()
	}
	ectx, ecancel := withCallDeadline(ctx, deadline)
	defer ecancel()
	runOnce := func(callCtx context.Context, admitted *admission) (*interfaces.ToolOutput, error) {
		if err := callCtx.Err(); err != nil {
			return nil, err
		}
		if argResult != nil {
			return argResult, nil
		}
		if admitted == nil {
			return nil, agentErrors.Newf(agentErrors.CodeStateValidation, "tool %q: journaled call is no longer completed", req.Name).
				WithComponent("dispatcher").
				WithOperation("invoke").
				WithContext("tool_name", req.Name)
		}
		result, e := d.execute(callCtx, admitted, settled, recoverArgs)
		if admitted.rejected == nil {
			result = labelUntrusted(admitted.entry, result)
		}
		return result, e
	}
	if input.CallID == "" {
		out, err = runOnce(ectx, admitted)
	} else {
		out, writeback, replayed, err = d.invokeDurable(ctx, ectx, ms, entry, input, admitted, argResult, recoverArgs, releaseWriteback, emit, runOnce)
	}
	if err != nil {
		return nil, err
	}
	absorbTaint(ctx, out)
	result := DispatchResult{Name: req.Name, CallID: input.CallID, ExecutionKey: input.ExecutionKey, Args: input.Args, Output: out, Replayed: replayed, Writeback: writeback}
	if err = d.deliverOrDefer(caller, resultCtx, deferred, result, emit, endTool, &handedOff); err != nil {
		return nil, err
	}
	return out, nil
}

func checkDurableBudget(ctx context.Context, toolName string) error {
	if controller, ok := budget.FromContext(ctx); ok && durable.HasJournal(ctx) && !controller.IsDurable() {
		return agentErrors.Newf(agentErrors.CodeInvalidConfig, "持久工具执行需要持久根预算").
			WithComponent("dispatcher").
			WithOperation("invoke").
			WithContext("tool_name", toolName)
	}
	return nil
}

func (d *Dispatcher) prepareCallInput(ctx context.Context, req ToolRequest) (context.Context, dispatchEntry, interfaces.ToolInput, error) {
	entry, ok := d.entries[req.Name]
	if !ok {
		return ctx, dispatchEntry{}, interfaces.ToolInput{}, agentErrors.Newf(agentErrors.CodeToolNotFound, "unknown tool %q", req.Name).
			WithComponent("dispatcher").
			WithOperation("invoke").
			WithContext("tool_name", req.Name)
	}
	if req.Input == nil || req.Input.Args == nil {
		return ctx, dispatchEntry{}, interfaces.ToolInput{}, agentErrors.Newf(agentErrors.CodeToolValidation, "tool %q requires object arguments", req.Name).
			WithComponent("dispatcher").
			WithOperation("invoke").
			WithContext("tool_name", req.Name)
	}
	// Context and execution key are host-controlled, never accepted from Args.
	input := *req.Input
	if key := durable.ExecutionKey(ctx); key != "" {
		input.ExecutionKey = key
	}
	if input.CallID != "" && input.ExecutionKey != "" {
		// Keep the parent in ctx for journal lookup; expose the child key to
		// validators/authorizers as well as the actual tool implementation.
		ctx = durable.WithExecutionKey(ctx, input.ExecutionKey)
		input.ExecutionKey = durable.ChildKey(input.ExecutionKey, "tool/"+input.CallID)
	}
	// 宿主输入键可以在原 ctx 没有执行键时启用日志，因此也校验最终绑定。
	if err := checkDurableBudget(ctx, req.Name); err != nil {
		return ctx, dispatchEntry{}, interfaces.ToolInput{}, err
	}
	return ctx, entry, input, nil
}

// validateAndBindInputs 在校验之前完成输入绑定注入；参数错误结果与正常执行走同一授权、事件和日志路径，只是不调用工具。
func validateAndBindInputs(vctx context.Context, ms *state.MechanicalState, entry dispatchEntry, input *interfaces.ToolInput, settled *settledSet) ([]state.StateCell, *interfaces.ToolOutput, error) {
	pinned, err := bindInputs(vctx, ms, entry, input)
	if err == nil {
		if err = toolargs.Validate(entry.resolved, input.Args); err != nil {
			message := err.Error()
			if detail, ok := err.(*agentErrors.AgentError); ok {
				message = detail.Message
			}
			err = &ArgumentError{Message: fmt.Sprintf("tool %q arguments: %s", entry.name, message), Err: err}
		} else if custom, ok := entry.tool.(interfaces.ValidatableTool); ok {
			if err = custom.Validate(vctx, input); err == nil {
				if err = toolargs.Validate(entry.resolved, input.Args); err != nil {
					return nil, nil, err
				}
			}
		}
	}
	if err != nil {
		if argResult, ok := argumentResult(err, settled); ok {
			return pinned, argResult, nil
		}
		return nil, nil, err
	}
	return pinned, nil, nil
}

func (d *Dispatcher) admitCall(ctx, vctx context.Context, ms *state.MechanicalState, entry dispatchEntry, input interfaces.ToolInput, pinned []state.StateCell, asks []hookAsk, deadline *time.Time) (*admission, error) {
	completed, err := journalCompleted(vctx, input.CallID)
	if err != nil {
		return nil, err
	}
	if completed {
		return nil, nil
	}
	if conflict := immutableConflict(ms, entry); conflict != "" {
		// 不可变单元已存在时执行前拒绝，交还模型；不必再走审批。
		return &admission{call: newCall(ctx, entry, input), entry: entry, input: input, rejected: Rejected(conflict, nil)}, nil
	}
	return d.admit(ctx, entry, input, pinned, asks, deadline)
}

func (d *Dispatcher) acquireExecutionResources(ctx context.Context, admitted *admission, deadline *time.Time) (func(), func(), error) {
	resume, err := pauseClock(deadline)
	if err != nil {
		return nil, nil, err
	}
	releaseExecution, err := d.acquireSlot(ctx, d.slots)
	if err != nil {
		return nil, nil, err
	}
	// 同一幂等键或写回目标的调用串行，后到者在锁内看到先到者写入的回执与目标单元。
	w, err := prepareWriteback(admitted)
	if err != nil {
		releaseExecution()
		return nil, nil, err
	}
	releaseWriteback := func() {}
	if w != nil {
		unlock, lockErr := d.writebackLocks.lock(ctx, w.lockKeys())
		if lockErr != nil {
			releaseExecution()
			return nil, nil, lockErr
		}
		releaseWriteback = unlock
	}
	resume()
	// 复核在日志之外：状态失效即中止，不留 pending 记录，恢复后重新绑定与审批。
	if err = recheckFresh(ctx, admitted); err != nil {
		releaseWriteback()
		releaseExecution()
		return nil, nil, err
	}
	return releaseExecution, releaseWriteback, nil
}

func (d *Dispatcher) buildDurablePolicy(ctx context.Context, ms *state.MechanicalState, entry dispatchEntry, input interfaces.ToolInput, admitted *admission, argResult *interfaces.ToolOutput) (durable.OperationPolicy, error) {
	policy := durable.OperationPolicy{MaxAttempts: d.config.MaxAttempts, RetryFailed: true, RetryInterrupted: true}
	if entry.policy != nil {
		policy = *entry.policy
	}
	if p, ok := entry.tool.(DurableCallPolicyProvider); ok && argResult == nil {
		if callPolicy, declared := p.DurableCallPolicy(input.Args); declared {
			if callPolicy.MaxAttempts < 1 {
				return durable.OperationPolicy{}, agentErrors.Newf(agentErrors.CodeInvalidConfig, "tool attempt policy required").
					WithComponent("dispatcher").
					WithOperation("invoke").
					WithContext("tool_name", entry.name)
			}
			policy = callPolicy
		}
	}
	if argResult != nil {
		return policy, nil
	}
	var toolReconcile func(context.Context) (*interfaces.ToolOutput, bool, error)
	reconcileEntry := entry
	reconcileInput := input
	if admitted != nil && admitted.rejected == nil {
		reconcileEntry = admitted.entry
		reconcileInput = admitted.input
	}
	if r, ok := reconcileEntry.tool.(ReconcilableTool); ok {
		toolReconcile = func(callCtx context.Context) (*interfaces.ToolOutput, bool, error) {
			lookup := reconcileInput
			result, found, e := r.Reconcile(callCtx, &lookup)
			if e != nil || !found {
				return nil, false, e
			}
			result = labelUntrusted(reconcileEntry, result)
			if _, rejected := RejectedResult(result); result == nil || result.Error != "" || (!result.Success && !rejected) {
				return nil, false, agentErrors.Newf(agentErrors.CodeInvalidOutput, "tool %q reconciled an unsuccessful result", reconcileEntry.name).
					WithComponent("dispatcher").
					WithOperation("invoke").
					WithContext("tool_name", reconcileEntry.name)
			}
			return result, true, nil
		}
		policy.Reconcile = func(callCtx context.Context) (json.RawMessage, bool, error) {
			result, found, e := toolReconcile(callCtx)
			if e != nil || !found {
				return nil, false, e
			}
			cells, e := produceCells(callCtx, ms, admitted, input.CallID, result)
			if e != nil {
				return nil, false, e
			}
			wb, wbCells, e := reconciledWriteback(callCtx, admitted, input.CallID, result)
			if e != nil {
				return nil, false, e
			}
			data, e := encodeJournaledOutput(result, wb, append(cells, wbCells...)...)
			return data, e == nil, e
		}
	}
	// 宿主核对结论替换工具自己的核对：结论已由人确认，不能再退回 attention。
	if resolution, listed := reconciliationFor(ctx, durable.ExecutionKey(ctx), "tool/"+input.CallID); listed {
		policy.Reconcile = func(callCtx context.Context) (json.RawMessage, bool, error) {
			if resolution == "not_applied" {
				data, e := encodeJournaledOutput(Rejected(reconciledNotApplied, nil), nil)
				return data, e == nil, e
			}
			result := &interfaces.ToolOutput{Success: true, Result: reconciledAppliedWithoutOutput}
			if toolReconcile != nil {
				if found, ok, e := toolReconcile(callCtx); e == nil && ok && found.Success {
					result = found
				}
			}
			// 宿主确认已生效：写回目标照样记下回执，缺撤销句柄时判为 APPLIED_WITH_WARNINGS。
			wb, wbCells, e := reconciledWriteback(callCtx, admitted, input.CallID, result)
			if e != nil {
				return nil, false, e
			}
			data, e := encodeJournaledOutput(result, wb, wbCells...)
			return data, e == nil, e
		}
	}
	return policy, nil
}

func (d *Dispatcher) invokeDurable(
	ctx, ectx context.Context,
	ms *state.MechanicalState,
	entry dispatchEntry,
	input interfaces.ToolInput,
	admitted *admission,
	argResult *interfaces.ToolOutput,
	recoverArgs bool,
	releaseWriteback func(),
	emit func(*core.StreamEvent) error,
	runOnce func(context.Context, *admission) (*interfaces.ToolOutput, error),
) (*interfaces.ToolOutput, *WritebackOutcome, bool, error) {
	intent, err := toolIntent(entry, input.CallerID, intentArgs(entry, input.Args))
	if err != nil {
		return nil, nil, false, err
	}
	// 与 durable 日志的 InputHash 同值，事件可直接关联到日志条目。
	sum := sha256.Sum256(intent)
	observe.SetIntentID(ctx, hex.EncodeToString(sum[:]))
	policy, err := d.buildDurablePolicy(ctx, ms, entry, input, admitted, argResult)
	if err != nil {
		return nil, nil, false, err
	}
	record, err := durable.Do(ectx, "tool/"+input.CallID, intent, policy, func(callCtx context.Context) (json.RawMessage, error) {
		// 门禁判定只依赖参数与当前状态，每次执行重新计算，不改写共享的 admitted。
		decision, decideErr := decideWriteback(callCtx, admitted)
		if decideErr != nil {
			return nil, decideErr
		}
		if decision != nil && decision.noop != nil {
			return encodeJournaledOutput(noopOutput(decision.noop), decision.noop)
		}
		a := admitted
		if decision != nil && decision.blocked != nil {
			blocked := *admitted
			blocked.rejected = blockedOutput(admitted.entry.name, decision.blocked)
			a = &blocked
		}
		result, invokeErr := runOnce(callCtx, a)
		if invokeErr != nil && (result == nil || callCtx.Err() == nil) {
			return nil, invokeErr
		}
		// 迟到的成功：工具已生效，交给 Do 记为已完成并由它告知调用方 ctx 已结束。
		cells, cellErr := produceCells(callCtx, ms, a, input.CallID, result)
		if cellErr != nil {
			return nil, cellErr
		}
		wb, wbCells, wbErr := decision.outcome(callCtx, input.CallID, result)
		if wbErr != nil {
			return nil, wbErr
		}
		return encodeJournaledOutput(result, wb, append(cells, wbCells...)...)
	})
	if err != nil {
		// 迟到的成功已由 durable.Do 落盘为 completed，在释放写回锁前同步应用 Cell，
		// 避免并发或后续同幂等键调用看不到回执而重复执行。
		if record != nil && record.Status == "completed" {
			if _, lateCells, _, decodeErr := decodeJournaledOutput(record.Value); decodeErr == nil && len(lateCells) > 0 {
				if cms, bound := state.MechanicalStateFrom(ctx); bound {
					_ = applyCells(cms, lateCells)
				}
			}
		}
		return nil, nil, false, err
	}
	// Journaled outputs use a JSON boundary on fresh and replayed calls alike.
	out, cells, writeback, err := decodeJournaledOutput(record.Value)
	if err == nil && len(cells) > 0 {
		// 替代工具的写回单元可能落在原工具未绑定状态的调用上，统一取 ctx 的机械状态。
		cms, bound := state.MechanicalStateFrom(ctx)
		if !bound {
			err = agentErrors.Newf(agentErrors.CodeInvalidConfig, "tool %q journaled state cells, but ctx has no MechanicalState", entry.name).
				WithComponent("dispatcher").
				WithOperation("invoke").
				WithContext("tool_name", entry.name)
		} else {
			err = applyCells(cms, cells)
		}
	}
	releaseWriteback()
	if err == nil && writeback != nil && !record.Replayed {
		observe.Emit(ctx, observe.Event{Type: "writeback_" + string(writeback.Verdict)})
	}
	if _, rejected := RejectedResult(out); err == nil && out != nil && !out.Success && !rejected && !recoverArgs {
		err = agentErrors.Newf(agentErrors.CodeInvalidConfig, "tool %q journaled an argument error result, but argument recovery is not enabled on this path", entry.name).
			WithComponent("dispatcher").
			WithOperation("invoke").
			WithContext("tool_name", entry.name)
	}
	if record.Replayed && err == nil {
		err = emit(&core.StreamEvent{Type: "tool_replayed", Tool: entry.name})
	}
	return out, writeback, record.Replayed, err
}

func (d *Dispatcher) deliverOrDefer(caller, resultCtx context.Context, deferred *deferredResult, result DispatchResult, emit func(*core.StreamEvent) error, endTool func(error, bool), handedOff *bool) error {
	if deferred == nil {
		return d.deliverResult(resultCtx, result, emit)
	}
	if err := deferred.add(deferredCall{
		deliver: func() error {
			e := Settle(caller, d.deliverResult(resultCtx, result, emit))
			endTool(e, result.Replayed)
			return e
		},
		abandon: func(e error) { endTool(e, result.Replayed) },
	}); err != nil {
		return err
	}
	*handedOff = true
	return nil
}

// admission 是准入阶段的结论：rejected 非 nil 时不执行工具，否则执行 entry 与 input（替代调用时为目标工具）。
type admission struct {
	call           *Call
	entry          dispatchEntry
	input          interfaces.ToolInput
	rejected       *interfaces.ToolOutput
	substitutedFor string
	// pinned 是绑定注入时的单元，RequiresFreshState 工具执行前据此复核。
	pinned []state.StateCell
	// args 是进入管线前的参数编码。Call.Args 与执行参数共用同一个 map，钩子改写它会让执行偏离审批过的参数。
	args json.RawMessage
}

// checkArgs 拒绝管线钩子对调用参数的改写；改参数须经 PreSubstitute 重新校验与准入。
func (a *admission) checkArgs(operation string) error {
	now, err := json.Marshal(a.input.Args)
	if err != nil {
		return err
	}
	if string(now) != string(a.args) {
		return agentErrors.Newf(agentErrors.CodeInvalidOutput, "tool %q: pipeline hook modified call arguments; use PreSubstitute to change them", a.entry.name).
			WithComponent("tool_pipeline").
			WithOperation(operation).
			WithContext("tool_name", a.entry.name)
	}
	return nil
}

func newAdmission(ctx context.Context, entry dispatchEntry, input interfaces.ToolInput, substitutedFor string) (*admission, error) {
	args, err := json.Marshal(input.Args)
	if err != nil {
		return nil, err
	}
	return &admission{call: newCall(ctx, entry, input), entry: entry, input: input, substitutedFor: substitutedFor, args: args}, nil
}

func newCall(ctx context.Context, entry dispatchEntry, input interfaces.ToolInput) *Call {
	return &Call{Tool: entry.name, CallID: input.CallID, ExecutionKey: input.ExecutionKey, CallerID: input.CallerID, SessionID: SessionIDFrom(ctx), Args: input.Args}
}

// toolIntent 是工具调用写入运行日志的意图；编码改变会让已有日志记录拒绝回放。
func toolIntent(entry dispatchEntry, caller string, args map[string]any) (json.RawMessage, error) {
	intent, err := json.Marshal(struct {
		Name, Schema, Caller string
		Args                 map[string]any
	}{entry.name, entry.schema, caller, args})
	if err != nil || entry.version == "" {
		return intent, err
	}
	return json.Marshal(struct {
		Original json.RawMessage
		Version  string
	}{intent, entry.version})
}

// approvalIntent 是审批答复在运行日志中绑定的意图：注入后的完整参数、绑定单元的版本与主体。没有 CallID 时不记录审批。
func approvalIntent(ctx context.Context, entry dispatchEntry, input interfaces.ToolInput, pinned []state.StateCell) (json.RawMessage, error) {
	if input.CallID == "" {
		return nil, nil
	}
	tool, err := toolIntent(entry, input.CallerID, input.Args)
	if err != nil {
		return nil, err
	}
	type pin struct {
		Scope, Key, CallID string
		Version            int64
	}
	pins := make([]pin, len(pinned))
	for i, c := range pinned {
		pins[i] = pin{Scope: string(c.Scope), Key: c.Key, CallID: c.Provenance.CallID, Version: c.Provenance.Version}
	}
	principal, _ := interfaces.PrincipalFrom(ctx)
	return json.Marshal(struct {
		Tool            json.RawMessage
		Pinned          []pin
		Subject, Tenant string
	}{tool, pins, principal.Subject, principal.TenantID})
}

// admit 执行管线的调用前钩子、审批与守卫；替代调用按目标工具重新校验、授权并经过准入，但不能再被替代。
// asks 是授权与污点检查要求的审批，与钩子的 Ask 合并为一次询问。pinned 是绑定注入的单元。
func (d *Dispatcher) admit(ctx context.Context, entry dispatchEntry, input interfaces.ToolInput, pinned []state.StateCell, asks []hookAsk, deadline *time.Time) (*admission, error) {
	p := d.config.Pipeline
	if p == nil {
		a := &admission{call: newCall(ctx, entry, input), entry: entry, input: input, pinned: pinned}
		if len(asks) > 0 {
			a.rejected = Rejected(entry.name+" requires approval but no approver is available", nil)
		}
		return a, nil
	}
	a, err := newAdmission(ctx, entry, input, "")
	if err != nil {
		return nil, err
	}
	a.pinned = pinned
	// 仅管线准入暂停原超时计时；替代目标的校验、授权仍消耗原调用的剩余额度。
	gate := func(a *admission, allowSubstitution bool, asks []hookAsk) (*interfaces.ToolOutput, *Substitution, error) {
		approval, err := approvalIntent(ctx, a.entry, a.input, a.pinned)
		if err != nil {
			return nil, nil, err
		}
		resume, err := pauseClock(deadline)
		if err != nil {
			return nil, nil, err
		}
		rejected, sub, err := p.gate(ctx, a.call, allowSubstitution, asks, approval)
		resume()
		return rejected, sub, err
	}
	rejected, sub, err := gate(a, true, asks)
	if err != nil {
		return nil, err
	}
	if sub == nil {
		a.rejected = rejected
		return a, a.checkArgs("admit")
	}
	target, ok := d.entries[sub.Tool]
	if !ok {
		return nil, fmt.Errorf("tool %q substitution %q: %w", entry.name, sub.Tool, agentErrors.ErrSubstituteUnknown)
	}
	if sub.Args == nil {
		return nil, agentErrors.Newf(agentErrors.CodeToolValidation, "tool %q substitution %q requires object arguments", entry.name, sub.Tool).
			WithComponent("dispatcher").
			WithOperation("admit").
			WithContext("tool_name", entry.name).
			WithContext("substitute", sub.Tool)
	}
	input.Args = sub.Args
	vctx, cancel := withCallDeadline(ctx, *deadline)
	defer cancel()
	targetAsks, targetPinned, err := d.checkSubstitute(vctx, target, &input)
	if err != nil {
		return nil, fmt.Errorf("tool %q substitution %q: %w", entry.name, sub.Tool, err)
	}
	if a, err = newAdmission(ctx, target, input, entry.name); err != nil {
		return nil, err
	}
	a.pinned = targetPinned
	if a.rejected, _, err = gate(a, false, targetAsks); err != nil {
		return nil, err
	}
	return a, a.checkArgs("admit")
}

// checkSubstitute 对替代调用执行与模型调用相同的校验与授权。替代参数来自宿主钩子，不合法即中止。
func (d *Dispatcher) checkSubstitute(ctx context.Context, target dispatchEntry, input *interfaces.ToolInput) ([]hookAsk, []state.StateCell, error) {
	vctx := ctx
	if target.timeout > 0 {
		var cancel context.CancelFunc
		vctx, cancel = context.WithTimeout(ctx, target.timeout)
		defer cancel()
	}
	ms, err := boundState(vctx, target, input.CallID)
	if err != nil {
		return nil, nil, err
	}
	pinned, err := bindInputs(vctx, ms, target, input)
	if err != nil {
		return nil, nil, err
	}
	if err := toolargs.Validate(target.resolved, input.Args); err != nil {
		return nil, nil, err
	}
	if custom, ok := target.tool.(interfaces.ValidatableTool); ok {
		if err := custom.Validate(vctx, input); err != nil {
			return nil, nil, err
		}
		if err := toolargs.Validate(target.resolved, input.Args); err != nil {
			return nil, nil, err
		}
	}
	asks, err := d.authorize(vctx, target, input)
	return asks, pinned, err
}

// authorize 是 Layer 2：按调用参数裁决，拒绝中止调用。返回的 Ask 都不带 Grant，审批人不会看到"本会话允许"。
// 读过不可信来源后，非只读工具另有一个污点 Ask，授权提供方放行也不能取消它。
func (d *Dispatcher) authorize(ctx context.Context, entry dispatchEntry, input *interfaces.ToolInput) ([]hookAsk, error) {
	var asks []hookAsk
	taint := runTaint(ctx)
	if len(taint) > 0 && !entry.metadata.ReadOnly {
		asks = append(asks, hookAsk{hook: taintAsk, decision: PreDecision{Kind: PreAsk, Feedback: fmt.Sprintf("读取过不可信来源（%s）后调用非只读工具 %s", strings.Join(taint, "、"), entry.name)}})
	}
	if d.config.Authorization == nil {
		return asks, nil
	}
	res, err := d.decide(ctx, entry, input.Args, taint)
	if err != nil {
		return nil, err
	}
	switch res.Decision {
	case interfaces.AuthAsk:
		return append(asks, hookAsk{hook: authorizationAsk, decision: PreDecision{Kind: PreAsk, Feedback: res.Reason}}), nil
	case interfaces.AuthDeny:
		e := authDenied(entry.name, "工具 %q 被授权策略拒绝：%s", entry.name, nonEmpty(res.Reason, "未给出原因"))
		if res.PolicyID != "" {
			e = e.WithContext("policy_id", res.PolicyID).WithContext("policy_version", res.PolicyVersion)
		}
		return nil, e
	}
	return asks, nil
}

// labelUntrusted 给不可信工具的成功结果标上 trust=untrusted 与执行的工具名；结果自带 trust=untrusted 时同样补上工具名。
// 结果是工具所有，改在副本上。
func labelUntrusted(entry dispatchEntry, out *interfaces.ToolOutput) *interfaces.ToolOutput {
	if out == nil || !out.Success || out.Error != "" {
		return out
	}
	if _, rejected := RejectedResult(out); rejected || (!entry.metadata.UntrustedOutput && out.Labels[labelTrust] != trustUntrusted) {
		return out
	}
	copied := *out
	copied.Labels = maps.Clone(out.Labels)
	if copied.Labels == nil {
		copied.Labels = make(map[string]string, 2)
	}
	copied.Labels[labelTrust] = trustUntrusted
	copied.Labels[labelTool] = entry.name
	return &copied
}

// runTaint 返回 ctx 绑定的 UnifiedState 的污点；未绑定时不跟踪污点。
func runTaint(ctx context.Context) []string {
	if u, ok := state.UnifiedStateFrom(ctx); ok {
		return u.TaintedBy()
	}
	return nil
}

// absorbTaint 把不可信结果的来源记入绑定的 UnifiedState。首次执行与日志回放都经过这里，恢复后污点不丢。
func absorbTaint(ctx context.Context, out *interfaces.ToolOutput) {
	u, ok := state.UnifiedStateFrom(ctx)
	if !ok || out == nil || out.Labels[labelTrust] != trustUntrusted {
		return
	}
	u.AddTaint("tool:" + out.Labels[labelTool])
	if source := strings.TrimSpace(out.Labels[labelSource]); source != "" {
		u.AddTaint("source:" + source)
	}
}

const (
	labelTrust     = "trust"
	labelTool      = "tool"
	labelSource    = "source"
	trustUntrusted = "untrusted"
)

// decide 向 DispatchConfig.Authorization 请求裁决，失败一律关闭：出错与未知裁决返回 ACCESS_DENIED，panic 返回 PanicError，
// 成功时裁决必为 Allow、Ask 或 Deny 之一。Layer 1 与 Layer 2 共用它，保证同一提供方、同一请求形状。
func (d *Dispatcher) decide(ctx context.Context, entry dispatchEntry, args map[string]any, taint []string) (res interfaces.AuthResult, err error) {
	defer func() {
		if v := recover(); v != nil {
			res, err = interfaces.AuthResult{}, agentErrors.NewPanicError(fmt.Sprintf("工具 %q 的授权回调", entry.name), v)
		}
	}()
	principal, _ := interfaces.PrincipalFrom(ctx)
	scope, _ := interfaces.AuthorityScopeFrom(ctx)
	res, err = d.config.Authorization.AuthorizeTool(ctx, interfaces.AuthRequest{Principal: principal, Scope: scope, Tool: entry.name, Meta: entry.metadata, Args: args, TaintedBy: taint})
	if err != nil {
		return interfaces.AuthResult{}, agentErrors.Wrapf(err, agentErrors.CodeAccessDenied, "工具 %q 授权失败", entry.name).
			WithComponent("dispatcher").
			WithOperation("authorize").
			WithContext("tool_name", entry.name)
	}
	switch res.Decision {
	case interfaces.AuthAllow, interfaces.AuthAsk, interfaces.AuthDeny:
		return res, nil
	}
	return interfaces.AuthResult{}, authDenied(entry.name, "工具 %q 的授权裁决无效：%q", entry.name, res.Decision)
}

func authDenied(tool, format string, args ...any) *agentErrors.AgentError {
	return agentErrors.Newf(agentErrors.CodeAccessDenied, format, args...).
		WithComponent("dispatcher").
		WithOperation("authorize").
		WithContext("tool_name", tool)
}

// journalCompleted 报告 CallID 在日志中是否已有完成记录。
func journalCompleted(ctx context.Context, callID string) (bool, error) {
	if callID == "" || !durable.HasJournal(ctx) || durable.ExecutionKey(ctx) == "" {
		return false, nil
	}
	record, err := durable.InspectOperation(ctx, "tool/"+callID)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return record.Status == "completed", nil
}

// execute 执行已准入的调用：Around 包住工具，PostHook 处理成功与拒绝结果。
func (d *Dispatcher) execute(ctx context.Context, a *admission, settled *settledSet, recoverArgs bool) (*interfaces.ToolOutput, error) {
	p := d.config.Pipeline
	if p == nil {
		if a.rejected != nil {
			return a.rejected, nil
		}
		return d.runTool(ctx, a.entry, a.input, settled, recoverArgs)
	}
	out := a.rejected
	if out == nil {
		var err error
		out, err = p.around(ctx, a.call, func(c context.Context) (*interfaces.ToolOutput, error) {
			if err := a.checkArgs("execute"); err != nil {
				return nil, err
			}
			return d.runTool(c, a.entry, a.input, settled, recoverArgs)
		})
		if err != nil {
			return nil, err
		}
		if out == nil {
			return nil, agentErrors.Newf(agentErrors.CodeInvalidOutput, "tool %q returned nil output", a.entry.name).
				WithComponent("dispatcher").
				WithOperation("execute").
				WithContext("tool_name", a.entry.name)
		}
	}
	// 交还模型的参数错误结果不经过调用后钩子，保持其形状供上层识别。
	if _, isArg := argumentResultMessage(out); isArg {
		return out, nil
	}
	out, err := p.post(ctx, a.call, out)
	if err != nil {
		return nil, err
	}
	// Around 与 PostHook 给出的结果同样只能是成功或拒绝。
	if _, rejected := RejectedResult(out); !rejected && (!out.Success || out.Error != "") {
		return nil, agentErrors.Newf(agentErrors.CodeToolExecution, "tool %q failed: %s", a.entry.name, nonEmpty(out.Error, "unsuccessful output from pipeline")).
			WithComponent("dispatcher").
			WithOperation("execute").
			WithContext("tool_name", a.entry.name)
	}
	if a.substitutedFor == "" {
		return out, nil
	}
	copied := *out
	copied.Metadata = make(map[string]any, len(out.Metadata)+2)
	for k, v := range out.Metadata {
		copied.Metadata[k] = v
	}
	copied.Metadata["substituted_for"] = a.substitutedFor
	copied.Metadata["substitute"] = a.entry.name
	return &copied, nil
}

// runTool 调用工具本身并校验结果。
func (d *Dispatcher) runTool(callCtx context.Context, entry dispatchEntry, input interfaces.ToolInput, settled *settledSet, recoverArgs bool) (*interfaces.ToolOutput, error) {
	if controller, ok := budget.FromContext(callCtx); ok {
		if e := controller.ReserveTool(callCtx, uuid.NewString()); e != nil {
			return nil, e
		}
	}
	result, e := entry.tool.Invoke(callCtx, &input)
	if e != nil {
		if out, ok := argumentResult(e, settled); ok && callCtx.Err() == nil {
			return out, nil
		}
		return nil, e
	}
	late := callCtx.Err()
	if result == nil {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidOutput, "tool %q returned nil output", entry.name).
			WithComponent("dispatcher").
			WithOperation("execute").
			WithContext("tool_name", entry.name)
	}
	if late != nil {
		if _, rejected := RejectedResult(result); rejected || !result.Success || result.Error != "" {
			return nil, late
		}
		// 成功结果与 ctx 错误一并返回：调用方据错误得知已放弃，持久路径仍据结果记为已完成，恢复时回放而不再执行。
		return result, late
	}
	if _, rejected := RejectedResult(result); rejected {
		return result, nil
	}
	if !result.Success || result.Error != "" {
		// 只透传直接注册的内层 Dispatcher 工具交还的参数错误结果；其他工具的同形状结果按失败处理。
		message, isArg := argumentResultMessage(result)
		if inner, ok := entry.tool.(*dispatchedTool); recoverArgs && isArg && ok && inner.d.config.ReturnArgumentErrors {
			return result, nil
		}
		if result.Error != "" {
			message = result.Error
		}
		return nil, agentErrors.Newf(agentErrors.CodeToolExecution, "tool %q failed: %s", entry.name, message).
			WithComponent("dispatcher").
			WithOperation("execute").
			WithContext("tool_name", entry.name)
	}
	return result, nil
}

// deliverResult 触发 OnResult 并发出 tool_end；回调失败时不发 tool_end。
func (d *Dispatcher) deliverResult(ctx context.Context, result DispatchResult, emit func(*core.StreamEvent) error) error {
	if d.config.OnResult != nil {
		err := func() (e error) {
			defer func() {
				if v := recover(); v != nil {
					e = agentErrors.NewPanicError(fmt.Sprintf("工具 %q 的结果回调", result.Name), v)
				}
			}()
			return d.config.OnResult(ctx, result)
		}()
		if err != nil {
			return err
		}
	}
	return emit(&core.StreamEvent{Type: "tool_end", Tool: result.Name})
}

type deferredResultKey struct{}

// deferredResult 保存经同一 ctx 发起的调用推迟的结果回调，按调用成功的先后追加；宿主可能在同一 ctx 下多次或并发调用。
// 每个调用只会被 deliver 或 ctx 结束时的放弃交付之一认领。
type deferredResult struct {
	ctx     context.Context
	mu      sync.Mutex
	calls   []deferredCall
	stop    func() bool
	dropped error // 放弃交付的原因，由下一次 deliver 报告
}

type deferredCall struct {
	deliver func() error
	abandon func(error)
}

func (p *deferredResult) add(c deferredCall) error {
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := p.ctx.Err(); err != nil {
		return err
	}
	p.calls = append(p.calls, c)
	// 只在有待交付调用时登记；不可取消的 ctx 上不登记，也不启动 goroutine。
	if p.stop == nil {
		p.stop = context.AfterFunc(p.ctx, p.abandon)
	}
	return nil
}

func (p *deferredResult) abandon() {
	p.mu.Lock()
	calls := p.calls
	p.calls, p.stop = nil, nil
	err := p.ctx.Err()
	if len(calls) > 0 {
		p.dropped = err
	}
	p.mu.Unlock()
	for _, c := range calls {
		c.abandon(err)
	}
}

// DeferResults makes Dispatcher calls issued through ctx defer OnResult and
// tool_end: a successful call only returns its result, and the callback fires
// when the caller runs deliver. Failed calls, or calls not made through the
// Dispatcher, add no callback. It only applies to Invoke and tools returned by
// Tools(); AsRunnable events end with the runnable's stream and are delivered
// immediately as usual.
//
// Observation of a deferred call ends in deliver, ending with an error if the
// callback fails. If ctx ends before deliver, undelivered calls are abandoned:
// their observation ends with ctx's error, the callback no longer fires (the
// journal is unchanged and replay triggers it again on resume), and the next
// deliver returns that error.
//
// It is meant for concurrent calls in one round: after all finish, deliver in
// call order, so callback order does not depend on execution order. Multiple
// calls under the same ctx each append a callback in order of success, which
// is undefined for concurrent calls; use a separate ctx per call when a
// deterministic order is needed. deliver must run after the calls return; it
// fires all callbacks not yet fired, in order, each exactly once. Consistent
// with Builder's same-round concurrency semantics, a failing callback does not
// skip the others (the failed one emits no tool_end), and after all fire it
// returns the earliest error.
func DeferResults(ctx context.Context) (context.Context, func() error) {
	pending := &deferredResult{ctx: ctx}
	return context.WithValue(ctx, deferredResultKey{}, pending), func() error {
		pending.mu.Lock()
		calls, first := pending.calls, pending.dropped
		pending.calls, pending.dropped = nil, nil
		if pending.stop != nil {
			pending.stop()
			pending.stop = nil
		}
		pending.mu.Unlock()
		for _, c := range calls {
			if err := c.deliver(); err != nil && first == nil {
				first = err
			}
		}
		return first
	}
}

func takeDeferredResult(ctx context.Context) (context.Context, *deferredResult) {
	pending, _ := ctx.Value(deferredResultKey{}).(*deferredResult)
	if pending == nil {
		return ctx, nil
	}
	return context.WithValue(ctx, deferredResultKey{}, (*deferredResult)(nil)), pending
}

func argumentResult(err error, settled *settledSet) (*interfaces.ToolOutput, bool) {
	if settled == nil {
		return nil, false
	}
	message, ok := argumentErrorMessage(err, settled)
	if !ok {
		return nil, false
	}
	// 不设置 Error 字段：调用方把 Error 视为执行失败，这里的结果要原样交给模型。
	return &interfaces.ToolOutput{Success: false, Result: map[string]any{"error": "invalid_arguments", "message": message}}, true
}

// argumentResultMessage 返回结果中的 message；第二个值表示结果是否为参数错误结果的形状。
func argumentResultMessage(out *interfaces.ToolOutput) (string, bool) {
	m, _ := out.Result.(map[string]any)
	message, _ := m["message"].(string)
	return message, !out.Success && out.Error == "" && m["error"] == "invalid_arguments"
}

func (d *Dispatcher) AsRunnable() *core.StreamRunnable[ToolRequest, *interfaces.ToolOutput] {
	return core.NewStreamRunnable(core.StreamModeSteps, func(ctx context.Context, req ToolRequest, emit func(core.StreamChunk[*interfaces.ToolOutput]) error) error {
		// runnable 返回后流已结束、内部 ctx 已取消，推迟的 tool_end 无处可发，因此不推迟。
		ctx, _ = takeDeferredResult(ctx)
		out, err := d.invoke(ctx, req, func(event *core.StreamEvent) error {
			return emit(core.StreamChunk[*interfaces.ToolOutput]{Event: event})
		}, false)
		if err != nil {
			return err
		}
		return emit(core.StreamChunk[*interfaces.ToolOutput]{Done: true, Data: out})
	})
}

// HookSpecs returns the declarations of the Pipeline's Pre and Post rules, so
// that the Builder can validate them together with its own hooks.
func (d *Dispatcher) HookSpecs() []HookSpec {
	if d == nil {
		return nil
	}
	return d.config.Pipeline.HookSpecs()
}

// Tools returns wrappers suitable for Builder.WithTools. They use the same
// dispatcher limits, validation and authorization as AsRunnable, without retry.
// A wrapper supports concurrent calls (Builder.WithParallelToolCalls) only when
// the registered tool declares ToolMetadata.ConcurrentSafe; one undeclared
// tool in a round makes the whole round sequential.
func (d *Dispatcher) Tools() []interfaces.Tool {
	if d == nil {
		return nil
	}
	out := make([]interfaces.Tool, 0, len(d.names))
	for _, name := range d.names {
		out = append(out, &dispatchedTool{d: d, entry: d.entries[name]})
	}
	return out
}

type dispatchedTool struct {
	d     *Dispatcher
	entry dispatchEntry
}

func (t *dispatchedTool) Name() string        { return t.entry.name }
func (t *dispatchedTool) Description() string { return t.entry.description }
func (t *dispatchedTool) ArgsSchema() string  { return t.entry.modelSchema }
func (t *dispatchedTool) Invoke(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	return t.d.invoke(ctx, ToolRequest{Name: t.entry.name, Input: in}, func(*core.StreamEvent) error { return nil }, t.d.config.ReturnArgumentErrors)
}

// Descriptor implements interfaces.DescribedTool. It forwards the registered
// tool's metadata (ConcurrentSafe calls still share MaxConcurrency) and adds
// the Dispatcher's journaling, event and argument-error guarantees; with
// ReturnArgumentErrors the Builder does not reject invalid arguments before
// committing the model turn.
func (t *dispatchedTool) Descriptor() interfaces.ToolMetadata {
	return t.d.describe(t.entry)
}

func (d *Dispatcher) describe(entry dispatchEntry) interfaces.ToolMetadata {
	meta := entry.metadata
	meta.IntentVersion = entry.version
	meta.Timeout = entry.timeout
	meta.DurableCalls = true
	meta.EmitsEvents = true
	meta.ReturnArgErrors = d.config.ReturnArgumentErrors
	return meta
}

// withCallDeadline 绑定单次调用的截止时间；零值表示不限时，只受 ctx 约束。
func withCallDeadline(ctx context.Context, deadline time.Time) (context.Context, context.CancelFunc) {
	if deadline.IsZero() {
		return context.WithCancel(ctx)
	}
	return context.WithDeadline(ctx, deadline)
}

// pauseClock 暂停单次超时计时，resume 按剩余时长顺延；零值截止时间不计时。
func pauseClock(deadline *time.Time) (resume func(), err error) {
	if deadline.IsZero() {
		return func() {}, nil
	}
	remaining := time.Until(*deadline)
	if remaining <= 0 {
		return nil, context.DeadlineExceeded
	}
	return func() { *deadline = time.Now().Add(remaining) }, nil
}

// acquireSlot 仅在不能立即取得槽位时计入排队。取得槽位后重查取消，
// 避免空闲槽位与 ctx 取消竞争时迟到执行；释放函数幂等，支持提前交接阶段。
func (d *Dispatcher) acquireSlot(ctx context.Context, slots chan struct{}) (func(), error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if slots == nil {
		return func() {}, nil
	}
	var once sync.Once
	release := func() { once.Do(func() { <-slots }) }
	acquired := func() (func(), error) {
		done := release
		if err := ctx.Err(); err != nil {
			done()
			return nil, err
		}
		return done, nil
	}
	select {
	case slots <- struct{}{}:
		return acquired()
	default:
	}
	d.queueMu.Lock()
	// 首次尝试后可能已有槽位释放；不向已无需等待的调用报告队列满。
	select {
	case slots <- struct{}{}:
		d.queueMu.Unlock()
		return acquired()
	default:
	}
	if d.config.MaxQueued > 0 && d.queued >= d.config.MaxQueued {
		d.queueMu.Unlock()
		return nil, agentErrors.ErrDispatcherBusy
	}
	d.queued++
	d.queueMu.Unlock()
	defer func() { d.queueMu.Lock(); d.queued--; d.queueMu.Unlock() }()
	select {
	case slots <- struct{}{}:
		return acquired()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
