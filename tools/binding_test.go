package tools

import (
	"context"
	"errors"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

var orderCell = state.CellRef{Scope: "session-1", Key: "order_id"}

const payOrderSchema = `{"type":"object","properties":{"order_id":{"type":"string"},"amount":{"type":"integer"}},"required":["order_id","amount"]}`

// orderTools 注册下单与付款两个工具：付款的 order_id 绑定到下单回执。paid 记录付款工具实际收到的订单号。
func orderTools(t *testing.T, cfg DispatchConfig, payMeta interfaces.ToolMetadata, created *int, paid *[]string) *Dispatcher {
	t.Helper()
	reg := NewRegistry()
	require.NoError(t, reg.Register(NewBaseTool("create_order", "create", `{"type":"object","properties":{}}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		*created++
		return &interfaces.ToolOutput{Success: true, Result: map[string]any{"receipt": map[string]any{"id": "ord-new"}}}, nil
	})))
	require.NoError(t, reg.Register(NewBaseTool("pay_order", "pay", payOrderSchema, func(_ context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		*paid = append(*paid, in.Args["order_id"].(string))
		return &interfaces.ToolOutput{Success: true, Result: "paid"}, nil
	}).WithMetadata(payMeta)))
	if cfg.Bindings == nil {
		cfg.Bindings = map[string]ToolBinding{
			"create_order": {Outputs: []OutputBinding{{Path: "receipt.id", Cell: orderCell, TTL: time.Hour}}},
			"pay_order":    {Inputs: []InputBinding{{Field: "order_id", Cell: orderCell, Producer: "create_order"}}},
		}
	}
	cfg.ReturnArgumentErrors = true
	d, err := NewDispatcher(reg, cfg)
	require.NoError(t, err)
	return d
}

func modelTool(t *testing.T, d *Dispatcher, name string) interfaces.Tool {
	t.Helper()
	for _, tool := range d.Tools() {
		if tool.Name() == name {
			return tool
		}
	}
	t.Fatalf("tool %q not found", name)
	return nil
}

func orderCellAt(producer string, validUntil time.Time) state.StateCell {
	return state.StateCell{Scope: orderCell.Scope, Key: orderCell.Key, Value: "ord-remembered", Provenance: state.Provenance{
		ProducerTool: producer, CallID: "c0", CapturedAt: time.Now().Add(-2 * time.Hour), ValidUntil: validUntil, Version: 1,
	}}
}

// 失败场景 ②：模型凭记忆填写订单号，或单元缺失、来源不符、过期时，付款不得以模型给的值执行。
func TestBoundInputRejectsModelValues(t *testing.T) {
	cases := []struct {
		name    string
		cell    *state.StateCell
		args    map[string]any
		message string
		paid    []string
	}{
		{name: "模型自填被绑定字段", cell: new(orderCellAt("create_order", time.Time{})), args: map[string]any{"order_id": "ord-from-memory", "amount": 5}, message: "must not be supplied"},
		{name: "单元缺失", args: map[string]any{"amount": 5}, message: "has not been recorded yet"},
		{name: "来源工具不符", cell: new(orderCellAt("search_orders", time.Time{})), args: map[string]any{"amount": 5}, message: `produced by tool "create_order"`},
		{name: "单元已过期", cell: new(orderCellAt("create_order", time.Now().Add(-time.Minute))), args: map[string]any{"amount": 5}, message: "has expired"},
		{name: "注入有效单元", cell: new(orderCellAt("create_order", time.Now().Add(time.Hour))), args: map[string]any{"amount": 5}, paid: []string{"ord-remembered"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var created int
			var paid []string
			d := orderTools(t, DispatchConfig{}, interfaces.ToolMetadata{}, &created, &paid)
			ms := state.NewMechanicalState()
			if tc.cell != nil {
				require.NoError(t, ms.SetCell(*tc.cell))
			}
			out, err := modelTool(t, d, "pay_order").Invoke(state.WithMechanicalState(context.Background(), ms), &interfaces.ToolInput{CallID: "p1", Args: tc.args})
			require.NoError(t, err)
			require.Equal(t, tc.paid, paid)
			message, isArg := ArgumentErrorResult(out)
			if tc.message == "" {
				require.True(t, out.Success)
				return
			}
			require.True(t, isArg)
			require.Contains(t, message, tc.message)
		})
	}
}

func TestBoundFieldHiddenFromModelSchema(t *testing.T) {
	var created int
	var paid []string
	d := orderTools(t, DispatchConfig{}, interfaces.ToolMetadata{}, &created, &paid)
	var schema struct {
		Properties map[string]any `json:"properties"`
		Required   []string       `json:"required"`
	}
	require.NoError(t, json.Unmarshal([]byte(modelTool(t, d, "pay_order").ArgsSchema()), &schema))
	require.NotContains(t, schema.Properties, "order_id")
	require.Contains(t, schema.Properties, "amount")
	require.Equal(t, []string{"amount"}, schema.Required)
	// 参数校验仍用完整 schema：注入后 order_id 满足 required。
	ms := state.NewMechanicalState()
	require.NoError(t, ms.SetCell(orderCellAt("create_order", time.Time{})))
	_, err := d.Invoke(state.WithMechanicalState(context.Background(), ms), ToolRequest{Name: "pay_order", Input: &interfaces.ToolInput{Args: map[string]any{"amount": 5}}})
	require.NoError(t, err)
	require.Equal(t, []string{"ord-remembered"}, paid)
}

// 崩溃后用新的 MechanicalState 重放日志：工具不再执行，单元及其来源原样重建，后续绑定调用照常注入。
func TestBoundOutputRebuiltFromJournal(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	base := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), store)
	var created int
	var paid []string
	d := orderTools(t, DispatchConfig{}, interfaces.ToolMetadata{}, &created, &paid)
	run := func(ms *state.MechanicalState) {
		ctx := state.WithMechanicalState(base, ms)
		_, err := modelTool(t, d, "create_order").Invoke(ctx, &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}})
		require.NoError(t, err)
		out, err := modelTool(t, d, "pay_order").Invoke(ctx, &interfaces.ToolInput{CallID: "p1", Args: map[string]any{"amount": 5}})
		require.NoError(t, err)
		require.True(t, out.Success)
	}

	first := state.NewMechanicalState()
	run(first)
	want, ok := first.GetCell(orderCell)
	require.True(t, ok)
	require.Equal(t, "ord-new", want.Value)
	require.Equal(t, state.Provenance{ProducerTool: "create_order", CallID: "c1", CapturedAt: want.Provenance.CapturedAt, ValidUntil: want.Provenance.CapturedAt.Add(time.Hour), Version: 1}, want.Provenance)

	resumed := state.NewMechanicalState()
	run(resumed)
	got, ok := resumed.GetCell(orderCell)
	require.True(t, ok)
	require.Equal(t, 1, created)
	require.Equal(t, []string{"ord-new"}, paid)
	require.True(t, got.Provenance.CapturedAt.Equal(want.Provenance.CapturedAt))
	require.True(t, got.Provenance.ValidUntil.Equal(want.Provenance.ValidUntil))
	got.Provenance.CapturedAt, got.Provenance.ValidUntil = want.Provenance.CapturedAt, want.Provenance.ValidUntil
	require.Equal(t, want, got)

	// 输入单元过期后，日志中已完成的付款调用仍按原意图回放。
	expired := state.NewMechanicalState()
	stale := want
	stale.Provenance.ValidUntil = time.Now().Add(-time.Minute)
	require.NoError(t, expired.SetCell(stale))
	out, err := modelTool(t, d, "pay_order").Invoke(state.WithMechanicalState(base, expired), &interfaces.ToolInput{CallID: "p1", Args: map[string]any{"amount": 5}})
	require.NoError(t, err)
	require.True(t, out.Success)
	require.Equal(t, []string{"ord-new"}, paid)
}

func TestBoundOutputImmutableAndMissingPath(t *testing.T) {
	var created int
	var paid []string
	d := orderTools(t, DispatchConfig{Bindings: map[string]ToolBinding{
		"create_order": {Outputs: []OutputBinding{
			{Path: "receipt.id", Cell: orderCell, Immutable: true},
			{Path: "receipt.missing", Cell: state.CellRef{Scope: "session-1", Key: "other"}},
		}},
	}}, interfaces.ToolMetadata{}, &created, &paid)
	ms := state.NewMechanicalState()
	sink := &eventSink{}
	ctx := state.WithMechanicalState(observe.WithObserver(context.Background(), sink), ms)
	create := modelTool(t, d, "create_order")

	out, err := create.Invoke(ctx, &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}})
	require.NoError(t, err)
	require.True(t, out.Success)
	_, ok := ms.GetCell(state.CellRef{Scope: "session-1", Key: "other"})
	require.False(t, ok, "路径缺失不写单元")
	require.True(t, slices.ContainsFunc(sink.events, func(e observe.Event) bool {
		return e.Type == "state_binding_missing" && e.Path == "create_order/receipt.missing"
	}))

	out, err = create.Invoke(ctx, &interfaces.ToolInput{CallID: "c2", Args: map[string]any{}})
	require.NoError(t, err)
	message, rejected := RejectedResult(out)
	require.True(t, rejected)
	require.Contains(t, message, "immutable")
	require.Equal(t, 1, created, "覆盖不可变单元的调用在执行前被拒")
	cell, _ := ms.GetCell(orderCell)
	require.Equal(t, "c1", cell.Provenance.CallID)
}

func TestBindingRequiresStateAndCallID(t *testing.T) {
	var created int
	var paid []string
	d := orderTools(t, DispatchConfig{}, interfaces.ToolMetadata{}, &created, &paid)
	cases := []struct {
		name string
		ctx  context.Context
		req  ToolRequest
	}{
		{name: "ctx 无机械状态", ctx: context.Background(), req: ToolRequest{Name: "pay_order", Input: &interfaces.ToolInput{Args: map[string]any{"amount": 5}}}},
		{name: "输出绑定缺 CallID", ctx: state.WithMechanicalState(context.Background(), state.NewMechanicalState()), req: ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{Args: map[string]any{}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := d.Invoke(tc.ctx, tc.req)
			require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
		})
	}
	require.Zero(t, created)
	require.Empty(t, paid)
}

func TestBindingConfigValidation(t *testing.T) {
	cell := state.CellRef{Scope: "s", Key: "k"}
	cases := []struct {
		name     string
		fresh    bool
		bindings map[string]ToolBinding
	}{
		{name: "未注册工具", bindings: map[string]ToolBinding{"nope": {}}},
		{name: "字段不在 schema", bindings: map[string]ToolBinding{"pay_order": {Inputs: []InputBinding{{Field: "missing", Cell: cell}}}}},
		{name: "字段重复", bindings: map[string]ToolBinding{"pay_order": {Inputs: []InputBinding{{Field: "order_id", Cell: cell}, {Field: "order_id", Cell: cell}}}}},
		{name: "输入坐标缺 Scope", bindings: map[string]ToolBinding{"pay_order": {Inputs: []InputBinding{{Field: "order_id", Cell: state.CellRef{Key: "k"}}}}}},
		{name: "输出坐标缺 Key", bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Cell: state.CellRef{Scope: "s"}}}}}},
		{name: "输出单元重复", bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Path: "a", Cell: cell}, {Path: "b", Cell: cell}}}}},
		{name: "有效期为负", bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Cell: cell, TTL: -time.Second}}}}},
		{name: "路径含空段", bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Path: "a..b", Cell: cell}}}}},
		{name: "RequiresFreshState 无输入绑定", fresh: true, bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Cell: cell}}}}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistry()
			noop := func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true}, nil
			}
			require.NoError(t, reg.Register(NewBaseTool("create_order", "create", `{"type":"object","properties":{}}`, noop)))
			require.NoError(t, reg.Register(NewBaseTool("pay_order", "pay", payOrderSchema, noop).WithMetadata(interfaces.ToolMetadata{RequiresFreshState: tc.fresh})))
			_, err := NewDispatcher(reg, DispatchConfig{Bindings: tc.bindings})
			require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
		})
	}
}

// 审批等待期间注入的单元被改写或过期：声明 RequiresFreshState 的工具中止且不执行，未声明的按注入值执行。
func TestRequiresFreshStateRecheck(t *testing.T) {
	cases := []struct {
		name   string
		fresh  bool
		mutate func(*state.MechanicalState) error
		code   agentErrors.Kind
		paid   []string
	}{
		{name: "未改动", fresh: true, paid: []string{"ord-remembered"}},
		{name: "被新版本覆盖", fresh: true, mutate: func(ms *state.MechanicalState) error {
			cell := orderCellAt("create_order", time.Time{})
			cell.Value, cell.Provenance.CallID, cell.Provenance.Version = "ord-other", "c9", 2
			return ms.SetCell(cell)
		}, code: agentErrors.KindConflict},
		{name: "已过期", fresh: true, mutate: func(ms *state.MechanicalState) error {
			return ms.SetCell(orderCellAt("create_order", time.Now().Add(-time.Second)))
		}, code: agentErrors.KindConflict},
		{name: "未声明不复核", mutate: func(ms *state.MechanicalState) error {
			cell := orderCellAt("create_order", time.Time{})
			cell.Value, cell.Provenance.CallID, cell.Provenance.Version = "ord-other", "c9", 2
			return ms.SetCell(cell)
		}, paid: []string{"ord-remembered"}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ms := state.NewMechanicalState()
			require.NoError(t, ms.SetCell(orderCellAt("create_order", time.Time{})))
			approve := ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
				if tc.mutate != nil {
					if err := tc.mutate(ms); err != nil {
						return ApprovalResult{}, err
					}
				}
				return ApprovalResult{Outcome: ApprovalAllowedOnce}, nil
			})
			var created int
			var paid []string
			d := orderTools(t, DispatchConfig{Pipeline: &Pipeline{
				Pre:      []PreRule{{Spec: HookSpec{Name: "approve-payment"}, Hook: decide(PreAsk, "")}},
				Approver: approve,
			}}, interfaces.ToolMetadata{RequiresFreshState: tc.fresh}, &created, &paid)
			out, err := d.Invoke(state.WithMechanicalState(context.Background(), ms), ToolRequest{Name: "pay_order", Input: &interfaces.ToolInput{CallID: "p1", Args: map[string]any{"amount": 5}}})
			require.Equal(t, tc.paid, paid)
			if tc.code != "" {
				require.Equal(t, tc.code, agentErrors.KindOf(err))
				return
			}
			require.NoError(t, err)
			require.True(t, out.Success)
		})
	}
}

// 宿主核对结论为已生效且工具能取回真实结果时，与工具自己对账一样记下输出单元；取不回结果时没有单元可记。
func TestHostReconciliationRecordsOutputCells(t *testing.T) {
	for _, tc := range []struct {
		name             string
		host, found, has bool
	}{
		{"工具自己对账", false, true, true},
		{"宿主确认且结果可取回", true, true, true},
		{"宿主确认但结果取不回", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistry()
			require.NoError(t, reg.Register(orderReconciler{NewBaseTool("create_order", "创建订单", `{"type":"object","properties":{}}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return nil, errors.New("订单已提交，但响应丢失")
			}), tc.found}))
			d, err := NewDispatcher(reg, DispatchConfig{Bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Path: "receipt.id", Cell: orderCell}}}}})
			require.NoError(t, err)
			ms := state.NewMechanicalState()
			ctx := state.WithMechanicalState(journalCtx(t), ms)
			req := ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}
			_, err = d.Invoke(ctx, req)
			require.Error(t, err)
			if tc.host {
				ctx = WithReconciliation(ctx, Reconciliation{Resolution: "applied", Operations: []durable.OperationRef{{ParentKey: "exec", ID: "tool/c1"}}})
			}
			_, err = d.Invoke(ctx, req)
			require.NoError(t, err)
			cell, ok := ms.GetCell(orderCell)
			require.Equal(t, tc.has, ok)
			if ok {
				require.Equal(t, "ord-20261229", cell.Value)
			}
		})
	}
}

