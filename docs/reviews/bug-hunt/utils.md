# utils Bug 审核

- 范围：`utils/`（含 `utils/httpclient`）全部 9 个 `.go` 文件（1741 行：非测试 644 行，测试 1097 行）与 `utils/httpclient/README.md`；相对基线 `093f5ff1` 无改动
- 依赖：`github.com/go-resty/resty/v2` v2.17.2，下文 `resty/` 指该版本源码
- 复现草稿：`/private/tmp/claude-501/s/187260844782/scratchpad/utils/`（`closer_test.go`、`client_test.go`、注入表 `o.json`；utils-07 用 `parse_test.go`、`o3.json`；移交项用 `api_test.go`、`o2.json`），可能被清理，关键代码摘录在下文
- 复现命令：`go test -count=1 -v -overlay=<草稿目录>/o.json -run '^TestHunt' ./utils/...`
- 现有测试：`go test -count=1 -race ./utils/...` 通过

该目录目前没有 YAML/JSON/文本解析代码（`utils/parser.go`、`utils/json` 已删除，见 CHANGELOG），相关风险点不适用。

## 结论

> 主会话复核（12-28-2026 22:41:49）：7 条均已重跑复现并对照源码，成立；定级不变。移交 `tools/http` 的 1 条已并入 [tools-sub.md](tools-sub.md)，编号 tools-sub-17（P1）；移交 `goagent-contrib` 的 1 条在本仓库之外，没有核对。

P0×0、P1×0、P2×3、P3×4，存疑 0。

1. utils-01：PUT 正文是 `io.Reader` 时，默认重试会发出空正文；服务端把资源写成空，调用方得到 200 且无错误。
2. utils-02：服务端已返回 200、只是响应解码失败时，DELETE/PUT 会被重发，与“只在网络错误时重试”不符，还会用第二次的结果盖掉第一次的。
3. utils-03：`RetryCount` 为负时请求不发出，返回 `(nil, nil)`，调用方读响应即 panic。

仓库内两个调用方（`tools/http/api_tool.go:98`、`llm/providers/deepseek.go:70`）都没有设置 `RetryCount`（为 0），不受前三条影响；受影响的是使用 `DefaultConfig()`/`Default()`（重试 3 次）或自行设置 `RetryCount` 的外部宿主。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `utils/closer.go` | 160 | 是 | utils-05 |
| `utils/httpclient/client.go` | 484 | 是 | utils-01、02、03、04、06、07 |
| `utils/closer_test.go` | 267 | 是 | 无 |
| `utils/closer_concurrency_test.go` | 56 | 是 | 无 |
| `utils/httpclient/client_test.go` | 301 | 是 | 无 |
| `utils/httpclient/client_cache_test.go` | 251 | 是 | 无 |
| `utils/httpclient/client_review_test.go` | 88 | 是 | 无（重试用例没有带正文，未覆盖 utils-01） |
| `utils/httpclient/client_race_test.go` | 59 | 是 | 无 |
| `utils/httpclient/client_redaction_test.go` | 75 | 是 | 无（query 用例不含引号、空格，未覆盖 utils-04） |

## 发现

### utils-01 PUT 正文为 `io.Reader` 时，重试发出空正文并返回成功

- 严重度：P2（远端数据被清空且没有错误；需要“流式正文”与“首次网络错误”同时出现，仓库内无此调用方）
- 证据级别：已复现
- 位置：`utils/httpclient/client.go:334-336`（重试判断不看正文能否重放）；默认重试 3 次在 `client.go:70`
- 触发条件：`RetryCount > 0`，`R().SetBody(<io.Reader>).Put(...)`，第一次请求在正文被读走后断开连接。
- 预期：重试发送相同正文，或不重试并返回网络错误。README `RetryCount` 一行承诺网络错误时重试 PUT；PUT 可重试的前提是重发同一内容。
- 实际：`resty/middleware.go:526-529` 对 `io.Reader` 不缓冲，每次尝试都由 `createHTTPRequest`（同文件 224-227 行）用同一个 reader 建请求。第一次已读完，之后正文为空。
- 复现（服务端第一次读完正文后断开连接，第二次保存收到的正文）：

```go
resp, err := NewClient(fastCfg()).R().SetBody(strings.NewReader("订单数据")).Put(srv.URL)
```

