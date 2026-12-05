package evaluation

import agentErrors "github.com/kart-io/goagent/errors"

// ErrEvaluationBudgetExceeded reports that the evaluation budget has been exhausted.
var ErrEvaluationBudgetExceeded = agentErrors.New(agentErrors.KindRateLimited, "evaluation budget exhausted")
