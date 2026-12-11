package state

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

func cellAt(scope, key, value, call string) StateCell {
	return StateCell{Scope: scope, Key: key, Value: value, Provenance: Provenance{ProducerTool: "lookup_order", CallID: call}}
}

func TestMechanicalStateProvenanceAndFreshness(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	ref := CellRef{Scope: "tenant-a", Key: "order_id"}
	m := NewMechanicalState()

	for _, bad := range []StateCell{
		{Key: "order_id", Value: "ord-1", Provenance: Provenance{ProducerTool: "t", CallID: "c"}},
		{Scope: "tenant-a", Key: "order_id", Value: "ord-1"},
	} {
		require.True(t, agentErrors.IsKind(m.SetCell(bad), agentErrors.KindInvalidInput), "缺少坐标或来源：%+v", bad)
	}

	require.NoError(t, m.SetCell(StateCell{
		Scope:     "tenant-a",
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
	}))
	err := m.SetCell(StateCell{Scope: "tenant-a", Key: "order_id", Value: "ord-2", Provenance: Provenance{ProducerTool: "other", CallID: "call-2", Version: 3}})
	require.True(t, agentErrors.IsKind(err, agentErrors.KindConflict), "不可变单元禁止覆盖")

	got, err := m.RequireFresh(ref, 2, now.Add(5*time.Minute))
	require.NoError(t, err)
	require.Equal(t, "ord-1", got.Value)
	_, err = m.RequireFresh(ref, 3, now.Add(5*time.Minute))
	require.True(t, agentErrors.IsKind(err, agentErrors.KindConflict), "版本不足")
	_, err = m.RequireFresh(ref, 2, now.Add(11*time.Minute))
	require.True(t, agentErrors.IsKind(err, agentErrors.KindConflict), "已过期")
	_, err = m.RequireFresh(CellRef{Scope: "tenant-b", Key: "order_id"}, 0, now)
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "其他作用域读不到")
}

// 同一 Key 在不同 Scope 下是不同单元，写入互不覆盖。
func TestMechanicalStateScopesAreIsolated(t *testing.T) {
	tests := []struct {
		name  string
		write []StateCell
		want  map[CellRef]string
	}{
		{
			name:  "两个子 Agent 写同名 Key",
			write: []StateCell{cellAt("agent/a", "order_id", "ord-a", "c1"), cellAt("agent/b", "order_id", "ord-b", "c2")},
			want:  map[CellRef]string{{Scope: "agent/a", Key: "order_id"}: "ord-a", {Scope: "agent/b", Key: "order_id"}: "ord-b"},
		},
		{
			name:  "同 Scope 同 Key 后写覆盖前写",
			write: []StateCell{cellAt("agent/a", "order_id", "ord-1", "c1"), cellAt("agent/a", "order_id", "ord-2", "c2")},
			want:  map[CellRef]string{{Scope: "agent/a", Key: "order_id"}: "ord-2"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m := NewMechanicalState()
			for _, c := range tt.write {
				require.NoError(t, m.SetCell(c))
			}
			require.Len(t, m.Snapshot(), len(tt.want))
			for ref, v := range tt.want {
				cell, ok := m.GetCell(ref)
				require.True(t, ok, ref.String())
				require.Equal(t, v, cell.Value)
			}
		})
	}
}

