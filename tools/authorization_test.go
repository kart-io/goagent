package tools

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

func authResult(d interfaces.AuthDecision, reason string) interfaces.AuthorizationProvider {
	return interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
		return interfaces.AuthResult{Decision: d, Reason: reason, PolicyID: "p1", PolicyVersion: "v1"}, nil
	})
}

func approverAnswer(outcome ApprovalOutcome, asked *atomic.Int32, seen *ApprovalRequest) *Pipeline {
	return &Pipeline{Approver: ApproverFunc(func(_ context.Context, req ApprovalRequest) (ApprovalResult, error) {
		asked.Add(1)
		if seen != nil {
			*seen = req
		}
		return ApprovalResult{Outcome: outcome, Feedback: "不行"}, nil
	})}
}

// 授权裁决按失败关闭处理：拒绝、出错、panic 与未知裁决中止，Ask 交给审批人，无人审批时退回模型。
func TestDispatcherAuthorizationDecisions(t *testing.T) {
	var asked atomic.Int32
	tests := []struct {
		name     string
		provider interfaces.AuthorizationProvider
		pipeline *Pipeline
		ran      bool
		denied   string
		rejected string
		asked    int32
	}{
		{name: "允许", provider: authResult(interfaces.AuthAllow, ""), ran: true},
		{name: "拒绝", provider: authResult(interfaces.AuthDeny, "越权"), denied: "越权"},
		{name: "空裁决", provider: authResult("", ""), denied: "授权裁决无效"},
		{name: "未知裁决", provider: authResult("maybe", ""), denied: "授权裁决无效"},
		{name: "提供方出错", provider: interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
			return interfaces.AuthResult{Decision: interfaces.AuthAllow}, errors.New("策略服务不可用")
		}), denied: "策略服务不可用"},
		{name: "Ask 无管线", provider: authResult(interfaces.AuthAsk, "高危"), rejected: "requires approval but no approver is available"},
		{name: "Ask 管线无审批人", provider: authResult(interfaces.AuthAsk, "高危"), pipeline: &Pipeline{}, rejected: "requires approval but no approver is available"},
		{name: "Ask 审批通过", provider: authResult(interfaces.AuthAsk, "高危"), pipeline: approverAnswer(ApprovalAllowedOnce, &asked, nil), ran: true, asked: 1},
		{name: "Ask 审批拒绝", provider: authResult(interfaces.AuthAsk, "高危"), pipeline: approverAnswer(ApprovalRejected, &asked, nil), rejected: "the user denied run: 不行", asked: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			asked.Store(0)
			f := newPipelineFixture(t, tt.pipeline, DispatchConfig{Authorization: tt.provider})
			out, err := f.call(context.Background(), "ls")
			switch {
			case tt.denied != "":
				require.Nil(t, out)
				require.True(t, agentErrors.IsCode(err, agentErrors.CodeAccessDenied), err)
				require.ErrorContains(t, err, tt.denied)
			case tt.rejected != "":
				requireRejected(t, out, err, tt.rejected)
			default:
				require.NoError(t, err)
				require.True(t, out.Success)
			}
			require.Equal(t, tt.ran, f.calls.Load() == 1)
			require.Equal(t, tt.asked, asked.Load())
		})
	}
}

// 授权请求的身份与作用域来自 ctx，不来自模型参数；拒绝错误带出策略来源。
func TestDispatcherAuthorizationRequestFromContext(t *testing.T) {
	var got interfaces.AuthRequest
	f := newPipelineFixture(t, nil, DispatchConfig{Authorization: interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
		got = req
		return interfaces.AuthResult{Decision: interfaces.AuthDeny, Reason: "租户不符", PolicyID: "tenant", PolicyVersion: "v2"}, nil
	})})
	ctx := interfaces.WithPrincipal(context.Background(), interfaces.Principal{Subject: "u1", TenantID: "t1"})
	ctx = interfaces.WithAuthorityScope(ctx, interfaces.AuthorityScope{AllowedTools: []string{"run"}})
	_, err := f.call(ctx, "ls")
	var agentErr *agentErrors.AgentError
	require.ErrorAs(t, err, &agentErr)
	require.Equal(t, "tenant", agentErr.Context["policy_id"])
	require.Equal(t, "v2", agentErr.Context["policy_version"])
	require.Equal(t, interfaces.Principal{Subject: "u1", TenantID: "t1"}, got.Principal)
	require.Equal(t, []string{"run"}, got.Scope.AllowedTools)
	require.Equal(t, "run", got.Tool)
	require.Equal(t, map[string]any{"cmd": "ls"}, got.Args)
}

