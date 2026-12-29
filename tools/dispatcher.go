package tools

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"sync"
	"time"

	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/tools/toolargs"
)

// DispatchConfig is immutable after construction. Tools must honor context.
// No implicit retries or background timeout workers.
type DispatchConfig struct {
	// MaxAttempts bounds explicit resume attempts for a journaled CallID.
	// Default 3. No retries occur inside a single Invoke.
	// Tools that do not declare a DurableOperationPolicy rerun failed and
	// interrupted calls on resume only when the host confirms them ReadOnly in
	// MetadataOverrides; other calls may already have taken effect, so they
	// fail closed until a ReconcilableTool, a declared policy or the host
	// settles them.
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
	// is bounded only by the host and root budget ctx. A call replaced through
	// PreSubstitute runs under the substitute tool's own timeout; the replaced
	// tool's timeout covers only the validation and authorization before it.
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
	// MetadataOverrides registers, per tool name, the host's governance
	// metadata; see MetadataOverride. It is the only way to lower the
	// DangerHigh a Remote tool otherwise gets. An unknown tool name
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

// DurablePolicyOverride lets the host override a tool's durable retry and
// reconciliation policy in MetadataOverride, taking precedence over
// DurablePolicyProvider, DurableCallPolicyProvider, and ReconcilableTool.
// MaxAttempts == 0 inherits DispatchConfig.MaxAttempts; negative values are
// rejected by Validate. A tool's own Resumable declaration is kept, so an
// override never makes a subflow's wait unrecoverable.
type DurablePolicyOverride struct {
	MaxAttempts      int  `json:"max_attempts,omitzero"`
	RetryFailed      bool `json:"retry_failed,omitzero"`
	RetryInterrupted bool `json:"retry_interrupted,omitzero"`
	DisableReconcile bool `json:"disable_reconcile,omitzero"`
}

// MetadataOverride is the host's registered governance metadata for one tool.
// It replaces the tool's self-reported values as a whole. ReadOnly,
// ConcurrentSafe and a Danger below DangerHigh take effect only through an
// override: a tool's own claim is ignored. An override is also the only way to
// clear a self-reported UntrustedOutput, and leaving UntrustedOutput false
// clears it, so keep it true when confirming a tool that reads untrusted data.
//
// In-process Go tools are linked into the host binary and their
// DurablePolicyProvider/ReconcilableTool implementations are trusted by default;
// set DurablePolicy to override or tighten third-party tool recovery behavior.
type MetadataOverride struct {
	Danger          interfaces.DangerLevel `json:"danger_level"`
	ReadOnly        bool                   `json:"read_only,omitzero"`
	PermissionScope string                 `json:"permission_scope,omitempty"`
	UntrustedOutput bool                   `json:"untrusted_output,omitzero"`
	ConcurrentSafe  bool                   `json:"concurrent_safe,omitzero"`
	DurablePolicy   *DurablePolicyOverride `json:"durable_policy,omitempty"`
}

// Validate reports an invalid Danger level or invalid DurablePolicy override.
func (o MetadataOverride) Validate() error {
	if !slices.Contains(dangerLevels, o.Danger) {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "覆盖风险等级 %q 无效", o.Danger)
	}
	if o.DurablePolicy != nil && o.DurablePolicy.MaxAttempts < 0 {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "覆盖持久尝试上限 %d 不能为负", o.DurablePolicy.MaxAttempts)
	}
	return nil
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
	modelSchema     string
	resolved        *toolargs.Schema
	version         string
	policy          *durable.OperationPolicy
	durableOverride *DurablePolicyOverride
	timeout         time.Duration
	metadata        interfaces.ToolMetadata
	// hostConfirmed 在构造时与 metadata 一并固化，之后改宿主的覆盖表不影响它。
	hostConfirmed bool
	binding       ToolBinding
	writeback     *writebackEntry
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
	// immutableCells 是任一输出绑定声明为不可变的单元，构造后只读。
	immutableCells map[state.CellRef]bool
}

