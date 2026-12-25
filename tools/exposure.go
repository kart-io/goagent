package tools

import (
	"context"
	"slices"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

// ExposureDenial records a tool that AuthorizeExposure removed, with the
// provider's reason and policy provenance.
type ExposureDenial struct {
	Tool          string `json:"tool"`
	Reason        string `json:"reason,omitempty"`
	PolicyID      string `json:"policy_id,omitempty"`
	PolicyVersion string `json:"policy_version,omitempty"`
}

// ExposureAuthorized reports whether AuthorizeExposure consults a provider that
// may deny any of ts: true when ts contains a tool returned by Dispatcher.Tools
// whose Dispatcher has an Authorization provider, or whose merged Danger level
// is unrecognized (which DefaultAuthorizationProvider denies fail-closed).
func ExposureAuthorized(ts []interfaces.Tool) bool {
	for _, t := range ts {
		dt, ok := t.(*dispatchedTool)
		if !ok {
			continue
		}
		if dt.d.config.Authorization != nil {
			return true
		}
		if dt.entry.metadata.Danger != "" && !slices.Contains(dangerLevels, dt.entry.metadata.Danger) {
			return true
		}
	}
	return false
}

// AuthorizeExposure is Layer 1 authorization: before a model request, it asks
// each Dispatcher tool's Authorization provider (the same one that authorizes
// calls) with nil Args, the Principal and AuthorityScope bound to ctx, the
// merged metadata and the taint of the UnifiedState bound to ctx. Tools denied
// are removed and reported in order; Ask keeps the tool, to be approved when
// called. An error, a panic or an unknown decision fails with ACCESS_DENIED.
//
// confirmed holds the host's metadata for tools that do not come from a
// Dispatcher, keyed by tool name and applied as InvokeUngoverned applies it: a
// zero or missing entry means unconfirmed. Dispatcher tools, including those
// wrapped by tools/middleware.Wrap, already carry DispatchConfig.MetadataOverrides and ignore it.
//
// AuthorityScope constraints bound to ctx (AllowedTools, DeniedTools,
// MaxRiskLevel, ExpiresAtUnix) are enforced for all tools. DispatchConfig's
// Authorization provider is consulted only for tools returned by
// Dispatcher.Tools; other tools, including Dispatcher tools wrapped by
// tools/middleware.Wrap, skip provider consultation here. Layer 2 still
// authorizes every call.
func AuthorizeExposure(ctx context.Context, ts []interfaces.Tool, confirmed map[string]MetadataOverride) ([]interfaces.Tool, []ExposureDenial, error) {
	kept := make([]interfaces.Tool, 0, len(ts))
	var denials []ExposureDenial
	for _, t := range ts {
		var name string
		var meta interfaces.ToolMetadata
		dt, isDispatched := t.(*dispatchedTool)
		if isDispatched {
			name = dt.entry.name
			meta = dt.entry.metadata
		} else {
			name = t.Name()
			meta = interfaces.DescribeTool(t)
			// 包装过的 Dispatcher 工具已按 Dispatcher 的登记值治理，只有裸工具在此合并。
			if !execscope.IsDispatched(t) {
				meta = bareMetadata(meta, confirmed[name], name)
			}
		}
		if denied, reason := checkAuthorityScope(ctx, name, meta); denied {
			denials = append(denials, ExposureDenial{Tool: name, Reason: reason, PolicyID: "authority_scope"})
			continue
		}
		if !isDispatched {
			kept = append(kept, t)
			continue
		}
		res, err := dt.d.decide(ctx, dt.entry, nil, runTaint(ctx))
		if err != nil {
			return nil, nil, err
		}
		if res.Decision == interfaces.AuthDeny {
			denials = append(denials, ExposureDenial{Tool: dt.entry.name, Reason: res.Reason, PolicyID: res.PolicyID, PolicyVersion: res.PolicyVersion})
			continue
		}
		kept = append(kept, t)
	}
	return kept, denials, nil
}
