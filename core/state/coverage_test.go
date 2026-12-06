package state

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

func TestMechanicalStateJSONRoundTrip(t *testing.T) {
	src := NewMechanicalState()
	captured := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	for _, c := range []StateCell{
		cellAt("tenant-b", "order_id", "ord-2", "c2"),
		{Scope: "tenant-a", Key: "order_id", Value: "ord-1", Provenance: Provenance{ProducerTool: "lookup_order", CallID: "c1", CapturedAt: captured, ValidUntil: captured.Add(time.Hour), Version: 3}},
	} {
		require.NoError(t, src.SetCell(c))
	}

	raw, err := json.Marshal(src)
	require.NoError(t, err)
	var restored MechanicalState
	require.NoError(t, json.Unmarshal(raw, &restored))
	require.Equal(t, src.Snapshot(), restored.Snapshot())

	require.Error(t, json.Unmarshal([]byte(`{"scope":"s"}`), &restored), "非数组应报错")
	require.Equal(t, src.Snapshot(), restored.Snapshot(), "解码失败不应改动已有单元")
}

func TestPlanWorkspaceJSONRoundTrip(t *testing.T) {
	src := NewPlanWorkspace()
	require.NoError(t, src.SetSteps([]PlanStep{
		{ID: "fetch", Title: "取数", Status: StepCompleted, ArtifactRefs: []string{"a1"}},
		{ID: "verify", Title: "校验", DependsOn: []string{"fetch"}, Verification: "金额一致", Status: StepNeedsReview},
		{ID: "ship", Title: "发布", DependsOn: []string{"verify"}, Status: StepBlocked},
	}))
	require.NoError(t, src.Review("verify", ReviewRecord{
		Reviewer: "ops", Conclusion: "人工核对通过", EvidenceRefs: []string{"ticket-1"},
		Next: StepCompleted, ReviewedAt: time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC),
	}))

	raw, err := json.Marshal(src)
	require.NoError(t, err)
	var restored PlanWorkspace
	require.NoError(t, json.Unmarshal(raw, &restored))
	require.Equal(t, src.Steps(), restored.Steps())
	require.Len(t, restored.Steps()[1].Reviews, 1, "复核记录须随工作区恢复")

	tests := []struct {
		name string
		raw  string
	}{
		{"非数组", `{"id":"a"}`},
		{"未知依赖", `[{"id":"a","title":"a","status":"pending","depends_on":["missing"]}]`},
		{"环", `[{"id":"a","title":"a","status":"pending","depends_on":["b"]},{"id":"b","title":"b","status":"pending","depends_on":["a"]}]`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Error(t, json.Unmarshal([]byte(tt.raw), &restored))
			require.Equal(t, src.Steps(), restored.Steps(), "解码失败不应改动已有步骤")
		})
	}
}

func TestPlanWorkspaceCloneIsIndependent(t *testing.T) {
	var nilWS *PlanWorkspace
	require.Empty(t, nilWS.Clone().Steps())

	src := NewPlanWorkspace()
	require.NoError(t, src.SetSteps([]PlanStep{{ID: "a", Title: "a", Status: StepPending, DependsOn: nil, ArtifactRefs: []string{"r1"}}}))
	clone := src.Clone()
	require.NoError(t, clone.SetSteps([]PlanStep{{ID: "a", Title: "改", Status: StepPending}, {ID: "b", Title: "b", Status: StepPending}}))
	require.Len(t, src.Steps(), 1)
	require.Equal(t, "a", src.Steps()[0].Title)
}

type copyProbe struct {
	Tags  []string          `json:"tags"`
	Attrs map[string]string `json:"attrs"`
	At    time.Time         `json:"at"`
	Big   int64             `json:"big"`
}

func TestStateCellCloneDeepCopiesValueTypes(t *testing.T) {
	at := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name   string
		value  func() any
		mutate func(any)
	}{
		{"nil", func() any { return nil }, func(any) {}},
		{"标量", func() any { return int64(7) }, func(any) {}},
		{"[]string", func() any { return []string{"a"} }, func(v any) { v.([]string)[0] = "x" }},
		{"[]int", func() any { return []int{1} }, func(v any) { v.([]int)[0] = 9 }},
		{"[]float64", func() any { return []float64{1.5} }, func(v any) { v.([]float64)[0] = 9 }},
		{"嵌套 []any", func() any { return []any{map[string]any{"k": "v"}} }, func(v any) { v.([]any)[0].(map[string]any)["k"] = "x" }},
		{
			"结构体保留类型", func() any {
				return copyProbe{Tags: []string{"a"}, Attrs: map[string]string{"k": "v"}, At: at, Big: 1<<53 + 1}
			},
			func(v any) { p := v.(copyProbe); p.Tags[0] = "x"; p.Attrs["k"] = "x" },
		},
		{
			"指针保留类型", func() any { return &copyProbe{Tags: []string{"a"}, At: at} },
			func(v any) { v.(*copyProbe).Tags[0] = "x" },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cell := StateCell{Scope: "s", Key: "k", Value: tt.value()}
			clone := cell.Clone()
			require.Equal(t, tt.value(), clone.Value)
			tt.mutate(cell.Value)
			require.Equal(t, tt.value(), clone.Value, "修改原值不应影响副本")
		})
	}
}

func TestStateCellCloneKeepsValueThatCannotBeEncoded(t *testing.T) {
	ch := make(chan int)
	cell := StateCell{Scope: "s", Key: "k", Value: ch}
	require.Equal(t, ch, cell.Clone().Value.(chan int), "无法编码的值按原值返回")
}

func TestStateCellIsFresh(t *testing.T) {
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	tests := []struct {
		name       string
		validUntil time.Time
		want       bool
	}{
		{"未设置有效期", time.Time{}, true},
		{"有效期内", now.Add(time.Second), true},
		{"恰好到期", now, false},
		{"已过期", now.Add(-time.Second), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cell := StateCell{Provenance: Provenance{ValidUntil: tt.validUntil}}
			require.Equal(t, tt.want, cell.IsFresh(now))
		})
	}
}

func TestWithUnifiedStateBindsMechanicalPlane(t *testing.T) {
	u := NewUnifiedState(GoalAnchor{Objective: "退款"})
	ctx := WithUnifiedState(context.Background(), u)

	got, ok := UnifiedStateFrom(ctx)
	require.True(t, ok)
	require.Same(t, u, got)
	m, ok := MechanicalStateFrom(ctx)
	require.True(t, ok)
	require.Same(t, u.Mechanical, m)

	_, ok = UnifiedStateFrom(context.Background())
	require.False(t, ok)
}

func TestMechanicalStateUnmarshalRejectsMissingProvenance(t *testing.T) {
	var m MechanicalState
	err := json.Unmarshal([]byte(`[{"scope":"s","key":"k","provenance":{"producer_tool":"t"}}]`), &m)
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput))
}
