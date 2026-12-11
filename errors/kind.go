// Package errors defines GoAgent's zero-dependency error kernel: 12 orthogonal
// error kinds, behavioral interfaces, a minimal Error wrapper, PanicError, and
// URL/DSN redaction helpers. Domain-specific errors and sentinels live in their
// owning packages.
package errors

// Kind categorizes an error across protocol and observability boundaries.
type Kind string

const (
	// KindInternal marks an unclassified internal system fault.
	KindInternal Kind = "internal"
	// KindInvalidInput marks invalid caller or model input/arguments.
	KindInvalidInput Kind = "invalid_input"
	// KindInvalidConfig marks invalid host/component configuration.
	KindInvalidConfig Kind = "invalid_config"
	// KindNotFound marks a missing resource, tool, session, or record.
	KindNotFound Kind = "not_found"
	// KindAlreadyExists marks a duplicate resource or reservation.
	KindAlreadyExists Kind = "already_exists"
	// KindConflict marks a state, version, lease, or intent conflict.
	KindConflict Kind = "conflict"
	// KindPermissionDenied marks an authentication or authorization refusal.
	KindPermissionDenied Kind = "permission_denied"
	// KindRejected marks an explicit business refusal, wait, or stop signal.
	KindRejected Kind = "rejected"
	// KindRateLimited marks quota, budget, or rate-limit exhaustion.
	KindRateLimited Kind = "rate_limited"
	// KindTimeout marks an operation or request deadline expiration.
	KindTimeout Kind = "timeout"
	// KindUnavailable marks a transient dependency, lock, or transport outage.
	KindUnavailable Kind = "unavailable"
	// KindCanceled marks caller-initiated cancellation.
	KindCanceled Kind = "canceled"
)

// DefaultFault reports whether errors of kind k are treated as system faults
// by default (logged and reported to operators, hidden from public output).
func (k Kind) DefaultFault() bool {
	switch k {
	case KindInvalidInput,
		KindNotFound,
		KindAlreadyExists,
		KindConflict,
		KindPermissionDenied,
		KindRejected,
		KindRateLimited,
		KindCanceled:
		return false
	default:
		return true
	}
}

// DefaultRetryable reports whether errors of kind k are safe to retry by default.
func (k Kind) DefaultRetryable() bool {
	switch k {
	case KindRateLimited, KindTimeout, KindUnavailable:
		return true
	default:
		return false
	}
}
