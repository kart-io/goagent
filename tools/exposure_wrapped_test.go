package tools_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/tools/middleware"
)

// 经中间件包装的 Dispatcher 工具已按 Dispatcher 的登记值治理，不能按裸工具再裁一次。
func TestAuthorizeExposureKeepsWrappedDispatcherMetadata(t *testing.T) {
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewBaseTool("read", "test", `{"type":"object"}`,
		func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true}, nil
		})))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{"read": {ReadOnly: true, Danger: interfaces.DangerLow}}})
	require.NoError(t, err)
	wrapped := middleware.Wrap(d.Tools()[0], func(_ interfaces.Tool, next middleware.ToolInvoker) middleware.ToolInvoker { return next })
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "u1"}, interfaces.AuthorityScope{MaxRiskLevel: interfaces.DangerMedium})
	require.NoError(t, err)

	// 裸工具的覆盖项即使同名也不作用于 Dispatcher 工具。
	confirmed := map[string]tools.MetadataOverride{"read": {Danger: interfaces.DangerHigh}}
	kept, denied, err := tools.AuthorizeExposure(ctx, []interfaces.Tool{wrapped}, confirmed)
	require.NoError(t, err)
	require.Empty(t, denied)
	require.Len(t, kept, 1)
}

// hostWrapper 是宿主自写的包装：有 Unwrap，但 Invoke 不保证经过内层，只能按裸工具裁决。
type hostWrapper struct{ interfaces.Tool }

func (w hostWrapper) Unwrap() interfaces.Tool { return w.Tool }

func TestAuthorizeExposureTreatsHostWrapperAsBare(t *testing.T) {
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewBaseTool("read", "test", `{"type":"object"}`,
		func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true}, nil
		})))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{"read": {ReadOnly: true, Danger: interfaces.DangerLow}}})
	require.NoError(t, err)
	ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "u1"}, interfaces.AuthorityScope{MaxRiskLevel: interfaces.DangerMedium})
	require.NoError(t, err)

	confirmed := map[string]tools.MetadataOverride{"read": {ReadOnly: true, Danger: interfaces.DangerHigh}}
	kept, _, err := tools.AuthorizeExposure(ctx, []interfaces.Tool{hostWrapper{d.Tools()[0]}}, confirmed)
	require.NoError(t, err)
	require.Empty(t, kept)
}
