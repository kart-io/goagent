package durable

import (
	"context"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

type journalContext struct{}

type replayOnlyContext struct{}

// WithReplayOnly restricts Do in the derived context to replaying completed
// records, without calling run or Reconcile. Host callbacks, authorization
// logic, and code that accesses storage directly must still ensure on their own
// that they are read-only.
func WithReplayOnly(ctx context.Context) context.Context {
	return context.WithValue(ctx, replayOnlyContext{}, true)
}

// WithJournal binds child operations to a host-owned store. An execution key
// must also be present. Records contain outputs and hashes of inputs, not inputs.
func WithJournal(ctx context.Context, store Store) context.Context {
	return context.WithValue(ctx, journalContext{}, store)
}

// JournalStore returns the journal Store bound to ctx, or nil if there is none.
// Nested subflows use it to write their state into the same Store as the parent
// journal.
func JournalStore(ctx context.Context) Store {
	if ctx == nil {
		return nil
	}
	if s, _ := ctx.Value(journalContext{}).(Store); s != nil {
		return s
	}
	if view, ok := execscope.Find[interface{ JournalStore() Store }](ctx); ok {
		return view.JournalStore()
	}
	return nil
}

// HasJournal reports whether Do in ctx journals operations: ctx carries both
// a journal Store and an execution key. Otherwise Do just calls run.
func HasJournal(ctx context.Context) bool {
	return JournalStore(ctx) != nil && ExecutionKey(ctx) != ""
}

// ChildKey derives an unambiguous key for a named logical operation. IDs must
// be stable across restarts; a fresh model-generated ID is not sufficient.
func ChildKey(parent, id string) string {
	if parent == "" || id == "" {
		return ""
	}
	b, _ := json.Marshal([]string{parent, id})
	return digest(string(b))
}

// OperationPolicy controls how Do retries, resumes and reconciles one journaled
// operation. It is part of the operation's identity: rerunning with a different
// MaxAttempts is rejected as a conflict.
type OperationPolicy struct {
	// MaxAttempts bounds the attempts recorded across invocations; zero means
	// one attempt and negative values are rejected.
	MaxAttempts int `json:"max_attempts"`
	// RetryFailed permits another attempt on a subsequent explicit invocation.
	// Do never loops or retries within a single invocation.
	// It applies only to ordinary failures with a known outcome; interrupted
	// records (crash, cancellation, timeout) are rerun only after Reconcile
	// confirms the effect did not take place or RetryInterrupted is declared.
	// When run returns nil but its value cannot be stored as JSON, the effect
	// has taken place, so the record fails as effect_unknown (interrupted).
	// A failure is recorded as interrupted by cancellation or timeout when
	// run's error wraps the context error, or when ctx has already ended as run
	// returns, whatever run returned.
	RetryFailed bool `json:"retry_failed"`
	// Reconcile is called before a rerun when a record was interrupted (stuck
	// in pending, failed due to cancellation or timeout, or failed with
	// ErrEffectUnknown) and checks by derived execution key whether the effect has taken
	// place: if found is true the record is completed with value without
	// calling run or counting an attempt; if it returns an error the record is
	// unchanged.
	Reconcile func(ctx context.Context) (value json.RawMessage, found bool, err error) `json:"-"`
	// Resumable declares that all effects of run are recorded under derived
	// execution keys, so re-entering only replays completed steps: waiting
	// records are always re-entered without counting an attempt, and pending
	// records are re-entered within MaxAttempts. Only operations that declare
	// it can record a *WaitError as waiting. Independently of Resumable, a run
	// that stops because an inner operation needs host attention keeps the
	// record pending without consuming an attempt and is always re-entered, so
	// that the host's conclusion reaches the inner record; the inner records
	// are journaled under derived keys and replay instead of rerunning. When
	// that re-entry is itself interrupted, a Resumable operation stays pending
	// in the same way; any other operation may already have moved past the inner
	// record to an effect of its own and becomes an ordinary interrupted record.
	// A Resumable operation also stays pending when an inner operation refuses
	// replay with ErrOperationIntentChanged: the inner records are unchanged, so
	// re-entering with the original intent continues from them.
	Resumable bool `json:"resumable"`
	// RetryInterrupted allows rerunning an interrupted operation within
	// MaxAttempts: one whose record is stuck in pending (process crash), failed
	// due to cancellation or timeout, or failed with ErrEffectUnknown. The previous execution may already
	// have taken effect, so the caller must accept duplicate effects; ordinary
	// failures are not interruptions.
	RetryInterrupted bool `json:"retry_interrupted"`
	// MigrateIntent is invoked inside the operation lock when an existing
	// completed record has a different InputHash (while MaxAttempts still
	// matches). It receives a copy of the stored record and the new InputHash;
	// returning accept=true replays the completed record and upgrades its stored
	// InputHash (without writing under WithReplayOnly). Returning accept=false
	// refuses replay with ErrOperationIntentChanged. Non-completed records never
	// invoke MigrateIntent.
	MigrateIntent func(ctx context.Context, stored OperationRecord, newInputHash string) (accept bool, err error) `json:"-"`
}

// IntentHash computes the canonical SHA-256 hex digest that Do stores in
// OperationRecord.InputHash for the given JSON intent.
func IntentHash(input json.RawMessage) string { return digest(string(input)) }

// OperationRecord is the journaled state of one operation, keyed by Key
// (derived from the parent execution key and ID). Replayed is set in memory
// when Do returns a stored result instead of running.
type OperationRecord struct {
	ID          string          `json:"id"`
	Key         string          `json:"key"`
	InputHash   string          `json:"input_hash"`
	Status      string          `json:"status"` // pending, completed, failed, waiting
	Attempts    int             `json:"attempts"`
	MaxAttempts int             `json:"max_attempts"`
	Value       json.RawMessage `json:"value"`
	FailureKind string          `json:"failure_kind,omitempty"`
	// Continuation is the set of waits saved by a waiting record (JSON of
	// []*WaitError) and contains only location information.
	Continuation json.RawMessage `json:"continuation,omitempty"`
	// Reconciled reports that the completed result came from Reconcile rather
	// than from this execution.
	Reconciled bool `json:"reconciled,omitzero"`
	// ParentKey is the execution key the operation ran under (ExecutionKey of
	// the ctx passed to Do); together with ID it forms the OperationRef a host
	// reconciles. Records written before it existed leave it empty.
	ParentKey string `json:"parent_key,omitempty"`
	// Taints is the set of untrusted sources recorded while the operation ran,
	// restored whenever the record is loaded by Do. Records written before it
	// existed leave it empty and restore nothing.
	Taints   []string `json:"taints,omitempty"`
	Replayed bool     `json:"-"`
}

// OperationRecord status values and schema version constants.
const (
	OperationVersion = "goagent-operation-v2"
	StatusPending    = "pending"
	StatusCompleted  = "completed"
	StatusFailed     = "failed"
	StatusWaiting    = "waiting"
)

const operationVersion = OperationVersion

type waitableContext struct{}

// CanWait reports whether returning *WaitError in ctx can be resumed: the
// innermost durable operation containing ctx has a journal and declares
// Resumable. Subflows that may wait (such as DurableGraph.AsChildRunnable) use
// it to fail before running any step.
func CanWait(ctx context.Context) bool {
	ok, _ := ctx.Value(waitableContext{}).(bool)
	return ok
}

// OperationError reports an operation whose outcome needs host attention.
// ParentKey and ID identify it as a durable.OperationRef.
type OperationError struct {
	ID, Kind  string
	ParentKey string `json:"parent_key,omitempty"`
}

// Error implements the error interface.
func (e *OperationError) Error() string {
	return fmt.Sprintf("operation %q needs host attention (%s)", e.ID, e.Kind)
}

// Unwrap returns ErrOperationAttention so callers can match it with errors.Is.
func (e *OperationError) Unwrap() error { return ErrOperationAttention }

// WaitStep locates one journaled operation on the path to a wait, outermost first.
type WaitStep struct {
	ID  string `json:"id"`
	Key string `json:"key"`
}

// WaitError is a normal pause awaiting host continuation (e.g. an approval).
// It is neither a failure nor a result. Do records it as waiting and prefixes
// its own step, so the path leads from the outermost operation to the wait.
// Only operations that declare Resumable can host a wait; other operations
// record it as a failure and return ErrWaitNotResumable.
type WaitError struct {
	Path         []WaitStep      `json:"path,omitempty"`
	Continuation json.RawMessage `json:"continuation,omitempty"`
	// Cause is the in-process diagnostic for this wait, such as a panic in
	// validate; it is not persisted and not exposed through Unwrap, so the wait
	// is not treated as a failure.
	Cause error `json:"-"`
}

// ErrorKind identifies the wait category without changing how wait leaves or
// diagnostic causes are unwrapped.
func (e *WaitError) ErrorKind() agentErrors.Kind {
	if e == nil {
		return agentErrors.KindInternal
	}
	return agentErrors.KindRejected
}

// Error implements the error interface.
func (e *WaitError) Error() string {
	ids := make([]string, len(e.Path))
	for i, step := range e.Path {
		ids[i] = step.ID
	}
	return fmt.Sprintf("operation waiting for host continuation at %q", strings.Join(ids, " > "))
}

// Waits returns the waits in err when every failure in its tree is a wait;
// otherwise nil, because a joined real failure must not be recorded as a pause.
func Waits(err error) []*WaitError {
	var waits []*WaitError
	var walk func(error) bool
	walk = func(e error) bool {
		if w, ok := e.(*WaitError); ok {
			if w == nil {
				return false
			}
			waits = append(waits, w)
			return true
		}
		switch u := e.(type) {
		case interface{ Unwrap() []error }:
			branches := u.Unwrap()
			for _, b := range branches {
				if b != nil && !walk(b) {
					return false
				}
			}
			return len(branches) > 0
		case interface{ Unwrap() error }:
			if inner := u.Unwrap(); inner != nil {
				return walk(inner)
			}
		}
		return false
	}
	if err == nil || !walk(err) {
		return nil
	}
	return waits
}

func decodeWaits(r *OperationRecord) ([]*WaitError, error) {
	var waits []*WaitError
	if json.Unmarshal(r.Continuation, &waits) != nil || len(waits) == 0 || slices.Contains(waits, nil) {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "invalid durable operation record")
	}
	return waits, nil
}

