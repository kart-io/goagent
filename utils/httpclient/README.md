# utils/httpclient

封装 [resty v2](https://github.com/go-resty/resty) 的 HTTP 客户端，统一超时、重试、默认请求头与连接池配置，并提供按配置复用的客户端缓存。LLM Provider 等内部组件经它发起请求。

## 创建客户端

```go
// 默认配置
client := httpclient.NewClient(nil)

// 自定义配置：未填写的字段取零值，不会补默认值，因此建议从 DefaultConfig() 修改
cfg := httpclient.DefaultConfig()
cfg.Timeout = 10 * time.Second
cfg.BaseURL = "https://api.example.com"
cfg.Headers["User-Agent"] = "MyApp/1.0"
client = httpclient.NewClient(cfg)

resp, err := client.R().
    SetContext(ctx).
    SetQueryParam("page", "1").
    Get("/users")
if err != nil {
    return err
}
if !resp.IsSuccess() {
    return fmt.Errorf("unexpected status %d", resp.StatusCode())
}
fmt.Println(string(resp.Body()))
```

`R()` 返回 `*resty.Request`，请求构造与发送使用 resty 的 API；`Resty()` 返回底层 `*resty.Client`。

### Config

| 字段 | `DefaultConfig()` 取值 | 说明 |
|---|---|---|
| `Timeout` | 30s | 请求超时 |
| `RetryCount` | 3 | resty 重试次数；只在网络错误时重试 GET、HEAD、OPTIONS、TRACE、PUT、DELETE，POST、PATCH 与非 2xx 响应不重试；正文是 `io.Reader` 或 multipart 的请求无法重放，也不重试；已收到响应后的本地失败（响应解析出错、重定向被拒绝）不重试。经 `Resty()` 追加的重试条件与它按“任一为真即重试”叠加 |
| `RetryWaitTime` / `RetryMaxWaitTime` | 1s / 5s | 重试等待。`RetryCount` 与 `RetryWaitTime` 为负数时按 0 处理 |
| `BaseURL` | 空 | |
| `Headers` | 空 map | 默认请求头 |
| `Debug` | false | resty 调试日志 |
| `DisableKeepAlive` | false | |
| `MaxIdleConnsPerHost` | 100 | 每主机空闲连接数；为 0 时使用 net/http 的默认值 |

Transport 基于 `http.DefaultTransport` 克隆，`MaxIdleConns` 固定为 100，`IdleConnTimeout` 为 90 秒。

### 修改配置

```go
client := httpclient.NewClient(nil).
    SetTimeout(20 * time.Second).
    SetRetryCount(5).
    SetHeader("Authorization", "Bearer token").
    SetBaseURL("https://api.example.com")

cfg := client.Config() // 配置副本，修改它不影响客户端
```

另有 `SetHeaders(map[string]string)`、`SetDebug(bool)`。这些方法修改当前 `*Client` 实例本身（勿与同一实例上的在途请求并发修改，单次请求级定制请使用 `client.R().SetHeader(...)`）。

## 默认客户端与缓存

- `Default()`：首次调用时以默认配置创建，之后返回同一实例。`SetDefault(c)` 替换它（可在首次 `Default()` 之前调用），`ResetDefault()` 使下次 `Default()` 重新创建；三者均并发安全。
- `GetOrCreateClient(cfg)`：按 `BaseURL`、`Headers`、超时、重试、`Debug`、`DisableKeepAlive`、`MaxIdleConnsPerHost` 的哈希复用底层连接池，并为每次调用返回独立的 `*Client` 实例，避免调用方修改默认头或调试开关时彼此串味或触发数据竞争。共享的传输层不能修改：在缓存客户端上经 `Resty()` 调用 `SetTLSClientConfig`、`SetProxy`、`SetRootCertificate` 等只会记录一条错误日志，不生效；需要自定义 TLS 或代理时改用 `NewClient` 或 `Config.HTTPClient`。最多缓存 128 个连接池，超出时淘汰最早加入的（已取得者仍可继续使用）；`SetCachingEnabled(false)` 后每次新建，可与查找并发调用。`ClearCache()` 清空缓存，`GetCacheStats()` 返回 `cached_clients` 与 `enabled`。

## 日志脱敏

resty 日志经 `slog.Default()` 输出，附带 `component=httpclient`；重试警告为 Warn 级别，`Config.Debug` 的内容为 Debug 级别，宿主的 slog 需启用该级别才能看到。日志中的 URL 经 `errors.RedactURL`/`RedactURLError` 去掉 userinfo、query 与 fragment，无法解析的 URL 整段显示为 `[REDACTED]`；Debug 日志中的 `Authorization`、`Proxy-Authorization`、`Cookie`、`Set-Cookie` 以及名称含 `key`、`token`、`secret` 的头显示为 `[REDACTED]`，实际请求不受影响。

## 测试

```bash
go test ./utils/httpclient/
```
