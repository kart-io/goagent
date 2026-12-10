package tools

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

// WritebackSpec is the host's declaration that calls of one tool write a
// state object and must pass the Dispatcher's writeback gate. Like Bindings
// and MetadataOverrides it belongs to the host's trust boundary. Every path is
// a dot-separated path into the call arguments after input bindings are
// filled, except References[].Path, which is a path into the payload.
//
// Before the tool runs, the gate blocks the call (verdict BLOCKED, returned
// to the model as a Rejected result listing the violations) when:
//   - ScopeKey is set, AuthorityScope.ResourceScopes[ScopeKey] is non-empty,
//     and the string at ScopePath differs from it;
//   - the payload at PayloadPath is missing or fails PayloadSchema;
//   - a reference in the payload names a cell that is not recorded;
//   - a value at AcceptedPaths was not filled from a cell carrying a
//     Provenance.ReceiptRef (the first segment must be an input-bound field);
//   - a value of IdempotencyKey is missing;
//   - the value at TargetKeyPath is not a non-empty string, or the target
//     cell is immutable.
//
// The call is also BLOCKED (check idempotency_key) when a receipt for the
// same tool and idempotency key records a different payload digest (the
// digest covers the canonical JSON text, so 1 and 1.0 differ when arguments
// carry numbers as json.Number); receipts
// written before PayloadDigest existed have none and block every reuse of
// their key.
//
// The call is a NOOP, and the tool does not run, when a receipt for the same
// tool and idempotency key records the same payload, or when the target cell
// was written by the gate and already holds the same payload. Otherwise the tool
// runs, and a successful result records, in the same journal record, an
// immutable state.WritebackReceipt cell in state.WritebackScope and the
// target cell {TargetScope, key} holding the payload, whose
// Provenance.ReceiptRef names the receipt. The undo handle is the string at
// UndoPath in the result; without one the verdict is APPLIED_WITH_WARNINGS.
//
// Gated calls need a CallID and a MechanicalState bound to ctx. Calls with
// the same idempotency key or target are serialized within one Dispatcher;
// deduplication across processes is left to the tool or the harness effects
// queue. The gate follows the tool that actually runs: a substitute chosen by
// a PreSubstitute hook is gated by its own spec.
type WritebackSpec struct {
	ScopeKey       string               `json:"scope_key,omitempty"`
	ScopePath      string               `json:"scope_path,omitempty"`
	TargetScope    string               `json:"target_scope"`
	TargetKeyPath  string               `json:"target_key_path"`
	PayloadPath    string               `json:"payload_path"`
	PayloadSchema  string               `json:"payload_schema"`
	References     []WritebackReference `json:"references,omitempty"`
	AcceptedPaths  []string             `json:"accepted_paths,omitempty"`
	IdempotencyKey []string             `json:"idempotency_key"`
	UndoPath       string               `json:"undo_path"`
}

// WritebackReference requires the value at Path in the payload, a string or
// an array of strings, to name recorded cells {Scope, value}. A reference to
// the write's own target cell is allowed; an absent Path is not checked.
type WritebackReference struct {
	Path  string `json:"path,omitempty"`
	Scope string `json:"scope"`
}

// WritebackVerdict is the writeback gate's decision for one call. Each
// verdict is emitted as a writeback_<verdict> event when the call is not
// replayed.
type WritebackVerdict string

const (
	WritebackApplied             WritebackVerdict = "applied"
	WritebackAppliedWithWarnings WritebackVerdict = "applied_with_warnings"
	WritebackNoop                WritebackVerdict = "noop"
	WritebackBlocked             WritebackVerdict = "blocked"
)

// WritebackViolation is one failed check of a BLOCKED call. Check is one of
// scope, payload_schema, references, accepted, idempotency_key and target.
type WritebackViolation struct {
	Check  string `json:"check"`
	Path   string `json:"path,omitempty"`
	Reason string `json:"reason"`
}

// WritebackOutcome is the writeback gate's result for one call. It is
// journaled with the tool result, so replay returns the original verdict.
// Receipt is set for APPLIED, APPLIED_WITH_WARNINGS and NOOP (when the
// existing receipt is known).
type WritebackOutcome struct {
	Verdict    WritebackVerdict        `json:"verdict"`
	Violations []WritebackViolation    `json:"violations,omitempty"`
	Warnings   []string                `json:"warnings,omitempty"`
	Receipt    *state.WritebackReceipt `json:"receipt,omitempty"`
}

