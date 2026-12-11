package tools

import (
	"time"

	"github.com/kart-io/goagent/interfaces"
)

// DispatchGovernance is a configuration snapshot without callbacks or resource
// references; it does not mean any specific business call is authorized.
type DispatchGovernance struct {
	ToolNames                                          []string
	AuthorizationConfigured, PipelineConfigured        bool
	MaxConcurrency, MaxAdmissionConcurrency, MaxQueued int
	Timeout                                            time.Duration
	// Tools holds each tool's effective metadata, after MetadataOverrides
	// and the Remote default are applied.
	Tools map[string]interfaces.ToolMetadata
}

// Governance returns an independent configuration snapshot of the dispatcher.
func (d *Dispatcher) Governance() DispatchGovernance {
	if d == nil {
		return DispatchGovernance{}
	}
	metas := make(map[string]interfaces.ToolMetadata, len(d.names))
	for _, name := range d.names {
		metas[name] = d.describe(d.entries[name])
	}
	return DispatchGovernance{Tools: metas, ToolNames: append([]string(nil), d.names...), AuthorizationConfigured: d.config.Authorization != nil, PipelineConfigured: d.config.Pipeline != nil, MaxConcurrency: d.config.MaxConcurrency, MaxAdmissionConcurrency: d.config.MaxAdmissionConcurrency, MaxQueued: d.config.MaxQueued, Timeout: d.config.Timeout}
}
