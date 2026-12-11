package cache

import agentErrors "github.com/kart-io/goagent/errors"

var (
	// ErrCacheMiss reports that the requested key is not present in the cache.
	ErrCacheMiss = agentErrors.New(agentErrors.KindNotFound, "cache miss")
	// ErrCacheDisabled reports that caching is disabled by configuration.
	ErrCacheDisabled = agentErrors.New(agentErrors.KindInvalidConfig, "cache is disabled")
)
