package workflow

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

// DurableConfig binds the graph to a host-controlled schema/code version.
// Bump Version when functions, state schemas, policies or nested runnables change;
// topology is fingerprinted automatically, Go closures cannot be fingerprinted.
type DurableConfig struct {
	// StateVersion and Components declare the host state and component versions;
	// a change prevents old runs from resuming.
	StateVersion  string            `json:"state_version,omitempty"`
	Components    map[string]string `json:"components,omitempty"`
	Store         durable.Store     `json:"-"`
	Version       string            `json:"version"`
	ApprovalNodes []string          `json:"approval_nodes"`
	// MaxNodeAttempts bounds how many times a single node may start before
	// completing across crashes or failures. Zero means unlimited; negative
	// values are rejected by CompileDurable. Resuming an active interrupt does
	// not consume an attempt. When exceeded, Run stops with an error wrapping
	// durable.ErrOperationAttention (D-06).
	MaxNodeAttempts int `json:"max_node_attempts,omitzero"`
}

// DurableGraph resumes at node boundaries. Branch routing is checkpointed
// separately from successful node output. Parallel branches checkpoint their
// individual results; recovery runs only branches without a committed result.
type DurableGraph[T any] struct {
	graph           *compiled[T]
	store           durable.Store
	version, plan   string
	stateVersion    string
	components      map[string]string
	approvals       map[string]bool
	maxNodeAttempts int
	beforeApprove   func(context.Context, string, *GraphSnapshot[T]) error
	resumeHandler   func(context.Context, string, *GraphSnapshot[T], json.RawMessage) (T, error)
	migration       MigrationPolicy[T]
}

// DurableOption configures durable graph behavior that depends on the state
// type T.
type DurableOption[T any] func(*DurableGraph[T])

// WithBeforeApprove calls fn inside the run lock before an approval takes
// effect, to verify whether external data changed during the pause (there is
// a window between the two lock acquisitions of Snapshot followed by Run). If
// fn returns an error or panics, the approval is rejected without changing the
// state, and approval can be retried later with the correct conditions. fn
// receives an independent copy of the latest checkpoint inside the lock;
// modifying it does not affect the run. When WithResumeHandler is configured,
// the human input is processed first, and this check then runs on a copy that
// includes the state to be saved.
func WithBeforeApprove[T any](fn func(ctx context.Context, id string, snap *GraphSnapshot[T]) error) DurableOption[T] {
	return func(d *DurableGraph[T]) { d.beforeApprove = fn }
}

// ApprovalRejectedError is the rejection when the WithBeforeApprove hook
// returns an error; the checkpoint is unchanged and still waiting. When the
// hook panics, *errors.PanicError is returned instead, which is not a
// rejection.
type ApprovalRejectedError struct{ Err error }

// Error implements the error interface.
func (e *ApprovalRejectedError) Error() string {
	if e == nil || e.Err == nil {
		return "批准前置校验拒绝"
	}
	return "批准前置校验拒绝: " + e.Err.Error()
}

// Unwrap returns the underlying rejection error.
func (e *ApprovalRejectedError) Unwrap() error { return e.Err }

// GraphSnapshot exposes continuation and business state without the storage envelope.
type GraphSnapshot[T any] struct {
	// Preview marks a transient node chunk. Its State is not committed and must
	// not be used as a resume checkpoint or a completed business result.
	Preview bool
	State   T
	Node    string
	Steps   int
	Routing bool
	// Key is the key Resume uses while waiting for approval; when Interrupts is
	// non-empty it is only the node intent key and cannot be used to respond; use
	// Interrupts[i].Key instead.
	Key     string
	Waiting bool
	Done    bool
	// Interrupts are the interrupts waiting for human input in the middle of node
	// execution, sorted by Key; empty while waiting for approval.
	Interrupts []InterruptPoint
	// Taint lists the sorted run-level untrusted source labels accumulated up to
	// this checkpoint. Read-only snapshot copy for approval UI and BeforeApprove.
	Taint []string
}