type orderReconciler struct {
	interfaces.Tool
	found bool
}

func (r orderReconciler) Reconcile(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, bool, error) {
	return &interfaces.ToolOutput{Success: true, Result: map[string]any{"receipt": map[string]any{"id": "ord-20261229"}}}, r.found, nil
}

// 并发安全的工具同时产出同一不可变单元：后到的调用等先到的写入单元后在执行前被拒，不留下第二次副作用；
// 不同会话的机械状态互不等待。两条日志记录都能在空状态上按序回放。
func TestImmutableOutputSerializesConcurrentCalls(t *testing.T) {
	for _, shared := range []bool{true, false} {
		var runs atomic.Int32
		entered, release := make(chan struct{}, 2), make(chan struct{})
		tool := NewBaseTool("create_order", "创建订单", `{"type":"object","properties":{}}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			runs.Add(1)
			entered <- struct{}{}
			<-release
			return &interfaces.ToolOutput{Success: true, Result: map[string]any{"id": "ord-20261229"}}, nil
		})
		d := dispatcherWith(t, DispatchConfig{
			MetadataOverrides: map[string]MetadataOverride{"create_order": {ConcurrentSafe: true, Danger: interfaces.DangerLow}},
			Bindings:          map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Path: "id", Cell: orderCell, Immutable: true}}}},
		}, tool)
		base, ms := journalCtx(t), state.NewMechanicalState()
		other := ms
		if !shared {
			other = state.NewMechanicalState()
		}
		var outs [2]*interfaces.ToolOutput
		var errs [2]error
		call := func(ctx context.Context, id string) (*interfaces.ToolOutput, error) {
			return d.Invoke(ctx, ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{CallID: id, Args: map[string]any{}}})
		}
		var wg sync.WaitGroup
		wg.Go(func() { outs[0], errs[0] = call(state.WithMechanicalState(base, ms), "c1") })
		<-entered
		wg.Go(func() { outs[1], errs[1] = call(state.WithMechanicalState(base, other), "c2") })
		if shared {
			// 给第二个调用进入工具的机会；正确实现下它一直在等待。
			select {
			case <-entered:
			case <-time.After(100 * time.Millisecond):
			}
		} else {
			<-entered
		}
		close(release)
		wg.Wait()
		require.NoError(t, errs[0])
		require.NoError(t, errs[1])
		if !shared {
			require.EqualValues(t, 2, runs.Load())
			continue
		}
		require.EqualValues(t, 1, runs.Load())
		reason, rejected := RejectedResult(outs[1])
		require.True(t, rejected)
		require.Contains(t, reason, "immutable")

		resumed := state.WithMechanicalState(base, state.NewMechanicalState())
		for _, id := range []string{"c1", "c2"} {
			_, err := call(resumed, id)
			require.NoError(t, err)
		}
		require.EqualValues(t, 1, runs.Load())
	}
}