func TestMechanicalStateJSONRejectsBadCells(t *testing.T) {
	tests := []struct {
		name string
		raw  string
	}{
		{"缺 Scope", `[{"key":"k","value":1,"provenance":{"producer_tool":"t","call_id":"c"}}]`},
		{"坐标重复", `[{"scope":"s","key":"k","provenance":{"producer_tool":"t","call_id":"c"}},{"scope":"s","key":"k","provenance":{"producer_tool":"t","call_id":"d"}}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var m MechanicalState
			require.True(t, agentErrors.IsKind(json.Unmarshal([]byte(tt.raw), &m), agentErrors.KindInvalidInput))
		})
	}
}

func TestPlanWorkspaceDAGInvariants(t *testing.T) {
	ws := NewPlanWorkspace()
	err := ws.SetSteps([]PlanStep{{ID: "a", DependsOn: []string{"b"}}, {ID: "b", DependsOn: []string{"a"}}})
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "环依赖")

	require.NoError(t, ws.SetSteps([]PlanStep{
		{ID: "fetch", Title: "取证", Status: StepPending},
		{ID: "approve", Title: "审批", DependsOn: []string{"fetch"}, Status: StepPending},
	}))
	ready := ws.ReadySteps()
	require.Len(t, ready, 1)
	require.Equal(t, "fetch", ready[0].ID)

	require.NoError(t, ws.MarkStatus("fetch", StepCompleted, []string{"art-1"}, ""))
	ready = ws.ReadySteps()
	require.Len(t, ready, 1)
	require.Equal(t, "approve", ready[0].ID)

	require.True(t, agentErrors.IsKind(ws.MarkStatus("fetch", StepFailed, nil, "retry"), agentErrors.KindConflict), "completed 不可回退")
}

func TestPlanWorkspaceReplanCannotResetSettledSteps(t *testing.T) {
	tests := []struct {
		name   string
		status StepStatus
		replan []PlanStep
	}{
		{"completed 改回 pending", StepCompleted, []PlanStep{{ID: "s", Status: StepPending}}},
		{"completed 被移除", StepCompleted, []PlanStep{{ID: "t"}}},
		{"needs_review 改回 pending", StepNeedsReview, []PlanStep{{ID: "s", Status: StepPending}}},
		{"needs_review 省略状态视为 pending", StepNeedsReview, []PlanStep{{ID: "s"}}},
		{"needs_review 被移除", StepNeedsReview, []PlanStep{{ID: "t"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := NewPlanWorkspace()
			require.NoError(t, ws.SetSteps([]PlanStep{{ID: "s"}}))
			require.NoError(t, ws.MarkStatus("s", tt.status, nil, ""))
			require.True(t, agentErrors.IsKind(ws.SetSteps(tt.replan), agentErrors.KindConflict))
			require.Equal(t, tt.status, ws.Steps()[0].Status)
		})
	}
}

func TestPlanWorkspaceNeedsReview(t *testing.T) {
	newWS := func(t *testing.T) *PlanWorkspace {
		ws := NewPlanWorkspace()
		require.NoError(t, ws.SetSteps([]PlanStep{{ID: "pay", Verification: "金额一致"}, {ID: "notify", DependsOn: []string{"pay"}}}))
		require.NoError(t, ws.MarkStatus("pay", StepRunning, nil, ""))
		require.NoError(t, ws.MarkStatus("pay", StepNeedsReview, nil, "验证失败：金额不一致"))
		return ws
	}
	valid := ReviewRecord{Reviewer: "ops@corp", Conclusion: "人工核对金额无误", EvidenceRefs: []string{"receipt/42"}, Next: StepCompleted}

	t.Run("下游保持阻塞且 MarkStatus 不能离开", func(t *testing.T) {
		ws := newWS(t)
		require.Empty(t, ws.ReadySteps())
		for _, s := range []StepStatus{StepPending, StepRunning, StepCompleted} {
			require.True(t, agentErrors.IsKind(ws.MarkStatus("pay", s, nil, ""), agentErrors.KindConflict), s)
		}
	})
	t.Run("复核记录不完整被拒", func(t *testing.T) {
		for _, bad := range []ReviewRecord{
			{Conclusion: valid.Conclusion, EvidenceRefs: valid.EvidenceRefs, Next: StepCompleted},
			{Reviewer: valid.Reviewer, EvidenceRefs: valid.EvidenceRefs, Next: StepCompleted},
			{Reviewer: valid.Reviewer, Conclusion: valid.Conclusion, Next: StepCompleted},
			{Reviewer: valid.Reviewer, Conclusion: valid.Conclusion, EvidenceRefs: valid.EvidenceRefs},
			{Reviewer: valid.Reviewer, Conclusion: valid.Conclusion, EvidenceRefs: valid.EvidenceRefs, Next: StepNeedsReview},
		} {
			ws := newWS(t)
			require.True(t, agentErrors.IsKind(ws.Review("pay", bad), agentErrors.KindInvalidInput), "%+v", bad)
			require.Equal(t, StepNeedsReview, ws.Steps()[0].Status)
		}
	})
	t.Run("复核后离开并解除下游阻塞", func(t *testing.T) {
		ws := newWS(t)
		require.NoError(t, ws.Review("pay", valid))
		steps := ws.Steps()
		require.Equal(t, StepCompleted, steps[0].Status)
		require.Len(t, steps[0].Reviews, 1)
		require.Equal(t, "ops@corp", steps[0].Reviews[0].Reviewer)
		require.Equal(t, "notify", ws.ReadySteps()[0].ID)
		require.True(t, agentErrors.IsKind(ws.Review("pay", valid), agentErrors.KindConflict), "不在 needs_review 时不能复核")
	})
	t.Run("重规划不能伪造或抹掉复核记录", func(t *testing.T) {
		ws := newWS(t)
		require.NoError(t, ws.Review("pay", valid))
		require.NoError(t, ws.SetSteps([]PlanStep{{ID: "pay", Status: StepCompleted, Reviews: []ReviewRecord{{Reviewer: "forged"}}}, {ID: "notify", DependsOn: []string{"pay"}}}))
		require.Equal(t, "ops@corp", ws.Steps()[0].Reviews[0].Reviewer)
	})
}

// 有依赖关系（含传递依赖）的两个步骤不能同时 running。
func TestPlanWorkspaceDependentStepsCannotRunTogether(t *testing.T) {
	plan := []PlanStep{{ID: "a"}, {ID: "b", DependsOn: []string{"a"}}, {ID: "c", DependsOn: []string{"b"}}, {ID: "x"}}
	tests := []struct {
		name    string
		running string
		start   string
		wantErr bool
	}{
		{"下游在上游运行时启动", "a", "b", true},
		{"上游在下游运行时启动", "b", "a", true},
		{"传递依赖", "a", "c", true},
		{"无依赖关系可并行", "a", "x", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := NewPlanWorkspace()
			require.NoError(t, ws.SetSteps(plan))
			require.NoError(t, ws.MarkStatus(tt.running, StepRunning, nil, ""))
			err := ws.MarkStatus(tt.start, StepRunning, nil, "")
			if tt.wantErr {
				require.True(t, agentErrors.IsKind(err, agentErrors.KindConflict))
				return
			}
			require.NoError(t, err)
		})
	}
	ws := NewPlanWorkspace()
	err := ws.SetSteps([]PlanStep{{ID: "a", Status: StepRunning}, {ID: "b", DependsOn: []string{"a"}, Status: StepRunning}})
	require.True(t, agentErrors.IsKind(err, agentErrors.KindConflict), "重规划也不能让依赖步骤同时运行")
}

func TestUnifiedStateLedgerAndTaint(t *testing.T) {
	u := NewUnifiedState(GoalAnchor{GoalID: "g", Objective: "o"})
	require.NoError(t, u.AdvanceLedger(5))
	require.True(t, agentErrors.IsKind(u.AdvanceLedger(4), agentErrors.KindConflict), "游标不回退")
	require.Equal(t, int64(5), u.Narrative().LedgerSeq)

	u.AddTaint("web:example.com", "", "mcp:search", "web:example.com")
	require.Equal(t, []string{"mcp:search", "web:example.com"}, u.TaintedBy())
	labels := u.TaintedBy()
	labels[0] = "changed"
	require.Equal(t, "mcp:search", u.TaintedBy()[0], "返回副本")
}

// 叙事面是持久化格式的一部分：字段名固定，游标为 0 时省略，解码后原样还原。
func TestSessionNarrativeWire(t *testing.T) {
	anchor := GoalAnchor{GoalID: "g", Objective: "o"}
	cases := []struct {
		name string
		n    SessionNarrative
		want string
	}{
		{name: "游标为零时省略", n: SessionNarrative{Anchor: anchor}, want: `{"anchor":{"goal_id":"g","objective":"o"}}`},
		{name: "游标非零", n: SessionNarrative{Anchor: anchor, LedgerSeq: 7}, want: `{"anchor":{"goal_id":"g","objective":"o"},"ledger_seq":7}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.n)
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(raw))
			var got SessionNarrative
			require.NoError(t, json.Unmarshal(raw, &got))
			require.Equal(t, tc.n, got)
		})
	}
}

