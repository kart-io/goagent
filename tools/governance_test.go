package tools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
)

func TestDispatchGovernanceReturnsIndependentValues(t *testing.T) {
	reg := NewRegistry()
	require.NoError(t, reg.Register(NewBaseTool("lookup", "合成查询", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true}, nil
	})))
	d, err := NewDispatcher(reg, DispatchConfig{Authorization: interfaces.AuthorizationFunc(func(context.Context, interfaces.AuthRequest) (interfaces.AuthResult, error) {
		return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
	}), MaxAdmissionConcurrency: 2, MaxQueued: 4})
	require.NoError(t, err)
	report := d.Governance()
	require.Equal(t, []string{"lookup"}, report.ToolNames)
	require.True(t, report.AuthorizationConfigured)
	require.Zero(t, report.Timeout, "Timeout 0 表示不限")
	report.ToolNames[0] = "被修改"
	require.Equal(t, []string{"lookup"}, d.Governance().ToolNames)
	var absent *Dispatcher
	require.Empty(t, absent.Governance())
}