// NewDispatcher validates cfg and creates a Dispatcher over registry.
func NewDispatcher(registry *Registry, cfg DispatchConfig) (dispatcher *Dispatcher, err error) {
	defer func() {
		if v := recover(); v != nil {
			dispatcher = nil
			err = agentErrors.NewPanicError("工具元数据", v)
		}
	}()
	var errs []error
	if registry == nil {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "tool registry is required"))
	}
	if cfg.MaxAttempts == 0 {
		cfg.MaxAttempts = shared.DefaultDispatcherAttempts
	}
	if cfg.MaxConcurrency < 0 || cfg.Timeout < 0 || cfg.MaxAttempts < 1 || cfg.MaxAdmissionConcurrency < 0 || cfg.MaxQueued < 0 || (cfg.Pipeline != nil && cfg.Pipeline.ApprovalTimeout < 0) {
		errs = append(errs, agentErrors.Newf(agentErrors.KindInvalidConfig, "tool concurrency, timeout and queue limits must not be negative"))
	}
	if cfg.Pipeline != nil {
		if perr := cfg.Pipeline.prepare(); perr != nil {
			errs = append(errs, perr)
		}
	}
	if len(errs) > 0 {
		if len(errs) == 1 {
			return nil, errs[0]
		}
		return nil, errors.Join(errs...)
	}
	d := &Dispatcher{entries: map[string]dispatchEntry{}, config: cfg, immutableCells: map[state.CellRef]bool{}}
	if cfg.MaxConcurrency > 0 {
		d.slots = make(chan struct{}, cfg.MaxConcurrency)
	}
	if cfg.MaxAdmissionConcurrency > 0 {
		d.admissionSlots = make(chan struct{}, cfg.MaxAdmissionConcurrency)
	}
	for _, tool := range registry.List() {
		if nilTool(tool) {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "nil tool")
		}
		name := tool.Name()
		if strings.TrimSpace(name) != name || name == "" {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "invalid tool name")
		}
		if _, ok := d.entries[name]; ok {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "duplicate tool %q", name)
		}
		raw := tool.ArgsSchema()
		resolved, e := toolargs.Compile(raw)
		if e != nil {
			return nil, fmt.Errorf("tool %q schema: %w", name, e)
		}
		if resolved.Type() != "object" {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "tool %q schema must have type object", name)
		}
		meta := governedMetadata(interfaces.DescribeTool(tool), cfg.MetadataOverrides, name)
		entry := dispatchEntry{tool: tool, name: name, description: tool.Description(), schema: raw, modelSchema: raw, resolved: resolved, timeout: cfg.Timeout, metadata: meta}
		if ov, ok := cfg.MetadataOverrides[name]; ok {
			entry.hostConfirmed = true
			if ov.DurablePolicy != nil {
				cp := *ov.DurablePolicy
				entry.durableOverride = &cp
			}
		}
		if meta.Timeout > 0 {
			entry.timeout = meta.Timeout
		} else if meta.Timeout < 0 {
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "tool %q timeout must not be negative", name)
		}
		entry.version = meta.IntentVersion
		if v, ok := unwrapToolAs[DurablePolicyProvider](tool); ok {
			policy := v.DurableOperationPolicy()
			if policy.MaxAttempts < 1 {
				return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "tool attempt policy required")
			}
			entry.policy = &policy
		}
		if meta.Interruptible {
			if entry.policy != nil {
				return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "工具 %q 不能同时声明持久策略与可中断", name)
			}
			if entry.version == "" {
				return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "可中断工具 %q 必须声明版本", name)
			}
			// MaxAttempts 为 1：只允许从等待中重入，崩溃留下的 pending 仍交给宿主处理。
			policy := durable.OperationPolicy{Resumable: true, MaxAttempts: 1}
			entry.policy = &policy
		}
		d.entries[name] = entry
		d.names = append(d.names, name)
	}
	slices.Sort(d.names)
	var postErrs []error
	if oerr := d.checkOverrides(); oerr != nil {
		postErrs = append(postErrs, oerr)
	}
	if berr := d.checkBindings(); berr != nil {
		postErrs = append(postErrs, berr)
	}
	if werr := d.checkWriteback(); werr != nil {
		postErrs = append(postErrs, werr)
	}
	if len(postErrs) == 1 {
		return nil, postErrs[0]
	}
	if len(postErrs) > 1 {
		return nil, errors.Join(postErrs...)
	}
	return d, nil
}