type graphState[T any] struct {
	Parallel   *parallelCheckpoint `json:"parallel,omitzero"`
	Node       string              `json:"node"`
	Routing    bool                `json:"routing"`
	State      T                   `json:"state"`
	Interrupts []InterruptPoint    `json:"interrupts,omitempty"`
	// KeyPlan records the original plan digest when a mid-node paused checkpoint
	// is upgraded via MigrationCompatible while preserving its execution Key.
	KeyPlan string `json:"key_plan,omitempty"`
	// Taint persists the run-level untrusted source labels across checkpoints.
	Taint []string `json:"taint,omitempty"`
	// NodeAttempts counts how many times the current node started without completing (D-06).
	NodeAttempts int `json:"node_attempts,omitzero"`
}

// DurableKey identifies this node/branch visit across retries. External effect
// services must deduplicate by this key or a stronger business request ID.
func DurableKey(ctx context.Context) string { return durable.ExecutionKey(ctx) }

func graphDigest(value any) string {
	data, _ := json.Marshal(value)
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

// CompileDurable validates cfg and compiles the graph into a recoverable DurableGraph.
func (g *Graph[T]) CompileDurable(ctx context.Context, cfg DurableConfig, opts ...DurableOption[T]) (*DurableGraph[T], error) {
	if cfg.Store == nil || cfg.Version == "" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "durable graph requires store and version")
	}
	if cfg.MaxNodeAttempts < 0 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "max node attempts must not be negative")
	}
	if strings.TrimSpace(cfg.StateVersion) != cfg.StateVersion {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "状态版本不能含首尾空白")
	}
	components := maps.Clone(cfg.Components)
	for name, version := range components {
		if name == "" || version == "" || strings.TrimSpace(name) != name || strings.TrimSpace(version) != version {
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "组件名和版本必须非空且无首尾空白")
		}
	}
	graph, err := g.compile(ctx)
	if err != nil {
		return nil, err
	}
	approvals := map[string]bool{}
	for _, node := range cfg.ApprovalNodes {
		if graph.nodes[node] == nil || approvals[node] {
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "unknown or duplicate approval node %q", node)
		}
		approvals[node] = true
	}
	branches := map[string][]string{}
	for name, branch := range graph.branches {
		branches[name] = slices.Sorted(maps.Keys(branch.targets))
	}
	parallel := map[string][]string{}
	// 只收录非零值策略：默认策略（全部成功、失败即取消）的摘要与引入本字段前一致，在途运行不受影响。
	completions := map[string]Completion{}
	for name, cfg := range graph.parallel {
		for _, branch := range cfg.Branches {
			parallel[name] = append(parallel[name], branch.Name)
		}
		if cfg.Completion != (Completion{}) {
			completions[name] = cfg.Completion
		}
	}
	descriptor := struct {
		Format       string
		Version      string
		Config       Config
		Nodes        []string
		Edges        map[string]string
		Branches     map[string][]string
		Approvals    map[string]bool
		Parallel     map[string][]string   `json:",omitempty"`
		Completions  map[string]Completion `json:",omitempty"`
		StateVersion string                `json:",omitempty"`
		Components   map[string]string     `json:",omitempty"`
	}{GraphFormatVersion, cfg.Version, graph.config, slices.Sorted(maps.Keys(graph.nodes)), graph.edges, branches, approvals, parallel, completions, cfg.StateVersion, components}
	d := &DurableGraph[T]{graph: graph, store: cfg.Store, version: cfg.Version, plan: graphDigest(descriptor), stateVersion: cfg.StateVersion, components: components, approvals: approvals, maxNodeAttempts: cfg.MaxNodeAttempts}
	for _, opt := range opts {
		if opt != nil {
			opt(d)
		}
	}
	if err := d.validateMigrationPolicy(); err != nil {
		return nil, err
	}
	return d, nil
}

func publicGraphSnapshot[T any](s *durable.Snapshot, state graphState[T]) *GraphSnapshot[T] {
	return &GraphSnapshot[T]{State: state.State, Node: state.Node, Steps: s.Next, Routing: state.Routing, Key: s.Key, Waiting: s.Waiting, Done: state.Node == constants.WorkflowEnd, Interrupts: slices.Clone(state.Interrupts), Taint: execscope.PublicTaint(state.Taint)}
}

