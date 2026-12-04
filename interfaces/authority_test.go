package interfaces

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestPrincipalDelegateAndClone(t *testing.T) {
	p := Principal{
		Subject:      "user-1",
		TenantID:     "tenant-a",
		Roles:        []string{"operator"},
		Environment:  "prod",
		AgentVersion: "v1.0.0",
	}
	require.True(t, p.Valid())
	require.False(t, (Principal{}).Valid())

	child := p.Delegate("planner").Delegate("executor")
	require.Equal(t, []string{"planner", "executor"}, child.DelegationChain)
	require.Empty(t, p.DelegationChain)

	// 修改克隆切片不影响原主体。
	child.Roles[0] = "admin"
	require.Equal(t, []string{"operator"}, p.Roles)
}

func TestAuthorityScopeNarrowAndAllows(t *testing.T) {
	parent := AuthorityScope{
		AllowedTools:   []string{"read_file", "write_file", "query_db"},
		DeniedTools:    []string{"delete_db"},
		ResourceScopes: map[string]string{"tenant": "t1", "path": "/repo"},
		MaxRiskLevel:   DangerHigh,
		ExpiresAtUnix:  2000,
	}
	child := AuthorityScope{
		AllowedTools:   []string{"read_file", "write_file", "exec_shell"},
		DeniedTools:    []string{"write_file"},
		ResourceScopes: map[string]string{"path": "/repo/sub", "env": "staging"},
		MaxRiskLevel:   DangerMedium,
		ExpiresAtUnix:  1500,
	}

	narrowed := parent.Narrow(child)
	// 取允许交集并剔除拒绝项，仅剩 read_file。
	require.Equal(t, []string{"read_file"}, narrowed.AllowedTools)
	require.ElementsMatch(t, []string{"delete_db", "write_file"}, narrowed.DeniedTools)
	require.Equal(t, DangerMedium, narrowed.MaxRiskLevel)
	require.Equal(t, int64(1500), narrowed.ExpiresAtUnix)
	require.Equal(t, map[string]string{"tenant": "t1", "path": "/repo/sub", "env": "staging"}, narrowed.ResourceScopes)

	require.True(t, narrowed.AllowsTool("read_file"))
	require.False(t, narrowed.AllowsTool("write_file"))
	require.False(t, narrowed.AllowsTool("exec_shell"))
	require.True(t, narrowed.AllowsDanger(DangerLow))
	require.True(t, narrowed.AllowsDanger(DangerMedium))
	require.False(t, narrowed.AllowsDanger(DangerHigh))
	// 未知风险等级在设置了上限时默认拒绝。
	require.False(t, narrowed.AllowsDanger(DangerLevel("unknown")))
}
