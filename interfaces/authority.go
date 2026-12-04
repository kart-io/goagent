package interfaces

import (
	"context"
	"maps"
	"slices"
)

// Principal identifies the trusted execution actor supplied by the host
// runtime or gateway. It must never be populated from model-generated tool
// arguments or prompts.
type Principal struct {
	Subject         string   `json:"subject"`
	TenantID        string   `json:"tenant_id,omitempty"`
	Roles           []string `json:"roles,omitempty"`
	Environment     string   `json:"environment,omitempty"`
	DelegationChain []string `json:"delegation_chain,omitempty"`
	AgentVersion    string   `json:"agent_version,omitempty"`
}

// Valid reports whether the principal carries a non-empty subject identity.
func (p Principal) Valid() bool {
	return p.Subject != ""
}

// Clone returns an independent copy of the principal.
func (p Principal) Clone() Principal {
	p.Roles = slices.Clone(p.Roles)
	p.DelegationChain = slices.Clone(p.DelegationChain)
	return p
}

// Delegate returns a derived principal with role appended to the delegation chain.
func (p Principal) Delegate(role string) Principal {
	out := p.Clone()
	if role != "" {
		out.DelegationChain = append(out.DelegationChain, role)
	}
	return out
}

// AuthorityScope defines the bounded capability and resource envelope for an
// agent run or delegated handoff.
type AuthorityScope struct {
	AllowedTools   []string          `json:"allowed_tools,omitempty"`
	DeniedTools    []string          `json:"denied_tools,omitempty"`
	ResourceScopes map[string]string `json:"resource_scopes,omitempty"`
	MaxRiskLevel   DangerLevel       `json:"max_risk_level,omitempty"`
	ExpiresAtUnix  int64             `json:"expires_at_unix,omitzero"`
}

// Clone returns an independent copy of the authority scope.
func (s AuthorityScope) Clone() AuthorityScope {
	s.AllowedTools = slices.Clone(s.AllowedTools)
	s.DeniedTools = slices.Clone(s.DeniedTools)
	s.ResourceScopes = maps.Clone(s.ResourceScopes)
	return s
}

// AllowsTool reports whether toolName is permitted by the static allow/deny
// lists in this scope. An empty AllowedTools allows any non-denied tool.
func (s AuthorityScope) AllowsTool(toolName string) bool {
	if toolName == "" || slices.Contains(s.DeniedTools, toolName) {
		return false
	}
	if len(s.AllowedTools) == 0 {
		return true
	}
	return slices.Contains(s.AllowedTools, toolName)
}

// AllowsDanger reports whether level fits within MaxRiskLevel. An empty
// MaxRiskLevel imposes no risk cap; an unknown non-empty MaxRiskLevel fails closed.
func (s AuthorityScope) AllowsDanger(level DangerLevel) bool {
	if s.MaxRiskLevel == "" {
		return true
	}
	maxRank, okMax := dangerRank(s.MaxRiskLevel)
	curRank, okCur := dangerRank(level)
	if !okMax || !okCur {
		return false
	}
	return curRank <= maxRank
}

// Narrow intersects this scope with child so delegated executions can only
// tighten capabilities, never widen them.
func (s AuthorityScope) Narrow(child AuthorityScope) AuthorityScope {
	out := AuthorityScope{
		DeniedTools:    mergeUniqueStrings(s.DeniedTools, child.DeniedTools),
		ResourceScopes: maps.Clone(s.ResourceScopes),
		MaxRiskLevel:   stricterDanger(s.MaxRiskLevel, child.MaxRiskLevel),
		ExpiresAtUnix:  earlierUnix(s.ExpiresAtUnix, child.ExpiresAtUnix),
	}
	switch {
	case len(s.AllowedTools) == 0:
		out.AllowedTools = slices.Clone(child.AllowedTools)
	case len(child.AllowedTools) == 0:
		out.AllowedTools = slices.Clone(s.AllowedTools)
	default:
		for _, t := range s.AllowedTools {
			if slices.Contains(child.AllowedTools, t) && !slices.Contains(out.AllowedTools, t) {
				out.AllowedTools = append(out.AllowedTools, t)
			}
		}
	}
	// 移除已被拒绝集合覆盖的允许项，避免调用方误读。
	out.AllowedTools = slices.DeleteFunc(out.AllowedTools, func(t string) bool {
		return slices.Contains(out.DeniedTools, t)
	})
	if len(child.ResourceScopes) > 0 {
		if out.ResourceScopes == nil {
			out.ResourceScopes = make(map[string]string, len(child.ResourceScopes))
		}
		for k, v := range child.ResourceScopes {
			// 子作用域可补充新资源键，或将已有键收敛为非空更窄范围；不允许清空父约束。
			if existing, ok := out.ResourceScopes[k]; !ok || (v != "" && existing == "") || v != "" {
				out.ResourceScopes[k] = v
			}
		}
	}
	return out
}

