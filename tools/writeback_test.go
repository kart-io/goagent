package tools

import (
	"context"
	"fmt"
	"strings"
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

const ticketArgsSchema = `{"type":"object","properties":{"ticket_id":{"type":"string"},"tenant":{"type":"string"},"patch":{"type":"object"},"request_id":{"type":"string"},"plan":{"type":"string"}},"required":["ticket_id"]}`

const ticketPatchSchema = `{"type":"object","properties":{"status":{"type":"string"},"related":{"type":"array","items":{"type":"string"}}},"required":["status"]}`

func ticketSpec() WritebackSpec {
	return WritebackSpec{
		ScopeKey:       "tenant",
		ScopePath:      "tenant",
		TargetScope:    "ticket",
		TargetKeyPath:  "ticket_id",
		PayloadPath:    "patch",
		PayloadSchema:  ticketPatchSchema,
		References:     []WritebackReference{{Path: "related", Scope: "ticket"}},
		IdempotencyKey: []string{"ticket_id", "request_id"},
		UndoPath:       "undo",
	}
}

// ticketFixture 是一个受写回门禁的改工单工具；undo 为空时工具不返回撤销句柄。
type ticketFixture struct {
	d       *Dispatcher
	calls   atomic.Int32
	undo    string
	delay   time.Duration
	out     func() (*interfaces.ToolOutput, error)
	mu      sync.Mutex
	results []DispatchResult
}

func newTicketFixture(t *testing.T, mutate func(*DispatchConfig), extra ...interfaces.Tool) *ticketFixture {
	t.Helper()
	f := &ticketFixture{undo: "undo-1"}
	reg := NewRegistry()
	require.NoError(t, reg.Register(NewBaseTool("update_ticket", "update", ticketArgsSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		f.calls.Add(1)
		time.Sleep(f.delay)
		if f.out != nil {
			return f.out()
		}
		result := map[string]any{"ok": true}
		if f.undo != "" {
			result["undo"] = f.undo
		}
		return &interfaces.ToolOutput{Success: true, Result: result}, nil
	})))
	for _, tool := range extra {
		require.NoError(t, reg.Register(tool))
	}
	cfg := DispatchConfig{
		Writeback: map[string]WritebackSpec{"update_ticket": ticketSpec()},
		OnResult: func(_ context.Context, r DispatchResult) error {
			f.mu.Lock()
			defer f.mu.Unlock()
			f.results = append(f.results, r)
			return nil
		},
	}
	if mutate != nil {
		mutate(&cfg)
	}
	d, err := NewDispatcher(reg, cfg)
	require.NoError(t, err)
	f.d = d
	return f
}

func ticketArgs(change func(map[string]any)) map[string]any {
	args := map[string]any{
		"ticket_id":  "t-1",
		"tenant":     "acme",
		"patch":      map[string]any{"status": "closed", "related": []any{"t-0"}},
		"request_id": "r-1",
	}
	if change != nil {
		change(args)
	}
	return args
}

func (f *ticketFixture) call(t *testing.T, ctx context.Context, callID string, args map[string]any) (*interfaces.ToolOutput, DispatchResult) {
	t.Helper()
	out, err := f.d.Invoke(ctx, ToolRequest{Name: "update_ticket", Input: &interfaces.ToolInput{CallID: callID, Args: args}})
	require.NoError(t, err)
	f.mu.Lock()
	defer f.mu.Unlock()
	return out, f.results[len(f.results)-1]
}

func ticketRef(key string) state.CellRef { return state.CellRef{Scope: "ticket", Key: key} }

func plainCell(ref state.CellRef, value any, version int64, immutable bool) state.StateCell {
	return state.StateCell{Scope: ref.Scope, Key: ref.Key, Value: value, Immutable: immutable, Provenance: state.Provenance{
		ProducerTool: "import", CallID: "seed", CapturedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Version: version,
	}}
}

func jsonValue(t *testing.T, v any) any {
	t.Helper()
	data, err := json.Marshal(v)
	require.NoError(t, err)
	var out any
	require.NoError(t, json.Unmarshal(data, &out))
	return out
}

