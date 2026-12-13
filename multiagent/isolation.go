package multiagent

import (
	"context"
	"errors"

	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/interfaces"
)

// IsolateMember derives an isolated execution context for a subagent member (C5):
//   - AuthorityScope is narrowed to ParentScope ∩ Member.RoleScope ∩ pkt.DelegatedScope.
//   - Principal delegates to Member.Name (appending Member.Name to DelegationChain).
//   - Optional Member.IsolateEnv injects an isolated workspace/environment view.
//   - The returned cleanup function revokes temporary session grants
//     (Member.RevokeGrants) and tears down the isolated environment on exit or failure.
func IsolateMember(ctx context.Context, member Member, pkt HandoffPacket) (childCtx context.Context, cleanup func(context.Context) error, err error) {
	parentScope, hasParentScope := interfaces.AuthorityScopeFrom(ctx)
	narrowed := member.RoleScope.Clone()
	if hasParentScope {
		narrowed = parentScope.Narrow(narrowed)
	}
	narrowed = narrowed.Narrow(pkt.DelegatedScope)

	childCtx = ctx
	parentPrincipal, hasPrincipal := interfaces.PrincipalFrom(ctx)
	if hasPrincipal && parentPrincipal.Valid() {
		childCtx, err = interfaces.BindAuthority(childCtx, parentPrincipal.Delegate(member.Name), narrowed)
		if err != nil {
			return nil, nil, err
		}
	} else if !isZeroAuthorityScope(narrowed) {
		subject := member.Name
		if subject == "" {
			subject = "subagent"
		}
		childCtx, err = interfaces.BindAuthority(childCtx, interfaces.Principal{Subject: subject}, narrowed)
		if err != nil {
			return nil, nil, err
		}
	}

	var envCleanup func(context.Context) error
	if member.IsolateEnv != nil {
		childCtx, envCleanup, err = member.IsolateEnv(childCtx)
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
		if member.RevokeGrants != nil {
			errs = errors.Join(errs, member.RevokeGrants(cleanCtx))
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