// Run holds the Store's run lock until completion, failure or approval wait.
// initial is ignored on resume. The host must authorize approvalKey before
// supplying it; the key only binds the approval to this precise node visit.
// Effects are at least once if a process dies after the effect but before Save.
// Routers must be pure; they may repeat after a crash before routing is saved.
func (d *DurableGraph[T]) Run(ctx context.Context, id string, initial T, approvalKey string) (*GraphSnapshot[T], error) {
	if d == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "compiled durable graph and run ID are required")
	}
	return d.run(ctx, d.store, id, initial, approvalKey, nil, func(core.StreamChunk[*GraphSnapshot[T]]) error { return nil })
}

// resolveGraphRunID 选择持久图使用的根 RunID：优先保留上下文已有的观测 RunID、
// 父 Agent 用量上下文的 RunID 或根预算的 RootKey，避免子图派生执行键覆盖根 RunID
// 导致节点内 Agent 报根冲突；顶层独立运行时退回图运行 ID。
func resolveGraphRunID(ctx context.Context, graphID string) string {
	if runID := observe.RunIDFromContext(ctx); runID != "" {
		return runID
	}
	if inv, ok := usage.FromContext(ctx); ok && inv.RunID != "" {
		return inv.RunID
	}
	if ctrl, ok := budget.FromContext(ctx); ok {
		if root := ctrl.Configuration().RootKey; root != "" {
			return root
		}
	}
	return graphID
}