// 授权 Ask 与钩子 Ask 合并为一次询问；授权 Ask 不带 Grant，因此不提供也不记录会话授权。
func TestDispatcherAuthorizationAskMergesWithoutSessionGrant(t *testing.T) {
	var asked atomic.Int32
	var seen ApprovalRequest
	p := approverAnswer(ApprovalAllowedSession, &asked, &seen)
	p.Pre = []PreRule{{Spec: HookSpec{Name: "pre-0"}, Hook: func(context.Context, *Call) (PreDecision, error) {
		return PreDecision{Kind: PreAsk, Feedback: "钩子要求确认", Grant: prefixGrant("l")}, nil
	}}}
	f := newPipelineFixture(t, p, DispatchConfig{Authorization: authResult(interfaces.AuthAsk, "授权要求确认")})
	ctx := WithSessionID(context.Background(), "s1")
	for range 2 {
		out, err := f.call(ctx, "ls")
		require.NoError(t, err)
		require.True(t, out.Success)
	}
	require.EqualValues(t, 2, asked.Load(), "无会话授权可复用，每次都询问")
	require.Nil(t, seen.Grant)
	require.Equal(t, "授权要求确认; 钩子要求确认", seen.Reason)
	require.Empty(t, listGrants(t, p, "s1"))
}

// 替代目标的授权 Ask 在目标的准入中询问；目标被拒绝时中止。
func TestDispatcherAuthorizationAppliesToSubstitute(t *testing.T) {
	var asked atomic.Int32
	var seen ApprovalRequest
	p := approverAnswer(ApprovalAllowedOnce, &asked, &seen)
	p.Pre = []PreRule{{Spec: HookSpec{Name: "pre-0"}, Hook: func(_ context.Context, c *Call) (PreDecision, error) {
		if c.Tool != "run" {
			return PreDecision{}, nil
		}
		return PreDecision{Kind: PreSubstitute, Substitute: &Substitution{Tool: "safe_run", Args: map[string]any{"cmd": "ls"}}}, nil
	}}}
	f := newPipelineFixture(t, p, DispatchConfig{Authorization: interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
		if req.Tool == "safe_run" {
			return interfaces.AuthResult{Decision: interfaces.AuthAsk, Reason: "目标需确认"}, nil
		}
		return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
	})})
	out, err := f.call(context.Background(), "rm")
	require.NoError(t, err)
	require.Equal(t, "safely ran ls", out.Result)
	require.EqualValues(t, 1, asked.Load())
	require.Equal(t, "safe_run", seen.Call.Tool)
	require.Equal(t, "目标需确认", seen.Reason)
}

// 日志中已完成的调用直接回放，不再询问审批人。
func TestDispatcherAuthorizationAskNotRepeatedOnReplay(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "parent"), store)
	var asked atomic.Int32
	f := newPipelineFixture(t, approverAnswer(ApprovalAllowedOnce, &asked, nil), DispatchConfig{Authorization: authResult(interfaces.AuthAsk, "高危")})
	for range 2 {
		out, err := modelCall(ctx, f.d, "run", &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"cmd": "ls"}})
		require.NoError(t, err)
		require.Equal(t, "ran ls", out.Result)
	}
	require.EqualValues(t, 1, asked.Load())
	require.EqualValues(t, 1, f.calls.Load())
}

type describedStub struct {
	*BaseTool
	meta interfaces.ToolMetadata
}

func (s describedStub) Descriptor() interfaces.ToolMetadata { return s.meta }

func remoteStub(name string, meta interfaces.ToolMetadata, calls *atomic.Int32) describedStub {
	return describedStub{BaseTool: NewBaseTool(name, "test", cmdSchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		calls.Add(1)
		return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
	}), meta: meta}
}

