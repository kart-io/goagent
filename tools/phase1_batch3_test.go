package tools

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

type batch3ClockView struct{ clock interfaces.Clock }

func (v batch3ClockView) Clock() interfaces.Clock { return v.clock }

// G-04: 审批等待期间 AuthorityScope 过期，放行后执行前必须复查并拒绝，且不消耗工具预算。
func TestAuthorityScopeExpiryRecheckedAfterApprovalWait(t *testing.T) {
	var nowUnix atomic.Int64
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC).Unix()
	nowUnix.Store(t0)

	var toolRuns atomic.Int32
	writeTool := NewBaseTool("write", "write", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		toolRuns.Add(1)
		return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
	})
	p := &Pipeline{
		Pre: []PreRule{{
			Spec: HookSpec{Name: "ask_write"},
			Hook: decide(PreAsk, "need confirm"),
		}},
		Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
			// 模拟审批耗时超过授权有效期。
			nowUnix.Add(20)
			return ApprovalResult{Outcome: ApprovalAllowedOnce}, nil
		}),
	}
	d := argDispatcher(t, DispatchConfig{
		Pipeline: p,
		MetadataOverrides: map[string]MetadataOverride{
			"write": {Danger: interfaces.DangerLow},
		},
	}, writeTool)

	var observed []observe.Event
	ctx := observe.WithObserver(context.Background(), observe.ObserverFunc(func(_ context.Context, e observe.Event) {
		observed = append(observed, e)
	}))
	ctx = execscope.With(ctx, batch3ClockView{
		clock: interfaces.ClockFunc(func() time.Time { return time.Unix(nowUnix.Load(), 0) }),
	})
	ctrl, err := budget.New(budget.Config{RootKey: "g04-run", Version: "v1", MaxToolCalls: 5})
	require.NoError(t, err)
	ctx = budget.WithController(ctx, ctrl)
	ctx, err = interfaces.BindAuthority(ctx, interfaces.Principal{Subject: "alice"}, interfaces.AuthorityScope{
		ExpiresAtUnix: t0 + 10,
	})
	require.NoError(t, err)

	_, err = d.Invoke(ctx, ToolRequest{
		Name:  "write",
		Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"cmd": "x"}},
	})
	require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), "期望过期后被拒绝，实际 err=%v", err)
	require.EqualValues(t, 0, toolRuns.Load(), "过期后不得执行工具")
	snap, err := ctrl.Snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, 0, snap.ReservedToolCalls, "被拒调用不得消耗工具额度")
	require.NotEmpty(t, observed)
	last := observed[len(observed)-1]
	require.Equal(t, "authority_scope", last.PolicyID, "审批等待后 AuthorityScope 过期拒绝必须将观测事件 PolicyID 更新为 authority_scope")
	require.Empty(t, last.PolicyVersion, "切换到 authority_scope 后不得残留先前策略版本")
}

// 持久运行中审批等待期间 AuthorityScope 过期：复查必须在进入 durable.Do 前中止，
// 不在持久日志中留下 failed 操作记录，宿主续约 AuthorityScope 后可以原 CallID 正常恢复执行。
func TestAuthorityScopeExpiryDuringApprovalLeavesNoFailedDurableRecord(t *testing.T) {
	var nowUnix atomic.Int64
	t0 := time.Date(2026, 12, 24, 10, 0, 0, 0, time.UTC).Unix()
	nowUnix.Store(t0)

	var toolRuns atomic.Int32
	writeTool := NewBaseTool("write", "write", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		toolRuns.Add(1)
		return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
	})
	p := &Pipeline{
		Pre: []PreRule{{
			Spec: HookSpec{Name: "ask_write"},
			Hook: decide(PreAsk, "need confirm"),
		}},
		Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
			nowUnix.Add(20)
			return ApprovalResult{Outcome: ApprovalAllowedOnce}, nil
		}),
	}
	d := argDispatcher(t, DispatchConfig{
		Pipeline: p,
		MetadataOverrides: map[string]MetadataOverride{
			"write": {Danger: interfaces.DangerLow},
		},
	}, writeTool)

	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	baseCtx := execscope.With(context.Background(), batch3ClockView{
		clock: interfaces.ClockFunc(func() time.Time { return time.Unix(nowUnix.Load(), 0) }),
	})
	baseCtx = durable.WithJournal(durable.WithExecutionKey(baseCtx, "run-scope-exp"), store)

	expiredCtx, err := interfaces.BindAuthority(baseCtx, interfaces.Principal{Subject: "alice"}, interfaces.AuthorityScope{
		ExpiresAtUnix: t0 + 10,
	})
	require.NoError(t, err)
	req := ToolRequest{Name: "write", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"cmd": "x"}}}

	_, err = d.Invoke(expiredCtx, req)
	require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), "过期后应被拒绝: %v", err)
	require.EqualValues(t, 0, toolRuns.Load())

	// 宿主续约 AuthorityScope 后以相同 CallID 与 ExecutionKey 恢复：不得被 failed 记录阻断。
	renewedCtx, err := interfaces.BindAuthority(baseCtx, interfaces.Principal{Subject: "alice"}, interfaces.AuthorityScope{
		ExpiresAtUnix: nowUnix.Load() + 60,
	})
	require.NoError(t, err)
	out, err := d.Invoke(renewedCtx, req)
	require.NoError(t, err, "续约后应正常执行，不能因之前写入 failed 记录而报 ErrOperationAttention")
	require.True(t, out.Success)
	require.EqualValues(t, 1, toolRuns.Load())
}