// run 把检查点与节点内持久操作都记在 store 中：独立运行时是 DurableConfig.Store，嵌套运行时是父操作日志的 Store。
func (d *DurableGraph[T]) run(ctx context.Context, store durable.Store, id string, initial T, approvalKey string, resumeInput json.RawMessage, emitChunk func(core.StreamChunk[*GraphSnapshot[T]]) error) (result *GraphSnapshot[T], err error) {
	ctx = observe.WithRunID(ctx, resolveGraphRunID(ctx, id))
	ctx = observe.WithWorkflowID(ctx, id)
	ctx, endGraph := observe.Start(ctx, observe.Event{Type: "graph", Path: "graph", WorkflowID: id})
	defer func() { endGraph(err, false) }()
	defer func() {
		if r := recover(); r != nil {
			err = execscope.RecoverPanicError(ctx, "workflow", "durable graph storage or serialization", r)
		}
	}()
	emit := func(event *core.StreamEvent) error {
		return emitChunk(core.StreamChunk[*GraphSnapshot[T]]{Event: event})
	}
	if d == nil || store == nil || id == "" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "compiled durable graph and run ID are required")
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	lockCtx, unlock, err := store.Lock(ctx, id)
	if err != nil {
		return nil, err
	}
	ctx = lockCtx
	defer func() {
		if e := unlock(); e != nil {
			err = errors.Join(err, e)
		}
	}()
	// 租约丢失时补上 ErrLeaseLost，调用方才能和自己取消区分开。
	defer func() { err = durable.JoinLeaseLost(lockCtx, err) }()
	var resumeTraceParent, resumeTraceState string
	checkpoint, err := store.Load(ctx, id)
	if errors.Is(err, os.ErrNotExist) {
		if approvalKey != "" {
			return nil, agentErrors.Newf(agentErrors.KindNotFound, "cannot approve a run that does not exist")
		}
		data, e := json.Marshal(graphState[T]{Node: d.graph.entry, State: initial, Taint: entryTaint(ctx)})
		if e != nil {
			return nil, e
		}
		tp, ts := observe.TraceParentFromContext(ctx)
		checkpoint = &durable.Snapshot{Version: d.version, Plan: d.plan, RunID: id, Data: data, TraceParent: tp, TraceState: ts}
		if err = store.Save(ctx, id, checkpoint); err != nil {
			return nil, err
		}
	} else if err != nil {
		return nil, err
	} else if checkpoint != nil && checkpoint.TraceParent != "" {
		resumeTraceParent, resumeTraceState = checkpoint.TraceParent, checkpoint.TraceState
		observe.AddRemoteSpanLink(ctx, resumeTraceParent, resumeTraceState)
	}
	if checkpoint != nil && (checkpoint.Version != d.version || checkpoint.Plan != d.plan) {
		migrated, merr := d.migrateCheckpoint(ctx, store, id, checkpoint)
		if merr != nil {
			return nil, merr
		}
		if migrated != nil {
			checkpoint = migrated
		}
	}
	state, err := d.decodeCheckpoint(id, checkpoint)
	if err != nil {
		return nil, err
	}
	result = publicGraphSnapshot(checkpoint, state)
	// 任何返回路径（含暂停、节点失败、路由失败与步数上限）都把累计污点交回外层。
	var rec *execscope.TaintRecorder
	defer func() {
		execscope.RecordTaint(ctx, state.Taint...)
		if rec != nil {
			execscope.RecordTaint(ctx, rec.Labels()...)
		}
	}()
	// Save using fresh snapshots; failed writes leave the last acknowledged state.
	// commit 保存快照，调用方保证 next.Data 是 nextState 的编码；save 用于状态变化后，先编码 nextState。
	commitWith := func(saveCtx context.Context, next durable.Snapshot, nextState graphState[T]) error {
		if tp, ts := observe.TraceParentFromContext(ctx); tp != "" {
			next.TraceParent, next.TraceState = tp, ts
		}
		if e := store.Save(saveCtx, id, &next); e != nil {
			return e
		}
		checkpoint = &next
		state = nextState
		result = publicGraphSnapshot(checkpoint, state)
		return nil
	}
	commit := func(next durable.Snapshot, nextState graphState[T]) error { return commitWith(ctx, next, nextState) }
	saveWith := func(saveCtx context.Context, next durable.Snapshot, nextState graphState[T]) error {
		data, e := json.Marshal(nextState)
		if e != nil {
			return e
		}
		next.Data = data
		return commitWith(saveCtx, next, nextState)
	}
	save := func(next durable.Snapshot, nextState graphState[T]) error { return saveWith(ctx, next, nextState) }
	// 中断等待恢复期间检查点保持等待：重新执行中途崩溃时仍可按“已回应”规则恢复。
	answered, answering := "", false
	if len(state.Interrupts) > 0 {
		if ctx, answered, answering, err = d.prepareInterruptResume(ctx, store, state.Interrupts, approvalKey, resumeInput); err != nil {
			return result, err
		}
		approvalKey = ""
	} else {
		if approvalKey != "" && (!checkpoint.Waiting || checkpoint.Key != approvalKey) {
			return result, ErrApprovalMismatch
		}
		if resumeInput != nil || (approvalKey != "" && d.resumeHandler != nil) {
			if approvalKey == "" || (resumeInput != nil && !json.Valid(resumeInput)) {
				return result, &ResumeRejectedError{Err: agentErrors.Newf(agentErrors.KindInvalidInput, "human input requires a waiting key and valid JSON")}
			}
			next, updated, e := d.applyResume(ctx, id, checkpoint, resumeInput)
			if e != nil {
				return result, e
			}
			if d.beforeApprove != nil {
				if err = d.checkBeforeApprove(ctx, id, &next); err != nil {
					return result, err
				}
			}
			if err = ctx.Err(); err != nil {
				return result, err
			}
			next.Approved, next.Waiting = true, false
			if err = save(next, updated); err != nil {
				return result, err
			}
			approvalKey = ""
		} else if approvalKey != "" && d.beforeApprove != nil {
			if err = d.checkBeforeApprove(ctx, id, checkpoint); err != nil {
				return result, err
			}
		}
	}
	for state.Node != constants.WorkflowEnd {
		if err = ctx.Err(); err != nil {
			return result, err
		}
		if state.Routing {
			var routingInput graphState[T]
			if err = json.Unmarshal(checkpoint.Data, &routingInput); err != nil {
				return result, err
			}
			target, e := d.route(execscope.WithInheritedTaint(ctx, state.Taint), state.Node, routingInput.State)
			if e != nil {
				return result, e
			}
			nextState := state
			nextState.Node = target
			nextState.Routing = false
			if err = save(*checkpoint, nextState); err != nil {
				return result, err
			}
			continue
		}
		if checkpoint.Next >= d.graph.config.MaxSteps {
			return result, fmt.Errorf("%w: limit %d", ErrWorkflowMaxSteps, d.graph.config.MaxSteps)
		}
		// 意图快照只改位置与键，状态沿用 checkpoint.Data，不重新编码。
		intent := *checkpoint
		keyPlan := d.plan
		if state.KeyPlan != "" {
			keyPlan = state.KeyPlan
		}
		intent.Key = graphDigest([]any{id, keyPlan, state.Node, checkpoint.Next})
		if d.approvals[state.Node] && !intent.Approved {
			if approvalKey == intent.Key {
				intent.Approved = true
				intent.Waiting = false
				approvalKey = ""
			} else {
				intent.Waiting = true
				if err = commit(intent, state); err != nil {
					return result, err
				}
				if err = emit(&core.StreamEvent{Type: "approval_required", Step: state.Node}); err != nil {
					return result, err
				}
				return result, durable.ErrApprovalRequired
			}
		}
		if d.maxNodeAttempts > 0 && !answering {
			if state.NodeAttempts >= d.maxNodeAttempts {
				return result, fmt.Errorf("node %q exceeded max attempts (%d): %w", state.Node, d.maxNodeAttempts, durable.ErrOperationAttention)
			}
			nextState := state
			nextState.NodeAttempts++
			if err = save(intent, nextState); err != nil {
				return result, err
			}
		} else {
			if err = commit(intent, state); err != nil {
				return result, err
			}
		}
		// Decode afresh to prevent mutable node inputs from modifying checkpoint data
		// or the state returned on a failed execution.
		var input graphState[T]
		if err = json.Unmarshal(checkpoint.Data, &input); err != nil {
			return result, err
		}
		if err = emit(&core.StreamEvent{Type: "node_start", Step: state.Node}); err != nil {
			return result, err
		}
		node := d.graph.nodes[state.Node]
		nodeName := state.Node
		// 节点本身成功但随后 ctx 结束时，流式执行层会丢弃结果；在这里留下结果以便照常记入检查点。
		var returned *T
		runner := core.NewStreamRunnable(core.StreamModeSteps, func(ctx context.Context, in T, done func(core.StreamChunk[T]) error) error {
			var out T
			var e error
			if cfg, ok := d.graph.parallel[nodeName]; ok {
				out, e = runDurableParallel(ctx, in, cfg, d.graph.config.MaxConcurrency, state.Parallel,
					func(saveCtx context.Context, progress *parallelCheckpoint) error {
						nextState := state
						nextState.Parallel = progress
						return saveWith(saveCtx, *checkpoint, nextState)
					}, func(event *core.StreamEvent) error {
						copy := *event
						copy.Step = nodeName + "/" + event.Step
						return emit(&copy)
					})
			} else {
				out, e = node(ctx, in, func(chunk core.StreamChunk[T]) error {
					var event *core.StreamEvent
					if chunk.Event != nil {
						copy := *chunk.Event
						copy.Step = nodeName
						if chunk.Event.Step != "" {
							copy.Step += "/" + chunk.Event.Step
						}
						event = &copy
					}
					preview := publicGraphSnapshot(checkpoint, state)
					preview.State = chunk.Data
					preview.Preview, preview.Done, preview.Waiting = true, false, false
					return emitChunk(core.StreamChunk[*GraphSnapshot[T]]{Data: preview, Event: event})
				})
			}
			if e != nil {
				return e
			}
			returned = &out
			return done(core.StreamChunk[T]{Done: true, Data: out})
		})
		nodeTaint := execscope.MergeTaint(state.Taint, entryTaint(ctx))
		stepCtx := execscope.WithGraphStep(ctx, execscope.GraphInputOrigin(ctx), checkpoint.Next > 0)
		baseNodeCtx := durable.AllowInterrupt(durable.WithJournal(durable.WithExecutionKey(stepCtx, intent.Key), store))
		var taintCtx context.Context
		taintCtx, rec = execscope.WithIsolatedTaintRecorder(execscope.WithInheritedTaint(baseNodeCtx, nodeTaint))
		if resumeTraceParent != "" {
			taintCtx = observe.WithRemoteSpanLink(taintCtx, resumeTraceParent, resumeTraceState)
			resumeTraceParent, resumeTraceState = "", ""
		}
		nodeCtx, endNode := observe.Start(taintCtx, observe.Event{Type: "node", Path: nodeName, OperationKey: intent.Key})
		output, e := runner.Invoke(nodeCtx, input.State)
		endNode(e, false)
		late := ctx.Err()
		if e != nil && returned != nil && late != nil {
			output, e = *returned, nil
		}
		if e != nil {
			if points, ok := interruptPoints(durable.Waits(e)); ok && ctx.Err() == nil {
				waiting := *checkpoint
				waiting.Waiting = true
				paused := state
				paused.Interrupts = points
				paused.Taint = execscope.MergeTaint(nodeTaint, rec.Labels())
				if err = save(waiting, paused); err != nil {
					return result, err
				}
				if i := slices.IndexFunc(points, func(p InterruptPoint) bool { return p.Key == answered && p.Rejected }); answered != "" && i >= 0 {
					var rejected error = agentErrors.Newf(agentErrors.KindInvalidInput, "中断输入被拒绝：%s", points[i].Reason)
					if cause := waitCause(durable.Waits(e)); cause != nil {
						rejected = fmt.Errorf("%w: %w", rejected, cause)
					}
					return result, &ResumeRejectedError{Err: rejected}
				}
				if err = emit(&core.StreamEvent{Type: "interrupt_required", Step: nodeName}); err != nil {
					return result, err
				}
				return result, durable.ErrApprovalRequired
			}
			return result, fmt.Errorf("node %q: %w", state.Node, e)
		}
		answered, answering = "", false
		next := *checkpoint
		next.Next++
		next.Key = ""
		next.Approved = false
		next.Waiting = false
		// 节点已返回，副作用已经生效：调用方此时取消也要记下结果，否则恢复时会重跑节点。
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), constants.DurableCompletionSaveTimeout)
		err = saveWith(saveCtx, next, graphState[T]{Node: state.Node, Routing: true, State: output, Taint: execscope.MergeTaint(nodeTaint, rec.Labels())})
		cancel()
		if err != nil || late != nil {
			return result, errors.Join(err, late)
		}
		if err = emit(&core.StreamEvent{Type: "node_end", Step: nodeName}); err != nil {
			return result, err
		}
	}
	return result, nil
}

