package core

import (
	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

// FailureArtifact is a serializable record of one failed unit of work, such as
// a parallel branch or a supervisor member. Branch names the unit, Code is the
// error's Kind, Message is its public text, and Attempt counts from 1.
// Expected and Retryable carry the classification; their zero values mean a
// non-retryable fault, so artifacts written without them restore as faults.
// Public reports that Message came from errors.PublicMessage; when it is false,
// Message is untrusted: decoding replaces it with "internal error", and so does
// the restored error.
type FailureArtifact struct {
	Branch    string `json:"branch"`
	Code      string `json:"code"`
	Message   string `json:"message"`
	Attempt   int    `json:"attempt"`
	Expected  bool   `json:"expected,omitzero"`
	Retryable bool   `json:"retryable,omitzero"`
	Public    bool   `json:"public,omitzero"`
}

// NewFailureArtifact describes err for branch using errors.KindOf,
// errors.PublicMessage, errors.IsFault and errors.IsRetryable. It never stores
// err.Error(); callers log the diagnostic text themselves. err must not be nil.
func NewFailureArtifact(branch string, err error, attempt int) FailureArtifact {
	return FailureArtifact{
		Branch:    branch,
		Code:      string(agentErrors.KindOf(err)),
		Message:   agentErrors.PublicMessage(err),
		Attempt:   attempt,
		Expected:  !agentErrors.IsFault(err),
		Retryable: agentErrors.IsRetryable(err),
		Public:    true,
	}
}

// UnmarshalJSONFrom decodes with the caller's options. An artifact without the
// public flag, such as one written before the flag existed, gets Message
// "internal error", because that Message may hold the original err.Error().
// It replaces the whole target rather than merging into its existing fields.
func (f *FailureArtifact) UnmarshalJSONFrom(dec *json.Decoder) error {
	type plain FailureArtifact
	var next plain
	if err := json.DecodeNext(dec, &next); err != nil {
		return err
	}
	if !next.Public {
		next.Message = "internal error"
	}
	*f = FailureArtifact(next)
	return nil
}

// Err rebuilds an error from the artifact, for failures restored from a
// checkpoint. errors.KindOf, errors.IsFault, errors.IsRetryable and
// errors.PublicMessage report the same results for it as for the error the
// artifact was built from; its Error() is the public Message, or
// "internal error" when Public is false.
func (f FailureArtifact) Err() error {
	return &restoredFailure{f: f}
}

// restoredFailure 以声明方式携带工件的分类，不保留原错误链。
type restoredFailure struct{ f FailureArtifact }

func (e *restoredFailure) Error() string               { return e.PublicMessage() }
func (e *restoredFailure) ErrorKind() agentErrors.Kind { return agentErrors.Kind(e.f.Code) }
func (e *restoredFailure) IsFault() bool               { return !e.f.Expected }
func (e *restoredFailure) Retryable() bool             { return e.f.Retryable }

// PublicMessage 不信任未标记 Public 的 Message：升级前的检查点在这里存的是 err.Error() 原文。
func (e *restoredFailure) PublicMessage() string {
	if !e.f.Public {
		return "internal error"
	}
	return e.f.Message
}
