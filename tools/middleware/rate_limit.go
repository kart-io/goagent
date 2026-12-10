package middleware

import (
	"context"
	"sync"
	"sync/atomic"
	"time"

	"golang.org/x/time/rate"

	"github.com/kart-io/goagent/core/logging"
	"github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// RateLimitConfig is the rate limiting middleware configuration.
type RateLimitConfig struct {
	// QPS is the requests-per-second limit.
	QPS float64 `json:"qps"`
	// Burst is the number of burst requests (token bucket capacity).
	Burst int `json:"burst"`
	// PerTool controls whether limits apply per tool name (false means a
	// global limit).
	PerTool bool `json:"per_tool"`
	// ContextLogger receives rejected calls; nil disables logging.
	ContextLogger logging.Logger `json:"-"`
	// WaitTimeout is the timeout for waiting for a token (0 means do not wait;
	// reject immediately).
	WaitTimeout time.Duration `json:"wait_timeout"`
	// key 由 WithRateLimitKey 设置；用指针保存是为了让 RateLimitConfig 保持可比较。
	key *func(ctx context.Context, input *interfaces.ToolInput) string
}

// RateLimitOption is a rate limiting middleware option.
type RateLimitOption func(*RateLimitConfig)

// WithQPS sets the QPS limit.
func WithQPS(qps float64) RateLimitOption {
	return func(cfg *RateLimitConfig) {
		cfg.QPS = qps
	}
}

// WithBurst sets the burst capacity.
func WithBurst(burst int) RateLimitOption {
	return func(cfg *RateLimitConfig) {
		cfg.Burst = burst
	}
}

// WithPerToolRateLimit enables per-tool-name rate limiting.
func WithPerToolRateLimit() RateLimitOption {
	return func(cfg *RateLimitConfig) {
		cfg.PerTool = true
	}
}

// WithRateLimitContextLogger sets the logger, typically a *slog.Logger or a
// *slogx.Logger.
func WithRateLimitContextLogger(logger logging.Logger) RateLimitOption {
	return func(cfg *RateLimitConfig) {
		cfg.ContextLogger = logger
	}
}

// WithWaitTimeout sets the timeout for waiting for a token.
//
// If set to 0, requests over the limit are rejected immediately without
// waiting. If set to > 0, it waits up to the given time to obtain a token.
func WithWaitTimeout(timeout time.Duration) RateLimitOption {
	return func(cfg *RateLimitConfig) {
		cfg.WaitTimeout = timeout
	}
}

// WithRateLimitKey limits each caller key separately, for example the
// Principal subject or tenant taken from ctx. Calls with the same key, empty
// included, share one quota. Buckets that have refilled completely are
// reclaimed lazily: a sweep runs when a new bucket is needed while the count
// has reached a threshold of at least 1024, twice the buckets left by the
// previous sweep.
// Memory therefore tracks the keys seen within one refill window (Burst/QPS),
// not all keys ever seen.
func WithRateLimitKey(key func(ctx context.Context, input *interfaces.ToolInput) string) RateLimitOption {
	return func(cfg *RateLimitConfig) {
		if key == nil {
			cfg.key = nil
			return
		}
		cfg.key = &key
	}
}

// RateLimitMiddleware rate-limits tool calls (functional implementation).
//
// It uses a token bucket algorithm to limit the tool call rate and supports:
//   - global limiting: all tools share one quota
//   - per-tool limiting: each tool has its own quota
//   - configurable QPS and burst capacity
//   - an optional wait timeout (block or reject immediately)
//
// Example:
//
//	rateLimitMW := RateLimit(
//	    WithQPS(10),           // 10 requests per second
//	    WithBurst(20),         // allow bursts of 20 requests
//	    WithPerToolRateLimit(), // limit each tool independently
//	)
//	wrappedTool := middleware.Wrap(myTool, rateLimitMW)
type RateLimitMiddleware struct {
	config    *RateLimitConfig
	global    *rate.Limiter
	buckets   map[bucketKey]*rate.Limiter
	nextSweep int
	mu        sync.RWMutex
	rejected  atomic.Int64
	allowed   atomic.Int64
}

type bucketKey struct{ tool, caller string }

// minSweepBuckets 是触发回收的最小桶数；回收后阈值翻倍，使回收开销均摊为常数。
const minSweepBuckets = 1024

// NewRateLimitMiddleware creates a new rate limiting middleware.
//
// Parameters:
//   - opts: configuration options
//
// Returns:
//   - *RateLimitMiddleware: the rate limiting middleware instance
func NewRateLimitMiddleware(opts ...RateLimitOption) *RateLimitMiddleware {
	cfg := &RateLimitConfig{
		QPS:         10,    // 默认 10 QPS
		Burst:       20,    // 默认突发 20
		PerTool:     false, // 默认全局限流
		WaitTimeout: 0,     // 默认不等待，直接拒绝
	}

	for _, opt := range opts {
		opt(cfg)
	}

	middleware := &RateLimitMiddleware{
		config:    cfg,
		buckets:   make(map[bucketKey]*rate.Limiter),
		nextSweep: minSweepBuckets,
	}

	// 如果是全局限流，创建全局限流器
	if !cfg.PerTool && cfg.key == nil {
		middleware.global = rate.NewLimiter(rate.Limit(cfg.QPS), cfg.Burst)
	}

	return middleware
}

// getLimiter 获取限流器（全局、按工具或按调用方 key）
func (m *RateLimitMiddleware) getLimiter(ctx context.Context, toolName string, input *interfaces.ToolInput) *rate.Limiter {
	if m.global != nil {
		return m.global
	}
	var key bucketKey
	if m.config.PerTool {
		key.tool = toolName
	}
	if m.config.key != nil {
		key.caller = (*m.config.key)(ctx, input)
	}

	m.mu.RLock()
	limiter, exists := m.buckets[key]
	m.mu.RUnlock()

	if exists {
		return limiter
	}

	m.mu.Lock()
	defer m.mu.Unlock()

	// 双重检查
	if limiter, exists := m.buckets[key]; exists {
		return limiter
	}

	if len(m.buckets) >= m.nextSweep {
		// 补满的桶与新建的桶等价，删掉不改变任何调用方的配额。
		for k, l := range m.buckets {
			if l.Tokens() >= float64(m.config.Burst) {
				delete(m.buckets, k)
			}
		}
		m.nextSweep = max(minSweepBuckets, 2*len(m.buckets))
	}

	limiter = rate.NewLimiter(rate.Limit(m.config.QPS), m.config.Burst)
	m.buckets[key] = limiter
	return limiter
}

// Wrap implements functional middleware wrapping.
//
// It returns a new ToolInvoker that rejects requests when the rate limit is
// exceeded.
func (m *RateLimitMiddleware) Wrap(tool interfaces.Tool, next ToolInvoker) ToolInvoker {
	return func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		limiter := m.getLimiter(ctx, tool.Name(), input)

		// 尝试获取令牌
		var allowed bool
		if m.config.WaitTimeout > 0 {
			// 有等待超时，尝试等待获取令牌
			waitCtx, cancel := context.WithTimeout(ctx, m.config.WaitTimeout)
			defer cancel()

			allowed = limiter.Wait(waitCtx) == nil
			if !allowed && ctx.Err() != nil {
				return nil, ctx.Err()
			}
		} else {
			// 无等待超时，立即检查是否允许
			allowed = limiter.Allow()
		}

		if !allowed {
			// 限流拒绝
			m.rejected.Add(1)

			if l := m.config.ContextLogger; l != nil {
				l.WarnContext(
					ctx,
					"工具调用被限流拒绝",
					"tool", tool.Name(),
					"qps", m.config.QPS,
					"rejected", m.rejected.Load(),
					"allowed", m.allowed.Load(),
				)
			}

			return nil, errors.Newf(errors.KindRateLimited, "rate limit exceeded for tool: %s", tool.Name())
		}

		// 允许请求
		m.allowed.Add(1)

		// 调用下一层
		output, err := next(ctx, input)

		// 添加限流元数据
		if output != nil {
			if output.Metadata == nil {
				output.Metadata = make(map[string]interface{})
			}
			output.Metadata["rate_limited"] = false
		}

		return output, err
	}
}

// GetStats returns rate limiting statistics (for testing and monitoring).
func (m *RateLimitMiddleware) GetStats() (allowed, rejected int64) {
	return m.allowed.Load(), m.rejected.Load()
}

// RateLimit returns the rate limiting middleware function (simplified
// interface).
//
// Parameters:
//   - opts: configuration options
//
// Returns:
//   - ToolMiddlewareFunc: the middleware function
func RateLimit(opts ...RateLimitOption) ToolMiddlewareFunc {
	middleware := NewRateLimitMiddleware(opts...)
	return middleware.Wrap
}