// storedWaits rebuilds the waits of a waiting record, prefixed with its own step.
func storedWaits(r *OperationRecord) error {
	waits, err := decodeWaits(r)
	if err != nil {
		return err
	}
	errs := make([]error, len(waits))
	for i, w := range waits {
		w.Path = append([]WaitStep{{ID: r.ID, Key: r.Key}}, w.Path...)
		errs[i] = w
	}
	if len(errs) == 1 {
		return errs[0]
	}
	return errors.Join(errs...)
}

// OperationStorageID returns the storage identity of an operation in the
// current journal Store; it neither accesses storage nor changes execution
// state.
func OperationStorageID(key string) string { return "goagent/operation/" + key }

// InspectOperation reads a child record under the same host store/parent key.
func InspectOperation(ctx context.Context, id string) (record *OperationRecord, err error) {
	store := JournalStore(ctx)
	key := ChildKey(ExecutionKey(ctx), id)
	if store == nil || key == "" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "operation journal, parent key and ID required")
	}
	lockCtx, unlock, err := store.Lock(ctx, OperationStorageID(key))
	if err != nil {
		return nil, err
	}
	ctx = lockCtx
	defer func() { err = errors.Join(err, unlock()) }()
	return loadOperation(ctx, store, key, id)
}

func loadOperation(ctx context.Context, store Store, key, id string) (*OperationRecord, error) {
	snapshot, err := store.Load(ctx, OperationStorageID(key))
	if err != nil {
		return nil, err
	}
	return DecodeOperationRecord(snapshot, key, id)
}