func (d *DurableGraph[T]) checkBeforeApprove(ctx context.Context, id string, checkpoint *durable.Snapshot) (err error) {
	defer func() {
		if r := recover(); r != nil {
			err = execscope.RecoverPanicError(ctx, "workflow", "批准前置校验", r)
		}
	}()
	// 重新解码出独立副本，避免钩子修改的状态随后续 Save 写入检查点。
	state, err := d.decodeCheckpoint(id, checkpoint)
	if err != nil {
		return err
	}
	if err = d.beforeApprove(ctx, id, publicGraphSnapshot(checkpoint, state)); err != nil {
		return &ApprovalRejectedError{Err: err}
	}
	return nil
}

func (d *DurableGraph[T]) decodeCheckpoint(id string, checkpoint *durable.Snapshot) (state graphState[T], err error) {
	defer func() {
		if r := recover(); r != nil {
			err = agentErrors.NewPanicError("checkpoint decoding", r)
		}
	}()
	if checkpoint == nil || checkpoint.Plan != d.plan || checkpoint.Version != d.version || checkpoint.RunID != id || checkpoint.Next < 0 || checkpoint.Next > d.graph.config.MaxSteps || json.Unmarshal(checkpoint.Data, &state) != nil || state.NodeAttempts < 0 {
		return state, agentErrors.Newf(agentErrors.KindInvalidInput, "checkpoint does not match versioned graph or is corrupt")
	}
	if state.Node != constants.WorkflowEnd && d.graph.nodes[state.Node] == nil {
		return state, agentErrors.Newf(agentErrors.KindInvalidInput, "checkpoint contains unknown node")
	}
	if err = d.validateContinuation(id, checkpoint, state); err != nil {
		return state, err
	}
	return state, nil
}