// writebackEntry 是登记后的写回声明与解析好的 Payload schema。
type writebackEntry struct {
	spec    WritebackSpec
	payload *jsonschema.Resolved
}

func validPath(p string) bool {
	return p != "" && !slices.Contains(strings.Split(p, "."), "")
}

// checkWriteback 校验写回声明；须在 checkOverrides 与 checkBindings 之后运行，依赖合并后的元数据与输入绑定。
func (d *Dispatcher) checkWriteback() error {
	for _, name := range slices.Sorted(maps.Keys(d.config.Bindings)) {
		for _, out := range d.config.Bindings[name].Outputs {
			if out.Cell.Scope == state.WritebackScope {
				return bindingError(name, "工具 %q 的输出绑定不能写入回执作用域 %q", name, state.WritebackScope)
			}
		}
	}
	for _, name := range slices.Sorted(maps.Keys(d.config.Writeback)) {
		entry, ok := d.entries[name]
		if !ok {
			return bindingError(name, "写回门禁登记了未注册的工具 %q", name)
		}
		s := d.config.Writeback[name]
		if err := checkWritebackSpec(name, entry, s); err != nil {
			return err
		}
		var schema jsonschema.Schema
		if err := json.Unmarshal([]byte(s.PayloadSchema), &schema); err != nil {
			return bindingError(name, "工具 %q 的写回 PayloadSchema 无法解析：%v", name, err)
		}
		resolved, err := schema.Resolve(nil)
		if err != nil {
			return bindingError(name, "工具 %q 的写回 PayloadSchema 无效：%v", name, err)
		}
		entry.writeback = &writebackEntry{spec: s, payload: resolved}
		d.entries[name] = entry
	}
	return nil
}

func checkWritebackSpec(name string, entry dispatchEntry, s WritebackSpec) error {
	switch {
	case entry.metadata.ReadOnly:
		return bindingError(name, "只读工具 %q 不能声明写回门禁", name)
	case strings.TrimSpace(s.TargetScope) == "":
		return bindingError(name, "工具 %q 的写回门禁需要 TargetScope", name)
	case s.TargetScope == state.WritebackScope:
		return bindingError(name, "工具 %q 的写回目标不能是回执作用域 %q", name, state.WritebackScope)
	case !validPath(s.TargetKeyPath), !validPath(s.PayloadPath), !validPath(s.UndoPath):
		return bindingError(name, "工具 %q 的写回门禁需要有效的 TargetKeyPath、PayloadPath 与 UndoPath", name)
	case strings.TrimSpace(s.PayloadSchema) == "":
		return bindingError(name, "工具 %q 的写回门禁需要 PayloadSchema", name)
	case len(s.IdempotencyKey) == 0 || slices.ContainsFunc(s.IdempotencyKey, func(p string) bool { return !validPath(p) }):
		return bindingError(name, "工具 %q 的写回门禁需要有效的幂等键路径", name)
	case (s.ScopeKey == "") != (s.ScopePath == ""), s.ScopePath != "" && !validPath(s.ScopePath):
		return bindingError(name, "工具 %q 的写回作用域须同时给出 ScopeKey 与有效的 ScopePath", name)
	}
	for _, r := range s.References {
		if strings.TrimSpace(r.Scope) == "" || r.Path != "" && !validPath(r.Path) {
			return bindingError(name, "工具 %q 的写回引用 %q 需要 Scope 与有效路径", name, r.Path)
		}
	}
	for _, p := range s.AcceptedPaths {
		field, _, _ := strings.Cut(p, ".")
		if !validPath(p) || !slices.ContainsFunc(entry.binding.Inputs, func(b InputBinding) bool { return b.Field == field }) {
			return bindingError(name, "工具 %q 的已验收路径 %q 须以输入绑定字段开头", name, p)
		}
	}
	for _, out := range entry.binding.Outputs {
		if out.Cell.Scope == s.TargetScope {
			return bindingError(name, "工具 %q 的输出绑定 %s 与写回目标作用域 %q 冲突", name, out.Cell, s.TargetScope)
		}
	}
	return nil
}

// writebackCall 是一次受门禁调用从参数中取出的写回内容，只依赖参数，回放与核对时可重新计算。
type writebackCall struct {
	entry      dispatchEntry
	spec       WritebackSpec
	payload    any
	hasPayload bool
	key        string
	missingKey []string
	digest     string
	target     state.CellRef
	hasTarget  bool
}

