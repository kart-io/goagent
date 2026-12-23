package constants

import "time"

// Timeouts.
const (
	DefaultSessionCleanupTimeout = 5 * time.Second
	// DefaultUsageHookTimeout bounds one budget usage statistics query plus
	// hook call when the caller does not choose a timeout.
	DefaultUsageHookTimeout = 5 * time.Second
	// DefaultImageGenerationTimeout bounds one image generation request when
	// the caller does not supply an HTTP client.
	DefaultImageGenerationTimeout = 60 * time.Second
)

// Per-layer defaults. Each layer has its own name even when values coincide.
const (
	// DefaultClientMaxTokens is no longer sent by default (0 omits max_tokens);
	// it is only the default for Anthropic's required max_tokens.
	DefaultClientMaxTokens    = 2000
	DefaultDispatcherAttempts = 3
	// DefaultImageTokens is the estimated token count of one attached image
	// when compaction is not given one.
	DefaultImageTokens = 1500
)
