package usage

import (
	"math"

	agentErrors "github.com/kart-io/goagent/errors"
)

// Supported reasoning effort levels.
const (
	EffortNone    = "none"
	EffortMinimal = "minimal"
	EffortLow     = "low"
	EffortMedium  = "medium"
	EffortHigh    = "high"
	EffortXHigh   = "xhigh"
	EffortMax     = "max"
)

// ReasoningConfig is an explicit request setting, never an inferred server
// default or a claim that two providers apply equivalent reasoning policies.
// BudgetSet preserves an explicit zero budget; -1 requests a dynamic budget.
type ReasoningConfig struct {
	Effort       string `json:"effort,omitempty"`
	BudgetTokens int    `json:"budget_tokens,omitzero"`
	BudgetSet    bool   `json:"budget_set,omitzero"`
}

// Validate rejects unknown efforts, budgets outside [-1, MaxInt32], a nonzero
// budget without BudgetSet, and an effort combined with a budget.
func (c ReasoningConfig) Validate() error {
	if c.BudgetSet && (c.BudgetTokens < -1 || int64(c.BudgetTokens) > math.MaxInt32) {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "invalid thinking budget")
	}
	if !c.BudgetSet && c.BudgetTokens != 0 {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "thinking budget requires BudgetSet")
	}
	if c.BudgetSet && c.Effort != "" {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "reasoning effort and thinking budget are mutually exclusive")
	}
	switch c.Effort {
	case "", EffortNone, EffortMinimal, EffortLow, EffortMedium, EffortHigh, EffortXHigh, EffortMax:
	default:
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "invalid reasoning effort")
	}
	return nil
}

// Clone copies explicit settings so mutable request hooks cannot change defaults.
func (c *ReasoningConfig) Clone() *ReasoningConfig {
	if c == nil {
		return nil
	}
	copy := *c
	return &copy
}
