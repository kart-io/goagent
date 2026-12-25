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
	// invocation; it runs on exit or failure.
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

	var envCleanup func(context.Context) error
	if policy.IsolateEnv != nil {
		childCtx, envCleanup, err = policy.IsolateEnv(childCtx)
		if err != nil {
			if envCleanup != nil {
				cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), shared.DefaultSessionCleanupTimeout)
				defer cancel()
				err = errors.Join(err, envCleanup(cleanCtx))
			}
			return nil, nil, err
		}
	}

	cleanup = func(_ context.Context) error {
		// 基于 childCtx 派生清理上下文，保留子 Agent 的 DelegationChain，避免吊销时误伤父 Agent 授权。
		cleanCtx, cancel := context.WithTimeout(context.WithoutCancel(childCtx), shared.DefaultSessionCleanupTimeout)
		defer cancel()
		var errs error
		if policy.RevokeGrants != nil {
			errs = errors.Join(errs, policy.RevokeGrants(cleanCtx))
		}
		if envCleanup != nil {
			errs = errors.Join(errs, envCleanup(cleanCtx))
		}
		return errs
	}
	return childCtx, cleanup, nil
}

func isZeroAuthorityScope(s interfaces.AuthorityScope) bool {
	return len(s.AllowedTools) == 0 && len(s.DeniedTools) == 0 && len(s.ResourceScopes) == 0 && s.MaxRiskLevel == "" && s.ExpiresAtUnix == 0
}
