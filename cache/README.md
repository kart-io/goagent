# cache 缓存系统

通用键值缓存，供工具缓存中间件（`tools/middleware.Caching`）等使用。

## 核心类型

| 名称 | 说明 |
|---|---|
| `Cache` | 接口：`Get`/`Set`/`Delete`/`Clear`/`Has`/`GetStats` |
| `Bytes` | 接口：`GetBytes`/`SetBytes`/`Delete`，只收发字节，供外部缓存（如 Redis）实现；`SimpleCache` 实现 |
| `SimpleCache` | 内置实现，`sync.Map` + TTL，默认后台每 `ttl/2` 清理一次过期条目，`Close()` 停止清理；访问驱动模式见 `WithoutBackgroundCleanup`；默认不限条目数；`WithMaxEntries(n)` 限制条目数，超出时先回收过期条目再淘汰其他条目，淘汰顺序由 `sync.Map` 遍历决定，不是 LRU |
| `Tagged` | 可选接口：`SetTagged` 写入条目并关联标签，`DeleteTag` 删除带该标签的全部条目；`SimpleCache` 实现，用于模型调用缓存的物理删除 |
| `NoOpCache` | 禁用实现：不存储条目，读写均返回 `cache.ErrCacheDisabled` |
| `CacheKeyGenerator` | 基于 SHA256 的键生成器 |
| `CacheStats` | 统计信息；`SimpleCache` 填写 `Hits`、`Misses`、`Size`、`HitRate` |
| `CacheConfig` | 配置；`NewCacheFromConfig` 在 `Enabled` 为 false 时返回 `NoOpCache`，否则返回以 `DefaultTTL` 构造的 `SimpleCache` |

`Tagged` 的实现要求：`DeleteTag` 幂等；删除任一标签就删除条目本身及其其他标签；外部后端里标签集合的过期时间不得短于条目 TTL；标签关联条目多时分批删除；一致性契约（"已完成"指 `SetTagged` 在 `DeleteTag` 开始前已返回）：S1（必须）`DeleteTag` 返回后，已完成的 `SetTagged` 写入的、带该标签的条目不可读，可用原子操作，也可用令牌或版本校验使旧写入在读取时失效，不要求事务或脚本；S2（实现须写明）这些条目何时物理删除，不能在 `DeleteTag` 返回时删除的情形须写明回收上限。`SimpleCache` 用同一把锁使 S2 在 `DeleteTag` 返回时成立。外部实现用 `cachetest.RunTagged` 验证契约。Agent 的模型答案缓存用 `builder.ModelConfig.ModelCache`，见[缓存指南](../docs/guides/CACHING_GUIDE_CN.md#模型调用缓存)，不要手写按提示词为键的缓存。

缓存错误定义在本包中：`cache.ErrCacheMiss`、`cache.ErrCacheDisabled`。

## 使用方法

### 基础操作

示例中的 `ctx` 为调用方提供的 `context.Context`，导入如下：

```go
import (
    "errors"
	"fmt"
    "time"

    "github.com/kart-io/goagent/cache"
)
```

```go
c := cache.NewSimpleCache(5 * time.Minute) // ttl <= 0 时取 5 分钟
defer c.Close()

_ = c.Set(ctx, "key", "value", 10*time.Minute) // ttl <= 0 时使用构造时的默认 TTL

value, err := c.Get(ctx, "key")
if errors.Is(err, cache.ErrCacheMiss) {
    // 未命中或已过期
}

exists, _ := c.Has(ctx, "key")
_ = c.Delete(ctx, "key")
_ = c.Clear(ctx)

stats := c.GetStats()
fmt.Printf("命中率: %.2f%%\n", stats.HitRate*100)
```

### LLM 调用缓存

```go
keyGen := cache.NewCacheKeyGenerator("llm")
key, err := keyGen.GenerateKey(prompt, map[string]interface{}{
    "temperature": 0.7,
    "model":       "gpt-4",
})
if err != nil {
    return nil, err
}

if cached, err := llmCache.Get(ctx, key); err == nil {
    return cached.(*llm.CompletionResponse), nil
}
resp, err := llm.Complete(ctx, client, req)
if err != nil {
    return nil, err
}
_ = llmCache.Set(ctx, key, resp, 5*time.Minute)
return resp, nil
```

### 工具执行缓存

```go
c := cache.NewSimpleCache(10 * time.Minute)
defer c.Close()
cachedTool := middleware.Wrap(originalTool, middleware.Caching(
    middleware.WithResultCache(c),
    middleware.WithTTL(10*time.Minute),
    middleware.WithReadOnlyTools(originalTool.Name()),
))
result, err := cachedTool.Invoke(ctx, input)
```

### 键生成

```go
gen := cache.NewCacheKeyGenerator("llm")
key, err := gen.GenerateKey("hello world", map[string]interface{}{"temp": 0.7}) // "llm:" + SHA256(长度前缀的 prompt 与参数 JSON)
gen.GenerateKeySimple("model", "gpt4", "system")                                // "llm:" + SHA256("5:model4:gpt46:system")
```

每段都带长度前缀，`("a|b", "c")` 与 `("a", "b|c")` 得到不同的键。参数无法序列化（如含 channel、函数）时 `GenerateKey` 返回 `KindInvalidInput`，不会退化成相同的键。

前缀为空时只返回十六进制哈希。

### 基于配置创建

```go
config := cache.DefaultCacheConfig() // Enabled=true，DefaultTTL=5m
config.DefaultTTL = 10 * time.Minute
c := cache.NewCacheFromConfig(config)
if enabled, ok := c.(*cache.SimpleCache); ok {
    defer enabled.Close()
}
```

`CacheConfig` 仅接受实际执行的 `Enabled` 和 `DefaultTTL`。旧 `Type`、`MaxSize`、`CleanupInterval` 已删除；配置文件须移除这些字段，使用统一 codec 的 Strict 解码时会拒绝旧字段。

`NewInMemoryCache`、`NewLRUCache`、`NewMultiTierCache` 及其类型已删除，不提供旧名转发。`SimpleCache` 按 TTL 过期，可用 `WithMaxEntries` 限制条目数，不提供 LRU 或多级回源；需要这些能力的宿主应提供实现 `Cache` 的缓存，并自行管理其资源生命周期。

## 代码结构

```text
cache/
├── base.go          # 接口、配置、键生成器、NoOpCache
├── bytes.go         # Bytes 接口
├── simple_cache.go  # SimpleCache
├── tagged.go        # Tagged 接口与 SimpleCache 的标签实现
└── cachetest/       # 契约测试（RunTagged）
```

## 扩展阅读

- [tools/middleware](../tools/middleware/) - 工具缓存中间件