func TestGoalAnchorValidateRequiredWrites(t *testing.T) {
	cases := []struct {
		name string
		refs []CellRef
		ok   bool
	}{
		{name: "合法", refs: []CellRef{{Scope: "ticket", Key: "t-1"}}, ok: true},
		{name: "缺 Scope", refs: []CellRef{{Key: "t-1"}}},
		{name: "缺 Key", refs: []CellRef{{Scope: "ticket", Key: "t-1"}, {Scope: "ticket"}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := GoalAnchor{GoalID: "g1", Objective: "关闭工单", RequiredWrites: tc.refs}.Validate()
			if tc.ok {
				require.NoError(t, err)
				return
			}
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "%v", err)
		})
	}
}

func TestUnifiedStateJSONRoundTripAndClone(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	u := NewUnifiedState(GoalAnchor{
		GoalID:          "goal-1",
		Objective:       "调整员工交通津贴",
		NonGoals:        []string{"不修改基本工资"},
		HardConstraints: []string{"必须经过审批"},
		RequiredWrites:  []CellRef{{Scope: "payroll", Key: "E-1"}},
		Version:         1,
		CreatedAt:       now,
	})
	require.NoError(t, u.Anchor().Validate())
	u.Anchor().RequiredWrites[0].Key = "E-2"
	require.Equal(t, []CellRef{{Scope: "payroll", Key: "E-1"}}, u.Anchor().RequiredWrites)
	require.NoError(t, u.AdvanceLedger(7))
	for _, scope := range []string{"agent/a", "agent/b"} {
		require.NoError(t, u.Mechanical.SetCell(StateCell{
			Scope:      scope,
			Key:        "employee_id",
			Value:      "E-" + scope,
			Provenance: Provenance{ProducerTool: "hr_lookup", CallID: "c-" + scope, ReceiptRef: "r1", CapturedAt: now, ValidUntil: now.Add(time.Hour), Version: 1},
		}))
	}
	require.NoError(t, u.Workspace.SetSteps([]PlanStep{{ID: "s1", Title: "校验"}, {ID: "s2", DependsOn: []string{"s1"}}}))
	require.NoError(t, u.Workspace.MarkStatus("s1", StepNeedsReview, nil, "验证失败"))
	require.NoError(t, u.Workspace.Review("s1", ReviewRecord{Reviewer: "r", Conclusion: "ok", EvidenceRefs: []string{"e"}, Next: StepCompleted, ReviewedAt: now}))
	u.AddTaint("web:example.com")

	raw, err := json.Marshal(u)
	require.NoError(t, err)
	var restored UnifiedState
	require.NoError(t, json.Unmarshal(raw, &restored))

	require.Equal(t, u.Narrative(), restored.Narrative())
	require.Equal(t, u.Mechanical.Snapshot(), restored.Mechanical.Snapshot())
	require.Equal(t, u.Workspace.Steps(), restored.Workspace.Steps())
	require.Equal(t, []string{"web:example.com"}, restored.TaintedBy())
	again, err := json.Marshal(&restored)
	require.NoError(t, err)
	require.JSONEq(t, string(raw), string(again))

	cloned := u.Clone()
	cloned.AddTaint("mcp:other")
	require.NoError(t, cloned.AdvanceLedger(9))
	require.NoError(t, cloned.Mechanical.SetCell(cellAt("agent/a", "employee_id", "changed", "c9")))
	require.Equal(t, []string{"web:example.com"}, u.TaintedBy())
	require.Equal(t, int64(7), u.Narrative().LedgerSeq)
	cell, _ := u.Mechanical.GetCell(CellRef{Scope: "agent/a", Key: "employee_id"})
	require.Equal(t, "E-agent/a", cell.Value)
}