// Snapshot loads and validates a continuation without executing it. It takes the
// run lock and may wait for active work; use a bounded context for status reads.
func (d *DurableGraph[T]) Snapshot(ctx context.Context, id string) (out *GraphSnapshot[T], err error) {
	if d == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "compiled durable graph and run ID are required")
	}
	return d.snapshot(ctx, d.store, id)
}

func (d *DurableGraph[T]) snapshot(ctx context.Context, store durable.Store, id string) (out *GraphSnapshot[T], err error) {
	if store == nil || id == "" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "compiled durable graph and run ID are required")
	}
	lockCtx, unlock, err := store.Lock(ctx, id)
	if err != nil {
		return nil, err
	}
	ctx = lockCtx
	defer func() {
		if e := unlock(); e != nil {
			err = errors.Join(err, e)
		}
	}()
	cp, err := store.Load(ctx, id)
	if err != nil {
		return nil, err
	}
	if cp != nil && (cp.Version != d.version || cp.Plan != d.plan) {
		migrated, merr := d.buildMigratedCheckpoint(ctx, id, cp)
		if merr != nil {
			return nil, merr
		}
		if migrated != nil {
			cp = migrated
		}
	}
	state, err := d.decodeCheckpoint(id, cp)
	if err != nil {
		return nil, err
	}
	return publicGraphSnapshot(cp, state), nil
}