// prepareWriteback 返回执行工具的写回内容；工具未声明写回门禁时返回 nil。
func prepareWriteback(a *admission) (*writebackCall, error) {
	if a == nil || a.rejected != nil || a.entry.writeback == nil {
		return nil, nil
	}
	s := a.entry.writeback.spec
	w := &writebackCall{entry: a.entry, spec: s}
	args := map[string]any(a.input.Args)
	if v, ok := lookupPath(args, s.PayloadPath); ok {
		payload, err := canonicalValue(v)
		if err != nil {
			return nil, err
		}
		data, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		w.payload, w.hasPayload, w.digest = payload, true, hex.EncodeToString(sum[:])
	}
	values := make([]any, 0, len(s.IdempotencyKey))
	for _, p := range s.IdempotencyKey {
		v, ok := lookupPath(args, p)
		if !ok {
			w.missingKey = append(w.missingKey, p)
		}
		values = append(values, v)
	}
	if len(w.missingKey) == 0 {
		data, err := json.Marshal(values)
		if err != nil {
			return nil, err
		}
		sum := sha256.Sum256(data)
		w.key = hex.EncodeToString(sum[:])
	}
	if v, ok := lookupPath(args, s.TargetKeyPath); ok {
		if key, isString := v.(string); isString && strings.TrimSpace(key) != "" {
			w.target, w.hasTarget = state.CellRef{Scope: s.TargetScope, Key: key}, true
		}
	}
	return w, nil
}

func (w *writebackCall) receiptRef() state.CellRef {
	return state.CellRef{Scope: state.WritebackScope, Key: w.entry.name + "/" + w.key}
}

// lockKeys 是同一 Dispatcher 内须串行的键：幂等键与写回目标。
func (w *writebackCall) lockKeys() []string {
	var keys []string
	if w.key != "" {
		keys = append(keys, "key:"+w.receiptRef().String())
	}
	if w.hasTarget {
		keys = append(keys, "target:"+w.target.String())
	}
	return keys
}

// canonicalValue 经 JSON 往返得到规范形式，数字为 json.Number，与日志解码后的值一致。
func canonicalValue(v any) (any, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var out any
	err = json.Unmarshal(data, &out, json.UseNumber)
	return out, err
}

func sameValue(a, b any) bool {
	x, errA := json.Marshal(a)
	y, errB := json.Marshal(b)
	return errA == nil && errB == nil && string(x) == string(y)
}

// check 返回执行前检查的违规项，为空表示放行。
func (w *writebackCall) check(ctx context.Context, ms *state.MechanicalState, a *admission) ([]WritebackViolation, error) {
	s, args := w.spec, map[string]any(a.input.Args)
	var out []WritebackViolation
	add := func(check, path, format string, v ...any) {
		out = append(out, WritebackViolation{Check: check, Path: path, Reason: fmt.Sprintf(format, v...)})
	}
	if s.ScopeKey != "" {
		scope, _ := interfaces.AuthorityScopeFrom(ctx)
		if want := scope.ResourceScopes[s.ScopeKey]; want != "" {
			if v, _ := lookupPath(args, s.ScopePath); v != want {
				add("scope", s.ScopePath, "must be within the authorized %q scope", s.ScopeKey)
			}
		}
	}
	if !w.hasPayload {
		add("payload_schema", s.PayloadPath, "payload is missing")
	} else {
		// jsonschema 只认 float64 数字，校验用不带 json.Number 的视图。
		data, err := json.Marshal(w.payload)
		if err != nil {
			return nil, err
		}
		var view any
		if err := json.Unmarshal(data, &view); err != nil {
			return nil, err
		}
		if err := w.entry.writeback.payload.Validate(view); err != nil {
			add("payload_schema", s.PayloadPath, "%v", err)
		}
		for _, r := range s.References {
			v, ok := lookupPath(w.payload, r.Path)
			if !ok {
				continue
			}
			ids, valid := referenceIDs(v)
			if !valid {
				add("references", r.Path, "must be a key string or an array of key strings")
				continue
			}
			for _, id := range ids {
				ref := state.CellRef{Scope: r.Scope, Key: id}
				if _, found := ms.GetCell(ref); found || w.hasTarget && ref == w.target {
					continue
				}
				add("references", r.Path, "refers to %s, which is not recorded", ref)
			}
		}
	}
	for _, p := range s.AcceptedPaths {
		field, _, _ := strings.Cut(p, ".")
		i := slices.IndexFunc(a.entry.binding.Inputs, func(b InputBinding) bool { return b.Field == field })
		if _, found := lookupPath(args, p); !found || i >= len(a.pinned) {
			add("accepted", p, "value is missing")
		} else if a.pinned[i].Provenance.ReceiptRef == "" {
			add("accepted", p, "comes from recorded state %s that has not been accepted", a.pinned[i].Ref())
		}
	}
	for _, p := range w.missingKey {
		add("idempotency_key", p, "idempotency key value is missing")
	}
	if !w.hasTarget {
		add("target", s.TargetKeyPath, "target key must be a non-empty string")
	} else if cell, ok := ms.GetCell(w.target); ok && cell.Immutable {
		add("target", s.TargetKeyPath, "target %s is immutable", w.target)
	}
	return out, nil
}