```
string:         hits=2 status=200 err=<nil> 服务端保存="订单数据"   （对照）
strings.Reader: hits=2 status=200 err=<nil> 服务端保存=""          FAIL
流:             hits=2 status=200 err=<nil> 服务端保存=""          FAIL
```

- 说明：根因是 resty 的限制，但打开重试并声明 PUT 可安全重试的是本包。
- 修复方向：`retryIdempotentOnError` 在 `resp.Request.Body` 为 `io.Reader` 时返回 false；或在首次发送前缓冲正文，并设上限。

### utils-02 已收到响应、本地处理失败时仍重发 PUT/DELETE

- 严重度：P2（重复副作用，且结果被改写；限幂等方法）
- 证据级别：已复现
- 位置：`utils/httpclient/client.go:332-336`
- 触发条件：`RetryCount > 0`，用 `SetResult` 解码，服务端返回 2xx 且 `Content-Type` 为 JSON，但正文不是合法 JSON。
- 预期：不重试，返回解码错误。依据：README“只在网络错误时重试 GET、HEAD、OPTIONS、TRACE、PUT、DELETE”、CHANGELOG 同样表述，以及 `client.go:333` 注释“与默认行为一致”。
- 实际：判断只看 `err != nil && resp != nil`。resty 用 `wrapNoRetryErr` 标记响应中间件的错误（`resty/client.go:1303-1309`），默认不重试；但 `Backoff` 先解包再调用条件函数（`resty/retry.go:124-132`），条件返回 true 就覆盖了“不可重试”标记。因此本包比 resty 默认多重试了这一类。
- 复现（服务端第一次删除成功但正文不是 JSON，第二次返回 404）：

```go
var out map[string]any
resp, err := c.R().SetResult(&out).Delete(srv.URL + "/订单/1")
```

```
resty 默认（对照）: hits=1 status=200 err=invalid character '已' looking for beginning of value
httpclient:         hits=2 status=404 err=<nil>                                              FAIL
```

删除其实已成功，调用方却看到 404，解码错误也丢了。

- 同一判断下另外两种非网络错误也会重试，实测各请求 4 次：响应体超过 `SetResponseBodyLimit`；`Config.HTTPClient.CheckRedirect` 拒绝重定向。这两种 resty 默认同样重试，但仍不符合 README 的“只在网络错误时”。
- 修复方向：已拿到响应（`resp.RawResponse != nil`）时不因解码、超限等本地错误重试。读响应体途中断线也属于此情形，要不要重试需一并定下并写进 README。

### utils-03 `RetryCount` 为负时不发请求，返回 `(nil, nil)`

- 严重度：P2（非法边界值，但表现为静默不执行加 panic）
- 证据级别：已复现
- 位置：`utils/httpclient/client.go:131`、`client.go:259-265`（两个入口都未校验）
- 触发条件：`Config.RetryCount < 0` 或 `SetRetryCount(-1)`。
- 预期：按不重试处理（至少发送一次），或明确报错。README 只写“resty 重试次数”，没有禁止负数。
- 实际：`resty/request.go:1047` 只对 0 走单次执行；负数进入 `Backoff`，循环条件 `attempt <= maxRetries` 一次都不成立（`resty/retry.go:114`）。
- 复现：

```go
resp, err := NewClient(&Config{RetryCount: -1}).R().Get(srv.URL)
_ = resp.IsSuccess()
```

```
hits=0 resp==nil:true err=<nil>
resp.IsSuccess() panic: runtime error: invalid memory address or nil pointer dereference
```

- 可达性（读码，未运行 contrib）：`goagent-contrib/tools/practical/api_caller.go:273` 用 `params.Retry.MaxAttempts - 1` 作为 `RetryCount`，而 `max_attempts` 来自工具参数，schema 没有下限（119-122 行），只对 0 补默认值（490 行）。模型传负数即可走到这里。
- 修复方向：在 `newClientWithTransport` 与 `SetRetryCount` 把负数归为 0。

### utils-04 原始 query 含引号、尖括号或空格时，Debug 日志泄漏其后的密钥

- 严重度：P3（需要开启 Debug、日志级别为 Debug，且 URL 以未转义形式传入）
- 证据级别：已复现
- 位置：`utils/httpclient/client.go:229`（`urlToken`），使用处 `client.go:201`、`client.go:211`
- 触发条件：`Get("/v1?q=it's")` 这类把未转义 query 直接写进 URL，密钥位于其后（包括用 `SetQueryParam` 追加的，它总是拼在原始 query 之后）。
- 预期：README“日志脱敏”一节：Debug 日志中的 URL 去掉 userinfo、query 与 fragment。
- 实际：正则遇到 `'`、`"`、`<`、`>` 或空白就停止，只删掉前半段 query；而 `net/url` 原样保留 `RawQuery` 中的这些字符。
- 复现：