// DecodeOperationRecord only decodes and validates an operation snapshot of the
// current version; it does not access the Store, run business logic, or modify
// its inputs. key and id are the operation identity the caller expects;
// migration tools and online execution share the same data contract.
func DecodeOperationRecord(snapshot *Snapshot, key, id string) (*OperationRecord, error) {
	var r OperationRecord
	if key == "" || id == "" || snapshot == nil || snapshot.Version != operationVersion || snapshot.RunID != OperationStorageID(key) || json.Unmarshal(snapshot.Data, &r) != nil ||
		r.ID != id || r.Key != key || r.InputHash == "" || r.Attempts < 1 || r.MaxAttempts < 1 || r.Attempts > r.MaxAttempts || !json.Valid(r.Value) ||
		(r.Status != "pending" && r.Status != "completed" && r.Status != "failed" && r.Status != "waiting") {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "invalid durable operation record")
	}
	// 等待状态与续跑定位信息必须一致，核对结果只能用于已完成记录。
	if (r.Status == "waiting") != (len(r.Continuation) > 0) || (r.Reconciled && r.Status != "completed") {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "invalid durable operation record")
	}
	if r.Status == "waiting" {
		if _, err := decodeWaits(&r); err != nil {
			return nil, err
		}
	}
	return &r, nil
}

