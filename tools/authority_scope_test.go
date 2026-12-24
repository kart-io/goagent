package tools

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

type fixedClock struct{ now time.Time }

func (c fixedClock) Now() time.Time { return c.now }

type clockView struct{ clk interfaces.Clock }

func (v clockView) Clock() interfaces.Clock { return v.clk }

func TestAuthorityScopeEnforcedWithoutProvider(t *testing.T) {
	var calls atomic.Int32
	mkTool := func(name string, danger interfaces.DangerLevel) interfaces.Tool {
		return describedStub{
			BaseTool: NewBaseTool(name, "test", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				calls.Add(1)
				return &interfaces.ToolOutput{Success: true}, nil
			}),
			meta: interfaces.ToolMetadata{Danger: danger},
		}
	}

	reg := NewRegistry()
	require.NoError(t, reg.Register(mkTool("read", interfaces.DangerLow)))
	require.NoError(t, reg.Register(mkTool("shell", interfaces.DangerHigh)))
	d, err := NewDispatcher(reg, DispatchConfig{
		MetadataOverrides: map[string]MetadataOverride{
			"read": {ReadOnly: true, Danger: interfaces.DangerLow},
		},
	})
	require.NoError(t, err)

	now := time.Unix(1000, 0)
	baseCtx := execscope.With(context.Background(), clockView{clk: fixedClock{now: now}})

	// 1. DeniedTools 与 MaxRiskLevel 在无 Authorization 时强制生效（Layer 1 & Layer 2）。
	ctx, err := interfaces.BindAuthority(baseCtx, interfaces.Principal{Subject: "u1"}, interfaces.AuthorityScope{
		AllowedTools: []string{"read", "shell"},
		DeniedTools:  []string{"shell"},
		MaxRiskLevel: interfaces.DangerLow,
	})
	require.NoError(t, err)

	kept, denials, err := AuthorizeExposure(ctx, d.Tools(), nil)
	require.NoError(t, err)
	require.Len(t, kept, 1)
	require.Equal(t, "read", kept[0].Name())
	require.Len(t, denials, 1)
	require.Equal(t, "shell", denials[0].Tool)

	_, err = d.Invoke(ctx, ToolRequest{Name: "shell", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}})
	require.Error(t, err)
	require.Equal(t, agentErrors.KindPermissionDenied, agentErrors.KindOf(err))

	out, err := d.Invoke(ctx, ToolRequest{Name: "read", Input: &interfaces.ToolInput{CallID: "c2", Args: map[string]any{}}})
	require.NoError(t, err)
	require.True(t, out.Success)
	require.Equal(t, int32(1), calls.Load())

	// 2. MaxRiskLevel 单独拦截高危工具。
	ctxRisk, err := interfaces.BindAuthority(baseCtx, interfaces.Principal{Subject: "u1"}, interfaces.AuthorityScope{
		MaxRiskLevel: interfaces.DangerMedium,
	})
	require.NoError(t, err)
	_, err = d.Invoke(ctxRisk, ToolRequest{Name: "shell", Input: &interfaces.ToolInput{CallID: "c3", Args: map[string]any{}}})
	require.Error(t, err)
	require.Equal(t, agentErrors.KindPermissionDenied, agentErrors.KindOf(err))

	// 3. ExpiresAtUnix 过期时拒绝所有工具。
	ctxExpired, err := interfaces.BindAuthority(baseCtx, interfaces.Principal{Subject: "u1"}, interfaces.AuthorityScope{
		ExpiresAtUnix: now.Unix(),
	})
	require.NoError(t, err)
	kept, denials, err = AuthorizeExposure(ctxExpired, d.Tools(), nil)
	require.NoError(t, err)
	require.Empty(t, kept)
	require.Len(t, denials, 2)
	_, err = d.Invoke(ctxExpired, ToolRequest{Name: "read", Input: &interfaces.ToolInput{CallID: "c4", Args: map[string]any{}}})
	require.Error(t, err)
	require.Equal(t, agentErrors.KindPermissionDenied, agentErrors.KindOf(err))
}

type unwrapStubTool struct {
	*BaseTool
	policy     durable.OperationPolicy
	validateFn func(context.Context, *interfaces.ToolInput) error
	reconciled atomic.Int32
}

func (u *unwrapStubTool) DurableOperationPolicy() durable.OperationPolicy { return u.policy }
func (u *unwrapStubTool) Validate(ctx context.Context, in *interfaces.ToolInput) error {
	if u.validateFn != nil {
		return u.validateFn(ctx, in)
	}
	return nil
}

func (u *unwrapStubTool) Reconcile(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, bool, error) {
	u.reconciled.Add(1)
	return &interfaces.ToolOutput{Success: true, Result: "reconciled"}, true, nil
}

type outerWrapTool struct {
	inner interfaces.Tool
}

func (w outerWrapTool) Name() string        { return w.inner.Name() }
func (w outerWrapTool) Description() string { return w.inner.Description() }
func (w outerWrapTool) ArgsSchema() string  { return w.inner.ArgsSchema() }
func (w outerWrapTool) Invoke(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	return w.inner.Invoke(ctx, in)
}
func (w outerWrapTool) Unwrap() interfaces.Tool { return w.inner }

func TestDispatcherAndValidatorUnwrapWrappedTool(t *testing.T) {
	var validateCalls atomic.Int32
	inner := &unwrapStubTool{
		BaseTool: NewBaseTool("side_effect", "test", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return nil, errors.New("boom")
		}),
		policy: durable.OperationPolicy{MaxAttempts: 1, RetryFailed: false},
		validateFn: func(_ context.Context, in *interfaces.ToolInput) error {
			validateCalls.Add(1)
			if in.Args["bad"] == true {
				return errors.New("rejected by custom validate")
			}
			return nil
		},
	}
	wrapped := outerWrapTool{inner: inner}

	// InputValidator 沿 Unwrap() 调用内层 ValidatableTool。
	v := NewInputValidator()
	err := v.Validate(context.Background(), wrapped, &interfaces.ToolInput{Args: map[string]any{"bad": true}})
	require.Error(t, err)
	require.Contains(t, err.Error(), "tool custom validation failed")
	require.Equal(t, int32(1), validateCalls.Load())

	// Dispatcher 沿 Unwrap() 识别 DurablePolicyProvider(MaxAttempts:1) 与 ValidatableTool。
	reg := NewRegistry()
	require.NoError(t, reg.Register(wrapped))
	d, err := NewDispatcher(reg, DispatchConfig{MaxAttempts: 3})
	require.NoError(t, err)
	require.NotNil(t, d.entries["side_effect"].policy)
	require.Equal(t, 1, d.entries["side_effect"].policy.MaxAttempts)

	_, err = d.Invoke(context.Background(), ToolRequest{Name: "side_effect", Input: &interfaces.ToolInput{CallID: "v1", Args: map[string]any{"bad": true}}})
	require.Error(t, err)
	require.Equal(t, int32(2), validateCalls.Load())
}
