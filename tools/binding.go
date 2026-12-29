package tools

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

// ToolBinding is the host's declaration of which arguments of one tool the
// Dispatcher fills from the MechanicalState bound to ctx by
// state.WithMechanicalState, and which result fields it records back as cells.
// Bindings belong to the host's trust boundary, like MetadataOverrides: the
// tool cannot declare them itself.
//
// Bound input fields are removed from the schema the model sees. The model
// supplying one anyway, a missing cell, a cell from another producer or an
// expired cell are argument errors: the call never falls back to a value the
// model generated. The journal intent leaves bound fields out, so a completed
// call replays even after its input cell expired.
//
// Output cells are written into the same journal record as the tool result,
// and both first execution and replay apply them to MechanicalState after
// decoding. On resume, bind a MechanicalState in the state the run started
// with (usually empty): replaying the journal in order rebuilds the cells with
// their provenance. Results of substituted calls record no cells.
type ToolBinding struct {
	Inputs  []InputBinding  `json:"inputs,omitempty"`
	Outputs []OutputBinding `json:"outputs,omitempty"`
}

// InputBinding fills the top-level argument Field from Cell. A non-empty
// Producer requires the cell to have been produced by that tool.
type InputBinding struct {
	Field    string        `json:"field"`
	Cell     state.CellRef `json:"cell"`
	Producer string        `json:"producer,omitempty"`
}

// OutputBinding records the value at Path in a successful result as Cell.
// Path is a dot-separated path into the JSON form of ToolOutput.Result; an
// empty Path records the whole Result. A positive TTL sets the cell's
// ValidUntil. A call whose output would overwrite an existing immutable cell
// is rejected before it runs, so calls producing a cell that any binding marks
// Immutable run one at a time per MechanicalState; a missing path records nothing and emits a
// state_binding_missing event.
type OutputBinding struct {
	Path      string        `json:"path,omitempty"`
	Cell      state.CellRef `json:"cell"`
	TTL       time.Duration `json:"ttl,omitzero"`
	Immutable bool          `json:"immutable,omitzero"`
}

func bindingError(tool, format string, args ...any) error {
	return agentErrors.Newf(agentErrors.KindInvalidConfig, format, args...)
}

func validRef(r state.CellRef) bool {
	return strings.TrimSpace(r.Scope) != "" && strings.TrimSpace(r.Key) != ""
}

// checkBindings 校验绑定声明，并为有输入绑定的工具生成去掉绑定字段的模型可见 schema。
func (d *Dispatcher) checkBindings() error {
	for _, name := range slices.Sorted(maps.Keys(d.config.Bindings)) {
		entry, ok := d.entries[name]
		if !ok {
			return bindingError(name, "参数绑定登记了未注册的工具 %q", name)
		}
		b := d.config.Bindings[name]
		fields := make([]string, 0, len(b.Inputs))
		for _, in := range b.Inputs {
			switch {
			case strings.TrimSpace(in.Field) == "":
				return bindingError(name, "工具 %q 的输入绑定缺少字段名", name)
			case slices.Contains(fields, in.Field):
				return bindingError(name, "工具 %q 的输入字段 %q 重复绑定", name, in.Field)
			case !validRef(in.Cell):
				return bindingError(name, "工具 %q 的输入字段 %q 需要 Scope 与 Key", name, in.Field)
			}
			fields = append(fields, in.Field)
		}
		var cells []state.CellRef
		for _, out := range b.Outputs {
			switch {
			case !validRef(out.Cell):
				return bindingError(name, "工具 %q 的输出绑定 %q 需要 Scope 与 Key", name, out.Path)
			case slices.Contains(cells, out.Cell):
				return bindingError(name, "工具 %q 的输出单元 %s 重复绑定", name, out.Cell)
			case out.TTL < 0:
				return bindingError(name, "工具 %q 的输出单元 %s 有效期不能为负", name, out.Cell)
			case out.Path != "" && slices.Contains(strings.Split(out.Path, "."), ""):
				return bindingError(name, "工具 %q 的输出路径 %q 无效", name, out.Path)
			}
			cells = append(cells, out.Cell)
			if out.Immutable {
				d.immutableCells[out.Cell] = true
			}
		}
		entry.binding = b
		if len(fields) > 0 {
			schema, err := stripBoundFields(name, entry.schema, fields)
			if err != nil {
				return err
			}
			entry.modelSchema = schema
		}
		d.entries[name] = entry
	}
	for _, name := range slices.Sorted(maps.Keys(d.entries)) {
		if d.entries[name].metadata.RequiresFreshState && len(d.config.Bindings[name].Inputs) == 0 {
			return bindingError(name, "工具 %q 声明了 RequiresFreshState，须在 DispatchConfig.Bindings 登记输入绑定", name)
		}
	}
	return nil
}

