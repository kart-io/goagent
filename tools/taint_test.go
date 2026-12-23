package tools

import (
	"context"
	"maps"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// taintFixture 注册 fetch（输出不可信）、read（只读）与 run（写）三个工具。
type taintFixture struct {
	d       *Dispatcher
	fetches atomic.Int32
	runs    atomic.Int32
	reads   atomic.Int32
	// fetchOut 是 fetch 返回的结果，工具每次返回同一个对象，用来检查 Dispatcher 不改它。
	fetchOut *interfaces.ToolOutput
}

func newTaintFixture(t *testing.T, cfg DispatchConfig, fetchMeta interfaces.ToolMetadata) *taintFixture {
	t.Helper()
	f := &taintFixture{fetchOut: &interfaces.ToolOutput{Success: true, Result: "page", Labels: map[string]string{"source": "web"}}}
	fetch := NewBaseTool("fetch", "test", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		f.fetches.Add(1)
		return f.fetchOut, nil
	}).WithMetadata(fetchMeta)
	read := NewBaseTool("read", "test", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		f.reads.Add(1)
		return &interfaces.ToolOutput{Success: true, Result: "file"}, nil
	}).WithMetadata(interfaces.ToolMetadata{ReadOnly: true})
	run := NewBaseTool("run", "test", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		f.runs.Add(1)
		return &interfaces.ToolOutput{Success: true, Result: "ran"}, nil
	})
	cfg.ReturnArgumentErrors = true
	if cfg.MetadataOverrides == nil {
		cfg.MetadataOverrides = map[string]MetadataOverride{"read": {ReadOnly: true, Danger: interfaces.DangerLow}}
	}
	f.d = argDispatcher(t, cfg, fetch, read, run)
	return f
}

func (f *taintFixture) call(ctx context.Context, tool string) (*interfaces.ToolOutput, error) {
	return modelCall(ctx, f.d, tool, &interfaces.ToolInput{Args: map[string]any{"cmd": "x"}})
}

func taintedCtx(labels ...string) (context.Context, *state.UnifiedState) {
	u := state.NewUnifiedState(state.GoalAnchor{})
	u.AddTaint(labels...)
	return state.WithUnifiedState(context.Background(), u), u
}

