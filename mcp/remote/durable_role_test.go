package remote

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// 等待输入期间用户的角色变了：恢复被拒绝，但调用保持待处理，换回原身份仍可继续，不重发初始调用。
func TestR2DurableResumeAfterRoleChange(t *testing.T) {
	ctx, s, seen := principalInputServer(t)
	adapted, err := Tools(ctx, s, WithDurableInput("v1"), WithPrincipalPropagation())
	require.NoError(t, err)
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(adapted[0]))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{
		"review": {Danger: interfaces.DangerMedium, UntrustedOutput: true},
	}})
	require.NoError(t, err)
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	answer, err := json.Marshal(inputAnswer())
	require.NoError(t, err)
	req := tools.ToolRequest{Name: "review", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}
	as := func(role string) context.Context {
		roleCtx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "bob", TenantID: "t1", Roles: []string{role}}, interfaces.AuthorityScope{})
		require.NoError(t, err)
		return durable.WithJournal(durable.WithExecutionKey(roleCtx, "parent"), store)
	}

	_, err = d.Invoke(as("ops"), req)
	waits := durable.Waits(err)
	require.Len(t, waits, 1, "%v", err)
	key := waits[0].Path[len(waits[0].Path)-1].Key

	for range 2 {
		_, err = d.Invoke(durable.WithResume(as("viewer"), key, string(answer)), req)
		require.ErrorIs(t, err, durable.ErrOperationIntentChanged)
		require.True(t, agentErrors.IsKind(err, agentErrors.KindConflict), "%v", err)
		require.Len(t, seen(), 1, "身份不同时不能发出续接")
	}

	out, err := d.Invoke(durable.WithResume(as("ops"), key, string(answer)), req)
	require.NoError(t, err)
	require.True(t, out.Success)
	require.Len(t, seen(), 2, "初始调用从日志回放")
}
