package parsers

import agentErrors "github.com/kart-io/goagent/errors"

var (
	// ErrParseFailed reports a general output parsing failure.
	ErrParseFailed = agentErrors.New(agentErrors.KindInternal, "failed to parse output")
	// ErrInvalidFormat reports that the output does not match the expected format.
	ErrInvalidFormat = agentErrors.New(agentErrors.KindInvalidInput, "invalid output format")
	// ErrMissingField reports that a required structured output field is missing.
	ErrMissingField = agentErrors.New(agentErrors.KindInvalidInput, "missing required field")
	// ErrTypeConversion reports a type conversion failure during parsing.
	ErrTypeConversion = agentErrors.New(agentErrors.KindInvalidInput, "type conversion failed")
	// ErrNoParsers reports that no output parsers were configured.
	ErrNoParsers = agentErrors.New(agentErrors.KindInvalidConfig, "no parsers configured")
)
