package tools

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/interfaces"
)

type hookEvents struct {
	mu     sync.Mutex
	events []observe.Event
}

func (h *hookEvents) Observe(_ context.Context, e observe.Event) {
	h.mu.Lock()
	defer h.mu.Unlock()
	h.events = append(h.events, e)
}

// of 返回给定类型事件的“路径末段:裁决”列表。
func (h *hookEvents) of(typ string) []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	var out []string
	for _, e := range h.events {
		if e.Type == typ {
			out = append(out, e.Path+":"+e.ErrorKind)
		}
	}
	return out
}

func failingPre(err error) PreHook {
	return func(context.Context, *Call) (PreDecision, error) { return PreDecision{}, err }
}

func TestPipelineHookModesAndFailurePolicies(t *testing.T) {
	boom := errors.New("policy backend down")
	tests := []struct {
		name      string
		rule      PreRule
		wantRun   bool
		wantAsk   bool
		wantErr   error
		rejected  string
		eventType string
		event     string
	}{
		{
			name:      "monitor 下拒绝只记录不拦截",
			rule:      PreRule{Spec: HookSpec{Name: "deny-rm", Mode: HookMonitor}, Hook: decide(PreDeny, "no rm")},
			wantRun:   true,
			eventType: "hook_monitor",
			event:     "run/deny-rm:deny",
		},
		{
			name:      "monitor 下终止也只记录",
			rule:      PreRule{Spec: HookSpec{Name: "halt", Mode: HookMonitor}, Hook: decide(PreStop, "halt")},
			wantRun:   true,
			eventType: "hook_monitor",
			event:     "run/halt:stop",
		},
		{
			name: "monitor 下替代也只记录",
			rule: PreRule{Spec: HookSpec{Name: "swap", Mode: HookMonitor}, Hook: func(context.Context, *Call) (PreDecision, error) {
				return PreDecision{Kind: PreSubstitute, Substitute: &Substitution{Tool: "safe_run", Args: map[string]any{"cmd": "ls"}}}, nil
			}},
			wantRun:   true,
			eventType: "hook_monitor",
			event:     "run/swap:substitute",
		},
		{
			name:      "soft 下拒绝转为审批",
			rule:      PreRule{Spec: HookSpec{Name: "deny-rm", Mode: HookSoft}, Hook: decide(PreDeny, "no rm")},
			wantRun:   true,
			wantAsk:   true,
			eventType: "hook_soft",
			event:     "run/deny-rm:deny",
		},
		{
			name:    "soft 下终止仍然生效",
			rule:    PreRule{Spec: HookSpec{Name: "halt", Mode: HookSoft}, Hook: decide(PreStop, "halt")},
			wantErr: &StopError{},
		},
		{
			name:     "enforce 下拒绝生效",
			rule:     PreRule{Spec: HookSpec{Name: "deny-rm"}, Hook: decide(PreDeny, "no rm")},
			rejected: "no rm",
		},
		{
			name:    "未声明失败策略时错误中止运行",
			rule:    PreRule{Spec: HookSpec{Name: "flaky"}, Hook: failingPre(boom)},
			wantErr: boom,
		},
		{
			name:      "FailOpen 忽略失败的钩子",
			rule:      PreRule{Spec: HookSpec{Name: "flaky", FailurePolicy: FailOpen}, Hook: failingPre(boom)},
			wantRun:   true,
			eventType: "hook_fail_open",
			event:     "run/flaky:execution",
		},
		{
			name:      "FailClosed 拒绝调用",
			rule:      PreRule{Spec: HookSpec{Name: "flaky", FailurePolicy: FailClosed}, Hook: failingPre(boom)},
			rejected:  "policy hook flaky failed",
			eventType: "hook_fail_closed",
			event:     "run/flaky:execution",
		},
		{
			name:      "Escalate 交给审批",
			rule:      PreRule{Spec: HookSpec{Name: "flaky", FailurePolicy: FailEscalate}, Hook: failingPre(boom)},
			wantRun:   true,
			wantAsk:   true,
			eventType: "hook_escalate",
			event:     "run/flaky:execution",
		},
		{
			name:    "上下文取消不被 FailOpen 吞掉",
			rule:    PreRule{Spec: HookSpec{Name: "flaky", FailurePolicy: FailOpen}, Hook: failingPre(context.Canceled)},
			wantErr: context.Canceled,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var asks []ApprovalRequest
			p := &Pipeline{Pre: []PreRule{tt.rule}, Approver: ApproverFunc(func(_ context.Context, req ApprovalRequest) (ApprovalResult, error) {
				asks = append(asks, req)
				return ApprovalResult{Outcome: ApprovalAllowedSession}, nil
			})}
			f := newPipelineFixture(t, p, DispatchConfig{})
			sink := &hookEvents{}
			out, err := f.call(observe.WithObserver(WithSessionID(context.Background(), "s"), sink), "rm -rf")
			switch e := tt.wantErr.(type) {
			case nil:
			case *StopError:
				require.ErrorAs(t, err, &e)
				return
			default:
				require.ErrorIs(t, err, e)
				return
			}
			if tt.rejected != "" {
				requireRejected(t, out, err, tt.rejected)
			} else {
				require.NoError(t, err)
				require.Equal(t, "ran rm -rf", out.Result)
			}
			require.Equal(t, tt.wantRun, f.calls.Load() == 1)
			require.Equal(t, tt.wantAsk, len(asks) == 1)
			for _, a := range asks {
				require.Nil(t, a.Grant, "降级产生的审批不提供会话授权")
			}
			if tt.eventType != "" {
				require.Equal(t, []string{tt.event}, sink.of(tt.eventType))
			}
		})
	}
}

