package middleware

import agentErrors "github.com/kart-io/goagent/errors"

// ErrCircuitOpen reports that the circuit breaker is open and rejecting requests.
var ErrCircuitOpen = agentErrors.New(agentErrors.KindUnavailable, "circuit breaker is open")