// governedMetadata 合并宿主登记值与自报元数据：收紧治理的自报值保留，放宽的
// （只读、可并发、低于高危的风险等级）只认登记值；远程工具未登记时按最严处理。
func governedMetadata(meta interfaces.ToolMetadata, overrides map[string]MetadataOverride, name string) interfaces.ToolMetadata {
	if o, ok := overrides[name]; ok {
		meta.Danger, meta.ReadOnly, meta.PermissionScope, meta.UntrustedOutput = o.Danger, o.ReadOnly, o.PermissionScope, o.UntrustedOutput
		meta.ConcurrentSafe = o.ConcurrentSafe
		return meta
	}
	meta.ReadOnly, meta.ConcurrentSafe = false, false
	// 非只读工具未声明等级时，风险上限按高危裁决，自报低危或中危都会放宽它。
	if meta.Danger == interfaces.DangerLow || meta.Danger == interfaces.DangerMedium {
		meta.Danger = ""
	}
	if meta.Remote {
		meta.Danger, meta.PermissionScope, meta.UntrustedOutput = interfaces.DangerHigh, "", true
	}
	return meta
}

var dangerLevels = []interfaces.DangerLevel{interfaces.DangerLow, interfaces.DangerMedium, interfaces.DangerHigh, interfaces.DangerCritical}

func (d *Dispatcher) checkOverrides() error {
	for _, name := range slices.Sorted(maps.Keys(d.config.MetadataOverrides)) {
		o := d.config.MetadataOverrides[name]
		if d.entries[name].tool == nil {
			return agentErrors.Newf(agentErrors.KindInvalidConfig, "元数据覆盖登记了未注册的工具 %q", name)
		}
		if err := o.Validate(); err != nil {
			return agentErrors.Wrapf(err, agentErrors.KindInvalidConfig, "工具 %q 元数据覆盖无效", name)
		}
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
// Tools implementing interfaces.ValidatableTool must keep Validate pure (no IO
// or side effects), as validation runs before authorization (G-10). A call
// already completed in the journal replays even if Validate now rejects it.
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
			err = execscope.RecoverPanicError(ctx, "tools.Dispatcher", fmt.Sprintf("工具 %q", req.Name), v)
		}
	}()
	if d == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "dispatcher is required")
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
	ctx, endTool = observe.Start(ctx, observe.Event{Type: "tool", Path: req.Name, OperationKey: input.ExecutionKey, CallID: input.CallID, HostConfirmed: entry.hostConfirmed})
	releaseAdmission, err := d.acquireSlot(ctx, d.admissionSlots)
	if err != nil {
		return nil, err
	}
	defer releaseAdmission()
	// 结果回调使用不含单次超时的 ctx：推迟回调时整轮结束才触发，不应因等待兄弟调用而超时。
	resultCtx := ctx
	if controller, ok := budget.FromContext(ctx); ok && controller.Configuration().DeadlineUnixMilli > 0 {
		// 根截止时间不约束回调；只换掉取消与截止，本次调用的值（推迟标记、重入检查、执行键）照常保留。
		resultCtx = valuesCtx{Context: caller, values: ctx}
	}
	// 单次超时约束校验、授权、日志读写与执行，在管线准入阶段（含等待人工审批）暂停计时。
	var deadline time.Time
	if entry.timeout > 0 {
		// wallclock: 工具单次执行超时按单调墙钟计算。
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
		if admitted != nil && admitted.substitutedFor != "" {
			// 执行的是目标工具，执行阶段按它自己的超时计时；此前的校验与授权已消耗原调用的额度。
			deadline = time.Time{}
			if timeout := admitted.entry.timeout; timeout > 0 {
				// wallclock: 替代工具的执行超时按单调墙钟计算。
				deadline = time.Now().Add(timeout)
			}
		}
	}
	releaseAdmission()
	// 在进入 durable.Do 前等待：排队取消不应留下 pending 操作；日志回放和拒绝不占执行槽位。
	if argResult == nil && admitted != nil && admitted.rejected == nil {
		var releaseExecution func()
		releaseExecution, releaseWriteback, err = d.acquireExecutionResources(ctx, ms, admitted, &deadline)
		if err != nil {
			return nil, err
		}
		defer releaseExecution()
		defer releaseWriteback()
	}
	ectx, ecancel := withCallDeadline(ctx, deadline)
	defer ecancel()
	runOnce := func(callCtx context.Context, admitted *admission) (*interfaces.ToolOutput, []string, error) {
		if err := callCtx.Err(); err != nil {
			return nil, nil, err
		}
		if argResult != nil {
			return argResult, nil, nil
		}
		if admitted == nil {
			return nil, nil, agentErrors.Newf(agentErrors.KindInvalidInput, "tool %q: journaled call is no longer completed", req.Name)
		}
		recCtx, rec := execscope.WithTaintRecorder(callCtx)
		result, e := d.execute(recCtx, admitted, settled, recoverArgs)
		if admitted.rejected == nil {
			result = labelUntrusted(admitted.entry, result)
		}
		return result, rec.Labels(), e
	}
	var extraTaints []string
	if input.CallID == "" {
		if durable.HasJournal(ctx) && ((admitted != nil && !admitted.entry.metadata.ReadOnly) || !entry.metadata.ReadOnly) {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "tool %q: durable execution of non-read-only tool requires CallID", req.Name)
		}
		out, extraTaints, err = runOnce(ectx, admitted)
	} else {
		out, writeback, replayed, extraTaints, err = d.invokeDurable(ctx, ectx, ms, entry, input, admitted, argResult, recoverArgs, releaseWriteback, emit, runOnce)
	}
	if err != nil {
		return nil, err
	}
	absorbTaints(ctx, out, extraTaints)
	result := DispatchResult{Name: req.Name, CallID: input.CallID, ExecutionKey: input.ExecutionKey, Args: input.Args, Output: out, Replayed: replayed, Writeback: writeback}
	if err = d.deliverOrDefer(caller, resultCtx, deferred, result, emit, endTool, &handedOff); err != nil {
		return nil, err
	}
	return out, nil
}