func TestPipelinePostFailOpenKeepsResult(t *testing.T) {
	boom := errors.New("redactor down")
	p := &Pipeline{Post: []PostRule{
		{Spec: HookSpec{Name: "redact", FailurePolicy: FailOpen}, Hook: func(context.Context, *Call, *interfaces.ToolOutput) (PostDecision, error) {
			return PostDecision{}, boom
		}},
	}}
	f := newPipelineFixture(t, p, DispatchConfig{})
	sink := &hookEvents{}
	out, err := f.call(observe.WithObserver(context.Background(), sink), "ls")
	require.NoError(t, err)
	require.Equal(t, "ran ls", out.Result)
	require.Equal(t, []string{"run/redact:execution"}, sink.of("hook_fail_open"))
}

// 钩子执行期间 ctx 已结束时，即使钩子返回的不是取消类错误，失败策略也不会把它降级放行。
func TestPipelineFailurePolicyStopsWhenContextDone(t *testing.T) {
	boom := errors.New("policy backend down")
	tests := []struct {
		name    string
		policy  FailurePolicy
		post    bool
		wantRun bool
	}{
		{"FailOpen 前置钩子", FailOpen, false, false},
		{"FailClosed 前置钩子", FailClosed, false, false},
		{"FailOpen 后置钩子", FailOpen, true, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			spec := HookSpec{Name: "flaky", FailurePolicy: tt.policy}
			p := &Pipeline{}
			if tt.post {
				p.Post = []PostRule{{Spec: spec, Hook: func(context.Context, *Call, *interfaces.ToolOutput) (PostDecision, error) {
					cancel()
					return PostDecision{}, boom
				}}}
			} else {
				p.Pre = []PreRule{{Spec: spec, Hook: func(context.Context, *Call) (PreDecision, error) {
					cancel()
					return PreDecision{}, boom
				}}}
			}
			f := newPipelineFixture(t, p, DispatchConfig{})
			sink := &hookEvents{}
			_, err := f.call(observe.WithObserver(ctx, sink), "ls")
			require.ErrorIs(t, err, boom)
			require.Equal(t, tt.wantRun, f.calls.Load() == 1)
			require.Empty(t, sink.of("hook_fail_open"))
			require.Empty(t, sink.of("hook_fail_closed"))
		})
	}
}

func TestPipelineRulesRunInPriorityOrder(t *testing.T) {
	var order []string
	record := func(name string) PreHook {
		return func(context.Context, *Call) (PreDecision, error) {
			order = append(order, name)
			return PreDecision{}, nil
		}
	}
	p := &Pipeline{Pre: []PreRule{
		{Spec: HookSpec{Name: "late", Priority: 10}, Hook: record("late")},
		{Spec: HookSpec{Name: "first"}, Hook: record("first")},
		{Spec: HookSpec{Name: "second"}, Hook: record("second")},
		{Spec: HookSpec{Name: "early", Priority: -5}, Hook: record("early")},
	}}
	f := newPipelineFixture(t, p, DispatchConfig{})
	_, err := f.call(context.Background(), "ls")
	require.NoError(t, err)
	require.Equal(t, []string{"early", "first", "second", "late"}, order)
	require.Equal(t, []string{"early", "first", "second", "late"}, specNames(f.d.HookSpecs()))
}

func specNames(specs []HookSpec) []string {
	names := make([]string, len(specs))
	for i, s := range specs {
		names[i] = s.Name
	}
	return names
}

func TestNewDispatcherRejectsInvalidHookSpecs(t *testing.T) {
	allow := decide(PreAllow, "")
	keep := func(context.Context, *Call, *interfaces.ToolOutput) (PostDecision, error) { return PostDecision{}, nil }
	tests := []struct {
		name    string
		p       *Pipeline
		wantErr string
	}{
		{"名字为空", &Pipeline{Pre: []PreRule{{Hook: allow}}}, "must be non-empty"},
		{"调用前后重名", &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "a"}, Hook: allow}}, Post: []PostRule{{Spec: HookSpec{Name: "a"}, Hook: keep}}}, "more than once"},
		{"PostTool 声明 FailClosed", &Pipeline{Post: []PostRule{{Spec: HookSpec{Name: "p", FailurePolicy: FailClosed}, Hook: keep}}}, "fail_closed"},
		{"PostTool 声明 soft", &Pipeline{Post: []PostRule{{Spec: HookSpec{Name: "p", Mode: HookSoft}, Hook: keep}}}, `mode "soft"`},
		{"阶段与注册点不符", &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "a", Stage: StagePostTool}, Hook: allow}}}, "registered at"},
		{"钩子为空", &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "a"}}}}, "is nil"},
		{"同阶段写同一处", &Pipeline{Post: []PostRule{
			{Spec: HookSpec{Name: "a", Writes: []string{"result"}}, Hook: keep},
			{Spec: HookSpec{Name: "b", Writes: []string{"result"}}, Hook: keep},
		}}, `both write "result"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := NewDispatcher(NewRegistry(), DispatchConfig{Pipeline: tt.p})
			require.ErrorContains(t, err, tt.wantErr)
			_, err = NewDispatcher(NewRegistry(), DispatchConfig{Pipeline: tt.p})
			require.ErrorContains(t, err, tt.wantErr, "共享的 Pipeline 再次创建 Dispatcher 时报同一错误")
		})
	}
}
