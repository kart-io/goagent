package state

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

func TestMechanicalStateProvenanceAndFreshness(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	m := NewMechanicalState()

	// 缺少来源坐标的写入必须被拒绝。
	err := m.SetCell(StateCell{Key: "order_id", Value: "ord-1"})
	require.True(t, agentErrors.IsCode(err, agentErrors.CodeStateValidation))

	// 正常写入带来源与有效期的单元。
	err = m.SetCell(StateCell{
		Key:       "order_id",
		Value:     "ord-1",
		Immutable: true,
		Provenance: Provenance{
			ProducerTool: "lookup_order",
			CallID:       "call-1",
			ReceiptRef:   "rcpt-1",
			CapturedAt:   now,
			ValidUntil:   now.Add(10 * time.Minute),
			Version:      2,
		},
	})
	require.NoError(t, err)

	// 不可变单元禁止覆盖。
	err = m.SetCell(StateCell{
		Key:        "order_id",
		Value:      "ord-2",
		Provenance: Provenance{ProducerTool: "other", CallID: "call-2", Version: 3},
	})
	require.True(t, agentErrors.IsCode(err, agentErrors.CodeConflict))

	// 新鲜度与版本检查。
	got, err := m.RequireFresh("order_id", 2, now.Add(5*time.Minute))
	require.NoError(t, err)
	require.Equal(t, "ord-1", got.Value)

	_, err = m.RequireFresh("order_id", 3, now.Add(5*time.Minute))
	require.True(t, agentErrors.IsCode(err, agentErrors.CodeConflict))

	_, err = m.RequireFresh("order_id", 2, now.Add(11*time.Minute))
	require.True(t, agentErrors.IsCode(err, agentErrors.CodeConflict))
}

func TestPlanWorkspaceDAGInvariants(t *testing.T) {
	ws := NewPlanWorkspace()

	// 环依赖必须被拒绝。
	err := ws.SetSteps([]PlanStep{
		{ID: "a", DependsOn: []string{"b"}},
		{ID: "b", DependsOn: []string{"a"}},
	})
	require.True(t, agentErrors.IsCode(err, agentErrors.CodeStateValidation))

	// 合法 DAG 与依赖就绪调度。
	err = ws.SetSteps([]PlanStep{
		{ID: "fetch", Title: "取证", Status: StepPending},
		{ID: "approve", Title: "审批", DependsOn: []string{"fetch"}, Status: StepPending},
	})
	require.NoError(t, err)

	ready := ws.ReadySteps()
	require.Len(t, ready, 1)
	require.Equal(t, "fetch", ready[0].ID)

	require.NoError(t, ws.MarkStatus("fetch", StepCompleted, []string{"art-1"}, ""))
	ready = ws.ReadySteps()
	require.Len(t, ready, 1)
	require.Equal(t, "approve", ready[0].ID)

	// 已完成步骤不可被状态回退。
	err = ws.MarkStatus("fetch", StepFailed, nil, "retry")
	require.True(t, agentErrors.IsCode(err, agentErrors.CodeConflict))

	// 重规划不能回退已完成步骤。
	err = ws.SetSteps([]PlanStep{
		{ID: "fetch", Title: "取证", Status: StepPending},
	})
	require.True(t, agentErrors.IsCode(err, agentErrors.CodeConflict))
}

func TestUnifiedStateJSONRoundTripAndClone(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	u := NewUnifiedState(GoalAnchor{
		GoalID:          "goal-1",
		Objective:       "调整员工交通津贴",
		NonGoals:        []string{"不修改基本工资"},
		HardConstraints: []string{"必须经过审批"},
		Version:         1,
		CreatedAt:       now,
	})
	require.NoError(t, u.Anchor.Validate())
	u.Set("summary", "待提交")
	require.NoError(t, u.Mechanical.SetCell(StateCell{
		Key:        "employee_id",
		Value:      "E-1842",
		Provenance: Provenance{ProducerTool: "hr_lookup", CallID: "c1", CapturedAt: now, Version: 1},
	}))
	require.NoError(t, u.Workspace.SetSteps([]PlanStep{{ID: "s1", Title: "校验", Status: StepCompleted}}))

	raw, err := json.Marshal(u)
	require.NoError(t, err)

	var restored UnifiedState
	require.NoError(t, json.Unmarshal(raw, &restored))
	require.Equal(t, "goal-1", restored.Anchor.GoalID)
	require.Equal(t, []string{"不修改基本工资"}, restored.Anchor.NonGoals)
	cell, ok := restored.Mechanical.GetCell("employee_id")
	require.True(t, ok)
	require.Equal(t, "E-1842", cell.Value)
	steps := restored.Workspace.Steps()
	require.Len(t, steps, 1)
	require.Equal(t, StepCompleted, steps[0].Status)
	summary, ok := restored.Get("summary")
	require.True(t, ok)
	require.Equal(t, "待提交", summary)

	cloned := u.Clone().(*UnifiedState)
	cloned.Set("summary", "已修改")
	origSummary, _ := u.Get("summary")
	require.Equal(t, "待提交", origSummary)
}