```go
c.R().SetQueryParam("key", "APIKEYSECRET").Get(srv.URL + "/v1?" + q)
```

```
q=its   日志="GET  /v1  "                                （对照）
q=it's  日志="GET  /v1's&key=APIKEYSECRET  "              FAIL
q=<b>   日志="GET  /v1<b>&key=APIKEYSECRET  "             FAIL
q="a"   日志="GET  /v1\"a\"&key=APIKEYSECRET  "           FAIL
q=a b   日志="GET  /v1 b&key=APIKEYSECRET  "              FAIL
```

- 限制：能通过 `net/url` 解析的 URL，重试告警走 `RedactURLError` 的结构化路径，`http://127.0.0.1:1/v1?q=it's a&key=KSECRET` 实测不泄漏；解析失败的 URL 见 utils-07。
- 修复方向：不要从拼好的文本里猜 URL 边界。请求行格式固定为 `METHOD  URI  PROTO`，可按行首方法与行尾协议整段替换。

### utils-05 `NewMultiCloser` 直接持有调用方切片，`Add` 会互相覆盖

- 严重度：P3（需要用 `slice...` 传入有剩余容量的切片，并复用该切片）
- 证据级别：已复现
- 位置：`utils/closer.go:117-119`、`closer.go:128`
- 触发条件：两个 `MultiCloser` 由同一个有剩余容量的切片展开创建，之后各自 `Add`；或创建后调用方继续对原切片 `append`。
- 预期：每个加入的资源恰好关闭一次（类型 godoc：组合多个 Closer，`Close` 只执行一次）。
- 实际：两者共用底层数组，后一次 `Add` 覆盖前一次写入的元素：一个资源泄漏，另一个被关闭两次，并且会被不拥有它的组合提前关闭。两个实例各用各的锁，并发 `Add` 时还构成数据竞争（推断，未单独复现）。
- 复现：

```go
common := append(make([]io.Closer, 0, 2), base)
a, b := NewMultiCloser(common...), NewMultiCloser(common...)
a.Add(x)
b.Add(y)
```

```
spare=false 只关闭 a 后: x=1 y=0；再关闭 b 后: x=1 y=1   （对照，无剩余容量）
spare=true  只关闭 a 后: x=0 y=1；再关闭 b 后: x=0 y=2   FAIL：x 未关闭，y 关闭两次
```

- 修复方向：`closers: slices.Clone(closers)`。

### utils-06 `Config()` 把大小写不同的同名请求头记成两条，用它重建客户端时结果随机

- 严重度：P3
- 证据级别：已复现
- 位置：`utils/httpclient/client.go:275`、`client.go:287-289`（按原始键写入 `config.Headers`）
- 触发条件：配置里是 `Authorization`，之后 `SetHeader("authorization", 新值)`，再读取 `Config()` 或用它新建客户端。
- 预期：`Config()` 返回客户端当前配置（`client.go:311` godoc、README“配置副本”）。
- 实际：resty 规范化键名，只有新值生效；`config.Headers` 却同时留着旧值和新值。重建时按 map 随机顺序写入，谁后写谁生效，轮换过的旧凭据可能重新启用。
- 复现：

```
实际生效="Bearer 新" Config()=map[Authorization:Bearer 旧 authorization:Bearer 新]
用 Config() 重建 200 次，生效值分布=map[Bearer 新:131 Bearer 旧:69]
```

- 修复方向：写入 `config.Headers` 前用 `http.CanonicalHeaderKey` 规范键名，`cloneConfig` 同样处理。

### utils-07 URL 解析失败时，重试日志泄漏密码（默认日志级别即可见）

- 严重度：P3（需要密码里有未转义的空格、引号或尖括号，即 URL 配置有误；但不需要开启 Debug）
- 证据级别：已复现
- 位置：`utils/httpclient/client.go:205-214`（`redactRestyArgs`）
- 触发条件：`RetryCount` 不为 0，请求 URL 的密码含上述字符。
- 预期：README“日志脱敏”一节：重试警告中的 URL 经 `RedactURL`/`RedactURLError` 去掉 userinfo。
- 实际：解析错误发生在请求前中间件，resty 把它包成 `*noRetryErr`（`resty/client.go:1219-1223`）再写日志（`resty/request.go:1061-1064`、`1076-1078`）。该类型没有 `Unwrap`（`resty/util.go:369-375`），`RedactURLError` 里的 `errors.As` 找不到 `*url.Error`，原样返回；剩下的正则在引号或空格处截断，看不到 `@`，也就认不出 userinfo。
- 复现（`c.R().Get(u)`，`RetryCount=3`）：