func referenceIDs(v any) ([]string, bool) {
	switch x := v.(type) {
	case string:
		return []string{x}, x != ""
	case []any:
		ids := make([]string, 0, len(x))
		for _, e := range x {
			s, ok := e.(string)
			if !ok || s == "" {
				return nil, false
			}
			ids = append(ids, s)
		}
		return ids, true
	}
	return nil, false
}

// existingReceipt 返回已生效写入的回执：同一幂等键已有回执，或目标单元由门禁写入且值与 Payload 相同。
func (w *writebackCall) existingReceipt(ms *state.MechanicalState) (*state.WritebackReceipt, bool, error) {
	if cell, ok := ms.GetCell(w.receiptRef()); ok {
		r, err := decodeReceipt(cell.Value)
		return r, err == nil, err
	}
	cell, ok := ms.GetCell(w.target)
	if !ok || !sameValue(cell.Value, w.payload) {
		return nil, false, nil
	}
	key, gated := strings.CutPrefix(cell.Provenance.ReceiptRef, state.WritebackScope+"/")
	if !gated {
		return nil, false, nil
	}
	receipt, ok := ms.GetCell(state.CellRef{Scope: state.WritebackScope, Key: key})
	if !ok {
		return nil, false, nil
	}
	r, err := decodeReceipt(receipt.Value)
	return r, err == nil, err
}