// 失败场景：模型越权写别的租户、写坏结构、引用不存在的对象、漏掉幂等键或改不可变对象时，工具都不得执行。
// 同一意图重复提交或目标已由门禁写成同值时判为 NOOP，不再执行；其余成功写入生成回执与目标单元。
func TestWritebackGateVerdicts(t *testing.T) {
	cases := []struct {
		name    string
		tenant  string
		undo    string
		seed    func(t *testing.T, ctx context.Context, f *ticketFixture, ms *state.MechanicalState)
		args    map[string]any
		verdict WritebackVerdict
		check   string
		calls   int32
		version int64
	}{
		{name: "放行并生成回执", tenant: "acme", undo: "undo-1", args: ticketArgs(nil), verdict: WritebackApplied, calls: 1, version: 1},
		{name: "授权未限定租户时不查作用域", args: ticketArgs(func(a map[string]any) { a["tenant"] = "other" }), undo: "undo-1", verdict: WritebackApplied, calls: 1, version: 1},
		{name: "缺撤销句柄判为带警告", tenant: "acme", args: ticketArgs(nil), verdict: WritebackAppliedWithWarnings, calls: 1, version: 1},
		{
			name: "覆盖非门禁写入的单元递增版本", tenant: "acme", undo: "undo-1", args: ticketArgs(nil), verdict: WritebackApplied, calls: 1, version: 4,
			seed: func(t *testing.T, _ context.Context, _ *ticketFixture, ms *state.MechanicalState) {
				require.NoError(t, ms.SetCell(plainCell(ticketRef("t-1"), map[string]any{"status": "open"}, 3, false)))
			},
		},
		{
			name: "同值但非门禁写入仍执行", tenant: "acme", undo: "undo-1", args: ticketArgs(nil), verdict: WritebackApplied, calls: 1, version: 2,
			seed: func(t *testing.T, _ context.Context, _ *ticketFixture, ms *state.MechanicalState) {
				require.NoError(t, ms.SetCell(plainCell(ticketRef("t-1"), map[string]any{"status": "closed", "related": []any{"t-0"}}, 1, false)))
			},
		},
		{name: "引用自身目标", tenant: "acme", undo: "undo-1", args: ticketArgs(func(a map[string]any) {
			a["patch"] = map[string]any{"status": "closed", "related": []any{"t-1"}}
		}), verdict: WritebackApplied, calls: 1, version: 1},
		{
			name: "同一幂等键换 CallID 判为 NOOP", tenant: "acme", undo: "undo-1", args: ticketArgs(nil), verdict: WritebackNoop, calls: 1, version: 1,
			seed: func(t *testing.T, ctx context.Context, f *ticketFixture, _ *state.MechanicalState) {
				f.call(t, ctx, "c0", ticketArgs(nil))
			},
		},
		{
			name: "门禁已写成同值判为 NOOP", tenant: "acme", undo: "undo-1", args: ticketArgs(nil), verdict: WritebackNoop, calls: 1, version: 1,
			seed: func(t *testing.T, ctx context.Context, f *ticketFixture, _ *state.MechanicalState) {
				f.call(t, ctx, "c0", ticketArgs(func(a map[string]any) { a["request_id"] = "r-0" }))
			},
		},
		{
			name: "门禁写过不同值再次执行", tenant: "acme", undo: "undo-1", args: ticketArgs(nil), verdict: WritebackApplied, calls: 2, version: 2,
			seed: func(t *testing.T, ctx context.Context, f *ticketFixture, _ *state.MechanicalState) {
				f.call(t, ctx, "c0", ticketArgs(func(a map[string]any) {
					a["request_id"] = "r-0"
					a["patch"] = map[string]any{"status": "open"}
				}))
			},
		},
		{name: "越出授权租户", tenant: "acme", args: ticketArgs(func(a map[string]any) { a["tenant"] = "other" }), verdict: WritebackBlocked, check: "scope"},
		{name: "缺少 Payload", tenant: "acme", args: ticketArgs(func(a map[string]any) { delete(a, "patch") }), verdict: WritebackBlocked, check: "payload_schema"},
		{name: "Payload 不符 schema", tenant: "acme", args: ticketArgs(func(a map[string]any) {
			a["patch"] = map[string]any{"related": []any{"t-0"}}
		}), verdict: WritebackBlocked, check: "payload_schema"},
		{name: "引用未记录的对象", tenant: "acme", args: ticketArgs(func(a map[string]any) {
			a["patch"] = map[string]any{"status": "closed", "related": []any{"t-9"}}
		}), verdict: WritebackBlocked, check: "references"},
		{name: "缺少幂等键", tenant: "acme", args: ticketArgs(func(a map[string]any) { delete(a, "request_id") }), verdict: WritebackBlocked, check: "idempotency_key"},
		{name: "目标键为空", tenant: "acme", args: ticketArgs(func(a map[string]any) { a["ticket_id"] = "" }), verdict: WritebackBlocked, check: "target"},
		{
			name: "目标不可变", tenant: "acme", args: ticketArgs(nil), verdict: WritebackBlocked, check: "target",
			seed: func(t *testing.T, _ context.Context, _ *ticketFixture, ms *state.MechanicalState) {
				require.NoError(t, ms.SetCell(plainCell(ticketRef("t-1"), map[string]any{"status": "archived"}, 1, true)))
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newTicketFixture(t, nil)
			f.undo = tc.undo
			ms := state.NewMechanicalState()
			require.NoError(t, ms.SetCell(plainCell(ticketRef("t-0"), map[string]any{"status": "open"}, 1, false)))
			ctx := state.WithMechanicalState(context.Background(), ms)
			if tc.tenant != "" {
				var err error
				ctx, err = interfaces.BindAuthority(ctx, interfaces.Principal{Subject: "agent"}, interfaces.AuthorityScope{ResourceScopes: map[string]string{"tenant": tc.tenant}})
				require.NoError(t, err)
			}
			if tc.seed != nil {
				tc.seed(t, ctx, f, ms)
			}
			before, hadTarget := ms.GetCell(ticketRef("t-1"))

			out, res := f.call(t, ctx, "c1", tc.args)
			require.Equal(t, tc.calls, f.calls.Load())
			require.NotNil(t, res.Writeback)
			require.Equal(t, tc.verdict, res.Writeback.Verdict)

			if tc.verdict == WritebackBlocked {
				reason, rejected := RejectedResult(out)
				require.True(t, rejected)
				require.Contains(t, reason, "writeback gate")
				require.Len(t, res.Writeback.Violations, 1, "%+v", res.Writeback.Violations)
				require.Equal(t, tc.check, res.Writeback.Violations[0].Check)
				after, hasTarget := ms.GetCell(ticketRef("t-1"))
				require.Equal(t, hadTarget, hasTarget)
				require.Equal(t, before, after)
				return
			}
			require.True(t, out.Success)
			receipt := res.Writeback.Receipt
			require.NotNil(t, receipt)
			require.Equal(t, "update_ticket", receipt.Tool)
			require.Equal(t, ticketRef(tc.args["ticket_id"].(string)), receipt.Target)

			target, ok := ms.GetCell(ticketRef("t-1"))
			require.True(t, ok)
			require.Equal(t, tc.version, target.Provenance.Version)
			receiptRef := state.WritebackScope + "/update_ticket/" + receipt.IdempotencyKey
			require.Equal(t, receiptRef, target.Provenance.ReceiptRef)
			stored, ok := ms.GetCell(state.CellRef{Scope: state.WritebackScope, Key: "update_ticket/" + receipt.IdempotencyKey})
			require.True(t, ok)
			require.True(t, stored.Immutable)
			if tc.verdict == WritebackNoop {
				require.Equal(t, "c0", receipt.CallID)
				require.Equal(t, "noop", out.Result.(map[string]any)["writeback"])
				require.Equal(t, before, target)
				return
			}
			require.Equal(t, "c1", receipt.CallID)
			require.Equal(t, "c1", target.Provenance.CallID)
			require.Equal(t, tc.version-1, receipt.PreviousVersion)
			require.Equal(t, jsonValue(t, tc.args["patch"]), jsonValue(t, target.Value))
			require.Equal(t, tc.undo, receipt.UndoRef)
			if tc.verdict == WritebackAppliedWithWarnings {
				require.Len(t, res.Writeback.Warnings, 1)
			} else {
				require.Empty(t, res.Writeback.Warnings)
			}
		})
	}
}

