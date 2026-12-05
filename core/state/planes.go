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
)

// GoalAnchor captures the immutable mission goal, non-goals, hard constraints,
// and acceptance criteria across long-horizon turns.
type GoalAnchor struct {
	GoalID             string   `json:"goal_id"`
	Objective          string   `json:"objective"`
	NonGoals           []string `json:"non_goals,omitempty"`
	HardConstraints    []string `json:"hard_constraints,omitempty"`
	AcceptanceCriteria []string `json:"acceptance_criteria,omitempty"`
	// RequiredWrites are the cells the mission must write through the tool
	// Dispatcher's writeback gate. workflow.PlanExecutor stops with
	// writeback_incomplete when the plan finishes while one of them has no
	// receipt in WritebackScope naming it. Validate rejects entries with an
	// empty Scope or Key.
	RequiredWrites []CellRef `json:"required_writes,omitempty"`
	Version        int64     `json:"version,omitzero"`
	CreatedAt      time.Time `json:"created_at,omitzero"`
}

// Validate checks that the anchor carries a valid goal ID and objective.
func (g GoalAnchor) Validate() error {
	if strings.TrimSpace(g.GoalID) == "" || strings.TrimSpace(g.Objective) == "" {
		return agentErrors.New(agentErrors.CodeStateValidation, "目标锚点需要非空的 GoalID 与 Objective").
			WithComponent("state").
			WithOperation("validate_goal_anchor")
	}
	for _, ref := range g.RequiredWrites {
		if !ref.valid() {
			return agentErrors.Newf(agentErrors.CodeStateValidation, "目标锚点的 RequiredWrites 含空的 Scope 或 Key：%q", ref.String()).
				WithComponent("state").
				WithOperation("validate_goal_anchor")
		}
	}
	return nil
}

// Clone returns an independent copy of the goal anchor.
func (g GoalAnchor) Clone() GoalAnchor {
	g.NonGoals = slices.Clone(g.NonGoals)
	g.HardConstraints = slices.Clone(g.HardConstraints)
	g.AcceptanceCriteria = slices.Clone(g.AcceptanceCriteria)
	g.RequiredWrites = slices.Clone(g.RequiredWrites)
	return g
}

