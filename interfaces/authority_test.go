package interfaces

import (
	"context"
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
	// 父作用域已约束的资源键保持原值，子作用域只能新增键。
	require.Equal(t, map[string]string{"tenant": "t1", "path": "/repo", "env": "staging"}, narrowed.ResourceScopes)

	require.True(t, narrowed.AllowsTool("read_file"))
	require.False(t, narrowed.AllowsTool("write_file"))
	require.False(t, narrowed.AllowsTool("exec_shell"))
	require.True(t, narrowed.AllowsDanger(DangerLow))
	require.True(t, narrowed.AllowsDanger(DangerMedium))
	require.False(t, narrowed.AllowsDanger(DangerHigh))
	// 未知风险等级在设置了上限时默认拒绝。
	require.False(t, narrowed.AllowsDanger(DangerLevel("unknown")))
}

func TestAuthorityScopeNarrowNeverWidens(t *testing.T) {
	tests := []struct {
		name   string
		parent AuthorityScope
		child  AuthorityScope
		check  func(t *testing.T, got AuthorityScope)
	}{
		{
			name:   "子作用域不能改写父资源键",
			parent: AuthorityScope{ResourceScopes: map[string]string{"tenant": "t1", "open": ""}},
			child:  AuthorityScope{ResourceScopes: map[string]string{"tenant": "t2", "open": "x", "new": "y"}},
			check: func(t *testing.T, got AuthorityScope) {
				require.Equal(t, map[string]string{"tenant": "t1", "open": "x", "new": "y"}, got.ResourceScopes)
			},
		},
		{
			name:   "允许列表交集为空时一个都不允许",
			parent: AuthorityScope{AllowedTools: []string{"a"}},
			child:  AuthorityScope{AllowedTools: []string{"b"}},
			check: func(t *testing.T, got AuthorityScope) {
				require.False(t, got.AllowsTool("a"))
				require.False(t, got.AllowsTool("b"))
				require.False(t, got.AllowsTool("c"))
			},
		},
		{
			name:   "允许项全部被拒绝时一个都不允许",
			parent: AuthorityScope{},
			child:  AuthorityScope{AllowedTools: []string{"a"}, DeniedTools: []string{"a"}},
			check: func(t *testing.T, got AuthorityScope) {
				require.False(t, got.AllowsTool("a"))
				require.False(t, got.AllowsTool("c"))
			},
		},
		{
			name:   "父风险上限未知时保留以拒绝一切",
			parent: AuthorityScope{MaxRiskLevel: DangerLevel("bogus")},
			child:  AuthorityScope{MaxRiskLevel: DangerHigh},
			check: func(t *testing.T, got AuthorityScope) {
				require.False(t, got.AllowsDanger(DangerLow))
			},
		},
		{
			name:   "子风险上限未知时保留以拒绝一切",
			parent: AuthorityScope{MaxRiskLevel: DangerHigh},
			child:  AuthorityScope{MaxRiskLevel: DangerLevel("bogus")},
			check: func(t *testing.T, got AuthorityScope) {
				require.False(t, got.AllowsDanger(DangerLow))
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := tt.parent.Narrow(tt.child)
			tt.check(t, got)
			require.NoError(t, scopeWithin(tt.parent, got), "Narrow 的结果必须能通过收窄判定")
		})
	}
}

