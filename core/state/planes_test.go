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

func TestUnifiedStateLedgerAndTaint(t *testing.T) {
	u := NewUnifiedState(GoalAnchor{GoalID: "g", Objective: "o"})
	require.NoError(t, u.AdvanceLedger(5))
	require.True(t, agentErrors.IsKind(u.AdvanceLedger(4), agentErrors.KindConflict), "游标不回退")
	require.Equal(t, int64(5), u.narrative.LedgerSeq)

	u.AddTaint("web:example.com", "", "mcp:search", "web:example.com")
	require.Equal(t, []string{"mcp:search", "web:example.com"}, u.TaintedBy())
	labels := u.TaintedBy()
	labels[0] = "changed"
	require.Equal(t, "mcp:search", u.TaintedBy()[0], "返回副本")
}

// 叙事面是持久化格式的一部分：字段名固定，游标为 0 时省略，解码后原样还原。
func TestNarrativePlaneWire(t *testing.T) {
	anchor := GoalAnchor{GoalID: "g", Objective: "o"}
	cases := []struct {
		name string
		n    narrativePlane
		want string
	}{
		{name: "游标为零时省略", n: narrativePlane{Anchor: anchor}, want: `{"anchor":{"goal_id":"g","objective":"o"}}`},
		{name: "游标非零", n: narrativePlane{Anchor: anchor, LedgerSeq: 7}, want: `{"anchor":{"goal_id":"g","objective":"o"},"ledger_seq":7}`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			raw, err := json.Marshal(tc.n)
			require.NoError(t, err)
			require.JSONEq(t, tc.want, string(raw))
			var got narrativePlane
			require.NoError(t, json.Unmarshal(raw, &got))
			require.Equal(t, tc.n, got)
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
		Version:         1,
		CreatedAt:       now,
	})
	require.NoError(t, u.Anchor().Validate())
	require.NoError(t, u.AdvanceLedger(7))
	for _, scope := range []string{"agent/a", "agent/b"} {
		require.NoError(t, u.Mechanical.SetCell(StateCell{
			Scope:      scope,
			Key:        "employee_id",
			Value:      "E-" + scope,
			Provenance: Provenance{ProducerTool: "hr_lookup", CallID: "c-" + scope, ReceiptRef: "r1", CapturedAt: now, ValidUntil: now.Add(time.Hour), Version: 1},
		}))
	}
	u.AddTaint("web:example.com")

	raw, err := json.Marshal(u)
	require.NoError(t, err)
	var restored UnifiedState
	require.NoError(t, json.Unmarshal(raw, &restored))

	require.Equal(t, u.narrative, restored.narrative)
	require.Equal(t, u.Mechanical.Snapshot(), restored.Mechanical.Snapshot())
	require.Equal(t, []string{"web:example.com"}, restored.TaintedBy())
	again, err := json.Marshal(&restored)
	require.NoError(t, err)
	require.JSONEq(t, string(raw), string(again))

	cloned := u.Clone()
	cloned.AddTaint("mcp:other")
	require.NoError(t, cloned.AdvanceLedger(9))
	require.NoError(t, cloned.Mechanical.SetCell(cellAt("agent/a", "employee_id", "changed", "c9")))
	require.Equal(t, []string{"web:example.com"}, u.TaintedBy())
	require.Equal(t, int64(7), u.narrative.LedgerSeq)
	cell, _ := u.Mechanical.GetCell(CellRef{Scope: "agent/a", Key: "employee_id"})
	require.Equal(t, "E-agent/a", cell.Value)
}

// 反序列化写回已有的机械状态对象：ctx 中绑定的指针恢复后仍指向同一份数据。
func TestUnifiedStateUnmarshalRestoresInPlace(t *testing.T) {
	src := NewUnifiedState(GoalAnchor{GoalID: "g1"})
	require.NoError(t, src.Mechanical.SetCell(cellAt("s", "order_id", "A-1", "c1")))
	raw, err := json.Marshal(src)
	require.NoError(t, err)

	dst := NewUnifiedState(GoalAnchor{})
	require.NoError(t, dst.Mechanical.SetCell(cellAt("s", "stale", "x", "c0")))
	mechanical := dst.Mechanical
	require.NoError(t, json.Unmarshal(raw, dst))

	require.Same(t, mechanical, dst.Mechanical)
	require.Equal(t, src.Mechanical.Snapshot(), mechanical.Snapshot(), "旧单元应被整体替换")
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

// 旧版持久化数据带有已删除的 workspace 字段：解码忽略它，其余平面照常还原。
func TestUnifiedStateUnmarshalIgnoresLegacyWorkspace(t *testing.T) {
	raw := `{"narrative":{"anchor":{"goal_id":"g1","objective":"o","required_writes":[{"scope":"s","key":"k"}]},"ledger_seq":3},"workspace":[{"id":"s1","title":"查询","status":"completed"}],"tainted_by":["web:x"]}`
	var u UnifiedState
	require.NoError(t, json.Unmarshal([]byte(raw), &u))
	require.Equal(t, "g1", u.Anchor().GoalID)
	require.Equal(t, int64(3), u.narrative.LedgerSeq)
	require.Equal(t, []string{"web:x"}, u.TaintedBy())
}
