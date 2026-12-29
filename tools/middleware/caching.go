package middleware

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kart-io/goagent/cache"
	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/logging"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/internal/snapshot"
	"github.com/kart-io/goagent/tools"
)

// ResultCache stores tool results for the caching middleware. Values are the
// middleware's own *interfaces.ToolOutput copies, so an in-process cache is
// required; any cache.Cache satisfies it.
type ResultCache interface {
	// Get returns a non-nil error when the key is absent.
	Get(ctx context.Context, key string) (any, error)
	Set(ctx context.Context, key string, value any, ttl time.Duration) error
}

// CachingConfig is the caching middleware configuration.
type CachingConfig struct {
	// ReadOnlyTools names the tools the host confirms as read-only; only their
	// results are cached. A tool's own ReadOnly claim is ignored.
	ReadOnlyTools []string `json:"read_only_tools,omitempty"`
	// Store holds cached results; when nil a built-in in-memory cache is used.
	Store ResultCache `json:"-"`
	// TTL is how long a cached result stays valid; 0 means it never expires
	// (it previously meant 5 minutes).
	TTL time.Duration `json:"ttl"`
	// MaxEntries caps the built-in cache used when Store is nil; 0 means no
	// cap (it previously meant 10000). Set it when keys come from model input,
	// otherwise memory grows with every distinct argument set.
	MaxEntries int `json:"max_entries,omitzero"`
	// KeyFunc derives the cache key from the tool name and arguments; an empty
	// key means the call is not cached.
	KeyFunc func(string, map[string]interface{}) string `json:"-"`
	// ContextLogger receives cache hits, misses and write failures; nil
	// disables logging.
	ContextLogger logging.Logger `json:"-"`
}

// CachingOption is a caching middleware option.
type CachingOption func(*CachingConfig)

// WithReadOnlyTools confirms tools as cacheable; see
// CachingConfig.ReadOnlyTools.
func WithReadOnlyTools(names ...string) CachingOption {
	return func(cfg *CachingConfig) {
		cfg.ReadOnlyTools = append(cfg.ReadOnlyTools, names...)
	}
}

// WithResultCache sets the result store; see CachingConfig.Store.
func WithResultCache(c ResultCache) CachingOption {
	return func(cfg *CachingConfig) {
		cfg.Store = c
	}
}

// WithTTL sets the cache expiration time.
func WithTTL(ttl time.Duration) CachingOption {
	return func(cfg *CachingConfig) {
		cfg.TTL = ttl
	}
}

// WithCacheMaxEntries caps the built-in cache; see CachingConfig.MaxEntries.
func WithCacheMaxEntries(n int) CachingOption {
	return func(cfg *CachingConfig) {
		cfg.MaxEntries = n
	}
}

// WithCacheKeyFunc sets the cache key generation function.
func WithCacheKeyFunc(f func(string, map[string]interface{}) string) CachingOption {
	return func(cfg *CachingConfig) {
		cfg.KeyFunc = f
	}
}

// WithCacheContextLogger sets the logger, typically a *slog.Logger or a
// *slogx.Logger.
func WithCacheContextLogger(logger logging.Logger) CachingOption {
	return func(cfg *CachingConfig) {
		cfg.ContextLogger = logger
	}
}

// cachingStats 统计信息
type cachingStats struct {
	Hits   atomic.Int64
	Misses atomic.Int64
}

// CachingMiddleware caches tool call results (functional implementation).
//
// It improves performance and avoids repeated computation by caching
// successful tool execution results, using a configurable TTL (time to live)
// and cache key generation function.
//
// Only tools listed in CachingConfig.ReadOnlyTools are cached; other tools are
// passed through, since replaying a write's result would skip the
// write. A call with neither a session ID (tools.WithSessionID) nor a
// ToolInput.CallerID is also passed through: its caller cannot be told apart,
// so its result must not be shared. Pass-through calls count neither hits nor
// misses.
//
// Example:
//
//	cachingMW := Caching(
//	    WithReadOnlyTools("lookup_order"),
//	    WithResultCache(myCache),
//	    WithTTL(10 * time.Minute),
//	)
//	wrappedTool := middleware.Wrap(myTool, cachingMW)
type CachingMiddleware struct {
	config *CachingConfig
	stats  *cachingStats
}

