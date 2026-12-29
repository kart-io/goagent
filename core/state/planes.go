// Package state provides unified mechanical and workspace state planes,
// goal anchoring, and copy-on-write state snapshots for agent runs.
package state

import (
	"cmp"
	"context"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

// GoalAnchor captures the immutable mission goal, non-goals, hard constraints,
// and acceptance criteria across long-horizon turns.
type GoalAnchor struct {
	GoalID             string    `json:"goal_id"`
	Objective          string    `json:"objective"`
	NonGoals           []string  `json:"non_goals,omitempty"`
	HardConstraints    []string  `json:"hard_constraints,omitempty"`
	AcceptanceCriteria []string  `json:"acceptance_criteria,omitempty"`
	Version            int64     `json:"version,omitzero"`
	CreatedAt          time.Time `json:"created_at,omitzero"`
}

// Validate checks that the anchor carries a valid goal ID and objective.
func (g GoalAnchor) Validate() error {
	if strings.TrimSpace(g.GoalID) == "" || strings.TrimSpace(g.Objective) == "" {
		return agentErrors.New(agentErrors.KindInvalidInput, "目标锚点需要非空的 GoalID 与 Objective")
	}
	return nil
}

// Clone returns an independent copy of the goal anchor.
func (g GoalAnchor) Clone() GoalAnchor {
	g.NonGoals = slices.Clone(g.NonGoals)
	g.HardConstraints = slices.Clone(g.HardConstraints)
	g.AcceptanceCriteria = slices.Clone(g.AcceptanceCriteria)
	return g
}

// narrativePlane is the narrative plane: the goal anchor plus a cursor into
// the core/session event ledger. LedgerSeq is the Seq of the last ledger event
// already projected into the context; the ledger itself stays in core/session.
type narrativePlane struct {
	Anchor    GoalAnchor `json:"anchor"`
	LedgerSeq int64      `json:"ledger_seq,omitzero"`
}

// Provenance identifies the trusted tool call and receipt that produced a
// mechanical state cell.
type Provenance struct {
	ProducerTool string    `json:"producer_tool"`
	CallID       string    `json:"call_id"`
	ReceiptRef   string    `json:"receipt_ref,omitempty"`
	CapturedAt   time.Time `json:"captured_at"`
	ValidUntil   time.Time `json:"valid_until,omitzero"`
	Version      int64     `json:"version,omitzero"`
}

// CellRef locates a mechanical state cell. Scope names the tenant, session,
// or sub-agent the value belongs to; the same Key under different scopes
// refers to different cells.
type CellRef struct {
	Scope string `json:"scope"`
	Key   string `json:"key"`
}

// String returns the canonical "scope/key" representation of the cell reference.
func (r CellRef) String() string { return r.Scope + "/" + r.Key }

// WritebackScope is the scope of the receipt cells the tool Dispatcher's
// writeback gate records; a receipt's key is "<tool>/<idempotency key>".
const WritebackScope = "writeback"

// WritebackReceipt records one write applied through the tool Dispatcher's
// writeback gate. It is stored as an immutable cell in WritebackScope, and the
// written target cell's Provenance.ReceiptRef names that cell. IdempotencyKey
// is the hex SHA-256 of the declared idempotency key values; PayloadDigest
// is the hex SHA-256 of the written payload's canonical JSON; PreviousVersion
// is the target cell's version before the write (0 when it did not exist);
// UndoRef is the undo handle the tool returned, empty when it returned none.
type WritebackReceipt struct {
	Tool            string    `json:"tool"`
	CallID          string    `json:"call_id"`
	IdempotencyKey  string    `json:"idempotency_key"`
	PayloadDigest   string    `json:"payload_digest"`
	Target          CellRef   `json:"target"`
	PreviousVersion int64     `json:"previous_version,omitzero"`
	UndoRef         string    `json:"undo_ref,omitempty"`
	AppliedAt       time.Time `json:"applied_at"`
}

func (r CellRef) valid() bool {
	return strings.TrimSpace(r.Scope) != "" && strings.TrimSpace(r.Key) != ""
}

// StateCell stores an authoritative mechanical value with provenance and
// freshness boundaries; models cannot overwrite it through free-form text.
type StateCell struct {
	Scope      string     `json:"scope"`
	Key        string     `json:"key"`
	Value      any        `json:"value"`
	Provenance Provenance `json:"provenance"`
	Immutable  bool       `json:"immutable,omitzero"`
}

// Ref returns the cell's (Scope, Key) coordinate.
func (c StateCell) Ref() CellRef { return CellRef{Scope: c.Scope, Key: c.Key} }

// IsFresh reports whether the cell is valid at the given time.
func (c StateCell) IsFresh(now time.Time) bool {
	if c.Provenance.ValidUntil.IsZero() {
		return true
	}
	return now.Before(c.Provenance.ValidUntil)
}

// Clone returns a deep copy of the state cell that keeps every value and type
// unchanged. Values that cannot be copied, such as channels and functions, and
// data referenced only by unexported fields may stay shared with the original.
func (c StateCell) Clone() StateCell {
	c.Value = deepCopyValue(c.Value)
	return c
}

// MechanicalState maintains authoritative mechanical parameters and receipts
// separate from conversational narratives. Cells are keyed by CellRef.
type MechanicalState struct {
	mu    sync.RWMutex
	cells map[CellRef]StateCell
}

// NewMechanicalState creates an empty mechanical state plane.
func NewMechanicalState() *MechanicalState {
	return &MechanicalState{cells: make(map[CellRef]StateCell)}
}

type mechanicalStateKey struct{}

// WithMechanicalState binds m to ctx. The tool Dispatcher reads it to fill
// bound arguments and to record cells produced by tool results.
func WithMechanicalState(ctx context.Context, m *MechanicalState) context.Context {
	return context.WithValue(ctx, mechanicalStateKey{}, m)
}

// MechanicalStateFrom returns the MechanicalState bound by WithMechanicalState.
func MechanicalStateFrom(ctx context.Context) (*MechanicalState, bool) {
	m, _ := ctx.Value(mechanicalStateKey{}).(*MechanicalState)
	return m, m != nil
}

// SetCell writes or updates a state cell after verifying its coordinate,
// provenance, immutability, and monotonic version constraints.
func (m *MechanicalState) SetCell(cell StateCell) error {
	if !cell.Ref().valid() || strings.TrimSpace(cell.Provenance.ProducerTool) == "" || strings.TrimSpace(cell.Provenance.CallID) == "" {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "机械状态单元需要 Scope、Key、ProducerTool 与 CallID")
	}
	if cell.Provenance.CapturedAt.IsZero() {
		// wallclock: 无上下文数据结构写入默认取系统 UTC 时间。
		cell.Provenance.CapturedAt = time.Now().UTC()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cells == nil {
		m.cells = make(map[CellRef]StateCell)
	}
	if existing, ok := m.cells[cell.Ref()]; ok {
		if existing.Immutable {
			return agentErrors.Newf(agentErrors.KindConflict, "不可变机械状态单元 %s 不能被覆盖", cell.Ref())
		}
		if cell.Provenance.Version > 0 && existing.Provenance.Version > cell.Provenance.Version {
			return agentErrors.Newf(agentErrors.KindConflict, "机械状态单元 %s 版本回退（当前 %d，传入 %d）", cell.Ref(), existing.Provenance.Version, cell.Provenance.Version)
		}
	}
	m.cells[cell.Ref()] = cell.Clone()
	return nil
}

// GetCell retrieves a copy of the state cell at ref.
func (m *MechanicalState) GetCell(ref CellRef) (StateCell, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cell, ok := m.cells[ref]
	if !ok {
		return StateCell{}, false
	}
	return cell.Clone(), true
}

// RequireFresh verifies that the cell at ref exists, meets minVersion, and has
// not expired at now before executing state-sensitive side effects.
func (m *MechanicalState) RequireFresh(ref CellRef, minVersion int64, now time.Time) (StateCell, error) {
	cell, ok := m.GetCell(ref)
	if !ok {
		return StateCell{}, agentErrors.Newf(agentErrors.KindInvalidInput, "缺少必需的机械状态单元 %s", ref)
	}
	if minVersion > 0 && cell.Provenance.Version < minVersion {
		return StateCell{}, agentErrors.Newf(agentErrors.KindConflict, "机械状态单元 %s 版本过期（当前 %d，需要 >= %d）", ref, cell.Provenance.Version, minVersion)
	}
	if !cell.IsFresh(now) {
		return StateCell{}, agentErrors.Newf(agentErrors.KindConflict, "机械状态单元 %s 已超过有效期", ref)
	}
	return cell, nil
}

// Snapshot returns deep copies of all cells ordered by Scope, then Key.
func (m *MechanicalState) Snapshot() []StateCell {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make([]StateCell, 0, len(m.cells))
	for _, c := range m.cells {
		out = append(out, c.Clone())
	}
	slices.SortFunc(out, func(a, b StateCell) int {
		return cmp.Or(cmp.Compare(a.Scope, b.Scope), cmp.Compare(a.Key, b.Key))
	})
	return out
}

// Clone returns an independent copy of the mechanical state plane.
func (m *MechanicalState) Clone() *MechanicalState {
	c := NewMechanicalState()
	if m == nil {
		return c
	}
	for _, cell := range m.Snapshot() {
		c.cells[cell.Ref()] = cell
	}
	return c
}

// MarshalJSON serializes the cells as a JSON array ordered by Scope, then Key.
func (m *MechanicalState) MarshalJSON() ([]byte, error) {
	return json.Marshal(m.Snapshot())
}

// UnmarshalJSON restores cells from JSON, rejecting invalid or duplicate
// coordinates.
func (m *MechanicalState) UnmarshalJSON(data []byte) error {
	var list []StateCell
	if err := json.Unmarshal(data, &list); err != nil {
		return err
	}
	cells, err := indexCells(list)
	if err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cells = cells
	return nil
}

func indexCells(list []StateCell) (map[CellRef]StateCell, error) {
	cells := make(map[CellRef]StateCell, len(list))
	for _, c := range list {
		if !c.Ref().valid() || strings.TrimSpace(c.Provenance.ProducerTool) == "" || strings.TrimSpace(c.Provenance.CallID) == "" {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "机械状态单元 %s 缺少坐标或来源", c.Ref())
		}
		if _, dup := cells[c.Ref()]; dup {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "机械状态单元 %s 重复", c.Ref())
		}
		cells[c.Ref()] = c
	}
	return cells, nil
}

