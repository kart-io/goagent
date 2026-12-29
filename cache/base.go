package cache

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

// Cache 定义缓存接口
//
// 借鉴 LangChain 的缓存设计，用于缓存 LLM 调用结果
// 减少 API 调用次数，降低成本和延迟
type Cache interface {
	// Get 获取缓存值
	Get(ctx context.Context, key string) (interface{}, error)

	// Set 设置缓存值
	Set(ctx context.Context, key string, value interface{}, ttl time.Duration) error

	// Delete 删除缓存值
	Delete(ctx context.Context, key string) error

	// Clear 清空所有缓存
	Clear(ctx context.Context) error

	// Has 检查键是否存在
	Has(ctx context.Context, key string) (bool, error)

	// GetStats 获取缓存统计信息
	GetStats() CacheStats
}

// CacheStats 缓存统计信息
type CacheStats struct {
	Hits      int64   // 命中次数
	Misses    int64   // 未命中次数
	Sets      int64   // 设置次数
	Deletes   int64   // 删除次数
	Evictions int64   // 驱逐次数
	Size      int64   // 当前大小
	MaxSize   int64   // 最大大小
	HitRate   float64 // 命中率
}

// CacheKeyGenerator 缓存键生成器
type CacheKeyGenerator struct {
	prefix string
}

// NewCacheKeyGenerator 创建键生成器
func NewCacheKeyGenerator(prefix string) *CacheKeyGenerator {
	return &CacheKeyGenerator{
		prefix: prefix,
	}
}

// GenerateKey 生成缓存键
//
// 根据提示和参数生成唯一的缓存键；参数无法序列化或含非法 UTF-8 时返回 KindInvalidInput。
func (g *CacheKeyGenerator) GenerateKey(prompt string, params map[string]interface{}) (string, error) {
	paramsJSON, err := json.Marshal(params)
	if err != nil {
		return "", agentErrors.Wrap(err, agentErrors.KindInvalidInput, "缓存键参数无法序列化")
	}
	// 默认编码把每个非法字节替换成 U+FFFD，不同参数会得到同一个键。结果含替换字符时再按 Strict 核对原值是否合法，合法参数的键不变。
	if bytes.Contains(paramsJSON, []byte(`\ufffd`)) || bytes.ContainsRune(paramsJSON, utf8.RuneError) {
		if _, err := json.Marshal(params, json.Strict); err != nil {
			return "", agentErrors.Wrap(err, agentErrors.KindInvalidInput, "缓存键参数含非法 UTF-8")
		}
	}
	return g.hash(prompt, string(paramsJSON)), nil
}

// GenerateKeySimple 生成简单的缓存键
func (g *CacheKeyGenerator) GenerateKeySimple(parts ...string) string {
	return g.hash(parts...)
}

// hash 给每段加长度前缀再求摘要，段内含分隔符也不会与其他切分方式撞键。
func (g *CacheKeyGenerator) hash(parts ...string) string {
	h := sha256.New()
	for _, part := range parts {
		_, _ = io.WriteString(h, strconv.Itoa(len(part)))
		_, _ = io.WriteString(h, ":")
		_, _ = io.WriteString(h, part)
	}
	sum := hex.EncodeToString(h.Sum(nil))
	if g.prefix != "" {
		return g.prefix + ":" + sum
	}
	return sum
}

// NoOpCache 无操作缓存
//
// 用于禁用缓存的场景
type NoOpCache struct{}

// NewNoOpCache 创建无操作缓存
func NewNoOpCache() *NoOpCache {
	return &NoOpCache{}
}

func (c *NoOpCache) Get(ctx context.Context, key string) (interface{}, error) {
	return nil, ErrCacheDisabled
}

func (c *NoOpCache) Set(ctx context.Context, key string, value interface{}, ttl time.Duration) error {
	return ErrCacheDisabled
}

func (c *NoOpCache) Delete(ctx context.Context, key string) error {
	return ErrCacheDisabled
}

func (c *NoOpCache) Clear(ctx context.Context) error {
	return ErrCacheDisabled
}

func (c *NoOpCache) Has(ctx context.Context, key string) (bool, error) {
	return false, ErrCacheDisabled
}

func (c *NoOpCache) GetStats() CacheStats {
	return CacheStats{}
}

// CacheConfig 缓存配置
type CacheConfig struct {
	Enabled    bool          `json:"enabled"`     // 是否启用缓存
	DefaultTTL time.Duration `json:"default_ttl"` // 默认 TTL
}

// DefaultCacheConfig 返回默认配置。
func DefaultCacheConfig() CacheConfig {
	return CacheConfig{Enabled: true, DefaultTTL: 5 * time.Minute}
}

// NewCacheFromConfig 按启用状态与默认 TTL 创建缓存。
// 启用时返回 *SimpleCache，调用方须调用其 Close 释放后台清理资源。
func NewCacheFromConfig(config CacheConfig) Cache {
	if !config.Enabled {
		return NewNoOpCache()
	}

	return NewSimpleCache(config.DefaultTTL)
}
