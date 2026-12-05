package core

import (
	"context"
	"errors"

	agentErrors "github.com/kart-io/goagent/errors"
)

// FailureArtifact is a serializable record of one failed unit of work, such as
// a parallel branch or a supervisor member. Branch names the unit, Code is the
// framework error code, and Attempt counts from 1.
type FailureArtifact struct {
	Branch  string `json:"branch"`
	Code    string `json:"code"`
	Message string `json:"message"`
	Attempt int    `json:"attempt"`
}

// NewFailureArtifact describes err for branch. Context cancellation and
// deadline errors map to CONTEXT_CANCELED and CONTEXT_TIMEOUT.
func NewFailureArtifact(branch string, err error, attempt int) FailureArtifact {
	code := agentErrors.KindOf(err)
	switch {
	case errors.Is(err, context.Canceled):
		code = agentErrors.KindCanceled
	case errors.Is(err, context.DeadlineExceeded):
		code = agentErrors.KindTimeout
	}
	return FailureArtifact{Branch: branch, Code: string(code), Message: err.Error(), Attempt: attempt}
}

// Err rebuilds an error carrying the artifact's code and message, for failures
// restored from a checkpoint.
func (f FailureArtifact) Err() error {
	return agentErrors.New(agentErrors.Kind(f.Code), f.Message)
}
