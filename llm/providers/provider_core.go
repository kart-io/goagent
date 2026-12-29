package providers

import (
	"github.com/kart-io/goagent/core/usage"
	agentllm "github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/internal/common"
)

// providerCore keeps the shared configuration and capability set as named
// fields so that the internal helper methods of llm/internal/common are not
// promoted onto the exported provider types; only the methods below are.
type providerCore struct {
	base *common.BaseProvider
	caps *common.ProviderCapabilities
}

// ModelName returns the configured model name.
func (c providerCore) ModelName() string { return c.base.ModelName() }

// ProviderName returns the provider name as a string.
func (c providerCore) ProviderName() string { return c.base.ProviderName() }

// CacheIdentity identifies the deployment for response caches: provider, base
// URL, configured model and a digest of the configured client-level defaults
// that change the answer. It is empty when no model is configured.
func (c providerCore) CacheIdentity() string { return c.base.CacheIdentity() }

// HasCapability reports whether the provider supports capability.
func (c providerCore) HasCapability(capability agentllm.Capability) bool {
	return c.caps.HasCapability(capability)
}

// Capabilities returns all capabilities the provider supports.
func (c providerCore) Capabilities() []agentllm.Capability { return c.caps.Capabilities() }

// ResolveReasoning returns the reasoning settings for req: the request's own
// settings when present, otherwise a copy of the client default.
func (c providerCore) ResolveReasoning(req *agentllm.CompletionRequest) *usage.ReasoningConfig {
	return c.base.ResolveReasoning(req)
}