// NewCachingMiddleware creates a new caching middleware.
//
// Parameters:
//   - opts: configuration options
//
// Returns:
//   - *CachingMiddleware: the caching middleware instance
func NewCachingMiddleware(opts ...CachingOption) *CachingMiddleware {
	cfg := &CachingConfig{
		KeyFunc: defaultCacheKeyFunc,
	}

	for _, opt := range opts {
		opt(cfg)
	}

	if cfg.Store == nil {
		cfg.Store = cache.NewSimpleCache(cfg.TTL, cache.WithoutBackgroundCleanup(), cache.WithMaxEntries(cfg.MaxEntries))
	}
	if cfg.KeyFunc == nil {
		cfg.KeyFunc = defaultCacheKeyFunc
	}
	return &CachingMiddleware{
		config: cfg,
		stats:  &cachingStats{},
	}
}

// Wrap implements functional middleware wrapping.
//
// It returns a new ToolInvoker that returns the cached result directly on a
// cache hit without calling the actual tool, avoiding unnecessary computation.
// Wrapping a tool already governed by tools.Dispatcher panics with
// errors.KindInvalidConfig because cache hits would bypass authorization,
// revocation, taint approval, budget and audit; wrap the raw tool first and
// register the cached tool with the Dispatcher instead.
func (m *CachingMiddleware) Wrap(tool interfaces.Tool, next ToolInvoker) ToolInvoker {
	if execscope.IsDispatched(tool) {
		panic(agentErrors.Newf(agentErrors.KindInvalidConfig, "工具 %q 已由 Dispatcher 治理，不能在外层包装缓存中间件（请先缓存工具再注册进 Dispatcher）", tool.Name()))
	}
	if !slices.Contains(m.config.ReadOnlyTools, tool.Name()) {
		return next
	}
	return func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		if input == nil {
			return next(ctx, input)
		}
		key := m.config.KeyFunc(tool.Name(), input.Args)
		if key == "" {
			return next(ctx, input)
		}
		cacheKey, scoped := scopedKey(ctx, input, key)
		if !scoped {
			return next(ctx, input)
		}

		// 尝试从缓存获取
		if result, ok := m.cachedOutput(ctx, cacheKey); ok {
			// 缓存命中
			m.stats.Hits.Add(1)

			if l := m.config.ContextLogger; l != nil {
				l.DebugContext(
					ctx,
					"工具缓存命中",
					"tool", tool.Name(),
					"cacheKey", cacheKey,
					"hits", m.stats.Hits.Load(),
					"misses", m.stats.Misses.Load(),
				)
			}

			// 添加缓存命中标记
			result.Metadata["cache_hit"] = true
			result.Metadata["cached"] = true

			return result, nil // 直接返回缓存结果，不调用 next
		}

		// 缓存未命中
		m.stats.Misses.Add(1)
		if l := m.config.ContextLogger; l != nil {
			l.DebugContext(
				ctx,
				"工具缓存未命中",
				"tool", tool.Name(),
				"cacheKey", cacheKey,
			)
		}

		// 调用实际工具
		output, err := next(ctx, input)
		if err != nil {
			return output, err
		}

		if output == nil {
			return nil, agentErrors.New(agentErrors.KindInternal, "工具返回空结果")
		}
		// 如果执行成功，缓存结果
		if output.Success {
			cachedOutput, copyErr := cloneToolOutput(output)
			if copyErr != nil {
				return output, nil
			} // 业务结果仍交付，不缓存无法隔离的资源对象。
			// 仅删除已隔离副本的临时键，不能再次插入原响应的可变引用。
			for k := range cachedOutput.Metadata {
				if strings.HasPrefix(k, "__") {
					delete(cachedOutput.Metadata, k)
				}
			}

			// 存储到缓存
			stored := false
			if err := m.config.Store.Set(ctx, cacheKey, cachedOutput, m.config.TTL); err != nil {
				if l := m.config.ContextLogger; l != nil {
					l.WarnContext(
						ctx,
						"缓存设置失败",
						"tool", tool.Name(),
						"error", err,
					)
				}
			} else {
				stored = true
			}

			// 添加缓存存储标记
			if output.Metadata == nil {
				output.Metadata = make(map[string]interface{})
			}
			output.Metadata["cache_hit"] = false
			output.Metadata["cache_stored"] = stored
		}

		return output, nil
	}
}

