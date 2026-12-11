package constants

import "time"

// Durable model and inbox policy. Changing the resend count fails the policy
// check of existing runs. DefaultModelResendAttempts is the default total send
// count for interrupted model turns (2 resends via LoopConfig.InterruptedModelResends);
// DefaultInboxWriteTimeout is the LoopConfig.PersistTimeout default.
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