func (d *DurableGraph[T]) validateContinuation(id string, cp *durable.Snapshot, state graphState[T]) error {
	if err := d.validateContinuationMetadata(id, cp, graphState[json.RawMessage]{Node: state.Node, Routing: state.Routing, Parallel: state.Parallel, Interrupts: state.Interrupts, KeyPlan: state.KeyPlan, NodeAttempts: state.NodeAttempts}); err != nil {
		return err
	}
	if state.Parallel != nil {
		return validateParallel(d.graph.parallel[state.Node], state.Parallel)
	}
	return nil
}

// validateContinuationMetadata 是执行与只读诊断共用的续跑结构校验，不解码业务状态。
func (d *DurableGraph[T]) validateContinuationMetadata(id string, cp *durable.Snapshot, state graphState[json.RawMessage]) error {
	if state.NodeAttempts < 0 {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "corrupt graph node attempts")
	}
	interrupted := len(state.Interrupts) > 0
	if state.Parallel != nil {
		cfg, ok := d.graph.parallel[state.Node]
		if !ok || state.Routing || cp.Key == "" || (cp.Waiting && !interrupted) || (d.approvals[state.Node] && !cp.Approved) {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "corrupt parallel continuation")
		}
		if err := validateParallelStructure(cfg, state.Parallel); err != nil {
			return err
		}
	}
	if state.Routing && (state.Node == constants.WorkflowEnd || cp.Next == 0) {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "corrupt graph routing position")
	}
	if state.Node == constants.WorkflowEnd && cp.Next == 0 {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "corrupt graph completion position")
	}
	if state.Routing || state.Node == constants.WorkflowEnd {
		if cp.Key != "" || state.KeyPlan != "" || cp.Waiting || cp.Approved || interrupted {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "corrupt completed node intent")
		}
		return nil
	}
	if interrupted {
		// 中断等待：节点已开始执行；审批节点必须已获批准。
		if !cp.Waiting || cp.Key == "" || (d.approvals[state.Node] && !cp.Approved) {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "corrupt graph interrupt state")
		}
		for _, p := range state.Interrupts {
			if p.Key == "" || p.ID == "" || !json.Valid(p.Info) {
				return agentErrors.Newf(agentErrors.KindInvalidInput, "corrupt graph interrupt state")
			}
		}
	} else {
		if cp.Waiting && cp.Approved {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "corrupt graph approval state")
		}
		if cp.Waiting || cp.Approved {
			if !d.approvals[state.Node] || cp.Key == "" {
				return agentErrors.Newf(agentErrors.KindInvalidInput, "corrupt graph approval binding")
			}
		}
	}
	if cp.Key == "" && state.KeyPlan != "" {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "corrupt graph execution key")
	}
	keyPlan := d.plan
	if state.KeyPlan != "" {
		keyPlan = state.KeyPlan
	}
	expected := graphDigest([]any{id, keyPlan, state.Node, cp.Next})
	if cp.Key != "" && cp.Key != expected {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "corrupt graph execution key")
	}
	return nil
}

func (d *DurableGraph[T]) route(ctx context.Context, name string, state T) (target string, err error) {
	defer func() {
		if r := recover(); r != nil {
			err = execscope.RecoverPanicError(ctx, "workflow", fmt.Sprintf("branch %q", name), r)
		}
	}()
	target = d.graph.edges[name]
	if branch, ok := d.graph.branches[name]; ok {
		target, err = branch.choose(ctx, state)
		if err != nil {
			return "", fmt.Errorf("branch %q: %w", name, err)
		}
		if !branch.targets[target] {
			return "", agentErrors.Newf(agentErrors.KindInternal, "branch %q selected undeclared destination %q", name, target)
		}
	}
	if err = ctx.Err(); err != nil {
		return "", err
	}
	return target, nil
}