```
直接 RedactURLError（对照）: parse "http://127.0.0.1:1/v1": net/url: invalid userinfo
level=WARN  msg="parse \"http://user:PWSECRET\\\"x@127.0.0.1:1/v1\": net/url: invalid userinfo, Attempt 1"   FAIL
level=ERROR msg="parse \"http://user:PW SECRET@127.0.0.1:1/v1\": net/url: invalid userinfo"               FAIL
```

- 修复方向：正则无法可靠识别这类文本。可在 resty 解析之前自行校验 URL 并返回已脱敏的错误，或识别 `parse "…": ` 这一固定格式，把引号内的整段 URL 脱敏。

## 存疑

无。

## 已排除

- 缓存键拼接有歧义（头值含 `,k:v` 时与另一组头碰撞）：缓存只共享 `*http.Transport`，请求头、超时、重试都在各自的 `Client` 上；影响传输层的 `DisableKeepAlive`、`MaxIdleConnsPerHost` 位于键末尾的固定格式段，碰撞不会串配置。
- 淘汰或 `ClearCache` 时不关闭空闲连接：CHANGELOG 已声明，`IdleConnTimeout` 90 秒后回收；K-14 也记录过。
- 同一实例上 `SetX` 与在途请求并发有数据竞争：README 明确要求不要这样用。
- ctx 取消后继续重试：`resty/retry.go:117-122` 每次尝试后检查 ctx，等待期间也监听 `ctx.Done()`。
- 响应体未关闭：默认由 resty 读完并关闭；`SetDoNotParseResponse` 时由调用方负责，这是 resty 的约定。
- 遮蔽日志头时改动真实请求头：resty 传入的是 `copyHeaders` 副本（`resty/middleware.go:329`、`374`）。
- 注入的 `HTTPClient` 的 `Timeout`、`Jar` 被忽略：CHANGELOG 已声明；`CheckRedirect` 返回的错误原样透传（`resty/client.go:694-701`）。
- 跨主机重定向带出 `X-Api-Key` 一类自定义头：这是 `net/http` 的标准行为，本包没有承诺额外剥离；`APITool` 自行限制了同源。
- Debug 日志打印请求与响应正文：README 的脱敏范围只含 URL 与列出的请求头。
- `RetryWaitTime` 为 0 导致随机数 panic：resty 把 0 改为 1 纳秒（`resty/retry.go:215-217`）；README 说明未填字段取零值。
- `Debug=true` 但默认 `slog` 级别为 Info 时看不到输出：改经 slog 输出是有意设计（CHANGELOG）。README“写到 stderr”已不准确，只是文档措辞，不计 bug。
- `CloseQuietly` 等遇到带类型的 nil 指针：只检查接口 nil，与 Go 惯例一致，godoc 没有另作承诺。
- `MultiCloser` 按加入顺序而非逆序关闭、重复 `Close` 返回 nil：godoc 已声明。

## 移交

- `tools`（tools-sub）：`APITool` 在多次调用间共享 cookie。`resty.New()` 自带 cookie jar（`resty/resty.go:20-25`），`tools/http/api_tool.go:105` 每个工具实例只有一个客户端。实测同一工具实例先请求 `/login`（返回 `Set-Cookie: sid=session-a`），再请求 `/x`，第二个请求自动带上 `sid=session-a`。同一实例服务多个会话或用户时，一方的登录态会用于另一方的请求。在 `tools/http` 源码、`tools/README*`、`docs/guides` 中未搜到对此的说明，严重度由该目录判断；修复可在 `APITool` 或本包关闭 jar。
- `errors`：审核中还遇到 `RedactURL` 在逗号处切断密码（`http://user:SEC,RET@127.0.0.1/v1` 实测返回 `http://user:SEC,127.0.0.1/v1`），已由 `errors.md` 的 errors-02 记录，不重复计数。
- `goagent-contrib`：`tools/practical/api_caller.go:273` 未校验负的 `max_attempts`，见 utils-03。