// 读过不可信来源后，非只读工具要先审批；只读工具与无污点的运行不受影响。授权放行不能取消污点审批，拒绝仍然中止。
func TestTaintAsksBeforeNonReadOnlyTool(t *testing.T) {
	var asked atomic.Int32
	var seen ApprovalRequest
	var authReq interfaces.AuthRequest
	recordAuth := func(d interfaces.AuthDecision) interfaces.AuthorizationProvider {
		return interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
			authReq = req
			return interfaces.AuthResult{Decision: d, Reason: "策略"}, nil
		})
	}
	tests := []struct {
		name      string
		taint     []string
		tool      string
		pipeline  *Pipeline
		auth      interfaces.AuthorizationProvider
		ran       bool
		asked     int32
		rejected  string
		denied    bool
		authTaint []string
	}{
		{name: "无污点不审批", tool: "run", pipeline: approverAnswer(ApprovalRejected, &asked, &seen), ran: true},
		{name: "污点后写工具审批通过", taint: []string{"tool:fetch"}, tool: "run", pipeline: approverAnswer(ApprovalAllowedOnce, &asked, &seen), ran: true, asked: 1},
		{name: "污点后写工具审批拒绝", taint: []string{"tool:fetch"}, tool: "run", pipeline: approverAnswer(ApprovalRejected, &asked, &seen), rejected: "the user denied run", asked: 1},
		{name: "污点后只读工具不审批", taint: []string{"tool:fetch"}, tool: "read", pipeline: approverAnswer(ApprovalRejected, &asked, &seen), ran: true},
		{name: "污点后无审批人退回模型", taint: []string{"tool:fetch"}, tool: "run", rejected: "requires approval but no approver is available"},
		{name: "授权放行不取消污点审批", taint: []string{"tool:fetch"}, tool: "run", pipeline: approverAnswer(ApprovalAllowedOnce, &asked, &seen), auth: recordAuth(interfaces.AuthAllow), ran: true, asked: 1, authTaint: []string{"tool:fetch"}},
		{name: "授权拒绝仍中止", taint: []string{"tool:fetch"}, tool: "run", pipeline: approverAnswer(ApprovalAllowedOnce, &asked, &seen), auth: recordAuth(interfaces.AuthDeny), denied: true, authTaint: []string{"tool:fetch"}},
		{name: "无污点时授权请求不带污点", tool: "run", auth: recordAuth(interfaces.AuthAllow), ran: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			asked.Store(0)
			seen, authReq = ApprovalRequest{}, interfaces.AuthRequest{}
			f := newTaintFixture(t, DispatchConfig{Pipeline: tt.pipeline, Authorization: tt.auth}, interfaces.ToolMetadata{UntrustedOutput: true})
			ctx, _ := taintedCtx(tt.taint...)
			out, err := f.call(ctx, tt.tool)
			switch {
			case tt.denied:
				require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), err)
			case tt.rejected != "":
				requireRejected(t, out, err, tt.rejected)
			default:
				require.NoError(t, err)
				require.True(t, out.Success)
			}
			require.Equal(t, tt.ran, f.runs.Load()+f.reads.Load() == 1)
			require.Equal(t, tt.asked, asked.Load())
			if tt.asked > 0 {
				require.Contains(t, seen.Reason, "tool:fetch")
				require.Nil(t, seen.Grant, "污点审批不提供本会话允许")
			}
			if tt.auth != nil {
				require.Equal(t, tt.authTaint, authReq.TaintedBy)
			}
		})
	}
}

// 不可信来源：工具自报、宿主覆盖（整体替换，可清除自报）、未登记的远程工具、结果标签 trust=untrusted。
// 标签只能加污点，不能把不可信工具的结果标成可信；未绑定 UnifiedState 时不跟踪污点。
func TestTaintSources(t *testing.T) {
	tests := []struct {
		name      string
		meta      interfaces.ToolMetadata
		overrides map[string]MetadataOverride
		labels    map[string]string
		unbound   bool
		want      []string
	}{
		{name: "可信工具", labels: map[string]string{"source": "web"}},
		{name: "工具自报不可信", meta: interfaces.ToolMetadata{UntrustedOutput: true}, labels: map[string]string{"source": "web"}, want: []string{"source:web", "tool:fetch"}},
		{name: "自报不可信无来源", meta: interfaces.ToolMetadata{UntrustedOutput: true}, want: []string{"tool:fetch"}},
		{name: "覆盖清除自报", meta: interfaces.ToolMetadata{UntrustedOutput: true}, overrides: map[string]MetadataOverride{"fetch": {Danger: interfaces.DangerLow}}},
		{name: "覆盖标为不可信", overrides: map[string]MetadataOverride{"fetch": {Danger: interfaces.DangerLow, UntrustedOutput: true}}, want: []string{"tool:fetch"}},
		{name: "未登记远程工具", meta: interfaces.ToolMetadata{Remote: true}, want: []string{"tool:fetch"}},
		{name: "登记的远程工具", meta: interfaces.ToolMetadata{Remote: true}, overrides: map[string]MetadataOverride{"fetch": {Danger: interfaces.DangerLow}}},
		{name: "结果标签加污点", labels: map[string]string{"trust": "untrusted", "source": "mail"}, want: []string{"source:mail", "tool:fetch"}},
		{name: "结果标签不能标成可信", meta: interfaces.ToolMetadata{UntrustedOutput: true}, labels: map[string]string{"trust": "trusted"}, want: []string{"tool:fetch"}},
		{name: "工具不能冒名", labels: map[string]string{"trust": "untrusted", "tool": "other"}, want: []string{"tool:fetch"}},
		{name: "未绑定状态不跟踪", meta: interfaces.ToolMetadata{UntrustedOutput: true}, unbound: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := newTaintFixture(t, DispatchConfig{MetadataOverrides: tt.overrides}, tt.meta)
			f.fetchOut.Labels = tt.labels
			original := maps.Clone(tt.labels)
			ctx, u := taintedCtx()
			if tt.unbound {
				ctx = context.Background()
			}
			out, err := f.call(ctx, "fetch")
			require.NoError(t, err)
			require.Equal(t, tt.want, u.TaintedBy())
			require.Equal(t, original, f.fetchOut.Labels, "Dispatcher 不改工具返回的结果")
			if len(tt.want) > 0 || tt.unbound {
				require.Equal(t, "untrusted", out.Labels["trust"])
				require.Equal(t, "fetch", out.Labels["tool"])
			}
			// 有污点时写工具因没有审批人被退回；无污点（含未绑定状态）时照常执行。
			out, err = f.call(ctx, "run")
			require.NoError(t, err)
			require.Equal(t, len(tt.want) == 0, out.Success, "%+v", out)
		})
	}
}

