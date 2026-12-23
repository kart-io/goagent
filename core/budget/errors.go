package budget

import (
	"errors"

	agentErrors "github.com/kart-io/goagent/errors"
)

var (
	// ErrModelBudgetExceeded reports that the root model/tool request budget is exhausted.
	ErrModelBudgetExceeded = agentErrors.New(agentErrors.KindRateLimited, "root model request budget exceeded")
	// ErrAgentCallLimit reports that a lineage would exceed MaxAgentCalls.
	ErrAgentCallLimit = agentErrors.New(agentErrors.KindRateLimited, "Agent 调用数超过上限")
	// ErrLineageBudgetExceeded reports that a reservation or agent call would
	// exceed a Config.LineageLimits branch limit.
	ErrLineageBudgetExceeded = agentErrors.New(agentErrors.KindRateLimited, "分支预算额度已用完")
	// ErrPoolBudgetExceeded reports that a reservation would exceed the shared budget pool.
	ErrPoolBudgetExceeded = agentErrors.New(agentErrors.KindRateLimited, "共享预算池额度已用完")
	// ErrBudgetFrozen reports that the shared budget pool is frozen and admits no new reservation.
	ErrBudgetFrozen = agentErrors.New(agentErrors.KindRateLimited, "共享预算池已冻结")
	// ErrReservationExists reports that a reservation key has already been recorded.
	ErrReservationExists = agentErrors.New(agentErrors.KindAlreadyExists, "model request reservation already exists")
	// ErrDeadlineReached reports that the root deadline has passed by the
	// controller's clock. Errors carrying it also match context.DeadlineExceeded.
	ErrDeadlineReached = agentErrors.New(agentErrors.KindTimeout, "根预算截止时间已到")
	// ErrTokenEstimateRequired reports that a token limit requires a host estimator.
	ErrTokenEstimateRequired = agentErrors.New(agentErrors.KindInvalidInput, "token limit requires a host estimate")
)

// IsBudgetStop reports whether err carries a budget stop signal that must end
// the run instead of being handed back to the model.
func IsBudgetStop(err error) bool {
	return errors.Is(err, ErrModelBudgetExceeded) || errors.Is(err, ErrAgentCallLimit) || errors.Is(err, ErrLineageBudgetExceeded) || errors.Is(err, ErrPoolBudgetExceeded) || errors.Is(err, ErrBudgetFrozen)
}