// Do journals a named child operation, caching successes and retaining failed
// outputs (e.g. usage on invalid model JSON). Stored errors contain categories
// only, to avoid persisting credentials from third-party error strings.
// Effects around a process crash still need target-side idempotency by child key.
func Do(ctx context.Context, id string, input json.RawMessage, policy OperationPolicy, run func(context.Context) (json.RawMessage, error)) (record *OperationRecord, err error) {
	if id == "" || !json.Valid(input) || run == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "operation requires ID, JSON intent and function")
	}
	if policy.MaxAttempts == 0 {
		policy.MaxAttempts = 1
	}
	if policy.MaxAttempts < 1 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "positive operation attempt budget required")
	}
	if err = ctx.Err(); err != nil {
		return nil, err
	}
	key := ChildKey(ExecutionKey(ctx), id)
	store := JournalStore(ctx)
	if store != nil && ExecutionKey(ctx) == "" {
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "durable: 已绑定 Journal Store 但缺少 ExecutionKey（请使用 execution.Scope.Bind 或 durable.WithExecutionKey）")
	}
	replayOnly, _ := ctx.Value(replayOnlyContext{}).(bool)
	reentry := false // Resumable 的外层正从内层待处理中重入：全部效果都在内层记录里，再次中断仍可重入。
	// 执行体的 ctx 必须在拿到锁之后从锁 ctx 派生，否则收不到租约丢失的取消。
	childOf := func(base context.Context) context.Context {
		if key != "" {
			base = WithExecutionKey(base, key)
		}
		base = context.WithValue(base, waitableContext{}, policy.Resumable && store != nil && key != "")
		return execscope.WithCallSlots(context.WithValue(base, interruptHostContext{}, false))
	}
	if store == nil || key == "" {
		if replayOnly {
			return nil, ErrReplayOnly
		}
		value, e := run(childOf(ctx))
		return &OperationRecord{ID: id, Key: key, Value: value, Attempts: 1}, e
	}
	storageID := OperationStorageID(key)
	lockCtx, unlock, err := store.Lock(ctx, storageID)
	if err != nil {
		return nil, err
	}
	ctx = lockCtx
	// 执行、核对与意图迁移期间读到的不可信来源随记录保存；recorder 链到外层，首次执行时外层照常即时可见。
	childCtx, rec := execscope.WithTaintRecorder(childOf(ctx))
	defer func() { err = errors.Join(err, unlock()) }()
	defer func() { err = JoinLeaseLost(lockCtx, err) }()
	inputHash := digest(string(input))
	record, err = loadOperation(ctx, store, key, id)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, journalError(ctx, err)
	}
	if replayOnly && (err != nil || record.Status != "completed") {
		return nil, ErrReplayOnly
	}
	parentKey := ExecutionKey(ctx)
	if err == nil {
		record.ParentKey = parentKey
		// 回放、失败返回与续跑都经过这里：此前尝试的来源先还原，再决定是否执行。
		restoreTaint(childCtx, record.Taints)
		if record.MaxAttempts != policy.MaxAttempts {
			return record, agentErrors.Wrap(ErrOperationIntentChanged, agentErrors.KindConflict, "replay refused")
		}
		if record.InputHash != inputHash {
			if record.Status != "completed" || policy.MigrateIntent == nil {
				return record, agentErrors.Wrap(ErrOperationIntentChanged, agentErrors.KindConflict, "replay refused")
			}
			storedCopy := *record
			storedCopy.Value = slices.Clone(record.Value)
			storedCopy.Continuation = slices.Clone(record.Continuation)
			accept, merr := migrateOperationIntent(childCtx, policy.MigrateIntent, storedCopy, inputHash)
			if merr != nil {
				return record, merr
			}
			if !accept {
				return record, agentErrors.Wrap(ErrOperationIntentChanged, agentErrors.KindConflict, "replay refused")
			}
			next := *record
			next.InputHash = inputHash
			if !replayOnly {
				if err = saveOperation(ctx, store, storageID, &next); err != nil {
					return record, err
				}
			}
			next.Replayed = true
			return &next, nil
		}
		if record.Status == "completed" {
			record.Replayed = true
			return record, nil
		}
		absent := false
		// nested 的外层没有中断：它停下是因为内层操作需要宿主处理，再次进入只回放内层记录。
		nested := record.Status == "pending" && record.FailureKind == nestedAttentionKind
		interrupted := record.Interrupted()
		canReconcile := interrupted || (record.Status == "failed" && record.FailureKind != "not_resumable")
		if canReconcile && policy.Reconcile != nil {
			value, found, e := reconcileOperation(childCtx, policy.Reconcile)
			if e != nil {
				return record, e
			}
			if found {
				next := *record
				next.Status, next.FailureKind, next.Value, next.Reconciled, next.Replayed = "completed", "", value, true, true
				next.Taints = rec.Labels()
				saveCtx, cancelSave := context.WithTimeout(context.WithoutCancel(ctx), constants.DurableCompletionSaveTimeout)
				err := saveOperation(saveCtx, store, storageID, &next)
				cancelSave()
				if err != nil {
					return record, journalError(context.WithoutCancel(ctx), err)
				}
				return &next, nil
			}
			absent = true
		}
		// 内层记录按子键写入日志，重新进入只回放它们，不依赖外层是否声明 Resumable；
		// 否则非 Resumable 的外层挡在前面，宿主对内层的核对结论永远送不到。
		resume := nested || (policy.Resumable && (record.Status == "waiting" || (record.Status == "pending" && record.Attempts < policy.MaxAttempts)))
		if record.Status == "waiting" && !resume {
			record.Replayed = true
			return record, &OperationError{ID: id, Kind: "not_resumable", ParentKey: parentKey}
		}
		resume = resume || (policy.RetryInterrupted && interrupted && record.Attempts < policy.MaxAttempts)
		retryFailed := policy.RetryFailed && (!interrupted || absent)
		if !resume && (!retryFailed || record.Attempts >= policy.MaxAttempts) {
			record.Replayed = true
			return record, &OperationError{ID: id, Kind: record.FailureKind, ParentKey: parentKey}
		}
		// 从等待或内层待处理中续跑不是新的尝试。
		if record.Status != "waiting" && !nested {
			record.Attempts++
		}
		reentry = nested && policy.Resumable
	} else {
		record = &OperationRecord{ID: id, Key: key, InputHash: inputHash, MaxAttempts: policy.MaxAttempts, ParentKey: parentKey}
		record.Attempts++
	}
	record.Status, record.FailureKind, record.Value, record.Continuation = "pending", "ambiguous", json.RawMessage(`null`), nil
	if reentry {
		record.FailureKind = nestedAttentionKind
	}
	save := func(saveCtx context.Context) error { return saveOperation(saveCtx, store, storageID, record) }
	if err = save(ctx); err != nil {
		return record, journalError(ctx, err)
	}
	// 写 pending 期间丢了租约就不能再执行副作用。
	if errors.Is(context.Cause(ctx), ErrLeaseLost) {
		return record, context.Cause(ctx)
	}
	settle := persistTaintOnArrival(ctx, rec, func(saveCtx context.Context, taints []string) {
		pending := *record
		pending.Taints = taints
		// 写失败不影响执行：来源仍在 rec 中，随最终记录再写一次。
		_ = saveOperation(saveCtx, store, storageID, &pending)
	})
	// 核对回调可能已占用 childCtx 的调用序号，执行体从头编号，恢复前后才一致。
	value, callErr := invokeOperation(execscope.WithCallSlots(context.WithValue(childCtx, attemptContext{}, record.Attempts)), run)
	settle()
	// run 已成功返回时效果已经生效：照常记为 completed 以便恢复时回放，同时把取消告知调用方。
	late := callErr == nil && ctx.Err() != nil
	if len(value) == 0 {
		value = json.RawMessage(`null`)
	}
	var outputErr error
	if !json.Valid(value) {
		value, outputErr = json.RawMessage(`null`), agentErrors.Newf(agentErrors.KindInternal, "operation output is not JSON")
	}
	if value, err = storedForm(value); err != nil {
		value, outputErr = json.RawMessage(`null`), err
	}
	if outputErr != nil {
		if callErr == nil {
			outputErr = &unstorableOutput{outputErr}
		}
		callErr = errors.Join(callErr, outputErr)
	}
	next := *record
	next.Value, next.Status, next.FailureKind = value, "completed", ""
	next.Taints = rec.Labels()
	if waits := Waits(callErr); waits != nil && !policy.Resumable {
		next.Status, next.FailureKind = "failed", "not_resumable"
		callErr = fmt.Errorf("%w：操作 %q 收到 %v", ErrWaitNotResumable, id, callErr)
	} else if waits != nil {
		next.Status = "waiting"
		if next.Continuation, err = json.Marshal(waits); err != nil {
			next.Status, next.FailureKind, next.Continuation = "failed", "execution", nil
			callErr = errors.Join(callErr, err)
		} else {
			callErr = storedWaits(&next)
			// Cause 不持久化，重建的等待与 waits 同序，从本次执行带回。
			for i, w := range Waits(callErr) {
				if i < len(waits) {
					w.Cause = waits[i].Cause
				}
			}
		}
	} else if (errors.Is(callErr, ErrOperationAttention) || errors.Is(callErr, ErrJournalUnavailable)) && !errors.Is(callErr, ErrEffectUnknown) {
		// 内层操作需要宿主处理，或内层日志读写失败、结果可能没有记下：外层没有失败也不能算一次尝试，保持 pending 以便恢复时重新进入内层记录。
		next.Status, next.FailureKind = "pending", nestedAttentionKind
	} else if policy.Resumable && errors.Is(callErr, ErrOperationIntentChanged) && !errors.Is(callErr, ErrEffectUnknown) {
		// 内层因意图不同拒绝回放时没有执行也没有改动记录；外层记为失败会让内层的等待与已完成步骤作废，换回原意图也无法继续。
		// 非 Resumable 的外层可能在内层之外还有自己的副作用，仍按失败处理。
		next.Status, next.FailureKind = "pending", nestedAttentionKind
	} else if callErr != nil {
		next.Status, next.FailureKind = "failed", "execution"
		// ctx 结束后供应方可能只返回“连接已关闭”，错误链里没有 ctx 错误，所以同时看 ctx.Err()。
		for _, c := range interruptKinds {
			if errors.Is(callErr, c.cause) || errors.Is(ctx.Err(), c.cause) {
				next.FailureKind = c.kind
				break
			}
		}
		if errors.Is(callErr, ErrEffectUnknown) {
			next.FailureKind = "effect_unknown"
			// 只返回分类错误：外层据此判断是内层待处理，而不是把结果未知记到自己身上。
			var output *unstorableOutput
			unstorable := errors.As(callErr, &output)
			callErr = &OperationError{ID: id, Kind: "effect_unknown", ParentKey: parentKey}
			if unstorable {
				callErr = errors.Join(callErr, output.error)
			}
		} else if reentry && next.FailureKind != "execution" {
			next.Status, next.FailureKind = "pending", nestedAttentionKind
		}
	}
	// Persist cancellation/failure evidence with a bounded independent context.
	saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), constants.DurableCompletionSaveTimeout)
	defer cancel()
	if late {
		callErr = errors.Join(callErr, ctx.Err())
	}
	if saveErr := saveOperation(saveCtx, store, storageID, &next); saveErr != nil {
		// 终态落盘失败时保留此前已持久化的 pending 记录，避免调用方误认为已完成。
		return record, errors.Join(callErr, journalError(context.WithoutCancel(ctx), saveErr))
	}
	return &next, callErr
}