// 反序列化写回已有的机械状态与工作区对象：ctx 中绑定的指针恢复后仍指向同一份数据。
func TestUnifiedStateUnmarshalRestoresInPlace(t *testing.T) {
	src := NewUnifiedState(GoalAnchor{GoalID: "g1"})
	require.NoError(t, src.Mechanical.SetCell(cellAt("s", "order_id", "A-1", "c1")))
	require.NoError(t, src.Workspace.SetSteps([]PlanStep{{ID: "s1", Title: "查询"}}))
	raw, err := json.Marshal(src)
	require.NoError(t, err)

	dst := NewUnifiedState(GoalAnchor{})
	require.NoError(t, dst.Mechanical.SetCell(cellAt("s", "stale", "x", "c0")))
	mechanical, workspace := dst.Mechanical, dst.Workspace
	require.NoError(t, json.Unmarshal(raw, dst))

	require.Same(t, mechanical, dst.Mechanical)
	require.Same(t, workspace, dst.Workspace)
	require.Equal(t, src.Mechanical.Snapshot(), mechanical.Snapshot(), "旧单元应被整体替换")
	require.Equal(t, src.Workspace.Steps(), workspace.Steps())
	require.Equal(t, "g1", dst.Anchor().GoalID)

	require.Error(t, json.Unmarshal([]byte(`{"mechanical":[{"scope":"s","key":"k"}]}`), dst))
	require.Equal(t, src.Mechanical.Snapshot(), mechanical.Snapshot(), "非法输入不应改动已有状态")
}