func decodeReceipt(v any) (*state.WritebackReceipt, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var r state.WritebackReceipt
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// writebackDecision 是执行前判定：blocked 或 noop 非 nil 时工具不执行。
type writebackDecision struct {
	call    *writebackCall
	blocked *WritebackOutcome
	noop    *WritebackOutcome
}

// decideWriteback 在调用工具之前判定；工具未声明写回门禁时返回 nil。
func decideWriteback(ctx context.Context, a *admission) (*writebackDecision, error) {
	w, err := prepareWriteback(a)
	if err != nil || w == nil {
		return nil, err
	}
	ms, _ := state.MechanicalStateFrom(ctx)
	violations, err := w.check(ctx, ms, a)
	if err != nil {
		return nil, err
	}
	if len(violations) > 0 {
		return &writebackDecision{call: w, blocked: &WritebackOutcome{Verdict: WritebackBlocked, Violations: violations}}, nil
	}
	receipt, found, err := w.existingReceipt(ms)
	if err != nil {
		return nil, err
	}
	if found && receipt.Tool == w.entry.name && receipt.IdempotencyKey == w.key && receipt.PayloadDigest != w.digest {
		return &writebackDecision{call: w, blocked: &WritebackOutcome{Verdict: WritebackBlocked, Violations: []WritebackViolation{{
			Check: "idempotency_key", Path: w.spec.PayloadPath,
			Reason: fmt.Sprintf("idempotency key was already applied by call %s with a different payload", receipt.CallID),
		}}}}, nil
	}
	if found {
		return &writebackDecision{call: w, noop: &WritebackOutcome{Verdict: WritebackNoop, Receipt: receipt}}, nil
	}
	return &writebackDecision{call: w}, nil
}

// outcome 是工具执行后记入日志的门禁结论：阻断与 NOOP 沿用执行前判定，放行的调用按结果生成回执与目标单元。
func (dec *writebackDecision) outcome(ctx context.Context, callID string, out *interfaces.ToolOutput) (*WritebackOutcome, []state.StateCell, error) {
	switch {
	case dec == nil:
		return nil, nil, nil
	case dec.blocked != nil:
		return dec.blocked, nil, nil
	case dec.noop != nil:
		return dec.noop, nil, nil
	}
	ms, _ := state.MechanicalStateFrom(ctx)
	return dec.call.applied(ctx, ms, callID, out)
}

// reconciledWriteback 为核对确认已生效的调用生成回执；工具已执行过，不再做执行前检查。
func reconciledWriteback(ctx context.Context, a *admission, callID string, out *interfaces.ToolOutput) (*WritebackOutcome, []state.StateCell, error) {
	w, err := prepareWriteback(a)
	if err != nil || w == nil {
		return nil, nil, err
	}
	return (&writebackDecision{call: w}).outcome(ctx, callID, out)
}

// blockedOutput 是交给模型的阻断结果，带违规项以便修正参数。
func blockedOutput(name string, o *WritebackOutcome) *interfaces.ToolOutput {
	return Rejected(fmt.Sprintf("tool %q write was blocked by the writeback gate", name), map[string]any{"violations": o.Violations})
}

// noopOutput 是未执行工具时交给模型的结果：写入已经生效，带已有回执。
func noopOutput(o *WritebackOutcome) *interfaces.ToolOutput {
	return &interfaces.ToolOutput{Success: true, Result: map[string]any{"writeback": string(WritebackNoop), "receipt": o.Receipt}}
}

// applied 在工具成功后生成回执单元与目标单元；结果不是成功时返回 nil。
func (w *writebackCall) applied(ctx context.Context, ms *state.MechanicalState, callID string, out *interfaces.ToolOutput) (*WritebackOutcome, []state.StateCell, error) {
	if w == nil || ms == nil || out == nil || !out.Success || out.Error != "" || !w.hasTarget || w.key == "" {
		return nil, nil, nil
	}
	if _, rejected := RejectedResult(out); rejected {
		return nil, nil, nil
	}
	result, err := canonicalValue(out.Result)
	if err != nil {
		return nil, nil, err
	}
	outcome := &WritebackOutcome{Verdict: WritebackApplied}
	undo, _ := lookupPath(result, w.spec.UndoPath)
	undoRef, _ := undo.(string)
	if undoRef == "" {
		outcome.Verdict = WritebackAppliedWithWarnings
		outcome.Warnings = []string{fmt.Sprintf("tool returned no undo handle at %q", w.spec.UndoPath)}
	}
	now := execscope.Now(ctx).UTC()
	current, _ := ms.GetCell(w.target)
	ref := w.receiptRef()
	receipt := state.WritebackReceipt{
		Tool:            w.entry.name,
		CallID:          callID,
		IdempotencyKey:  w.key,
		PayloadDigest:   w.digest,
		Target:          w.target,
		PreviousVersion: current.Provenance.Version,
		UndoRef:         undoRef,
		AppliedAt:       now,
	}
	outcome.Receipt = &receipt
	provenance := state.Provenance{ProducerTool: w.entry.name, CallID: callID, CapturedAt: now, Version: 1}
	receiptCell := state.StateCell{Scope: ref.Scope, Key: ref.Key, Value: receipt, Immutable: true, Provenance: provenance}
	provenance.ReceiptRef = ref.String()
	provenance.Version = current.Provenance.Version + 1
	target := state.StateCell{Scope: w.target.Scope, Key: w.target.Key, Value: w.payload, Provenance: provenance}
	return outcome, []state.StateCell{receiptCell, target}, nil
}

// keyedLock 按键串行；等待可被 ctx 取消。
type keyedLock struct {
	mu   sync.Mutex
	held map[string]chan struct{}
}

// lock 按排序顺序获取全部键，避免交叉等待；返回的函数释放全部键。
func (l *keyedLock) lock(ctx context.Context, keys []string) (func(), error) {
	keys = slices.Sorted(slices.Values(keys))
	keys = slices.Compact(keys)
	var acquired []string
	release := func() {
		l.mu.Lock()
		defer l.mu.Unlock()
		for _, k := range acquired {
			close(l.held[k])
			delete(l.held, k)
		}
		acquired = nil
	}
	for _, k := range keys {
		for {
			l.mu.Lock()
			if l.held == nil {
				l.held = map[string]chan struct{}{}
			}
			done, busy := l.held[k]
			if !busy {
				l.held[k] = make(chan struct{})
				l.mu.Unlock()
				acquired = append(acquired, k)
				break
			}
			l.mu.Unlock()
			select {
			case <-done:
			case <-ctx.Done():
				release()
				return nil, ctx.Err()
			}
		}
	}
	var once sync.Once
	return func() { once.Do(release) }, nil
}