// 已验收路径只接受来自带 ReceiptRef 单元的绑定值：未验收的草案不能被写成正式对象。
func TestWritebackGateAcceptedPaths(t *testing.T) {
	planCell := state.CellRef{Scope: "plan", Key: "p-1"}
	for _, tc := range []struct {
		name       string
		receiptRef string
		verdict    WritebackVerdict
	}{
		{name: "已验收", receiptRef: "acceptance/p-1", verdict: WritebackApplied},
		{name: "未验收", verdict: WritebackBlocked},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTicketFixture(t, func(cfg *DispatchConfig) {
				cfg.Bindings = map[string]ToolBinding{"update_ticket": {Inputs: []InputBinding{{Field: "plan", Cell: planCell}}}}
				spec := ticketSpec()
				spec.AcceptedPaths = []string{"plan"}
				cfg.Writeback["update_ticket"] = spec
			})
			ms := state.NewMechanicalState()
			require.NoError(t, ms.SetCell(plainCell(ticketRef("t-0"), "t-0", 1, false)))
			cell := plainCell(planCell, "方案一", 1, false)
			cell.Provenance.ReceiptRef = tc.receiptRef
			require.NoError(t, ms.SetCell(cell))
			_, res := f.call(t, state.WithMechanicalState(context.Background(), ms), "c1", ticketArgs(nil))
			require.Equal(t, tc.verdict, res.Writeback.Verdict)
			if tc.verdict == WritebackBlocked {
				require.Equal(t, int32(0), f.calls.Load())
				require.Equal(t, []WritebackViolation{{Check: "accepted", Path: "plan", Reason: `comes from recorded state plan/p-1 that has not been accepted`}}, res.Writeback.Violations)
			}
		})
	}
}