// UnifiedState separates agent runtime state into two orthogonal planes:
// the narrative (goal anchor and ledger cursor) and mechanical state with
// provenance. It also carries the run-level taint set, which only grows.
type UnifiedState struct {
	Mechanical *MechanicalState
	mu         sync.RWMutex
	narrative  narrativePlane
	taintedBy  []string
}

// NewUnifiedState creates a UnifiedState initialized with the given GoalAnchor.
func NewUnifiedState(anchor GoalAnchor) *UnifiedState {
	return &UnifiedState{
		Mechanical: NewMechanicalState(),
		narrative:  narrativePlane{Anchor: anchor.Clone()},
	}
}

// Anchor returns a copy of the goal anchor.
func (u *UnifiedState) Anchor() GoalAnchor {
	u.mu.RLock()
	defer u.mu.RUnlock()
	return u.narrative.Anchor.Clone()
}

// AdvanceLedger moves the ledger cursor to seq; the cursor never moves back.
func (u *UnifiedState) AdvanceLedger(seq int64) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if seq < u.narrative.LedgerSeq {
		return agentErrors.Newf(agentErrors.KindConflict, "Ledger 游标不能回退（当前 %d，传入 %d）", u.narrative.LedgerSeq, seq)
	}
	u.narrative.LedgerSeq = seq
	return nil
}