// stripBoundFields 从顶层 properties 与 required 中去掉绑定字段；字段必须是顶层属性。
func stripBoundFields(name, raw string, fields []string) (string, error) {
	var schema map[string]any
	if err := json.Unmarshal([]byte(raw), &schema, json.UseNumber); err != nil {
		return "", bindingError(name, "工具 %q 的参数 schema 无法解析：%v", name, err)
	}
	props, _ := schema["properties"].(map[string]any)
	for _, f := range fields {
		if _, ok := props[f]; !ok {
			return "", bindingError(name, "工具 %q 的输入字段 %q 不是 schema 的顶层属性", name, f)
		}
		delete(props, f)
	}
	if required, ok := schema["required"].([]any); ok {
		schema["required"] = slices.DeleteFunc(required, func(v any) bool {
			s, _ := v.(string)
			return slices.Contains(fields, s)
		})
	}
	data, err := json.Marshal(schema)
	return string(data), err
}

// boundState 返回绑定与写回门禁所需的机械状态；都没有时返回 nil。
func boundState(ctx context.Context, entry dispatchEntry, callID string) (*state.MechanicalState, error) {
	if len(entry.binding.Inputs) == 0 && len(entry.binding.Outputs) == 0 && entry.writeback == nil {
		return nil, nil
	}
	ms, ok := state.MechanicalStateFrom(ctx)
	if !ok {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "工具 %q 声明了参数绑定或写回门禁，但 ctx 未绑定 MechanicalState", entry.name)
	}
	if entry.writeback != nil && callID == "" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "工具 %q 声明了写回门禁，调用需要 CallID 作为回执来源", entry.name)
	}
	if len(entry.binding.Outputs) > 0 && callID == "" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "工具 %q 声明了输出绑定，调用需要 CallID 作为来源", entry.name)
	}
	return ms, nil
}

// bindInputs 把绑定单元的值注入参数副本，返回注入时的单元供执行前复核。过期单元仅在日志中已有完成记录时放行，保证完成的调用可以回放。
func bindInputs(ctx context.Context, ms *state.MechanicalState, entry dispatchEntry, input *interfaces.ToolInput) ([]state.StateCell, error) {
	if len(entry.binding.Inputs) == 0 {
		return nil, nil
	}
	args := maps.Clone(input.Args)
	now := execscope.Now(ctx)
	pinned := make([]state.StateCell, 0, len(entry.binding.Inputs))
	for _, b := range entry.binding.Inputs {
		if _, supplied := args[b.Field]; supplied {
			return nil, &ArgumentError{Message: fmt.Sprintf("tool %q argument %q is filled from recorded state and must not be supplied", entry.name, b.Field)}
		}
		cell, ok := ms.GetCell(b.Cell)
		if !ok {
			return nil, &ArgumentError{Message: fmt.Sprintf("tool %q argument %q needs state that has not been recorded yet; call the tool that produces it first", entry.name, b.Field)}
		}
		if b.Producer != "" && cell.Provenance.ProducerTool != b.Producer {
			return nil, &ArgumentError{Message: fmt.Sprintf("tool %q argument %q needs state produced by tool %q", entry.name, b.Field, b.Producer)}
		}
		if !cell.IsFresh(now) {
			completed, err := completedCall(ctx, input.CallID)
			if err != nil {
				return nil, err
			}
			if completed == nil {
				return nil, &ArgumentError{Message: fmt.Sprintf("tool %q argument %q needs state that has expired; call the tool that produces it again", entry.name, b.Field)}
			}
		}
		args[b.Field] = cell.Value
		pinned = append(pinned, cell)
	}
	input.Args = args
	return pinned, nil
}

// recheckFresh 在准入与审批之后复核 RequiresFreshState 工具注入的单元：仍在、未过期且仍是注入时那一版。
// 审批可能等待很久，期间状态被改写或过期时按旧值执行就是错的，因此中止而不是交还模型。
func recheckFresh(ctx context.Context, a *admission) error {
	if !a.entry.metadata.RequiresFreshState || len(a.pinned) == 0 {
		return nil
	}
	ms, _ := state.MechanicalStateFrom(ctx)
	now := execscope.Now(ctx)
	for _, pin := range a.pinned {
		cell, err := ms.RequireFresh(pin.Ref(), 0, now)
		if err == nil && (cell.Provenance.Version != pin.Provenance.Version || cell.Provenance.CallID != pin.Provenance.CallID) {
			err = agentErrors.Newf(agentErrors.KindConflict, "机械状态单元 %s 已被改写（注入时版本 %d，当前版本 %d）", pin.Ref(), pin.Provenance.Version, cell.Provenance.Version)
		}
		if err != nil {
			return agentErrors.Wrapf(err, agentErrors.KindConflict, "工具 %q 注入的状态在执行前已失效", a.entry.name)
		}
	}
	return nil
}