func TestBindAuthority(t *testing.T) {
	rootP := Principal{Subject: "u1", TenantID: "t1", Environment: "prod", AgentVersion: "v1", Roles: []string{"ops", "dev"}, DelegationChain: []string{"planner"}}
	rootS := AuthorityScope{
		AllowedTools:   []string{"read", "write"},
		DeniedTools:    []string{"drop"},
		ResourceScopes: map[string]string{"repo": "r1", "open": ""},
		MaxRiskLevel:   DangerHigh,
		ExpiresAtUnix:  2000,
	}
	edit := func(f func(p *Principal, s *AuthorityScope)) (Principal, AuthorityScope) {
		p, s := rootP.Clone(), rootS.Clone()
		f(&p, &s)
		return p, s
	}
	tests := []struct {
		name  string
		mod   func(p *Principal, s *AuthorityScope)
		field string
	}{
		{"相同绑定可重复", func(*Principal, *AuthorityScope) {}, ""},
		{"收窄角色、追加委托、收窄作用域", func(p *Principal, s *AuthorityScope) {
			p.Roles = []string{"ops"}
			p.DelegationChain = append(p.DelegationChain, "executor")
			s.AllowedTools = []string{"read"}
			s.DeniedTools = append(s.DeniedTools, "write")
			s.MaxRiskLevel = DangerMedium
			s.ExpiresAtUnix = 1000
			s.ResourceScopes = map[string]string{"repo": "r1", "open": "x", "new": "y"}
		}, ""},
		{"更换主体", func(p *Principal, _ *AuthorityScope) { p.Subject = "attacker" }, "Principal.Subject"},
		{"更换租户", func(p *Principal, _ *AuthorityScope) { p.TenantID = "t2" }, "Principal.TenantID"},
		{"更换环境", func(p *Principal, _ *AuthorityScope) { p.Environment = "dev" }, "Principal.Environment"},
		{"更换 Agent 版本", func(p *Principal, _ *AuthorityScope) { p.AgentVersion = "v2" }, "Principal.AgentVersion"},
		{"新增角色", func(p *Principal, _ *AuthorityScope) { p.Roles = append(p.Roles, "admin") }, "Principal.Roles"},
		{"截断委托链", func(p *Principal, _ *AuthorityScope) { p.DelegationChain = nil }, "Principal.DelegationChain"},
		{"改写委托链", func(p *Principal, _ *AuthorityScope) { p.DelegationChain = []string{"other", "x"} }, "Principal.DelegationChain"},
		{"清空允许列表", func(_ *Principal, s *AuthorityScope) { s.AllowedTools = nil }, "AuthorityScope.AllowedTools"},
		{"新增允许工具", func(_ *Principal, s *AuthorityScope) { s.AllowedTools = append(s.AllowedTools, "exec") }, "AuthorityScope.AllowedTools"},
		{"删除拒绝工具", func(_ *Principal, s *AuthorityScope) { s.DeniedTools = nil }, "AuthorityScope.DeniedTools"},
		{"提高风险上限", func(_ *Principal, s *AuthorityScope) { s.MaxRiskLevel = DangerCritical }, "AuthorityScope.MaxRiskLevel"},
		{"去掉风险上限", func(_ *Principal, s *AuthorityScope) { s.MaxRiskLevel = "" }, "AuthorityScope.MaxRiskLevel"},
		{"推迟过期", func(_ *Principal, s *AuthorityScope) { s.ExpiresAtUnix = 3000 }, "AuthorityScope.ExpiresAtUnix"},
		{"去掉过期", func(_ *Principal, s *AuthorityScope) { s.ExpiresAtUnix = 0 }, "AuthorityScope.ExpiresAtUnix"},
		{"改写资源键", func(_ *Principal, s *AuthorityScope) { s.ResourceScopes["repo"] = "r2" }, "AuthorityScope.ResourceScopes[repo]"},
		{"删除资源键", func(_ *Principal, s *AuthorityScope) { delete(s.ResourceScopes, "repo") }, "AuthorityScope.ResourceScopes[repo]"},
	}
	root, err := BindAuthority(context.Background(), rootP, rootS)
	require.NoError(t, err)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p, s := edit(tt.mod)
			ctx, err := BindAuthority(root, p, s)
			if tt.field == "" {
				require.NoError(t, err)
				got, ok := PrincipalFrom(ctx)
				require.True(t, ok)
				require.Equal(t, p, got)
				gotS, ok := AuthorityScopeFrom(ctx)
				require.True(t, ok)
				require.Equal(t, s, gotS)
				return
			}
			require.Nil(t, ctx)
			var be *AuthorityBindingError
			require.ErrorAs(t, err, &be)
			require.Equal(t, tt.field, be.Field)
		})
	}
}

func TestBindAuthorityScopeEdges(t *testing.T) {
	p := Principal{Subject: "u1"}
	tests := []struct {
		name          string
		parent, child AuthorityScope
		field         string
	}{
		{"Narrow 丢弃父级空名拒绝项仍可绑定", AuthorityScope{DeniedTools: []string{""}}, AuthorityScope{DeniedTools: []string{""}}.Narrow(AuthorityScope{}), ""},
		{"父级未知风险等级原样保留", AuthorityScope{MaxRiskLevel: "bogus"}, AuthorityScope{MaxRiskLevel: "bogus"}, ""},
		{"父级未知风险等级不能去掉", AuthorityScope{MaxRiskLevel: "bogus"}, AuthorityScope{}, "AuthorityScope.MaxRiskLevel"},
		{"父级未知风险等级不能换成已知", AuthorityScope{MaxRiskLevel: "bogus"}, AuthorityScope{MaxRiskLevel: DangerHigh}, "AuthorityScope.MaxRiskLevel"},
		{"子级未知风险等级视为更严", AuthorityScope{MaxRiskLevel: DangerHigh}, AuthorityScope{MaxRiskLevel: "bogus"}, ""},
		{"父级有过期时子级负值被拒", AuthorityScope{ExpiresAtUnix: 2000}, AuthorityScope{ExpiresAtUnix: -1}, "AuthorityScope.ExpiresAtUnix"},
		{"父级空值资源键可删除", AuthorityScope{ResourceScopes: map[string]string{"open": ""}}, AuthorityScope{}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			root, err := BindAuthority(context.Background(), p, tt.parent)
			require.NoError(t, err)
			_, err = BindAuthority(root, p, tt.child)
			if tt.field == "" {
				require.NoError(t, err)
				return
			}
			var be *AuthorityBindingError
			require.ErrorAs(t, err, &be)
			require.Equal(t, tt.field, be.Field)
		})
	}
}

func TestBindAuthorityRootAndCopies(t *testing.T) {
	_, err := BindAuthority(context.Background(), Principal{}, AuthorityScope{})
	var be *AuthorityBindingError
	require.ErrorAs(t, err, &be)
	require.Equal(t, "Principal.Subject", be.Field)

	_, ok := PrincipalFrom(context.Background())
	require.False(t, ok)
	_, ok = AuthorityScopeFrom(context.Background())
	require.False(t, ok)

	p := Principal{Subject: "u1", Roles: []string{"ops"}}
	s := AuthorityScope{AllowedTools: []string{"read"}}
	ctx, err := BindAuthority(context.Background(), p, s)
	require.NoError(t, err)
	// 调用方之后修改原切片不影响已绑定的值，读出的副本也不回写。
	p.Roles[0] = "admin"
	s.AllowedTools[0] = "write"
	got, _ := PrincipalFrom(ctx)
	got.Roles[0] = "x"
	again, _ := PrincipalFrom(ctx)
	require.Equal(t, []string{"ops"}, again.Roles)
	gotS, _ := AuthorityScopeFrom(ctx)
	require.Equal(t, []string{"read"}, gotS.AllowedTools)
}
