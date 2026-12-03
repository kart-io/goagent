package state

import (
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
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
		return agentErrors.New(agentErrors.CodeStateValidation, "目标锚点需要非空的 GoalID 与 Objective").
			WithComponent("state").
			WithOperation("validate_goal_anchor")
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

// StateCell stores an authoritative mechanical value with provenance and
// freshness boundaries; models cannot overwrite it through free-form text.
type StateCell struct {
	Key        string     `json:"key"`
	Value      any        `json:"value"`
	Provenance Provenance `json:"provenance"`
	Immutable  bool       `json:"immutable,omitzero"`
}

// IsFresh reports whether the cell is valid at the given time.
func (c StateCell) IsFresh(now time.Time) bool {
	if c.Provenance.ValidUntil.IsZero() {
		return true
	}
	return now.Before(c.Provenance.ValidUntil)
}

// Clone returns a deep copy of the state cell.
func (c StateCell) Clone() StateCell {
	c.Value = deepCopyValue(c.Value)
	return c
}

// MechanicalState maintains authoritative mechanical parameters and receipts
// separate from conversational narratives.
type MechanicalState struct {
	mu    sync.RWMutex
	cells map[string]StateCell
}

// NewMechanicalState creates an empty mechanical state plane.
func NewMechanicalState() *MechanicalState {
	return &MechanicalState{cells: make(map[string]StateCell)}
}

// SetCell writes or updates a state cell after verifying provenance,
// immutability, and monotonic version constraints.
func (m *MechanicalState) SetCell(cell StateCell) error {
	if strings.TrimSpace(cell.Key) == "" || strings.TrimSpace(cell.Provenance.ProducerTool) == "" || strings.TrimSpace(cell.Provenance.CallID) == "" {
		return agentErrors.New(agentErrors.CodeStateValidation, "机械状态单元需要 Key、ProducerTool 与 CallID").
			WithComponent("mechanical_state").
			WithOperation("set_cell")
	}
	if cell.Provenance.CapturedAt.IsZero() {
		cell.Provenance.CapturedAt = time.Now().UTC()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cells == nil {
		m.cells = make(map[string]StateCell)
	}
	if existing, ok := m.cells[cell.Key]; ok {
		if existing.Immutable {
			return agentErrors.Newf(agentErrors.CodeConflict, "不可变机械状态单元 %q 不能被覆盖", cell.Key).
				WithComponent("mechanical_state").
				WithOperation("set_cell")
		}
		if cell.Provenance.Version > 0 && existing.Provenance.Version > cell.Provenance.Version {
			return agentErrors.Newf(agentErrors.CodeConflict, "机械状态单元 %q 版本回退（当前 %d，传入 %d）", cell.Key, existing.Provenance.Version, cell.Provenance.Version).
				WithComponent("mechanical_state").
				WithOperation("set_cell")
		}
	}
	m.cells[cell.Key] = cell.Clone()
	return nil
}

// GetCell retrieves a copy of the state cell by key.
func (m *MechanicalState) GetCell(key string) (StateCell, bool) {
	m.mu.RLock()
	defer m.mu.RUnlock()
	cell, ok := m.cells[key]
	if !ok {
		return StateCell{}, false
	}
	return cell.Clone(), true
}

// RequireFresh verifies that key exists, meets minVersion, and has not expired
// at now before executing state-sensitive side effects.
func (m *MechanicalState) RequireFresh(key string, minVersion int64, now time.Time) (StateCell, error) {
	cell, ok := m.GetCell(key)
	if !ok {
		return StateCell{}, agentErrors.Newf(agentErrors.CodeStateValidation, "缺少必需的机械状态单元 %q", key).
			WithComponent("mechanical_state").
			WithOperation("require_fresh")
	}
	if minVersion > 0 && cell.Provenance.Version < minVersion {
		return StateCell{}, agentErrors.Newf(agentErrors.CodeConflict, "机械状态单元 %q 版本过期（当前 %d，需要 >= %d）", key, cell.Provenance.Version, minVersion).
			WithComponent("mechanical_state").
			WithOperation("require_fresh")
	}
	if !cell.IsFresh(now) {
		return StateCell{}, agentErrors.Newf(agentErrors.CodeConflict, "机械状态单元 %q 已超过有效期", key).
			WithComponent("mechanical_state").
			WithOperation("require_fresh")
	}
	return cell, nil
}

// Snapshot returns a deep-copied map of all mechanical cells.
func (m *MechanicalState) Snapshot() map[string]StateCell {
	m.mu.RLock()
	defer m.mu.RUnlock()
	out := make(map[string]StateCell, len(m.cells))
	for k, v := range m.cells {
		out[k] = v.Clone()
	}
	return out
}

// Clone returns an independent copy of the mechanical state plane.
func (m *MechanicalState) Clone() *MechanicalState {
	if m == nil {
		return NewMechanicalState()
	}
	return &MechanicalState{cells: m.Snapshot()}
}

// MarshalJSON serializes mechanical cells as a JSON object.
func (m *MechanicalState) MarshalJSON() ([]byte, error) {
	return json.Marshal(m.Snapshot())
}

// UnmarshalJSON restores mechanical cells from JSON.
func (m *MechanicalState) UnmarshalJSON(data []byte) error {
	var cells map[string]StateCell
	if err := json.Unmarshal(data, &cells); err != nil {
		return err
	}
	if cells == nil {
		cells = make(map[string]StateCell)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.cells = cells
	return nil
}

// StepStatus describes the execution lifecycle state of one PlanStep.
type StepStatus string

const (
	StepPending          StepStatus = "pending"
	StepReady            StepStatus = "ready"
	StepRunning          StepStatus = "running"
	StepAwaitingApproval StepStatus = "awaiting_approval"
	StepCompleted        StepStatus = "completed"
	StepBlocked          StepStatus = "blocked"
	StepFailed           StepStatus = "failed"
)

// PlanStep represents a typed unit of work in the execution workspace DAG.
type PlanStep struct {
	ID              string     `json:"id"`
	Title           string     `json:"title"`
	DependsOn       []string   `json:"depends_on,omitempty"`
	AllowedTools    []string   `json:"allowed_tools,omitempty"`
	ExpectedOutputs []string   `json:"expected_outputs,omitempty"`
	Verification    string     `json:"verification,omitempty"`
	RollbackHint    string     `json:"rollback_hint,omitempty"`
	Status          StepStatus `json:"status"`
	ArtifactRefs    []string   `json:"artifact_refs,omitempty"`
	Attempt         int        `json:"attempt,omitzero"`
	Error           string     `json:"error,omitempty"`
}

// Clone returns an independent copy of the plan step.
func (s PlanStep) Clone() PlanStep {
	s.DependsOn = slices.Clone(s.DependsOn)
	s.AllowedTools = slices.Clone(s.AllowedTools)
	s.ExpectedOutputs = slices.Clone(s.ExpectedOutputs)
	s.ArtifactRefs = slices.Clone(s.ArtifactRefs)
	return s
}

// PlanWorkspace tracks the typed execution DAG and milestone progress.
type PlanWorkspace struct {
	mu    sync.RWMutex
	steps []PlanStep
}

// NewPlanWorkspace creates an empty plan workspace.
func NewPlanWorkspace() *PlanWorkspace {
	return &PlanWorkspace{}
}

// SetSteps validates and installs a plan DAG, rejecting unknown dependencies,
// cycles, or attempts to revert already completed steps.
func (w *PlanWorkspace) SetSteps(steps []PlanStep) error {
	cloned := make([]PlanStep, len(steps))
	byID := make(map[string]int, len(steps))
	for i, s := range steps {
		if strings.TrimSpace(s.ID) == "" {
			return agentErrors.New(agentErrors.CodeStateValidation, "计划步骤需要非空 ID").
				WithComponent("plan_workspace").
				WithOperation("set_steps")
		}
		if _, dup := byID[s.ID]; dup {
			return agentErrors.Newf(agentErrors.CodeStateValidation, "计划步骤 ID %q 重复", s.ID).
				WithComponent("plan_workspace").
				WithOperation("set_steps")
		}
		c := s.Clone()
		if c.Status == "" {
			c.Status = StepPending
		}
		byID[c.ID] = i
		cloned[i] = c
	}
	for _, s := range cloned {
		for _, dep := range s.DependsOn {
			if _, ok := byID[dep]; !ok {
				return agentErrors.Newf(agentErrors.CodeStateValidation, "计划步骤 %q 依赖不存在的前置步骤 %q", s.ID, dep).
					WithComponent("plan_workspace").
					WithOperation("set_steps")
			}
		}
	}
	if err := detectPlanCycle(cloned, byID); err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	// 已提交完成的步骤在局部重规划中不得静默回退。
	prev := make(map[string]PlanStep, len(w.steps))
	for _, s := range w.steps {
		prev[s.ID] = s
	}
	for _, next := range cloned {
		if old, ok := prev[next.ID]; ok && old.Status == StepCompleted && next.Status != StepCompleted {
			return agentErrors.Newf(agentErrors.CodeConflict, "已完成步骤 %q 不能在重规划中被回退为 %q", next.ID, next.Status).
				WithComponent("plan_workspace").
				WithOperation("set_steps")
		}
	}
	w.steps = cloned
	return nil
}

func detectPlanCycle(steps []PlanStep, byID map[string]int) error {
	// 0 = 未访问, 1 = 访问中, 2 = 已完成
	mark := make([]int, len(steps))
	var visit func(int) error
	visit = func(idx int) error {
		switch mark[idx] {
		case 1:
			return agentErrors.Newf(agentErrors.CodeStateValidation, "计划 DAG 存在循环依赖（涉及步骤 %q）", steps[idx].ID).
				WithComponent("plan_workspace").
				WithOperation("validate_dag")
		case 2:
			return nil
		}
		mark[idx] = 1
		for _, dep := range steps[idx].DependsOn {
			if err := visit(byID[dep]); err != nil {
				return err
			}
		}
		mark[idx] = 2
		return nil
	}
	for i := range steps {
		if mark[i] == 0 {
			if err := visit(i); err != nil {
				return err
			}
		}
	}
	return nil
}

// ReadySteps returns steps whose dependencies are all completed and whose
// status is pending or ready.
func (w *PlanWorkspace) ReadySteps() []PlanStep {
	w.mu.RLock()
	defer w.mu.RUnlock()
	statusByID := make(map[string]StepStatus, len(w.steps))
	for _, s := range w.steps {
		statusByID[s.ID] = s.Status
	}
	var ready []PlanStep
	for _, s := range w.steps {
		if s.Status != StepPending && s.Status != StepReady {
			continue
		}
		allDone := true
		for _, dep := range s.DependsOn {
			if statusByID[dep] != StepCompleted {
				allDone = false
				break
			}
		}
		if allDone {
			ready = append(ready, s.Clone())
		}
	}
	return ready
}

// MarkStatus updates the status, artifacts, and error message of step id.
func (w *PlanWorkspace) MarkStatus(id string, status StepStatus, artifacts []string, errMsg string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i := range w.steps {
		if w.steps[i].ID != id {
			continue
		}
		if w.steps[i].Status == StepCompleted && status != StepCompleted {
			return agentErrors.Newf(agentErrors.CodeConflict, "已完成步骤 %q 状态不可变", id).
				WithComponent("plan_workspace").
				WithOperation("mark_status")
		}
		w.steps[i].Status = status
		if len(artifacts) > 0 {
			w.steps[i].ArtifactRefs = append(slices.Clone(w.steps[i].ArtifactRefs), artifacts...)
		}
		w.steps[i].Error = errMsg
		if status == StepRunning {
			w.steps[i].Attempt++
		}
		return nil
	}
	return agentErrors.Newf(agentErrors.CodeNotFound, "计划步骤 %q 不存在", id).
		WithComponent("plan_workspace").
		WithOperation("mark_status")
}

// Steps returns a cloned slice of all steps in order.
func (w *PlanWorkspace) Steps() []PlanStep {
	w.mu.RLock()
	defer w.mu.RUnlock()
	out := make([]PlanStep, len(w.steps))
	for i, s := range w.steps {
		out[i] = s.Clone()
	}
	return out
}

// Clone returns an independent copy of the plan workspace.
func (w *PlanWorkspace) Clone() *PlanWorkspace {
	if w == nil {
		return NewPlanWorkspace()
	}
	return &PlanWorkspace{steps: w.Steps()}
}

// MarshalJSON serializes the workspace steps.
func (w *PlanWorkspace) MarshalJSON() ([]byte, error) {
	return json.Marshal(w.Steps())
}

// UnmarshalJSON restores workspace steps and validates DAG invariants.
func (w *PlanWorkspace) UnmarshalJSON(data []byte) error {
	var steps []PlanStep
	if err := json.Unmarshal(data, &steps); err != nil {
		return err
	}
	return w.SetSteps(steps)
}

// UnifiedState separates agent runtime state into three orthogonal planes:
// narrative anchor, mechanical state with provenance, and task workspace DAG.
type UnifiedState struct {
	Anchor     GoalAnchor       `json:"anchor"`
	Mechanical *MechanicalState `json:"mechanical"`
	Workspace  *PlanWorkspace   `json:"workspace"`
	narrative  *AgentState      // 兼容过渡的轻量叙事键值投影
	mu         sync.RWMutex
}

// NewUnifiedState creates a UnifiedState initialized with the given GoalAnchor.
func NewUnifiedState(anchor GoalAnchor) *UnifiedState {
	return &UnifiedState{
		Anchor:     anchor.Clone(),
		Mechanical: NewMechanicalState(),
		Workspace:  NewPlanWorkspace(),
		narrative:  NewAgentState(),
	}
}

func (u *UnifiedState) ensure() {
	if u.Mechanical == nil {
		u.Mechanical = NewMechanicalState()
	}
	if u.Workspace == nil {
		u.Workspace = NewPlanWorkspace()
	}
	if u.narrative == nil {
		u.narrative = NewAgentState()
	}
}

// Get retrieves a narrative metadata value by key (State interface compatibility).
func (u *UnifiedState) Get(key string) (any, bool) {
	u.mu.RLock()
	n := u.narrative
	u.mu.RUnlock()
	if n == nil {
		return nil, false
	}
	return n.Get(key)
}

// Set writes a narrative metadata value by key (State interface compatibility).
func (u *UnifiedState) Set(key string, value any) {
	u.mu.Lock()
	u.ensure()
	n := u.narrative
	u.mu.Unlock()
	n.Set(key, value)
}

// Update applies batch updates to narrative metadata (State interface compatibility).
func (u *UnifiedState) Update(updates map[string]any) {
	u.mu.Lock()
	u.ensure()
	n := u.narrative
	u.mu.Unlock()
	n.Update(updates)
}

// Snapshot returns a copy of narrative metadata (State interface compatibility).
func (u *UnifiedState) Snapshot() map[string]any {
	u.mu.RLock()
	n := u.narrative
	u.mu.RUnlock()
	if n == nil {
		return map[string]any{}
	}
	return n.Snapshot()
}

// Clone returns an independent deep copy of all three planes.
func (u *UnifiedState) Clone() State {
	u.mu.RLock()
	defer u.mu.RUnlock()
	cloned := &UnifiedState{
		Anchor:     u.Anchor.Clone(),
		Mechanical: u.Mechanical.Clone(),
		Workspace:  u.Workspace.Clone(),
		narrative:  NewAgentState(),
	}
	if u.narrative != nil {
		cloned.narrative = u.narrative.Clone().(*AgentState)
	}
	return cloned
}

// Delete removes a key from narrative metadata.
func (u *UnifiedState) Delete(key string) {
	u.mu.RLock()
	n := u.narrative
	u.mu.RUnlock()
	if n != nil {
		n.Delete(key)
	}
}

// Clear resets narrative metadata.
func (u *UnifiedState) Clear() {
	u.mu.RLock()
	n := u.narrative
	u.mu.RUnlock()
	if n != nil {
		n.Clear()
	}
}

// Keys returns all narrative metadata keys.
func (u *UnifiedState) Keys() []string {
	u.mu.RLock()
	n := u.narrative
	u.mu.RUnlock()
	if n == nil {
		return nil
	}
	return n.Keys()
}

// Size returns the number of narrative metadata entries.
func (u *UnifiedState) Size() int {
	u.mu.RLock()
	n := u.narrative
	u.mu.RUnlock()
	if n == nil {
		return 0
	}
	return n.Size()
}

type unifiedStateWire struct {
	Anchor     GoalAnchor           `json:"anchor"`
	Mechanical map[string]StateCell `json:"mechanical,omitempty"`
	Workspace  []PlanStep           `json:"workspace,omitempty"`
	Narrative  map[string]any       `json:"narrative,omitempty"`
}

// MarshalJSON encodes all three state planes into JSON.
func (u *UnifiedState) MarshalJSON() ([]byte, error) {
	u.mu.RLock()
	anchor := u.Anchor.Clone()
	mech := u.Mechanical
	ws := u.Workspace
	nar := u.narrative
	u.mu.RUnlock()
	wire := unifiedStateWire{Anchor: anchor}
	if mech != nil {
		wire.Mechanical = mech.Snapshot()
	}
	if ws != nil {
		wire.Workspace = ws.Steps()
	}
	if nar != nil {
		wire.Narrative = nar.Snapshot()
	}
	return json.Marshal(wire)
}

// UnmarshalJSON restores all three state planes from JSON.
func (u *UnifiedState) UnmarshalJSON(data []byte) error {
	var wire unifiedStateWire
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	mech := NewMechanicalState()
	if len(wire.Mechanical) > 0 {
		mech.cells = maps.Clone(wire.Mechanical)
	}
	ws := NewPlanWorkspace()
	if len(wire.Workspace) > 0 {
		if err := ws.SetSteps(wire.Workspace); err != nil {
			return err
		}
	}
	u.mu.Lock()
	defer u.mu.Unlock()
	u.Anchor = wire.Anchor.Clone()
	u.Mechanical = mech
	u.Workspace = ws
	u.narrative = NewAgentStateWithData(wire.Narrative)
	return nil
}