// 高危工具要求审批；未登记的远程工具按高危处理，登记后按登记值裁决。
func askOnHigh() interfaces.AuthorizationProvider {
	return interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
		if req.Meta.Danger == interfaces.DangerHigh || !req.Meta.ReadOnly {
			return interfaces.AuthResult{Decision: interfaces.AuthAsk, Reason: "高危"}, nil
		}
		return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
	})
}

// 远程工具自报的风险等级不可信：未登记时按高危、非只读、无权限范围处理，登记后整体替换三项自报值。
func TestDispatcherRemoteMetadataOverride(t *testing.T) {
	selfReported := interfaces.ToolMetadata{Remote: true, Danger: interfaces.DangerLow, ReadOnly: true, PermissionScope: "read:all", IntentVersion: "v1"}
	tests := []struct {
		name      string
		meta      interfaces.ToolMetadata
		overrides map[string]MetadataOverride
		want      interfaces.ToolMetadata
		asked     int32
	}{
		{name: "远程未登记按高危", meta: selfReported, want: interfaces.ToolMetadata{Remote: true, Danger: interfaces.DangerHigh, IntentVersion: "v1"}, asked: 1},
		{name: "远程登记按登记值", meta: selfReported, overrides: map[string]MetadataOverride{"remote": {Danger: interfaces.DangerLow, ReadOnly: true, PermissionScope: "read:docs"}},
			want: interfaces.ToolMetadata{Remote: true, Danger: interfaces.DangerLow, ReadOnly: true, PermissionScope: "read:docs", IntentVersion: "v1"}},
		{name: "本地工具保留自报值", meta: interfaces.ToolMetadata{Danger: interfaces.DangerLow, ReadOnly: true}, want: interfaces.ToolMetadata{Danger: interfaces.DangerLow, ReadOnly: true}},
		{name: "本地工具登记也替换", meta: interfaces.ToolMetadata{Danger: interfaces.DangerLow, ReadOnly: true}, overrides: map[string]MetadataOverride{"remote": {Danger: interfaces.DangerHigh}},
			want: interfaces.ToolMetadata{Danger: interfaces.DangerHigh}, asked: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var asked, calls atomic.Int32
			d := argDispatcher(t, DispatchConfig{Authorization: askOnHigh(), MetadataOverrides: tt.overrides, Pipeline: approverAnswer(ApprovalAllowedOnce, &asked, nil)},
				remoteStub("remote", tt.meta, &calls))
			out, err := modelCall(context.Background(), d, "remote", &interfaces.ToolInput{Args: map[string]any{"cmd": "ls"}})
			require.NoError(t, err)
			require.True(t, out.Success)
			require.Equal(t, tt.asked, asked.Load())

			tool := d.Tools()[0]
			got := interfaces.DescribeTool(tool)
			require.Equal(t, tt.want.Danger, got.Danger)
			require.Equal(t, tt.want.ReadOnly, got.ReadOnly)
			require.Equal(t, tt.want.PermissionScope, got.PermissionScope)
			require.Equal(t, tt.want.Remote, got.Remote)
			require.Equal(t, tt.want.IntentVersion, got.IntentVersion)
			require.Equal(t, got, d.Governance().Tools["remote"])
		})
	}
}

// 覆盖表登记未知工具或非法风险等级时构造失败。
func TestDispatcherMetadataOverrideValidation(t *testing.T) {
	tests := []struct {
		name      string
		overrides map[string]MetadataOverride
		contains  string
	}{
		{name: "未知工具", overrides: map[string]MetadataOverride{"nope": {Danger: interfaces.DangerLow}}, contains: "nope"},
		{name: "空风险等级", overrides: map[string]MetadataOverride{"remote": {}}, contains: "风险等级"},
		{name: "非法风险等级", overrides: map[string]MetadataOverride{"remote": {Danger: "extreme"}}, contains: "extreme"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			reg := NewRegistry()
			require.NoError(t, reg.Register(remoteStub("remote", interfaces.ToolMetadata{Remote: true}, &calls)))
			_, err := NewDispatcher(reg, DispatchConfig{MetadataOverrides: tt.overrides})
			require.True(t, agentErrors.IsCode(err, agentErrors.CodeInvalidConfig), err)
			require.ErrorContains(t, err, tt.contains)
		})
	}
}

