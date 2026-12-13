package spill_test

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/tools/spill"
)

func TestReadToolMetadataAndTenantIsolation(t *testing.T) {
	store, err := spill.New(t.TempDir(), 16)
	require.NoError(t, err)

	readTool := store.ReadTool()
	meta := interfaces.DescribeTool(readTool)
	require.True(t, meta.ReadOnly, "read_spill 应声明为 ReadOnly")
	require.True(t, meta.UntrustedOutput, "read_spill 应声明 UntrustedOutput 以维持污点跟踪")

	aCtx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{TenantID: "tenant-a", Subject: "u1"}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	ctxA := tools.WithSessionID(aCtx, "same-session")

	bCtx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{TenantID: "tenant-b", Subject: "u2"}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	ctxB := tools.WithSessionID(bCtx, "same-session")

	hook := store.Hook()
	out := &interfaces.ToolOutput{Success: true, Result: strings.Repeat("secret-payload-", 4)}
	call := &tools.Call{Tool: "api", SessionID: "same-session", CallID: "c1"}
	decision, err := hook(ctxA, call, out)
	require.NoError(t, err)
	require.NotNil(t, decision.Replace)
	resMap, ok := decision.Replace.Result.(map[string]any)
	require.True(t, ok)
	spillPath, _ := resMap["spill_path"].(string)
	require.NotEmpty(t, spillPath)

	// 租户 A 可读取自己的落盘文件
	readA, err := readTool.Invoke(ctxA, &interfaces.ToolInput{Args: map[string]any{"path": spillPath}})
	require.NoError(t, err)
	require.True(t, readA.Success)

	// 租户 B 使用相同 SessionID 无法读取租户 A 的落盘文件
	readB, err := readTool.Invoke(ctxB, &interfaces.ToolInput{Args: map[string]any{"path": spillPath}})
	require.NoError(t, err)
	require.False(t, readB.Success, "不同租户不得跨租户读取 spill 文件")
}