func mergeUniqueStrings(a, b []string) []string {
	if len(a) == 0 && len(b) == 0 {
		return nil
	}
	out := make([]string, 0, len(a)+len(b))
	for _, s := range a {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	for _, s := range b {
		if s != "" && !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func earlierUnix(a, b int64) int64 {
	if a <= 0 {
		return b
	}
	if b <= 0 {
		return a
	}
	if a < b {
		return a
	}
	return b
}

func stricterDanger(a, b DangerLevel) DangerLevel {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	ra, okA := dangerRank(a)
	rb, okB := dangerRank(b)
	if !okA || !okB {
		return DangerLow
	}
	if ra <= rb {
		return a
	}
	return b
}

func dangerRank(level DangerLevel) (int, bool) {
	switch level {
	case "", DangerLow:
		return 1, true
	case DangerMedium:
		return 2, true
	case DangerHigh:
		return 3, true
	case DangerCritical:
		return 4, true
	default:
		return 0, false
	}
}

// AuthDecision represents the deterministic verdict of tool authorization.
type AuthDecision string

const (
	// AuthAllow permits tool exposure or execution.
	AuthAllow AuthDecision = "allow"
	// AuthDeny rejects tool exposure or execution.
	AuthDeny AuthDecision = "deny"
	// AuthAsk requires explicit human or host approval before execution.
	AuthAsk AuthDecision = "ask"
)

// AuthRequest carries the trusted identity, authority envelope, tool metadata,
// and optional arguments for authorization evaluation. Args is nil during Layer 1
// assembly/step filtering and non-nil during Layer 2 invocation checks.
type AuthRequest struct {
	Principal Principal
	Scope     AuthorityScope
	Tool      string
	Meta      ToolMetadata
	Args      map[string]any
}

// AuthResult reports the verdict and policy provenance of an authorization check.
type AuthResult struct {
	Decision      AuthDecision `json:"decision"`
	Reason        string       `json:"reason,omitempty"`
	PolicyID      string       `json:"policy_id,omitempty"`
	PolicyVersion string       `json:"policy_version,omitempty"`
}

// AuthorizationProvider evaluates tool exposure (Layer 1) and invocation
// authorization (Layer 2) from one consistent policy source.
type AuthorizationProvider interface {
	AuthorizeTool(ctx context.Context, req AuthRequest) (AuthResult, error)
}

// AuthorizationFunc adapts an ordinary function to AuthorizationProvider.
type AuthorizationFunc func(ctx context.Context, req AuthRequest) (AuthResult, error)

// AuthorizeTool calls f(ctx, req).
func (f AuthorizationFunc) AuthorizeTool(ctx context.Context, req AuthRequest) (AuthResult, error) {
	return f(ctx, req)
}

type (
	principalKey      struct{}
	authorityScopeKey struct{}
)

// WithPrincipal returns a context carrying a copy of the trusted principal.
// Authorization requests and observation events read it from there.
func WithPrincipal(ctx context.Context, p Principal) context.Context {
	return context.WithValue(ctx, principalKey{}, p.Clone())
}

// PrincipalFrom returns a copy of the principal bound by WithPrincipal.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	p, ok := ctx.Value(principalKey{}).(Principal)
	return p.Clone(), ok
}

// WithAuthorityScope returns a context carrying a copy of the authority scope
// that authorization requests evaluate against.
func WithAuthorityScope(ctx context.Context, s AuthorityScope) context.Context {
	return context.WithValue(ctx, authorityScopeKey{}, s.Clone())
}

// AuthorityScopeFrom returns a copy of the scope bound by WithAuthorityScope.
func AuthorityScopeFrom(ctx context.Context) (AuthorityScope, bool) {
	s, ok := ctx.Value(authorityScopeKey{}).(AuthorityScope)
	return s.Clone(), ok
}