// intentArgs 去掉绑定字段：注入值由状态决定，不属于模型发起的调用意图。
func intentArgs(entry dispatchEntry, args map[string]any) map[string]any {
	if len(entry.binding.Inputs) == 0 {
		return args
	}
	out := maps.Clone(args)
	for _, b := range entry.binding.Inputs {
		delete(out, b.Field)
	}
	return out
}

// outputLockKeys 是产出可能不可变的单元时须串行的键。含机械状态的地址，不同会话的同名单元互不等待；
// 替代调用不产出单元。
func (d *Dispatcher) outputLockKeys(ms *state.MechanicalState, a *admission) []string {
	if a.substitutedFor != "" {
		return nil
	}
	var keys []string
	for _, b := range a.entry.binding.Outputs {
		if d.immutableCells[b.Cell] {
			keys = append(keys, fmt.Sprintf("cell:%p:%s", ms, b.Cell))
		}
	}
	return keys
}

// immutableConflict 返回会覆盖已有不可变单元的输出绑定说明；为空表示没有冲突。
func immutableConflict(ms *state.MechanicalState, entry dispatchEntry) string {
	for _, b := range entry.binding.Outputs {
		if cell, ok := ms.GetCell(b.Cell); ok && cell.Immutable {
			return fmt.Sprintf("tool %q would overwrite immutable recorded state %s", entry.name, b.Cell)
		}
	}
	return ""
}

// produceCells 按输出绑定从成功结果生成单元；版本取当前版本加一。
func produceCells(ctx context.Context, ms *state.MechanicalState, a *admission, callID string, out *interfaces.ToolOutput) ([]state.StateCell, error) {
	if ms == nil || a == nil || out == nil || !out.Success || out.Error != "" || len(a.entry.binding.Outputs) == 0 {
		return nil, nil
	}
	if a.substitutedFor != "" {
		return nil, nil
	}
	if _, rejected := RejectedResult(out); rejected {
		return nil, nil
	}
	data, err := json.Marshal(out.Result)
	if err != nil {
		return nil, err
	}
	var result any
	if err := json.Unmarshal(data, &result, json.UseNumber); err != nil {
		return nil, err
	}
	now := execscope.Now(ctx).UTC()
	cells := make([]state.StateCell, 0, len(a.entry.binding.Outputs))
	for _, b := range a.entry.binding.Outputs {
		value, ok := lookupPath(result, b.Path)
		if !ok {
			observe.Emit(ctx, observe.Event{Type: "state_binding_missing", Path: b.Path})
			continue
		}
		current, _ := ms.GetCell(b.Cell)
		cell := state.StateCell{
			Scope:     b.Cell.Scope,
			Key:       b.Cell.Key,
			Value:     value,
			Immutable: b.Immutable,
			Provenance: state.Provenance{
				ProducerTool: a.entry.name,
				CallID:       callID,
				CapturedAt:   now,
				Version:      current.Provenance.Version + 1,
			},
		}
		if b.TTL > 0 {
			cell.Provenance.ValidUntil = now.Add(b.TTL)
		}
		cells = append(cells, cell)
	}
	return cells, nil
}

func lookupPath(v any, path string) (any, bool) {
	if path == "" {
		return v, v != nil
	}
	for _, seg := range strings.Split(path, ".") {
		m, ok := v.(map[string]any)
		if !ok {
			return nil, false
		}
		if v, ok = m[seg]; !ok {
			return nil, false
		}
	}
	return v, v != nil
}

// applyCells 把日志记录中的单元写回机械状态；同一调用产生的同版本单元已在时跳过，回放对不可变单元幂等。
func applyCells(ms *state.MechanicalState, cells []state.StateCell) error {
	for _, c := range cells {
		if cur, ok := ms.GetCell(c.Ref()); ok && cur.Provenance.CallID == c.Provenance.CallID && cur.Provenance.Version == c.Provenance.Version {
			continue
		}
		if err := ms.SetCell(c); err != nil {
			return err
		}
	}
	return nil
}