// 单元的复合值按深拷贝读写：修改写入方或读出方的值都不影响已存的单元。
func TestStateCellValueIsDeepCopied(t *testing.T) {
	m := NewMechanicalState()
	value := map[string]any{"items": []any{"a"}, "meta": map[string]any{"k": "v"}}
	require.NoError(t, m.SetCell(StateCell{
		Scope: "s", Key: "cart", Value: value,
		Provenance: Provenance{ProducerTool: "cart", CallID: "c1"},
	}))
	value["items"].([]any)[0] = "changed"
	value["meta"].(map[string]any)["k"] = "changed"

	cell, ok := m.GetCell(CellRef{Scope: "s", Key: "cart"})
	require.True(t, ok)
	got := cell.Value.(map[string]any)
	require.Equal(t, "a", got["items"].([]any)[0])
	require.Equal(t, "v", got["meta"].(map[string]any)["k"])

	got["meta"].(map[string]any)["k"] = "mutated"
	again, _ := m.GetCell(CellRef{Scope: "s", Key: "cart"})
	require.Equal(t, "v", again.Value.(map[string]any)["meta"].(map[string]any)["k"])
}

func TestPlanWorkspaceReplan(t *testing.T) {
	// a → b → c，x 独立，d 依赖 a 与 x。
	plan := []PlanStep{
		{ID: "a"},
		{ID: "b", DependsOn: []string{"a"}},
		{ID: "c", DependsOn: []string{"b"}},
		{ID: "x"},
		{ID: "d", DependsOn: []string{"a", "x"}},
	}
	setup := func(t *testing.T) *PlanWorkspace {
		ws := NewPlanWorkspace()
		require.NoError(t, ws.SetSteps(plan))
		require.NoError(t, ws.MarkStatus("a", StepCompleted, []string{"art-a"}, ""))
		require.NoError(t, ws.MarkStatus("x", StepCompleted, nil, ""))
		require.NoError(t, ws.MarkStatus("b", StepRunning, nil, ""))
		require.NoError(t, ws.MarkStatus("b", StepFailed, nil, "超时"))
		return ws
	}
	ids := func(steps []PlanStep) []string {
		out := make([]string, len(steps))
		for i, s := range steps {
			out[i] = s.ID
		}
		return out
	}
	tests := []struct {
		name     string
		failed   string
		repl     []PlanStep
		wantIDs  []string
		wantCode agentErrors.Kind
	}{
		{"替换失败步骤及后代并占原位置", "b", []PlanStep{{ID: "b2", DependsOn: []string{"a"}}, {ID: "c2", DependsOn: []string{"b2"}}}, []string{"a", "b2", "c2", "x", "d"}, ""},
		{"可复用被替换的 ID", "b", []PlanStep{{ID: "b", DependsOn: []string{"a"}, Status: StepReady}}, []string{"a", "b", "x", "d"}, ""},
		{"空替换即放弃该分支", "b", nil, []string{"a", "x", "d"}, ""},
		{"替换 ID 与范围外步骤冲突被拒", "b", []PlanStep{{ID: "x"}}, nil, agentErrors.KindInvalidInput},
		{"替换依赖不存在的步骤被拒", "b", []PlanStep{{ID: "b2", DependsOn: []string{"c"}}}, nil, agentErrors.KindInvalidInput},
		{"替换步骤不能自带终态", "b", []PlanStep{{ID: "b2", Status: StepCompleted}}, nil, agentErrors.KindInvalidInput},
		{"非 failed 步骤不能重规划", "a", nil, nil, agentErrors.KindConflict},
		{"未知步骤", "nope", nil, nil, agentErrors.KindNotFound},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ws := setup(t)
			before := ws.Steps()
			err := ws.Replan(tt.failed, tt.repl)
			if tt.wantCode != "" {
				require.True(t, agentErrors.IsKind(err, tt.wantCode), "%v", err)
				require.Equal(t, before, ws.Steps(), "失败时工作区不变")
				return
			}
			require.NoError(t, err)
			after := ws.Steps()
			require.Equal(t, tt.wantIDs, ids(after))
			for _, s := range after {
				if s.ID == "a" {
					require.Equal(t, before[0], s, "范围外的已完成步骤逐字不变")
				}
				if s.ID == "b" {
					require.Equal(t, StepReady, s.Status)
					require.Zero(t, s.Attempt, "替换步骤从头开始")
					require.Empty(t, s.Error)
				}
			}
		})
	}

	t.Run("替换步骤的运行痕迹被清空", func(t *testing.T) {
		ws := setup(t)
		require.NoError(t, ws.Replan("b", []PlanStep{{ID: "b", Attempt: 3, Error: "旧", ArtifactRefs: []string{"x"}, Reviews: []ReviewRecord{{Reviewer: "forged"}}}}))
		s := ws.Steps()[1]
		require.Equal(t, PlanStep{ID: "b", Status: StepPending}, s)
	})
	t.Run("ReplanScope 按计划顺序列出范围", func(t *testing.T) {
		ws := setup(t)
		scope, err := ws.ReplanScope("b")
		require.NoError(t, err)
		require.Equal(t, []string{"b", "c"}, scope)
	})
}