// interruptKinds maps context errors to interrupted failure kinds; the first
// match wins.
var interruptKinds = []interruptKind{
	{context.DeadlineExceeded, "deadline"},
	{context.Canceled, "canceled"},
}

// Interrupted reports whether the operation stopped without a known outcome,
// so its effect may already have taken place: it was left pending (other than
// waiting on an inner operation) or failed as canceled, deadline or
// effect_unknown. Do consults Reconcile, when declared, before rerunning such
// a record; hosts reconciling operations use the same test.
func (r *OperationRecord) Interrupted() bool {
	switch r.Status {
	case StatusPending:
		return r.FailureKind != nestedAttentionKind
	case StatusFailed:
		return r.FailureKind == "effect_unknown" || slices.ContainsFunc(interruptKinds, func(c interruptKind) bool { return c.kind == r.FailureKind })
	}
	return false
}

// persistTaintOnArrival 让 rec 每收到新的不可信来源就先写进 pending 记录，再交还执行体：执行后、最终保存前进程退出时，
// Reconcile 找回的结果仍带着这些来源。返回的函数在执行体结束后调用，此后不再写，避免覆盖最终记录。
func persistTaintOnArrival(ctx context.Context, rec *execscope.TaintRecorder, save func(context.Context, []string)) (settle func()) {
	var mu sync.Mutex
	settled := false
	rec.OnNew(func() {
		mu.Lock()
		defer mu.Unlock()
		if settled {
			return
		}
		saveCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), constants.DurableCompletionSaveTimeout)
		defer cancel()
		save(saveCtx, rec.Labels())
	})
	return func() {
		mu.Lock()
		defer mu.Unlock()
		settled = true
	}
}

