package cache

import (
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

var (
	// ErrCacheMiss reports that the requested key is not present in the cache.
	ErrCacheMiss = agentErrors.Wrap(interfaces.ErrCacheMiss, agentErrors.KindNotFound, "cache miss")
	// ErrCacheDisabled reports that caching is disabled by configuration.
	ErrCacheDisabled = agentErrors.New(agentErrors.KindInvalidConfig, "cache is disabled")
)
