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
	AllowedTools []string `json:"allowed_tools,omitempty"`
	DeniedTools  []string `json:"denied_tools,omitempty"`
	// ResourceScopes maps host-defined resource scope keys to permitted values.
	// Within the kernel it is enforced by the Dispatcher writeback gate
	// (ScopeKey/ScopePath) and forwarded to host Authorization providers;
	// ordinary tools without writeback rules or host policy checks do not
	// automatically enforce it.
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
// tighten capabilities, never widen them. Resource keys already constrained by
// the parent keep the parent value; child may add keys or fill empty values.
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
	restricted := len(s.AllowedTools) > 0 || len(child.AllowedTools) > 0
	allowed := slices.DeleteFunc(slices.Clone(out.AllowedTools), func(t string) bool {
		return slices.Contains(out.DeniedTools, t)
	})
	if restricted && len(allowed) == 0 {
		// 空允许列表表示不限，交集为空时改为保留原列表并全部拒绝，表达“一个都不允许”。
		if len(s.AllowedTools) > 0 {
			allowed = slices.Clone(s.AllowedTools)
		} else {
			allowed = slices.Clone(child.AllowedTools)
		}
		out.DeniedTools = mergeUniqueStrings(out.DeniedTools, allowed)
	}
	out.AllowedTools = allowed
	for k, v := range child.ResourceScopes {
		if out.ResourceScopes == nil {
			out.ResourceScopes = make(map[string]string, len(child.ResourceScopes))
		}
		if out.ResourceScopes[k] == "" {
			out.ResourceScopes[k] = v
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
	// 未知等级在 AllowsDanger 中拒绝一切，保留它才不会放宽。
	if !okA {
		return a
	}
	if !okB {
		return b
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
// TaintedBy lists the untrusted sources already read in this run; when it is
// non-empty the Dispatcher asks for approval before a tool that is not
// ReadOnly runs, whatever the provider decides, so a provider only needs it to
// deny outright.
type AuthRequest struct {
	Principal Principal
	Scope     AuthorityScope
	Tool      string
	Meta      ToolMetadata
	Args      map[string]any
	TaintedBy []string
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

// AuthorityBindingError reports why BindAuthority refused a binding. Field
// names the Principal or AuthorityScope field that would have been widened.
type AuthorityBindingError struct {
	Field  string
	Reason string
}

// Error implements error.
func (e *AuthorityBindingError) Error() string {
	return "interfaces: authority binding rejected: " + e.Field + " " + e.Reason
}

// ErrorKindName classifies authority binding rejection as permission_denied
// without importing the errors package from Layer 0 interfaces (G-23).
func (*AuthorityBindingError) ErrorKindName() string { return "permission_denied" }

// IsFault implements errors.Fault, reporting that an authority binding
// rejection is an expected caller/policy denial rather than a system fault.
func (*AuthorityBindingError) IsFault() bool { return false }

type authorityBinding struct {
	principal Principal
	scope     AuthorityScope
}

type authorityKey struct{}

// BindAuthority returns a context carrying copies of the trusted principal and
// authority scope. The first binding in a context chain is the root; any later
// binding must be within the bound one: Subject, TenantID, Environment and
// AgentVersion stay equal, Roles form a subset, DelegationChain only appends,
// and s must satisfy the same tightening rules Narrow produces. A widening
// binding returns *AuthorityBindingError and leaves ctx unchanged.
func BindAuthority(ctx context.Context, p Principal, s AuthorityScope) (context.Context, error) {
	if !p.Valid() {
		return nil, &AuthorityBindingError{Field: "Principal.Subject", Reason: "must be non-empty"}
	}
	if parent, ok := ctx.Value(authorityKey{}).(authorityBinding); ok {
		if err := principalWithin(parent.principal, p); err != nil {
			return nil, err
		}
		if err := scopeWithin(parent.scope, s); err != nil {
			return nil, err
		}
	}
	return context.WithValue(ctx, authorityKey{}, authorityBinding{principal: p.Clone(), scope: s.Clone()}), nil
}

// PrincipalFrom returns a copy of the principal bound by BindAuthority.
func PrincipalFrom(ctx context.Context) (Principal, bool) {
	b, ok := ctx.Value(authorityKey{}).(authorityBinding)
	return b.principal.Clone(), ok
}

// AuthorityScopeFrom returns a copy of the scope bound by BindAuthority.
func AuthorityScopeFrom(ctx context.Context) (AuthorityScope, bool) {
	b, ok := ctx.Value(authorityKey{}).(authorityBinding)
	return b.scope.Clone(), ok
}

func principalWithin(parent, child Principal) error {
	for _, f := range []struct {
		name      string
		old, next string
	}{
		{"Principal.Subject", parent.Subject, child.Subject},
		{"Principal.TenantID", parent.TenantID, child.TenantID},
		{"Principal.Environment", parent.Environment, child.Environment},
		{"Principal.AgentVersion", parent.AgentVersion, child.AgentVersion},
	} {
		if f.old != f.next {
			return &AuthorityBindingError{Field: f.name, Reason: "must not change"}
		}
	}
	for _, r := range child.Roles {
		if !slices.Contains(parent.Roles, r) {
			return &AuthorityBindingError{Field: "Principal.Roles", Reason: "must be a subset of the bound roles"}
		}
	}
	if len(child.DelegationChain) < len(parent.DelegationChain) || !slices.Equal(parent.DelegationChain, child.DelegationChain[:len(parent.DelegationChain)]) {
		return &AuthorityBindingError{Field: "Principal.DelegationChain", Reason: "may only append to the bound chain"}
	}
	return nil
}

func scopeWithin(parent, child AuthorityScope) error {
	if len(parent.AllowedTools) > 0 {
		if len(child.AllowedTools) == 0 {
			return &AuthorityBindingError{Field: "AuthorityScope.AllowedTools", Reason: "must not drop the bound allow list"}
		}
		for _, t := range child.AllowedTools {
			if !slices.Contains(parent.AllowedTools, t) {
				return &AuthorityBindingError{Field: "AuthorityScope.AllowedTools", Reason: "must be a subset of the bound allow list"}
			}
		}
	}
	for _, t := range parent.DeniedTools {
		// Narrow 丢弃空名，空名工具本就被 AllowsTool 拒绝，不要求保留。
		if t != "" && !slices.Contains(child.DeniedTools, t) {
			return &AuthorityBindingError{Field: "AuthorityScope.DeniedTools", Reason: "must keep every bound denial"}
		}
	}
	if parent.MaxRiskLevel != "" && !riskWithin(parent.MaxRiskLevel, child.MaxRiskLevel) {
		return &AuthorityBindingError{Field: "AuthorityScope.MaxRiskLevel", Reason: "must not exceed the bound risk cap"}
	}
	if parent.ExpiresAtUnix > 0 && (child.ExpiresAtUnix <= 0 || child.ExpiresAtUnix > parent.ExpiresAtUnix) {
		return &AuthorityBindingError{Field: "AuthorityScope.ExpiresAtUnix", Reason: "must not be later than the bound expiry"}
	}
	for k, v := range parent.ResourceScopes {
		if v != "" && child.ResourceScopes[k] != v {
			return &AuthorityBindingError{Field: "AuthorityScope.ResourceScopes[" + k + "]", Reason: "must keep the bound value"}
		}
	}
	return nil
}

// riskWithin reports whether child caps risk at or below the non-empty parent cap.
// An unknown parent cap rejects everything, so only the same value stays within it.
func riskWithin(parent, child DangerLevel) bool {
	if child == parent {
		return true
	}
	pr, okP := dangerRank(parent)
	cr, okC := dangerRank(child)
	return okP && child != "" && (!okC || cr <= pr)
}