type unifiedStateKey struct{}

// WithUnifiedState binds u to ctx together with its MechanicalState, so
// MechanicalStateFrom returns u.Mechanical. The tool Dispatcher reads the
// taint set from it and adds the labels of untrusted results to it.
func WithUnifiedState(ctx context.Context, u *UnifiedState) context.Context {
	var m *MechanicalState
	if u != nil {
		m = u.Mechanical
	}
	return context.WithValue(WithMechanicalState(ctx, m), unifiedStateKey{}, u)
}

// UnifiedStateFrom returns the UnifiedState bound by WithUnifiedState.
func UnifiedStateFrom(ctx context.Context) (*UnifiedState, bool) {
	u, _ := ctx.Value(unifiedStateKey{}).(*UnifiedState)
	return u, u != nil
}

// AddTaint adds untrusted source labels to the run-level taint set. Labels
// are never removed within a run. Markers internal to the runtime are ignored.
func (u *UnifiedState) AddTaint(labels ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, l := range execscope.PublicTaint(labels) {
		if l = strings.TrimSpace(l); l != "" && !slices.Contains(u.taintedBy, l) {
			u.taintedBy = append(u.taintedBy, l)
		}
	}
	slices.Sort(u.taintedBy)
}

// TaintedBy returns the sorted untrusted source labels seen in this run.
func (u *UnifiedState) TaintedBy() []string {
	u.mu.RLock()
	defer u.mu.RUnlock()
	return slices.Clone(u.taintedBy)
}

// Clone returns an independent deep copy of all planes and the taint set.
func (u *UnifiedState) Clone() *UnifiedState {
	u.mu.RLock()
	defer u.mu.RUnlock()
	n := u.narrative
	n.Anchor = n.Anchor.Clone()
	return &UnifiedState{
		Mechanical: u.Mechanical.Clone(),
		narrative:  n,
		taintedBy:  slices.Clone(u.taintedBy),
	}
}

type unifiedStateWire struct {
	Narrative  narrativePlane `json:"narrative"`
	Mechanical []StateCell    `json:"mechanical,omitempty"`
	TaintedBy  []string       `json:"tainted_by,omitempty"`
}

// MarshalJSON encodes all planes and the taint set into JSON.
func (u *UnifiedState) MarshalJSON() ([]byte, error) {
	c := u.Clone()
	return json.Marshal(unifiedStateWire{
		Narrative:  c.narrative,
		Mechanical: c.Mechanical.Snapshot(),
		TaintedBy:  c.taintedBy,
	})
}

// UnmarshalJSON restores all planes and the taint set from JSON. Existing
// Mechanical plane is restored in place, so a context bound with
// WithMechanicalState keeps seeing the restored cells.
func (u *UnifiedState) UnmarshalJSON(data []byte) error {
	var wire unifiedStateWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	cells, err := indexCells(wire.Mechanical)
	if err != nil {
		return err
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.narrative = wire.Narrative
	if u.Mechanical == nil {
		u.Mechanical = &MechanicalState{cells: cells}
	} else {
		u.Mechanical.mu.Lock()
		u.Mechanical.cells = cells
		u.Mechanical.mu.Unlock()
	}
	taint := slices.Clone(wire.TaintedBy)
	slices.Sort(taint)
	u.taintedBy = slices.Compact(taint)
	return nil
}
