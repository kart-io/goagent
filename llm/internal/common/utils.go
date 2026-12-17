package common

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"
	"time"

	agentErrors "github.com/kart-io/goagent/errors"
	agentllm "github.com/kart-io/goagent/llm"
)

// RetryAfterDuration parses a Retry-After header given as seconds or an HTTP
// date; missing, unparsable, or already-expired values all return 0, meaning
// none was given.
func RetryAfterDuration(header string, now time.Time) time.Duration {
	if seconds, err := strconv.ParseInt(strings.TrimSpace(header), 10, 64); err == nil {
		return time.Duration(min(max(seconds, 0), math.MaxInt64/int64(time.Second))) * time.Second
	}
	if at, err := http.ParseTime(header); err == nil {
		return max(at.Sub(now), 0)
	}
	return 0
}

// GenerateCallID generates a cryptographically secure unique ID for tool calls
func GenerateCallID() string {
	// Use crypto/rand for secure random number generation
	b := make([]byte, 8)
	if _, err := rand.Read(b); err != nil {
		// Fallback to timestamp-based ID if crypto/rand fails
		// wallclock: 调用 ID 只求唯一，不参与业务时间。
		return fmt.Sprintf("call_%d", time.Now().UnixNano())
	}
	// wallclock: 调用 ID 只求唯一，不参与业务时间。
	return fmt.Sprintf("call_%d_%s", time.Now().UnixNano(), hex.EncodeToString(b))
}

// IsRetryable prefers the provider's recovery information; only when that is
// missing does it fall back to the existing framework codes.
func IsRetryable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return false
	}
	var providerErr *agentllm.ProviderError
	if errors.As(err, &providerErr) {
		return agentllm.ClassifyError(err).Retryable
	}

	return agentErrors.IsRetryable(err)
}