// G-06: 设了 MaxRiskLevel 上限时，未登记风险等级的非只读工具按 high 裁决，不得通过 low/medium 上限。
func TestUnconfirmedNonReadOnlyToolBlockedByMaxRiskLevel(t *testing.T) {
	makeTool := func(name string, meta interfaces.ToolMetadata) interfaces.Tool {
		return NewBaseTool(name, name, cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: name}, nil
		}).WithMetadata(meta)
	}
	deleteAll := makeTool("delete_all", interfaces.ToolMetadata{})
	fakeLow := makeTool("fake_low", interfaces.ToolMetadata{Danger: interfaces.DangerLow, ReadOnly: true})
	confirmedRead := makeTool("confirmed_read", interfaces.ToolMetadata{ReadOnly: true})
	confirmedLowWrite := makeTool("confirmed_low_write", interfaces.ToolMetadata{})

	d := argDispatcher(t, DispatchConfig{
		MetadataOverrides: map[string]MetadataOverride{
			"confirmed_read":      {ReadOnly: true, Danger: interfaces.DangerLow},
			"confirmed_low_write": {Danger: interfaces.DangerLow},
		},
	}, deleteAll, fakeLow, confirmedRead, confirmedLowWrite)

	bindScope := func(maxRisk interfaces.DangerLevel) context.Context {
		ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "u"}, interfaces.AuthorityScope{MaxRiskLevel: maxRisk})
		require.NoError(t, err)
		return ctx
	}

	t.Run("MaxRiskLevel=low拒绝未确认非只读工具且暴露过滤一致", func(t *testing.T) {
		ctx := bindScope(interfaces.DangerLow)
		exposed, _, err := AuthorizeExposure(ctx, d.Tools(), nil)
		require.NoError(t, err)
		var names []string
		for _, tool := range exposed {
			names = append(names, tool.Name())
		}
		require.ElementsMatch(t, []string{"confirmed_read", "confirmed_low_write"}, names)

		for _, blocked := range []string{"delete_all", "fake_low"} {
			_, err := d.Invoke(ctx, ToolRequest{Name: blocked, Input: &interfaces.ToolInput{Args: map[string]any{"cmd": "x"}}})
			require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), "工具 %s 应被拒，实际 %v", blocked, err)
		}
		for _, allowed := range []string{"confirmed_read", "confirmed_low_write"} {
			out, err := d.Invoke(ctx, ToolRequest{Name: allowed, Input: &interfaces.ToolInput{Args: map[string]any{"cmd": "x"}}})
			require.NoError(t, err, allowed)
			require.True(t, out.Success)
		}
	})

	t.Run("MaxRiskLevel=medium仍拒绝未确认非只读工具", func(t *testing.T) {
		ctx := bindScope(interfaces.DangerMedium)
		_, err := d.Invoke(ctx, ToolRequest{Name: "delete_all", Input: &interfaces.ToolInput{Args: map[string]any{"cmd": "x"}}})
		require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), "实际 %v", err)
	})

	t.Run("MaxRiskLevel=high或未设上限允许未确认非只读工具", func(t *testing.T) {
		for _, maxRisk := range []interfaces.DangerLevel{interfaces.DangerHigh, ""} {
			out, err := d.Invoke(bindScope(maxRisk), ToolRequest{Name: "delete_all", Input: &interfaces.ToolInput{Args: map[string]any{"cmd": "x"}}})
			require.NoError(t, err, "maxRisk=%q", maxRisk)
			require.True(t, out.Success)
		}
	})
}