// SessionNarrative is the narrative plane: the goal anchor plus a cursor into
// the core/session event ledger. LedgerSeq is the Seq of the last ledger event
// already projected into the context; the ledger itself stays in core/session.
type SessionNarrative struct {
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

func (r CellRef) String() string { return r.Scope + "/" + r.Key }

// WritebackScope is the scope of the receipt cells the tool Dispatcher's
// writeback gate records; a receipt's key is "<tool>/<idempotency key>".
const WritebackScope = "writeback"

// WritebackReceipt records one write applied through the tool Dispatcher's
// writeback gate. It is stored as an immutable cell in WritebackScope, and the
// written target cell's Provenance.ReceiptRef names that cell. IdempotencyKey
// is the hex SHA-256 of the declared idempotency key values; PreviousVersion
// is the target cell's version before the write (0 when it did not exist);
// UndoRef is the undo handle the tool returned, empty when it returned none.
type WritebackReceipt struct {
	Tool            string    `json:"tool"`
	CallID          string    `json:"call_id"`
	IdempotencyKey  string    `json:"idempotency_key"`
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

// Clone returns a deep copy of the state cell.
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

func mechanicalError(code agentErrors.ErrorCode, op, format string, args ...any) error {
	return agentErrors.Newf(code, format, args...).WithComponent("mechanical_state").WithOperation(op)
}

// SetCell writes or updates a state cell after verifying its coordinate,
// provenance, immutability, and monotonic version constraints.
func (m *MechanicalState) SetCell(cell StateCell) error {
	if !cell.Ref().valid() || strings.TrimSpace(cell.Provenance.ProducerTool) == "" || strings.TrimSpace(cell.Provenance.CallID) == "" {
		return mechanicalError(agentErrors.CodeStateValidation, "set_cell", "机械状态单元需要 Scope、Key、ProducerTool 与 CallID")
	}
	if cell.Provenance.CapturedAt.IsZero() {
		cell.Provenance.CapturedAt = time.Now().UTC()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.cells == nil {
		m.cells = make(map[CellRef]StateCell)
	}
	if existing, ok := m.cells[cell.Ref()]; ok {
		if existing.Immutable {
			return mechanicalError(agentErrors.CodeConflict, "set_cell", "不可变机械状态单元 %s 不能被覆盖", cell.Ref())
		}
		if cell.Provenance.Version > 0 && existing.Provenance.Version > cell.Provenance.Version {
			return mechanicalError(agentErrors.CodeConflict, "set_cell", "机械状态单元 %s 版本回退（当前 %d，传入 %d）", cell.Ref(), existing.Provenance.Version, cell.Provenance.Version)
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
		return StateCell{}, mechanicalError(agentErrors.CodeStateValidation, "require_fresh", "缺少必需的机械状态单元 %s", ref)
	}
	if minVersion > 0 && cell.Provenance.Version < minVersion {
		return StateCell{}, mechanicalError(agentErrors.CodeConflict, "require_fresh", "机械状态单元 %s 版本过期（当前 %d，需要 >= %d）", ref, cell.Provenance.Version, minVersion)
	}
	if !cell.IsFresh(now) {
		return StateCell{}, mechanicalError(agentErrors.CodeConflict, "require_fresh", "机械状态单元 %s 已超过有效期", ref)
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
			return nil, mechanicalError(agentErrors.CodeStateValidation, "decode", "机械状态单元 %s 缺少坐标或来源", c.Ref())
		}
		if _, dup := cells[c.Ref()]; dup {
			return nil, mechanicalError(agentErrors.CodeStateValidation, "decode", "机械状态单元 %s 重复", c.Ref())
		}
		cells[c.Ref()] = c
	}
	return cells, nil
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
	// StepNeedsReview marks a step whose Verification failed. It is not
	// retried automatically, a replan cannot reset it, and it can only be
	// left through PlanWorkspace.Review. Dependent steps stay blocked.
	StepNeedsReview StepStatus = "needs_review"
)

// ReviewRecord is the review that lets a step leave StepNeedsReview.
type ReviewRecord struct {
	Reviewer     string     `json:"reviewer"`
	Conclusion   string     `json:"conclusion"`
	EvidenceRefs []string   `json:"evidence_refs"`
	Next         StepStatus `json:"next"`
	ReviewedAt   time.Time  `json:"reviewed_at"`
}

// PlanStep represents a typed unit of work in the execution workspace DAG.
type PlanStep struct {
	ID              string         `json:"id"`
	Title           string         `json:"title"`
	DependsOn       []string       `json:"depends_on,omitempty"`
	AllowedTools    []string       `json:"allowed_tools,omitempty"`
	ExpectedOutputs []string       `json:"expected_outputs,omitempty"`
	Verification    string         `json:"verification,omitempty"`
	RollbackHint    string         `json:"rollback_hint,omitempty"`
	Status          StepStatus     `json:"status"`
	ArtifactRefs    []string       `json:"artifact_refs,omitempty"`
	Attempt         int            `json:"attempt,omitzero"`
	Error           string         `json:"error,omitempty"`
	Reviews         []ReviewRecord `json:"reviews,omitempty"`
}

// Clone returns an independent copy of the plan step.
func (s PlanStep) Clone() PlanStep {
	s.DependsOn = slices.Clone(s.DependsOn)
	s.AllowedTools = slices.Clone(s.AllowedTools)
	s.ExpectedOutputs = slices.Clone(s.ExpectedOutputs)
	s.ArtifactRefs = slices.Clone(s.ArtifactRefs)
	s.Reviews = slices.Clone(s.Reviews)
	for i := range s.Reviews {
		s.Reviews[i].EvidenceRefs = slices.Clone(s.Reviews[i].EvidenceRefs)
	}
	return s
}

// PlanWorkspace tracks the typed execution DAG and milestone progress. It
// enforces the ledger invariants: completed and needs_review steps cannot be
// reset or removed by a replan, and two steps related by dependency cannot
// both be running.
type PlanWorkspace struct {
	mu    sync.RWMutex
	steps []PlanStep
}

// NewPlanWorkspace creates an empty plan workspace.
func NewPlanWorkspace() *PlanWorkspace {
	return &PlanWorkspace{}
}

func planError(code agentErrors.ErrorCode, op, format string, args ...any) error {
	return agentErrors.Newf(code, format, args...).WithComponent("plan_workspace").WithOperation(op)
}

// SetSteps validates and installs a plan DAG (initial plan or replan). It
// rejects unknown dependencies, cycles, concurrently running dependent steps,
// and any change that resets or removes a completed or needs_review step.
// Review records of existing steps are kept; the input cannot replace them.
func (w *PlanWorkspace) SetSteps(steps []PlanStep) error {
	cloned, err := normalizeSteps(steps, "set_steps")
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	byID := make(map[string]int, len(cloned))
	for i, s := range cloned {
		byID[s.ID] = i
	}
	for _, old := range w.steps {
		if old.Status != StepCompleted && old.Status != StepNeedsReview {
			continue
		}
		i, ok := byID[old.ID]
		if !ok {
			return planError(agentErrors.CodeConflict, "set_steps", "%s 状态的步骤 %q 不能在重规划中被移除", old.Status, old.ID)
		}
		if cloned[i].Status != old.Status {
			return planError(agentErrors.CodeConflict, "set_steps", "%s 状态的步骤 %q 不能在重规划中被改为 %q", old.Status, old.ID, cloned[i].Status)
		}
	}
	prev := make(map[string]PlanStep, len(w.steps))
	for _, s := range w.steps {
		prev[s.ID] = s
	}
	for i := range cloned {
		cloned[i].Reviews = prev[cloned[i].ID].Clone().Reviews
	}
	w.steps = cloned
	return nil
}

// ReplanScope returns, in plan order, the IDs that Replan(failedID, ...)
// would replace: the failed step and all of its descendants. It fails with
// CodeNotFound for an unknown step and with CodeConflict when the step is not
// failed or when any step in the scope is downstream of a needs_review step,
// because a replan cannot reset what a pending review blocks.
func (w *PlanWorkspace) ReplanScope(failedID string) ([]string, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	scope, err := replanScope(w.steps, failedID)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, s := range w.steps {
		if scope[s.ID] {
			ids = append(ids, s.ID)
		}
	}
	return ids, nil
}

// Replan replaces the failed step failedID and all of its descendants with
// replacement and keeps every other step unchanged; the replacement takes the
// failed step's position. Replacement steps start fresh: their status must be
// empty, pending or ready, and their attempt, artifacts, error and reviews are
// cleared. A replacement ID equal to a kept step's ID is rejected as a
// duplicate, so steps outside the scope cannot be changed. The scope rules are
// those of ReplanScope, and the result must pass the checks of SetSteps.
func (w *PlanWorkspace) Replan(failedID string, replacement []PlanStep) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	scope, err := replanScope(w.steps, failedID)
	if err != nil {
		return err
	}
	fresh := make([]PlanStep, len(replacement))
	for i, s := range replacement {
		if s.Status != "" && s.Status != StepPending && s.Status != StepReady {
			return planError(agentErrors.CodeStateValidation, "replan", "替换步骤 %q 的状态须为空、pending 或 ready，实际为 %q", s.ID, s.Status)
		}
		s = s.Clone()
		s.Attempt, s.ArtifactRefs, s.Error, s.Reviews = 0, nil, "", nil
		fresh[i] = s
	}
	next := make([]PlanStep, 0, len(w.steps)-len(scope)+len(fresh))
	for _, s := range w.steps {
		switch {
		case s.ID == failedID:
			next = append(next, fresh...)
		case !scope[s.ID]:
			next = append(next, s)
		}
	}
	cloned, err := normalizeSteps(next, "replan")
	if err != nil {
		return err
	}
	w.steps = cloned
	return nil
}

// SyncBlocked marks pending and ready steps that are downstream of a
// needs_review step as blocked, and returns blocked steps that no longer are
// to pending. Call it after a step enters or leaves needs_review.
func (w *PlanWorkspace) SyncBlocked() {
	w.mu.Lock()
	defer w.mu.Unlock()
	for i, s := range w.steps {
		held := underReview(w.steps, s.ID)
		switch {
		case held && (s.Status == StepPending || s.Status == StepReady):
			w.steps[i].Status = StepBlocked
		case !held && s.Status == StepBlocked:
			w.steps[i].Status = StepPending
		}
	}
}

// normalizeSteps 克隆并校验整份计划：ID 非空且唯一、依赖存在、无环、有依赖关系的步骤不同时运行；空状态补为 pending。
func normalizeSteps(steps []PlanStep, op string) ([]PlanStep, error) {
	cloned := make([]PlanStep, len(steps))
	byID := make(map[string]int, len(steps))
	for i, s := range steps {
		if strings.TrimSpace(s.ID) == "" {
			return nil, planError(agentErrors.CodeStateValidation, op, "计划步骤需要非空 ID")
		}
		if _, dup := byID[s.ID]; dup {
			return nil, planError(agentErrors.CodeStateValidation, op, "计划步骤 ID %q 重复", s.ID)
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
				return nil, planError(agentErrors.CodeStateValidation, op, "计划步骤 %q 依赖不存在的前置步骤 %q", s.ID, dep)
			}
		}
	}
	if err := detectPlanCycle(cloned, byID); err != nil {
		return nil, err
	}
	if err := checkRunningPairs(cloned); err != nil {
		return nil, err
	}
	return cloned, nil
}

// replanScope 返回失败步骤及其全部后代；范围内有步骤处于 needs_review 下游、或已 completed/needs_review 时拒绝。
func replanScope(steps []PlanStep, failedID string) (map[string]bool, error) {
	i := slices.IndexFunc(steps, func(s PlanStep) bool { return s.ID == failedID })
	if i < 0 {
		return nil, planError(agentErrors.CodeNotFound, "replan", "计划步骤 %q 不存在", failedID)
	}
	if steps[i].Status != StepFailed {
		return nil, planError(agentErrors.CodeConflict, "replan", "只能重规划 failed 步骤，%q 当前为 %q", failedID, steps[i].Status)
	}
	scope := descendants(steps, failedID)
	scope[failedID] = true
	for _, s := range steps {
		if !scope[s.ID] {
			continue
		}
		if s.Status == StepCompleted || s.Status == StepNeedsReview {
			return nil, planError(agentErrors.CodeConflict, "replan", "%s 状态的步骤 %q 不能在重规划中被替换", s.Status, s.ID)
		}
		if underReview(steps, s.ID) {
			return nil, planError(agentErrors.CodeConflict, "replan", "步骤 %q 处于 needs_review 步骤下游，复核前不能重规划", s.ID)
		}
	}
	return scope, nil
}

// underReview 报告 id 是否有处于 needs_review 的传递前置步骤。
func underReview(steps []PlanStep, id string) bool {
	for dep := range ancestors(steps, id) {
		if i := slices.IndexFunc(steps, func(p PlanStep) bool { return p.ID == dep }); steps[i].Status == StepNeedsReview {
			return true
		}
	}
	return false
}

func detectPlanCycle(steps []PlanStep, byID map[string]int) error {
	// 0 = 未访问, 1 = 访问中, 2 = 已完成
	mark := make([]int, len(steps))
	var visit func(int) error
	visit = func(idx int) error {
		switch mark[idx] {
		case 1:
			return planError(agentErrors.CodeStateValidation, "validate_dag", "计划 DAG 存在循环依赖（涉及步骤 %q）", steps[idx].ID)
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

// ancestors 返回 id 的全部传递前置步骤。
func ancestors(steps []PlanStep, id string) map[string]bool {
	deps := make(map[string][]string, len(steps))
	for _, s := range steps {
		deps[s.ID] = s.DependsOn
	}
	seen := map[string]bool{}
	stack := slices.Clone(deps[id])
	for len(stack) > 0 {
		d := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if !seen[d] {
			seen[d] = true
			stack = append(stack, deps[d]...)
		}
	}
	return seen
}

// descendants 返回依赖 id 的全部传递后续步骤。
func descendants(steps []PlanStep, id string) map[string]bool {
	seen := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for _, s := range steps {
			if seen[s.ID] {
				continue
			}
			if slices.ContainsFunc(s.DependsOn, func(d string) bool { return d == id || seen[d] }) {
				seen[s.ID], changed = true, true
			}
		}
	}
	return seen
}

// checkRunningPairs 拒绝存在传递依赖关系的两个步骤同时 running。
func checkRunningPairs(steps []PlanStep) error {
	for _, s := range steps {
		if s.Status != StepRunning {
			continue
		}
		for dep := range ancestors(steps, s.ID) {
			if i := slices.IndexFunc(steps, func(p PlanStep) bool { return p.ID == dep }); steps[i].Status == StepRunning {
				return planError(agentErrors.CodeConflict, "check_running", "步骤 %q 依赖 %q，二者不能同时运行", s.ID, dep)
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
// A completed step cannot change status, a needs_review step can only be left
// through Review, and a step cannot start running while a step it depends on,
// or that depends on it, is running.
func (w *PlanWorkspace) MarkStatus(id string, status StepStatus, artifacts []string, errMsg string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	i := slices.IndexFunc(w.steps, func(s PlanStep) bool { return s.ID == id })
	if i < 0 {
		return planError(agentErrors.CodeNotFound, "mark_status", "计划步骤 %q 不存在", id)
	}
	switch cur := w.steps[i].Status; {
	case cur == StepCompleted && status != StepCompleted:
		return planError(agentErrors.CodeConflict, "mark_status", "已完成步骤 %q 状态不可变", id)
	case cur == StepNeedsReview && status != StepNeedsReview:
		return planError(agentErrors.CodeConflict, "mark_status", "待复核步骤 %q 只能经复核记录离开", id)
	}
	next := slices.Clone(w.steps)
	next[i].Status = status
	if status == StepRunning {
		if err := checkRunningPairs(next); err != nil {
			return err
		}
	}
	s := &w.steps[i]
	s.Status = status
	if len(artifacts) > 0 {
		s.ArtifactRefs = append(slices.Clone(s.ArtifactRefs), artifacts...)
	}
	s.Error = errMsg
	if status == StepRunning {
		s.Attempt++
	}
	return nil
}

// Review records a review of a needs_review step and moves it to rec.Next.
// The record needs a reviewer, a conclusion, at least one evidence reference,
// and a Next status other than needs_review.
func (w *PlanWorkspace) Review(id string, rec ReviewRecord) error {
	if strings.TrimSpace(rec.Reviewer) == "" || strings.TrimSpace(rec.Conclusion) == "" || len(rec.EvidenceRefs) == 0 {
		return planError(agentErrors.CodeStateValidation, "review", "复核记录需要复核者、结论与证据引用")
	}
	if rec.Next == "" || rec.Next == StepNeedsReview {
		return planError(agentErrors.CodeStateValidation, "review", "复核记录需要指明离开 needs_review 后的状态")
	}
	if rec.ReviewedAt.IsZero() {
		rec.ReviewedAt = time.Now().UTC()
	}
	rec.EvidenceRefs = slices.Clone(rec.EvidenceRefs)
	w.mu.Lock()
	defer w.mu.Unlock()
	i := slices.IndexFunc(w.steps, func(s PlanStep) bool { return s.ID == id })
	if i < 0 {
		return planError(agentErrors.CodeNotFound, "review", "计划步骤 %q 不存在", id)
	}
	if w.steps[i].Status != StepNeedsReview {
		return planError(agentErrors.CodeConflict, "review", "步骤 %q 不处于 needs_review", id)
	}
	next := slices.Clone(w.steps)
	next[i].Status = rec.Next
	if err := checkRunningPairs(next); err != nil {
		return err
	}
	w.steps[i].Status = rec.Next
	w.steps[i].Reviews = append(slices.Clone(w.steps[i].Reviews), rec)
	if rec.Next == StepRunning {
		w.steps[i].Attempt++
	}
	return nil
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

// UnmarshalJSON restores workspace steps, including review records, and
// validates DAG invariants.
func (w *PlanWorkspace) UnmarshalJSON(data []byte) error {
	var steps []PlanStep
	if err := json.Unmarshal(data, &steps); err != nil {
		return err
	}
	restored, err := restoreWorkspace(steps)
	if err != nil {
		return err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	w.steps = restored.steps
	return nil
}

// restoreWorkspace 从持久化数据重建工作区：复核记录随数据恢复，而 SetSteps 会丢弃输入中的复核记录。
func restoreWorkspace(steps []PlanStep) (*PlanWorkspace, error) {
	ws := NewPlanWorkspace()
	if err := ws.SetSteps(steps); err != nil {
		return nil, err
	}
	for i := range ws.steps {
		ws.steps[i].Reviews = steps[i].Clone().Reviews
	}
	return ws, nil
}

// UnifiedState separates agent runtime state into three orthogonal planes:
// the narrative (goal anchor and ledger cursor), mechanical state with
// provenance, and the task workspace DAG. It also carries the run-level taint
// set, which only grows.
type UnifiedState struct {
	Mechanical *MechanicalState
	Workspace  *PlanWorkspace
	mu         sync.RWMutex
	narrative  SessionNarrative
	taintedBy  []string
}

// NewUnifiedState creates a UnifiedState initialized with the given GoalAnchor.
func NewUnifiedState(anchor GoalAnchor) *UnifiedState {
	return &UnifiedState{
		Mechanical: NewMechanicalState(),
		Workspace:  NewPlanWorkspace(),
		narrative:  SessionNarrative{Anchor: anchor.Clone()},
	}
}

// Narrative returns a copy of the narrative plane.
func (u *UnifiedState) Narrative() SessionNarrative {
	u.mu.RLock()
	defer u.mu.RUnlock()
	n := u.narrative
	n.Anchor = n.Anchor.Clone()
	return n
}

// Anchor returns a copy of the goal anchor.
func (u *UnifiedState) Anchor() GoalAnchor { return u.Narrative().Anchor }

// AdvanceLedger moves the ledger cursor to seq; the cursor never moves back.
func (u *UnifiedState) AdvanceLedger(seq int64) error {
	u.mu.Lock()
	defer u.mu.Unlock()
	if seq < u.narrative.LedgerSeq {
		return agentErrors.Newf(agentErrors.CodeConflict, "Ledger 游标不能回退（当前 %d，传入 %d）", u.narrative.LedgerSeq, seq).
			WithComponent("state").
			WithOperation("advance_ledger")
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
// are never removed within a run.
func (u *UnifiedState) AddTaint(labels ...string) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, l := range labels {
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
		Workspace:  u.Workspace.Clone(),
		narrative:  n,
		taintedBy:  slices.Clone(u.taintedBy),
	}
}

type unifiedStateWire struct {
	Narrative  SessionNarrative `json:"narrative"`
	Mechanical []StateCell      `json:"mechanical,omitempty"`
	Workspace  []PlanStep       `json:"workspace,omitempty"`
	TaintedBy  []string         `json:"tainted_by,omitempty"`
}

// MarshalJSON encodes all planes and the taint set into JSON.
func (u *UnifiedState) MarshalJSON() ([]byte, error) {
	c := u.Clone()
	return json.Marshal(unifiedStateWire{
		Narrative:  c.narrative,
		Mechanical: c.Mechanical.Snapshot(),
		Workspace:  c.Workspace.Steps(),
		TaintedBy:  c.taintedBy,
	})
}

// UnmarshalJSON restores all planes and the taint set from JSON. Existing
// Mechanical and Workspace planes are restored in place, so a context bound with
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
	ws, err := restoreWorkspace(wire.Workspace)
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
	if u.Workspace == nil {
		u.Workspace = ws
	} else {
		u.Workspace.mu.Lock()
		u.Workspace.steps = ws.steps
		u.Workspace.mu.Unlock()
	}
	taint := slices.Clone(wire.TaintedBy)
	slices.Sort(taint)
	u.taintedBy = slices.Compact(taint)
	return nil
}