// seededState 只含被引用的 t-0，便于断言门禁没有多写任何单元。
func seededState(t *testing.T) *state.MechanicalState {
	t.Helper()
	ms := state.NewMechanicalState()
	require.NoError(t, ms.SetCell(plainCell(ticketRef("t-0"), "t-0", 1, false)))
	return ms
}

// 工具失败或业务拒绝时写入没有生效，不得留下回执或目标单元。
func TestWritebackGateToolFailureWritesNothing(t *testing.T) {
	for _, tc := range []struct {
		name    string
		out     func() (*interfaces.ToolOutput, error)
		wantErr bool
	}{
		{name: "业务拒绝", out: func() (*interfaces.ToolOutput, error) { return Rejected("工单已锁定", nil), nil }},
		{name: "执行出错", out: func() (*interfaces.ToolOutput, error) { return nil, fmt.Errorf("上游超时") }, wantErr: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTicketFixture(t, nil)
			f.out = tc.out
			ms := seededState(t)
			_, err := f.d.Invoke(state.WithMechanicalState(context.Background(), ms),
				ToolRequest{Name: "update_ticket", Input: &interfaces.ToolInput{CallID: "c1", Args: ticketArgs(nil)}})
			if tc.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Nil(t, f.results[0].Writeback)
			}
			require.Equal(t, int32(1), f.calls.Load())
			require.Len(t, ms.Snapshot(), 1)
		})
	}
}