// restoreTaint 把记录中的来源还原到 ctx 绑定的 UnifiedState 与 recorder 链，与 Dispatcher 吸收结果污点的去处一致。
func restoreTaint(ctx context.Context, taints []string) {
	if len(taints) == 0 {
		return
	}
	if u, ok := state.UnifiedStateFrom(ctx); ok {
		u.AddTaint(taints...)
	}
	execscope.RecordTaint(ctx, taints...)
}

type interruptKind struct {
	cause error
	kind  string
}

// nestedAttentionKind marks a pending record whose run stopped because an
// inner operation needs host attention.
const nestedAttentionKind = "nested_attention"

type attemptContext struct{}

// OperationAttempt returns the current attempt number (starting at 1) of the
// durable operation containing ctx; it returns 0 outside an operation with a
// journal.
func OperationAttempt(ctx context.Context) int {
	n, _ := ctx.Value(attemptContext{}).(int)
	return n
}

func saveOperation(ctx context.Context, store Store, storageID string, record *OperationRecord) error {
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	return store.Save(ctx, storageID, &Snapshot{RunID: storageID, Version: operationVersion, Data: data})
}

// journalError 标记日志读写失败；ctx 已结束时原样返回，外层仍按取消或超时记录。
func journalError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return err
	}
	return &journalFailure{err}
}

