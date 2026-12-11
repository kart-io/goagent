package refund

import agentErrors "github.com/kart-io/goagent/errors"

// ErrRefundNotFound reports that no refund record exists for the requested key.
var ErrRefundNotFound = agentErrors.New(agentErrors.KindNotFound, "refund record not found")