// 污点之前的会话授权在污点之后不再放行：污点 Ask 没有 Grant，每次都要询问。
func TestTaintBypassesSessionGrant(t *testing.T) {
	var asked atomic.Int32
	p := approverAnswer(ApprovalAllowedSession, &asked, nil)
	p.Pre = []PreRule{{Spec: HookSpec{Name: "confirm"}, Hook: func(context.Context, *Call) (PreDecision, error) {
		return PreDecision{Kind: PreAsk, Grant: allGrant{}}, nil
	}}}
	f := newTaintFixture(t, DispatchConfig{Pipeline: p}, interfaces.ToolMetadata{UntrustedOutput: true})
	ctx, u := taintedCtx()
	ctx = WithSessionID(ctx, "s1")
	for range 2 {
		_, err := f.call(ctx, "run")
		require.NoError(t, err)
	}
	require.EqualValues(t, 1, asked.Load(), "无污点时会话授权生效")
	_, err := f.call(ctx, "fetch")
	require.NoError(t, err)
	require.Equal(t, []string{"source:web", "tool:fetch"}, u.TaintedBy())
	for range 2 {
		_, err = f.call(ctx, "run")
		require.NoError(t, err)
	}
	require.EqualValues(t, 3, asked.Load(), "污点后每次都询问")
	require.EqualValues(t, 4, f.runs.Load())
}

type allGrant struct{}

func (allGrant) Describe() string   { return "all" }
func (allGrant) Matches(*Call) bool { return true }

// 同一会话中参数相同的并发审批，污点前后的调用不共用一次答复。
func TestTaintSeparatesCoalescedApprovals(t *testing.T) {
	var asked atomic.Int32
	release := make(chan struct{})
	p := &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "confirm"}, Hook: decide(PreAsk, "")}}, Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
		asked.Add(1)
		<-release
		return ApprovalResult{Outcome: ApprovalAllowedOnce}, nil
	})}
	f := newTaintFixture(t, DispatchConfig{Pipeline: p, MaxConcurrency: 4}, interfaces.ToolMetadata{})
	clean, _ := taintedCtx()
	tainted, _ := taintedCtx("tool:fetch")
	var wg sync.WaitGroup
	for _, ctx := range []context.Context{clean, tainted} {
		wg.Go(func() {
			_, err := f.call(WithSessionID(ctx, "s1"), "run")
			require.NoError(t, err)
		})
	}
	require.Eventually(t, func() bool { return asked.Load() == 2 }, time.Second, 5*time.Millisecond)
	close(release)
	wg.Wait()
	require.EqualValues(t, 2, f.runs.Load())
}