// journalFailure 让错误匹配 ErrJournalUnavailable，但不改变底层错误的文本与分类。
type journalFailure struct{ error }

func (e *journalFailure) Unwrap() error { return e.error }

func (e *journalFailure) Is(target error) bool { return target == ErrJournalUnavailable }

// unstorableOutput 表示执行体已成功返回但结果无法保存：效果已经发生，记为结果未知，而不是可按 RetryFailed 重跑的失败。
type unstorableOutput struct{ error }

func (e *unstorableOutput) Unwrap() error { return e.error }

func (e *unstorableOutput) Is(target error) bool { return target == ErrEffectUnknown }

func reconcileOperation(ctx context.Context, reconcile func(context.Context) (json.RawMessage, bool, error)) (value json.RawMessage, found bool, err error) {
	defer func() {
		if v := recover(); v != nil {
			value, found, err = nil, false, agentErrors.NewPanicError("持久操作的核对", v)
		}
	}()
	value, found, err = reconcile(ctx)
	if err == nil && found {
		if len(value) == 0 {
			value = json.RawMessage(`null`)
		}
		if !json.Valid(value) {
			return nil, false, agentErrors.Newf(agentErrors.KindInternal, "reconciled output is not JSON")
		}
		if value, err = storedForm(value); err != nil {
			return nil, false, err
		}
	}
	return value, found, err
}

// storedForm 返回 raw 的副本，字节与落盘后读回的一致（压缩空白、转义 <>&，键序与数字写法不变）。
// 首次执行与恢复须看到相同字节，否则以它为输入的操作会因意图摘要不同而无法回放。
func storedForm(raw json.RawMessage) (json.RawMessage, error) {
	return json.Marshal(raw)
}

func invokeOperation(ctx context.Context, run func(context.Context) (json.RawMessage, error)) (value json.RawMessage, err error) {
	defer func() {
		if v := recover(); v != nil {
			value, err = nil, agentErrors.NewPanicError("持久操作", v)
		}
	}()
	return run(ctx)
}

func migrateOperationIntent(ctx context.Context, fn func(context.Context, OperationRecord, string) (bool, error), stored OperationRecord, newInputHash string) (accept bool, err error) {
	defer func() {
		if v := recover(); v != nil {
			accept, err = false, agentErrors.NewPanicError("持久操作意图迁移", v)
		}
	}()
	return fn(ctx, stored, newInputHash)
}