// GetStats returns cache statistics (for testing and monitoring).
func (m *CachingMiddleware) GetStats() (hits, misses int64) {
	return m.stats.Hits.Load(), m.stats.Misses.Load()
}

// Caching returns the caching middleware function (simplified interface).
//
// Parameters:
//   - opts: configuration options
//
// Returns:
//   - ToolMiddlewareFunc: the middleware function
func Caching(opts ...CachingOption) ToolMiddlewareFunc {
	middleware := NewCachingMiddleware(opts...)
	return middleware.Wrap
}

// defaultCacheKeyFunc 是默认的缓存键生成函数
//
// 格式: tool:<tool_name>:<完整 sha256(args)>
//
// 示例格式: tool:calculator:<64个十六进制字符>
// 参数无法序列化或含非法 UTF-8 时返回空键，本次调用不缓存。
func defaultCacheKeyFunc(toolName string, args map[string]interface{}) string {
	// 过滤掉内部元数据
	filtered := make(map[string]interface{})
	for k, v := range args {
		if len(k) < 2 || k[:2] != "__" {
			filtered[k] = v
		}
	}

	// 序列化参数
	data, err := json.Marshal(filtered)
	if err != nil {
		return ""
	}
	// 非法 UTF-8 会被替换成 U+FFFD，不同参数得到相同字节；原文本来就含 U+FFFD 时同样不缓存，只损失一次命中。
	if bytes.Contains(data, []byte(`\ufffd`)) || bytes.Contains(data, []byte("\uFFFD")) {
		return ""
	}

	// 计算 SHA256 哈希
	hash := sha256.Sum256(data)
	hashStr := hex.EncodeToString(hash[:])

	// 保留完整摘要，避免短键碰撞复用另一组参数的结果。
	return "tool:" + toolName + ":" + hashStr
}

// scopedKey 把租户、主体、会话与调用者并入缓存键：工具结果可能依赖调用者身份，不同租户/会话或调用者以相同参数调用不共享结果。
// 自定义 KeyFunc 同样经过它，KeyFunc 只决定作用域内的键。全部作用域字段为空时无法区分调用方，返回 false，不缓存。
func scopedKey(ctx context.Context, input *interfaces.ToolInput, key string) (string, bool) {
	session := tools.SessionIDFrom(ctx)
	principal, _ := interfaces.PrincipalFrom(ctx)
	if session == "" && input.CallerID == "" && principal.Subject == "" {
		return "", false
	}
	material := fmt.Sprintf("%d:%s\x00%d:%s\x00%d:%s\x00%d:%s\x00%s",
		len(principal.TenantID), principal.TenantID,
		len(principal.Subject), principal.Subject,
		len(principal.DelegationChain), strings.Join(principal.DelegationChain, "\x00"),
		len(session), session,
		input.CallerID,
	)
	scope := sha256.Sum256([]byte(material))
	return hex.EncodeToString(scope[:16]) + ":" + key, true
}

// cloneToolOutput 隔离所有业务字段，保留具体 Go 类型。
func cloneToolOutput(out *interfaces.ToolOutput) (*interfaces.ToolOutput, error) {
	cloned, err := snapshot.Clone(out)
	if err != nil {
		return nil, err
	}
	result := cloned.(*interfaces.ToolOutput)
	if result.Metadata == nil {
		result.Metadata = make(map[string]any)
	}
	return result, nil
}

// cachedOutput 将共享缓存中的非本组件数据视为未命中，异常缓存不阻断真实工具。
func (m *CachingMiddleware) cachedOutput(ctx context.Context, key string) (*interfaces.ToolOutput, bool) {
	value, err := m.config.Store.Get(ctx, key)
	if err != nil {
		return nil, false
	}
	out, ok := value.(*interfaces.ToolOutput)
	if !ok || out == nil {
		return nil, false
	}
	copy, err := cloneToolOutput(out)
	return copy, err == nil
}