// Layer 1 用同一提供方以 Args == nil 裁决：拒绝的工具不再提供给模型，Ask 保留到调用时审批，非 Dispatcher 工具原样保留。
func TestAuthorizeExposure(t *testing.T) {
	byName := func(m map[string]interfaces.AuthResult) interfaces.AuthorizationProvider {
		return interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
			return m[req.Tool], nil
		})
	}
	allow := interfaces.AuthResult{Decision: interfaces.AuthAllow}
	tests := []struct {
		name     string
		provider interfaces.AuthorizationProvider
		kept     []string
		denials  []ExposureDenial
		err      string
	}{
		{name: "无提供方不过滤", kept: []string{"read", "write", "local"}},
		{name: "拒绝的工具去掉，Ask 保留", provider: byName(map[string]interfaces.AuthResult{
			"read":  allow,
			"write": {Decision: interfaces.AuthDeny, Reason: "只读租户", PolicyID: "tenant", PolicyVersion: "v2"},
		}), kept: []string{"read", "local"}, denials: []ExposureDenial{{Tool: "write", Reason: "只读租户", PolicyID: "tenant", PolicyVersion: "v2"}}},
		{name: "Ask 保留", provider: authResult(interfaces.AuthAsk, "高危"), kept: []string{"read", "write", "local"}},
		{name: "未知裁决中止", provider: authResult("maybe", ""), err: "授权裁决无效"},
		{name: "提供方出错中止", provider: interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
			return interfaces.AuthResult{}, errors.New("策略服务不可用")
		}), err: "策略服务不可用"},
		{name: "提供方 panic 中止", provider: interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
			panic("坏策略")
		}), err: "授权回调"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var calls atomic.Int32
			d := argDispatcher(t, DispatchConfig{Authorization: tt.provider}, remoteStub("read", interfaces.ToolMetadata{}, &calls), remoteStub("write", interfaces.ToolMetadata{}, &calls))
			local := NewBaseTool("local", "test", cmdSchema, nil)
			ts := append(d.Tools(), local)
			require.Equal(t, tt.provider != nil, ExposureAuthorized(ts))

			kept, denials, err := AuthorizeExposure(context.Background(), ts)
			if tt.err != "" {
				require.Nil(t, kept)
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			names := make([]string, len(kept))
			for i, k := range kept {
				names[i] = k.Name()
			}
			require.Equal(t, tt.kept, names)
			require.Equal(t, tt.denials, denials)
			require.Zero(t, calls.Load(), "Layer 1 不执行工具")
		})
	}
}

// 两层请求都带 ctx 中的身份与合并覆盖表后的元数据；Layer 1 的 Args 为 nil，Layer 2 为调用参数。
func TestAuthorizationLayersShareProvider(t *testing.T) {
	var reqs []interfaces.AuthRequest
	provider := interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
		reqs = append(reqs, req)
		return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
	})
	var calls atomic.Int32
	d := argDispatcher(t, DispatchConfig{Authorization: provider},
		describedStub{BaseTool: NewBaseTool("remote", "test", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			calls.Add(1)
			return &interfaces.ToolOutput{Success: true}, nil
		}), meta: interfaces.ToolMetadata{Remote: true, Danger: interfaces.DangerLow}})
	ctx := interfaces.WithPrincipal(context.Background(), interfaces.Principal{Subject: "u1"})
	ctx = interfaces.WithAuthorityScope(ctx, interfaces.AuthorityScope{MaxRiskLevel: interfaces.DangerMedium})

	_, _, err := AuthorizeExposure(ctx, d.Tools())
	require.NoError(t, err)
	_, err = modelCall(ctx, d, "remote", &interfaces.ToolInput{Args: map[string]any{}})
	require.NoError(t, err)

	require.Len(t, reqs, 2)
	for _, req := range reqs {
		require.Equal(t, "u1", req.Principal.Subject)
		require.Equal(t, interfaces.DangerMedium, req.Scope.MaxRiskLevel)
		require.Equal(t, interfaces.DangerHigh, req.Meta.Danger, "远程工具未登记按高危")
	}
	require.Nil(t, reqs[0].Args, "Layer 1")
	require.NotNil(t, reqs[1].Args, "Layer 2")
}