// 门禁跟随实际执行的工具：替换成受门禁工具时照样检查并写回执，替换成不受门禁工具时不再检查。
func TestWritebackGateFollowsSubstitute(t *testing.T) {
	var noted atomic.Int32
	note := NewBaseTool("note", "note", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		noted.Add(1)
		return &interfaces.ToolOutput{Success: true, Result: "noted"}, nil
	})
	for _, tc := range []struct {
		name    string
		tool    string
		args    map[string]any
		to      Substitution
		verdict WritebackVerdict
		cells   int
	}{
		{name: "替换为受门禁工具", tool: "note", args: map[string]any{}, to: Substitution{Tool: "update_ticket", Args: ticketArgs(nil)}, verdict: WritebackApplied, cells: 3},
		{name: "替换为不受门禁工具", tool: "update_ticket", args: ticketArgs(func(a map[string]any) { a["tenant"] = "other" }), to: Substitution{Tool: "note", Args: map[string]any{}}, cells: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			noted.Store(0)
			f := newTicketFixture(t, func(cfg *DispatchConfig) {
				cfg.Pipeline = &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "swap"}, Hook: func(_ context.Context, c *Call) (PreDecision, error) {
					if c.Tool == tc.tool {
						return PreDecision{Kind: PreSubstitute, Substitute: &tc.to}, nil
					}
					return PreDecision{}, nil
				}}}}
			}, note)
			ms := seededState(t)
			_, err := f.d.Invoke(state.WithMechanicalState(context.Background(), ms),
				ToolRequest{Name: tc.tool, Input: &interfaces.ToolInput{CallID: "c1", Args: tc.args}})
			require.NoError(t, err)
			if tc.verdict == "" {
				require.Nil(t, f.results[0].Writeback)
				require.Equal(t, int32(1), noted.Load())
			} else {
				require.Equal(t, tc.verdict, f.results[0].Writeback.Verdict)
				require.Equal(t, int32(1), f.calls.Load())
			}
			require.Len(t, ms.Snapshot(), tc.cells)
		})
	}
}

// 崩溃后由工具 Reconcile 或宿主核对确认已生效的调用同样写回执与目标单元；宿主确认未生效时什么都不写。
func TestWritebackGateReconcile(t *testing.T) {
	undoResult := &interfaces.ToolOutput{Success: true, Result: map[string]any{"ok": true, "undo": "undo-1"}}
	for _, tc := range []struct {
		name       string
		resolution string
		found      bool
		verdict    WritebackVerdict
		cells      int
	}{
		{name: "工具核对已生效", found: true, verdict: WritebackApplied, cells: 3},
		{name: "宿主确认已生效", resolution: "applied", found: true, verdict: WritebackApplied, cells: 3},
		{name: "宿主确认已生效但工具找不到结果", resolution: "applied", verdict: WritebackAppliedWithWarnings, cells: 3},
		{name: "宿主确认未生效", resolution: "not_applied", found: true, cells: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			tool := &reconcilingTool{
				BaseTool: NewBaseTool("update_ticket", "update", ticketArgsSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
					calls.Add(1)
					return undoResult, nil
				}),
				lookup: func(*interfaces.ToolInput) (*interfaces.ToolOutput, bool, error) {
					if !tc.found {
						return nil, false, nil
					}
					return undoResult, true, nil
				},
			}
			var got []DispatchResult
			reg := NewRegistry()
			require.NoError(t, reg.Register(tool))
			d, err := NewDispatcher(reg, DispatchConfig{
				Writeback: map[string]WritebackSpec{"update_ticket": ticketSpec()},
				OnResult:  func(_ context.Context, r DispatchResult) error { got = append(got, r); return nil },
			})
			require.NoError(t, err)
			ctx := journalForTest(t, &failSecondSave{Store: mustFileStore(t)})
			req := ToolRequest{Name: "update_ticket", Input: &interfaces.ToolInput{CallID: "c1", Args: ticketArgs(nil)}}
			_, err = d.Invoke(state.WithMechanicalState(ctx, seededState(t)), req)
			require.ErrorContains(t, err, "crash")

			if tc.resolution != "" {
				ctx = WithReconciliation(ctx, Reconciliation{Resolution: tc.resolution, Operations: []durable.OperationRef{{ParentKey: "parent", ID: "tool/c1"}}})
			}
			ms := seededState(t)
			_, err = d.Invoke(state.WithMechanicalState(ctx, ms), req)
			require.NoError(t, err)
			require.Equal(t, int32(1), calls.Load(), "核对路径不再执行工具")
			last := got[len(got)-1]
			cells := ms.Snapshot()
			require.Len(t, cells, tc.cells)
			if tc.verdict == "" {
				require.Nil(t, last.Writeback)
				return
			}
			require.Equal(t, tc.verdict, last.Writeback.Verdict)
			target, ok := ms.GetCell(ticketRef("t-1"))
			require.True(t, ok)
			require.Equal(t, last.Writeback.Receipt.Target, ticketRef("t-1"))
			_, ok = ms.GetCell(state.CellRef{Scope: state.WritebackScope, Key: strings.TrimPrefix(target.Provenance.ReceiptRef, state.WritebackScope+"/")})
			require.True(t, ok, "目标单元的 ReceiptRef 指向真实回执")
		})
	}
}