// 持久调用的污点标签随结果写入日志：崩溃后状态丢失，回放已完成的调用即恢复污点，工具不再执行。
func TestTaintSurvivesJournalReplay(t *testing.T) {
	store := mustFileStore(t)
	f := newTaintFixture(t, DispatchConfig{}, interfaces.ToolMetadata{UntrustedOutput: true})
	req := ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"cmd": "x"}}}
	for range 2 {
		ctx, u := taintedCtx()
		ctx = durable.WithJournal(durable.WithExecutionKey(ctx, "run"), store)
		_, err := f.d.Invoke(ctx, req)
		require.NoError(t, err)
		require.Equal(t, []string{"source:web", "tool:fetch"}, u.TaintedBy())
	}
	require.EqualValues(t, 1, f.fetches.Load())
}

// 替代调用按目标工具检查污点：只读目标不审批，写目标要审批。
func TestTaintAppliesToSubstitute(t *testing.T) {
	var asked atomic.Int32
	for _, tc := range []struct {
		target string
		asked  int32
	}{{"read", 0}, {"run", 1}} {
		t.Run(tc.target, func(t *testing.T) {
			asked.Store(0)
			p := approverAnswer(ApprovalAllowedOnce, &asked, nil)
			p.Pre = []PreRule{{Spec: HookSpec{Name: "sub"}, Hook: func(_ context.Context, c *Call) (PreDecision, error) {
				if c.Tool == "fetch" {
					return PreDecision{Kind: PreSubstitute, Substitute: &Substitution{Tool: tc.target, Args: map[string]any{"cmd": "x"}}}, nil
				}
				return PreDecision{Kind: PreAllow}, nil
			}}}
			f := newTaintFixture(t, DispatchConfig{Pipeline: p}, interfaces.ToolMetadata{ReadOnly: true})
			ctx, _ := taintedCtx("tool:web")
			out, err := f.call(ctx, "fetch")
			require.NoError(t, err)
			require.True(t, out.Success)
			require.Equal(t, tc.asked, asked.Load())
		})
	}
}

// 崩溃后经 Reconcile 找回的不可信结果同样打标签，污点不因核对路径丢失。
func TestTaintSurvivesReconcile(t *testing.T) {
	store := mustFileStore(t)
	base := NewBaseTool("fetch", "test", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "page"}, nil
	}).WithMetadata(interfaces.ToolMetadata{UntrustedOutput: true})
	tool := &reconcilingTool{BaseTool: base, lookup: func(*interfaces.ToolInput) (*interfaces.ToolOutput, bool, error) {
		return &interfaces.ToolOutput{Success: true, Result: "page", Labels: map[string]string{"source": "web"}}, true, nil
	}}
	d := singleToolDispatcher(t, tool)
	req := ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}
	ctx := journalForTest(t, &failSecondSave{Store: store})
	_, err := d.Invoke(ctx, req)
	require.ErrorContains(t, err, "crash")

	u := state.NewUnifiedState(state.GoalAnchor{})
	out, err := d.Invoke(state.WithUnifiedState(ctx, u), req)
	require.NoError(t, err)
	require.Equal(t, "page", out.Result)
	require.Len(t, tool.keys, 1, "第二次调用经 Reconcile 找回结果")
	require.Equal(t, []string{"source:web", "tool:fetch"}, u.TaintedBy())
}

// Layer 1 暴露授权同样把当前运行的污点交给授权提供方。
func TestTaintReachesExposureAuthorization(t *testing.T) {
	var got []string
	provider := interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
		got = req.TaintedBy
		return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
	})
	f := newTaintFixture(t, DispatchConfig{Authorization: provider}, interfaces.ToolMetadata{})
	ctx, _ := taintedCtx("source:mail")
	_, _, err := AuthorizeExposure(ctx, f.d.Tools(), nil)
	require.NoError(t, err)
	require.Equal(t, []string{"source:mail"}, got)
}
