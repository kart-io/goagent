package multiagent

import (
	"context"
	"errors"

	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/interfaces"
)

// IsolationPolicy describes how a subagent or graph node is isolated from its
// caller. The zero value adds no restriction and no environment.
type IsolationPolicy struct {
	// RoleScope is the most the member may do; it is intersected with the caller's scope.
	RoleScope interfaces.AuthorityScope
	// IsolateEnv optionally creates an isolated workspace or environment view
	// and returns the member's context and an optional cleanup.
	IsolateEnv func(context.Context) (context.Context, func(context.Context) error, error)
	// RevokeGrants revokes temporary session grants or handles created for one
	// invocation; it runs on exit or failure, including a failed IsolateEnv. It
	// and the environment cleanup each get their own time limit.
	RevokeGrants func(context.Context) error
}

// IsolateMember derives an isolated execution context for the member name (C5):
//   - AuthorityScope is narrowed to ParentScope ∩ policy.RoleScope ∩ delegated.
//   - Principal delegates to name (appending name to DelegationChain) when ctx
//     carries a valid Principal; hosts that rely on DelegationChain for
//     per-member audit or grant isolation must bind a valid Principal on ctx (G-14).
//   - Optional policy.IsolateEnv injects an isolated workspace/environment view.
//   - The returned cleanup function revokes temporary session grants when
//     policy.RevokeGrants is supplied and tears down the isolated environment
//     on exit or failure.
func IsolateMember(ctx context.Context, name string, policy IsolationPolicy, delegated interfaces.AuthorityScope) (childCtx context.Context, cleanup func(context.Context) error, err error) {
	return isolateMember(ctx, name, policy, delegated, true)
}

func isolateMember(ctx context.Context, name string, policy IsolationPolicy, delegated interfaces.AuthorityScope, appendChain bool) (childCtx context.Context, cleanup func(context.Context) error, err error) {
	parentScope, hasParentScope := interfaces.AuthorityScopeFrom(ctx)
	narrowed := policy.RoleScope.Clone()
	if hasParentScope {
		narrowed = parentScope.Narrow(narrowed)
	}
	narrowed = narrowed.Narrow(delegated)

	childCtx = ctx
	parentPrincipal, hasPrincipal := interfaces.PrincipalFrom(ctx)
	if hasPrincipal && parentPrincipal.Valid() {
		nextPrincipal := parentPrincipal
		if appendChain {
			nextPrincipal = parentPrincipal.Delegate(name)
		}
		childCtx, err = interfaces.BindAuthority(childCtx, nextPrincipal, narrowed)
		if err != nil {
			return nil, nil, err
		}
	} else if !isZeroAuthorityScope(narrowed) {
		subject := name
		if subject == "" {
			subject = "subagent"
		}
		childCtx, err = interfaces.BindAuthority(childCtx, interfaces.Principal{Subject: subject}, narrowed)
		if err != nil {
			return nil, nil, err
		}
	}

	revoke := policy.RevokeGrants
	if revoke != nil && !appendChain {
		revoke = func(ctx context.Context) error {
			ctx, err := delegateAuthority(ctx, name)
			if err != nil {
				return err
			}
			return policy.RevokeGrants(ctx)
		}
	}
	memberCtx := childCtx
	var envCleanup func(context.Context) error
	if policy.IsolateEnv != nil {
		childCtx, envCleanup, err = policy.IsolateEnv(memberCtx)
		if err != nil {
			// IsolateEnv 可能在失败前已创建授权或环境；它返回的 ctx 此时不可用。
			return nil, nil, errors.Join(err, releaseIsolation(memberCtx, revoke, envCleanup))
		}
	}
	return childCtx, func(context.Context) error {
		return releaseIsolation(childCtx, revoke, envCleanup)
	}, nil
}

// delegateAuthority 把 name 追加到委托链，权限范围不变。叠加隔离时执行 ctx 的委托链由内层追加，
// 外层吊销授权须自行补上，否则会撤销父 Agent 与兄弟节点的授权。
func delegateAuthority(ctx context.Context, name string) (context.Context, error) {
	principal, ok := interfaces.PrincipalFrom(ctx)
	if !ok || !principal.Valid() {
		return ctx, nil
	}
	scope, _ := interfaces.AuthorityScopeFrom(ctx)
	return interfaces.BindAuthority(ctx, principal.Delegate(name), scope)
}

// releaseIsolation 先吊销授权再拆除环境。两步各有时限，前一步超时、出错或 panic 都不影响后一步。
// ctx 须带子 Agent 的 DelegationChain，避免吊销时误伤父 Agent 的授权。
func releaseIsolation(ctx context.Context, revoke, envCleanup func(context.Context) error) (err error) {
	bounded := func(step func(context.Context) error) error {
		if step == nil {
			return nil
		}
		stepCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shared.DefaultSessionCleanupTimeout)
		defer cancel()
		return step(stepCtx)
	}
	defer func() { err = errors.Join(err, bounded(envCleanup)) }()
	return bounded(revoke)
}

func isZeroAuthorityScope(s interfaces.AuthorityScope) bool {
	return len(s.AllowedTools) == 0 && len(s.DeniedTools) == 0 && len(s.ResourceScopes) == 0 && s.MaxRiskLevel == "" && s.ExpiresAtUnix == 0
}