func TestPlanWorkspaceReplanBlockedByReview(t *testing.T) {
	// a 失败，r 待复核，c 同时依赖二者。
	ws := NewPlanWorkspace()
	require.NoError(t, ws.SetSteps([]PlanStep{{ID: "a"}, {ID: "r"}, {ID: "c", DependsOn: []string{"a", "r"}}, {ID: "z", DependsOn: []string{"c"}}}))
	require.NoError(t, ws.MarkStatus("a", StepFailed, nil, "坏了"))
	require.NoError(t, ws.MarkStatus("r", StepNeedsReview, nil, "验收未通过"))
	ws.SyncBlocked()
	status := func() map[string]StepStatus {
		m := map[string]StepStatus{}
		for _, s := range ws.Steps() {
			m[s.ID] = s.Status
		}
		return m
	}
	require.Equal(t, map[string]StepStatus{"a": StepFailed, "r": StepNeedsReview, "c": StepBlocked, "z": StepBlocked}, status())

	_, err := ws.ReplanScope("a")
	require.True(t, agentErrors.IsKind(err, agentErrors.KindConflict))
	require.True(t, agentErrors.IsKind(ws.Replan("a", []PlanStep{{ID: "a2"}}), agentErrors.KindConflict), "复核前不能重置 needs_review 下游")
	require.Equal(t, StepBlocked, status()["c"])

	require.NoError(t, ws.Review("r", ReviewRecord{Reviewer: "ops", Conclusion: "人工确认", EvidenceRefs: []string{"e/1"}, Next: StepCompleted}))
	ws.SyncBlocked()
	require.Equal(t, map[string]StepStatus{"a": StepFailed, "r": StepCompleted, "c": StepPending, "z": StepPending}, status(), "复核后解除阻塞")
	require.NoError(t, ws.Replan("a", []PlanStep{{ID: "a2"}, {ID: "c", DependsOn: []string{"a2", "r"}}}))
	require.Equal(t, map[string]StepStatus{"a2": StepPending, "r": StepCompleted, "c": StepPending}, status())
}
