package constants

import "time"

// Durable model and inbox policy. Changing the resend count fails the policy
// check of existing runs. DefaultModelResendAttempts is the former default total
// send count for interrupted model turns; the framework no longer resends by
// default. Set LoopConfig.InterruptedModelResends to DefaultModelResendAttempts - 1
// to keep it. DefaultInboxWriteTimeout is the LoopConfig.PersistTimeout default.
const (
	DefaultModelResendAttempts = 3
	DefaultInboxWriteTimeout   = 5 * time.Second
	// MaxModelRetryAfter bounds how long a turn lock is held waiting for the
	// server to recover.
	MaxModelRetryAfter = time.Minute
	// Backoff for transient request errors, separate from provider SDK retries.
	DefaultTransientRetryBaseDelay = 500 * time.Millisecond
	DefaultTransientRetryMaxDelay  = 8 * time.Second
)