func checkDurableBudget(ctx context.Context, toolName string) error {
	if controller, ok := budget.FromContext(ctx); ok && durable.HasJournal(ctx) && !controller.IsDurable() {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "持久工具执行需要持久根预算")
	}
	return nil
}

func (d *Dispatcher) prepareCallInput(ctx context.Context, req ToolRequest) (context.Context, dispatchEntry, interfaces.ToolInput, error) {
	entry, ok := d.entries[req.Name]
	if !ok {
		return ctx, dispatchEntry{}, interfaces.ToolInput{}, agentErrors.Newf(agentErrors.KindNotFound, "unknown tool %q", req.Name)
	}
	if req.Input == nil || req.Input.Args == nil {
		return ctx, dispatchEntry{}, interfaces.ToolInput{}, agentErrors.Newf(agentErrors.KindInvalidInput, "tool %q requires object arguments", req.Name)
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
	if input.CallID == "" && durable.HasJournal(ctx) && !entry.metadata.ReadOnly {
		return ctx, dispatchEntry{}, interfaces.ToolInput{}, agentErrors.Newf(agentErrors.KindInvalidInput, "tool %q: durable execution of non-read-only tool requires CallID", req.Name)
	}
	return ctx, entry, input, nil
}

// validateAndBindInputs 在校验之前完成输入绑定注入；参数错误结果与正常执行走同一授权、事件和日志路径，只是不调用工具。
func validateAndBindInputs(vctx context.Context, ms *state.MechanicalState, entry dispatchEntry, input *interfaces.ToolInput, settled *settledSet) ([]state.StateCell, *interfaces.ToolOutput, error) {
	pinned, err := bindInputs(vctx, ms, entry, input)
	if err == nil {
		if err = entry.resolved.Validate(input.Args); err != nil {
			message := err.Error()
			if detail, ok := err.(*agentErrors.Error); ok {
				message = detail.Message
			}
			err = &ArgumentError{Message: fmt.Sprintf("tool %q arguments: %s", entry.name, message), Err: err}
		} else if custom, ok := unwrapToolAs[interfaces.ValidatableTool](entry.tool); ok {
			if err = custom.Validate(vctx, input); err == nil {
				if err = entry.resolved.Validate(input.Args); err != nil {
					return nil, nil, err
				}
			} else if done, e := completedCall(vctx, input.CallID); e != nil {
				return nil, nil, e
			} else if done != nil {
				// 自定义校验可能依赖工具自己改变过的外部状态（如删除后文件已不存在），不能挡住已完成调用的回放；
				// 记录本身就是参数错误结果时沿用本次校验错误。
				if out, _, _, _, e := decodeJournaledOutput(done.Value); e != nil {
					return nil, nil, e
				} else if _, isArg := argumentResultMessage(out); !isArg {
					err = nil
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

func (d *Dispatcher) acquireExecutionResources(ctx context.Context, ms *state.MechanicalState, admitted *admission, deadline *time.Time) (func(), func(), error) {
	resume, err := pauseClock(deadline)
	if err != nil {
		return nil, nil, err
	}
	// 先获取热点写回锁、再占用全局执行槽位，避免等待同一写回键的调用占满并发槽位引发队头阻塞。
	w, err := prepareWriteback(admitted)
	if err != nil {
		return nil, nil, err
	}
	releaseWriteback := func() {}
	keys := d.outputLockKeys(ms, admitted)
	if w != nil {
		keys = append(keys, w.lockKeys()...)
	}
	if len(keys) > 0 {
		unlock, lockErr := d.writebackLocks.lock(ctx, keys)
		if lockErr != nil {
			return nil, nil, lockErr
		}
		releaseWriteback = unlock
	}
	if admitted.substitutedFor == "" {
		// 准入之后可能已有并发调用写入不可变单元，持锁后复查，避免产生副作用后才写不进单元。
		if conflict := immutableConflict(ms, admitted.entry); conflict != "" {
			admitted.rejected = Rejected(conflict, nil)
			resume()
			return func() {}, releaseWriteback, nil
		}
	}
	releaseExecution, err := d.acquireSlot(ctx, d.slots)
	if err != nil {
		releaseWriteback()
		return nil, nil, err
	}
	resume()
	// 复核在日志之外：状态失效即中止，不留 pending 记录，恢复后重新绑定与审批。
	if err = recheckFresh(ctx, admitted); err != nil {
		releaseWriteback()
		releaseExecution()
		return nil, nil, err
	}
	// 审批等待或排队期间授权作用域可能过期，在进入 durable.Do 前复查，避免写入 failed 持久记录阻碍续约后恢复。
	if denied, reason := checkAuthorityScope(ctx, admitted.entry.name, admitted.entry.metadata); denied {
		observe.SetPolicy(ctx, "authority_scope", "")
		releaseWriteback()
		releaseExecution()
		return nil, nil, authDenied(admitted.entry.name, "工具 %q 被授权作用域拒绝：%s", admitted.entry.name, reason)
	}
	return releaseExecution, releaseWriteback, nil
}

// AsRunnable adapts the Dispatcher as a core.StreamRunnable that emits tool execution events.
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

// Tools returns wrappers suitable for builder.Spec.Tools. They use the same
// dispatcher limits, validation and authorization as AsRunnable, without retry.
// A wrapper supports concurrent calls (builder.LoopConfig.ParallelToolCalls) only when
// DispatchConfig.MetadataOverrides confirms ConcurrentSafe for the tool; one
// unconfirmed tool in a round makes the whole round sequential.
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
func (t *dispatchedTool) GoAgentDispatchedTool(execscope.DispatchedToken) {
}

func (t *dispatchedTool) GoAgentDispatcher(execscope.DispatchedToken) *Dispatcher {
	return t.d
}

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

// valuesCtx 的取消与截止取自内嵌的 Context，值取自 values。
type valuesCtx struct {
	context.Context
	values context.Context
}

func (c valuesCtx) Value(key any) any { return c.values.Value(key) }

// pauseClock 暂停单次超时计时，resume 按剩余时长顺延；零值截止时间不计时。
func pauseClock(deadline *time.Time) (resume func(), err error) {
	if deadline.IsZero() {
		return func() {}, nil
	}
	// wallclock: 单次超时截止时间按墙钟生成，剩余时长同用墙钟。
	remaining := time.Until(*deadline)
	if remaining <= 0 {
		return nil, context.DeadlineExceeded
	}
	// wallclock: 准入暂停后按单调墙钟恢复剩余超时。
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
		return nil, ErrDispatcherBusy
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
