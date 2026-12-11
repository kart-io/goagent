package interfaces

import (
	"context"
	"maps"
)

// AcceptanceStatus reports the outcome of an external acceptance probe.
type AcceptanceStatus string

const (
	// AcceptancePassed confirms external state matches expected business invariants.
	AcceptancePassed AcceptanceStatus = "passed"
	// AcceptanceFailed reports an explicit mismatch or missing external effect.
	AcceptanceFailed AcceptanceStatus = "failed"
	// AcceptanceInconclusive reports that verification could not be completed.
	AcceptanceInconclusive AcceptanceStatus = "inconclusive"
)

// AcceptanceRequest provides execution context and candidate output for
// consumer-side external acceptance verification.
type AcceptanceRequest struct {
	Principal   Principal      `json:"principal"`
	RunID       string         `json:"run_id,omitempty"`
	SessionID   string         `json:"session_id,omitempty"`
	GoalID      string         `json:"goal_id,omitempty"`
	OutcomeKey  string         `json:"outcome_key,omitempty"`
	Output      any            `json:"output,omitempty"`
	Metadata    map[string]any `json:"metadata,omitempty"`
	ReceiptRefs []string       `json:"receipt_refs,omitempty"`
}

// AcceptanceResult captures verifiable external evidence beyond exit codes or
// model self-assessments.
type AcceptanceResult struct {
	Status     AcceptanceStatus `json:"status"`
	Reason     string           `json:"reason,omitempty"`
	ReceiptRef string           `json:"receipt_ref,omitempty"`
	Evidence   map[string]any   `json:"evidence,omitempty"`
}

// Clone returns an independent copy of the acceptance result.
func (r AcceptanceResult) Clone() AcceptanceResult {
	r.Evidence = maps.Clone(r.Evidence)
	return r
}

// ExternalAcceptanceProbe verifies business success from outside the agent
// boundary (for example, post-write readback, API verification, or diff checks).
type ExternalAcceptanceProbe interface {
	Probe(ctx context.Context, req AcceptanceRequest) (AcceptanceResult, error)
}