// 崩溃后同一 CallID 回放：工具不再执行，返回原判定且不再发事件，新的机械状态从日志重建回执与目标单元。
func TestWritebackGateReplay(t *testing.T) {
	for _, tc := range []struct {
		name    string
		args    map[string]any
		verdict WritebackVerdict
		calls   int32
		cells   int
	}{
		{name: "放行", args: ticketArgs(nil), verdict: WritebackApplied, calls: 1, cells: 3},
		{name: "阻断", args: ticketArgs(func(a map[string]any) { a["tenant"] = "other" }), verdict: WritebackBlocked, cells: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTicketFixture(t, nil)
			sink := &eventSink{}
			base, err := interfaces.BindAuthority(observe.WithObserver(journalCtx(t), sink), interfaces.Principal{Subject: "agent"},
				interfaces.AuthorityScope{ResourceScopes: map[string]string{"tenant": "acme"}})
			require.NoError(t, err)
			var snapshots [][]state.StateCell
			for range 2 {
				ms := state.NewMechanicalState()
				require.NoError(t, ms.SetCell(plainCell(ticketRef("t-0"), "t-0", 1, false)))
				_, res := f.call(t, state.WithMechanicalState(base, ms), "c1", tc.args)
				require.Equal(t, tc.verdict, res.Writeback.Verdict)
				snapshots = append(snapshots, ms.Snapshot())
			}
			require.Equal(t, tc.calls, f.calls.Load())
			require.Len(t, snapshots[0], tc.cells)
			require.Equal(t, snapshots[0], snapshots[1])
			require.False(t, f.results[0].Replayed)
			require.True(t, f.results[1].Replayed)
			require.Equal(t, f.results[0].Writeback, f.results[1].Writeback)
			var verdicts []string
			for _, e := range sink.events {
				if strings.HasPrefix(e.Type, "writeback_") {
					verdicts = append(verdicts, e.Type)
				}
			}
			require.Equal(t, []string{"writeback_" + string(tc.verdict)}, verdicts)
		})
	}
}

// 同一幂等键的并发调用串行：只有一次执行，其余在锁内看到回执判为 NOOP。
func TestWritebackGateConcurrentSameKey(t *testing.T) {
	f := newTicketFixture(t, nil)
	f.delay = 20 * time.Millisecond
	ms := state.NewMechanicalState()
	require.NoError(t, ms.SetCell(plainCell(ticketRef("t-0"), "t-0", 1, false)))
	ctx := state.WithMechanicalState(context.Background(), ms)
	const n = 8
	var wg sync.WaitGroup
	errs := make([]error, n)
	for i := range n {
		wg.Go(func() {
			_, errs[i] = f.d.Invoke(ctx, ToolRequest{Name: "update_ticket", Input: &interfaces.ToolInput{CallID: fmt.Sprintf("c%d", i), Args: ticketArgs(nil)}})
		})
	}
	wg.Wait()
	for _, err := range errs {
		require.NoError(t, err)
	}
	require.Equal(t, int32(1), f.calls.Load())
	verdicts := map[WritebackVerdict]int{}
	for _, r := range f.results {
		verdicts[r.Writeback.Verdict]++
	}
	require.Equal(t, map[WritebackVerdict]int{WritebackApplied: 1, WritebackNoop: n - 1}, verdicts)
}

func TestWritebackGateNeedsCallIDAndState(t *testing.T) {
	ms := state.NewMechanicalState()
	require.NoError(t, ms.SetCell(plainCell(ticketRef("t-0"), "t-0", 1, false)))
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		callID string
	}{
		{name: "缺少 CallID", ctx: state.WithMechanicalState(context.Background(), ms)},
		{name: "缺少机械状态", ctx: context.Background(), callID: "c1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newTicketFixture(t, nil)
			_, err := f.d.Invoke(tc.ctx, ToolRequest{Name: "update_ticket", Input: &interfaces.ToolInput{CallID: tc.callID, Args: ticketArgs(nil)}})
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "%v", err)
			require.Equal(t, int32(0), f.calls.Load())
		})
	}
}