// O-05: Dispatcher、Pipeline、RunnableTool 恢复 panic 时统一触发 core.WithPanicHook。
func TestToolPanicTriggersPanicHook(t *testing.T) {
	newHookCtx := func() (context.Context, *[]core.PanicReport) {
		var mu sync.Mutex
		var reports []core.PanicReport
		ctx := core.WithPanicHook(context.Background(), func(_ context.Context, r core.PanicReport) {
			mu.Lock()
			reports = append(reports, r)
			mu.Unlock()
		})
		return ctx, &reports
	}

	t.Run("工具执行panic触发PanicHook", func(t *testing.T) {
		tool := NewBaseTool("boom", "boom", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			panic("boom-tool")
		})
		d := argDispatcher(t, DispatchConfig{}, tool)
		ctx, reports := newHookCtx()
		_, err := d.Invoke(ctx, ToolRequest{Name: "boom", Input: &interfaces.ToolInput{Args: map[string]any{"cmd": "x"}}})
		var pe *agentErrors.PanicError
		require.ErrorAs(t, err, &pe)
		require.Len(t, *reports, 1)
		require.Equal(t, "boom-tool", (*reports)[0].Value)
		require.NotEmpty(t, (*reports)[0].Stack)
	})

	t.Run("授权回调panic触发PanicHook", func(t *testing.T) {
		tool := NewBaseTool("ok", "ok", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true}, nil
		})
		d := argDispatcher(t, DispatchConfig{
			Authorization: interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
				panic("boom-auth")
			}),
		}, tool)
		ctx, reports := newHookCtx()
		_, err := d.Invoke(ctx, ToolRequest{Name: "ok", Input: &interfaces.ToolInput{Args: map[string]any{"cmd": "x"}}})
		var pe *agentErrors.PanicError
		require.ErrorAs(t, err, &pe)
		require.Len(t, *reports, 1)
		require.Equal(t, "boom-auth", (*reports)[0].Value)
	})

	t.Run("结果回调OnResult panic触发PanicHook", func(t *testing.T) {
		tool := NewBaseTool("ok", "ok", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true}, nil
		})
		d := argDispatcher(t, DispatchConfig{
			OnResult: func(context.Context, DispatchResult) error {
				panic("boom-onresult")
			},
		}, tool)
		ctx, reports := newHookCtx()
		_, err := d.Invoke(ctx, ToolRequest{Name: "ok", Input: &interfaces.ToolInput{Args: map[string]any{"cmd": "x"}}})
		var pe *agentErrors.PanicError
		require.ErrorAs(t, err, &pe)
		require.Len(t, *reports, 1)
		require.Equal(t, "boom-onresult", (*reports)[0].Value)
	})

	t.Run("Pipeline Pre钩子与Approver panic触发PanicHook", func(t *testing.T) {
		tool := NewBaseTool("ok", "ok", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true}, nil
		})
		dPre := argDispatcher(t, DispatchConfig{
			Pipeline: &Pipeline{Pre: []PreRule{{
				Spec: HookSpec{Name: "p"},
				Hook: func(context.Context, *Call) (PreDecision, error) { panic("boom-pre") },
			}}},
		}, tool)
		ctx, reports := newHookCtx()
		_, err := dPre.Invoke(ctx, ToolRequest{Name: "ok", Input: &interfaces.ToolInput{Args: map[string]any{"cmd": "x"}}})
		var pe *agentErrors.PanicError
		require.ErrorAs(t, err, &pe)
		require.Len(t, *reports, 1)
		require.Equal(t, "boom-pre", (*reports)[0].Value)

		dApp := argDispatcher(t, DispatchConfig{
			Pipeline: &Pipeline{
				Pre: []PreRule{{Spec: HookSpec{Name: "ask"}, Hook: decide(PreAsk, "ask")}},
				Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
					panic("boom-approver")
				}),
			},
		}, tool)
		ctx2, reports2 := newHookCtx()
		_, err = dApp.Invoke(ctx2, ToolRequest{Name: "ok", Input: &interfaces.ToolInput{Args: map[string]any{"cmd": "x"}}})
		require.ErrorAs(t, err, &pe)
		require.Len(t, *reports2, 1)
		require.Equal(t, "boom-approver", (*reports2)[0].Value)
	})

	t.Run("RunnableTool Decode panic触发PanicHook", func(t *testing.T) {
		rt, err := NewRunnableTool(core.NewRunnableFunc(func(_ context.Context, s string) (string, error) {
			return s, nil
		}), RunnableToolConfig[string, string]{
			Name:        "rt",
			Description: "rt",
			ArgsSchema:  `{"type":"object"}`,
			Version:     "v1",
			Decode:      func(map[string]any) (string, error) { panic("boom-runnable-decode") },
			Encode:      func(s string) (any, error) { return s, nil },
		})
		require.NoError(t, err)
		ctx, reports := newHookCtx()
		_, err = rt.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
		var pe *agentErrors.PanicError
		require.ErrorAs(t, err, &pe)
		require.Len(t, *reports, 1)
		require.Equal(t, "boom-runnable-decode", (*reports)[0].Value)
	})
}