func TestWritebackConfigValidation(t *testing.T) {
	with := func(change func(*WritebackSpec)) func(*DispatchConfig) {
		return func(cfg *DispatchConfig) {
			spec := ticketSpec()
			change(&spec)
			cfg.Writeback["update_ticket"] = spec
		}
	}
	for _, tc := range []struct {
		name   string
		mutate func(*DispatchConfig)
	}{
		{name: "未注册的工具", mutate: func(cfg *DispatchConfig) { cfg.Writeback["missing"] = ticketSpec() }},
		{name: "只读工具", mutate: func(cfg *DispatchConfig) {
			cfg.MetadataOverrides = map[string]MetadataOverride{"update_ticket": {Danger: interfaces.DangerLow, ReadOnly: true}}
		}},
		{name: "缺少 TargetScope", mutate: with(func(s *WritebackSpec) { s.TargetScope = " " })},
		{name: "目标为回执作用域", mutate: with(func(s *WritebackSpec) { s.TargetScope = state.WritebackScope })},
		{name: "路径含空段", mutate: with(func(s *WritebackSpec) { s.PayloadPath = "patch..status" })},
		{name: "缺少 UndoPath", mutate: with(func(s *WritebackSpec) { s.UndoPath = "" })},
		{name: "缺少 PayloadSchema", mutate: with(func(s *WritebackSpec) { s.PayloadSchema = "" })},
		{name: "PayloadSchema 无法解析", mutate: with(func(s *WritebackSpec) { s.PayloadSchema = "{" })},
		{name: "PayloadSchema 无效", mutate: with(func(s *WritebackSpec) { s.PayloadSchema = `{"$ref":"#/missing"}` })},
		{name: "缺少幂等键", mutate: with(func(s *WritebackSpec) { s.IdempotencyKey = nil })},
		{name: "幂等键路径无效", mutate: with(func(s *WritebackSpec) { s.IdempotencyKey = []string{"ticket_id", ""} })},
		{name: "作用域只给 ScopeKey", mutate: with(func(s *WritebackSpec) { s.ScopePath = "" })},
		{name: "引用缺少 Scope", mutate: with(func(s *WritebackSpec) { s.References = []WritebackReference{{Path: "related"}} })},
		{name: "已验收路径不是输入绑定字段", mutate: with(func(s *WritebackSpec) { s.AcceptedPaths = []string{"plan"} })},
		{name: "输出绑定写目标作用域", mutate: func(cfg *DispatchConfig) {
			cfg.Bindings = map[string]ToolBinding{"update_ticket": {Outputs: []OutputBinding{{Path: "ok", Cell: ticketRef("flag")}}}}
		}},
		{name: "输出绑定写回执作用域", mutate: func(cfg *DispatchConfig) {
			cfg.Bindings = map[string]ToolBinding{"update_ticket": {Outputs: []OutputBinding{{Path: "ok", Cell: state.CellRef{Scope: state.WritebackScope, Key: "x"}}}}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistry()
			require.NoError(t, reg.Register(NewBaseTool("update_ticket", "update", ticketArgsSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				return &interfaces.ToolOutput{Success: true}, nil
			})))
			cfg := DispatchConfig{Writeback: map[string]WritebackSpec{"update_ticket": ticketSpec()}}
			tc.mutate(&cfg)
			_, err := NewDispatcher(reg, cfg)
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "%v", err)
		})
	}
}

func TestKeyedLockCancel(t *testing.T) {
	var l keyedLock
	release, err := l.lock(context.Background(), []string{"b", "a", "a"})
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	_, err = l.lock(ctx, []string{"c", "a"})
	require.ErrorIs(t, err, context.DeadlineExceeded)
	// 取消的等待者释放已拿到的 c，不残留。
	again, err := l.lock(context.Background(), []string{"c"})
	require.NoError(t, err)
	again()
	release()
	release()
	final, err := l.lock(context.Background(), []string{"a", "b"})
	require.NoError(t, err)
	final()
}
