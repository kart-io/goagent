# utils Bug 审核（第二轮）

## 结论

- 盲审：P0×0、P1×0、P2×4、P3×6，共 10 条，全部已复现。
- **盲审不完整**：查调用方时，`grep` 的排除模式没有生效（按 `./docs/reviews/` 排除，实际输出不带 `./`），在写报告前看到了第一轮 utils-01、02、03、04、06、07 的标题和位置，以及两轮 tools-sub 报告中关于 cookie jar 的一行。没有看到第一轮的正文、复现代码和 utils-05。下文标“标题已暴露”的 6 条是带着提示复现的，不能算独立发现；其余 4 条（01、05、08、10）来自通读源码。
- 对比后：**成立 9 条（P2×4、P3×5）**。两轮都有 7 条，其中只有 utils-05 是独立得出的一致，另 6 条标题已提前暴露；第一轮独有 0，否定 0，未定 0；第二轮新增 2 条（r2-01、r2-08）。r2-10 改列已排除。
- 最重要的 3 条：
  1. r2-01：经 `Resty()` 关闭证书校验或设置代理，会静默作用到其他同配置客户端。
  2. r2-02：PUT 流式正文重试时发出空正文，且返回成功。
  3. r2-03：服务端已经处理的 PUT/DELETE 会被重发。
- 仓库内两个调用方（`tools/http/api_tool.go:98`、`llm/providers/deepseek.go:70`）都没有设置 `RetryCount`，也没有在缓存客户端上改传输层，以上三条目前只影响外部宿主。
- 会话中没有使用 claude-mem，阶段一也没有看到钩子注入的历史标题。阶段二末尾钩子注入过一批历史标题，内容不涉及 `utils` 的发现，未采用。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `utils/closer.go` | 160 | 是 | r2-05 |
| `utils/httpclient/client.go` | 484 | 是 | r2-01 至 04、06 至 10 |
| `utils/closer_concurrency_test.go` | 56 | 是 | 无 |
| `utils/closer_test.go` | 267 | 是 | 无 |
| `utils/httpclient/client_test.go` | 301 | 是 | 无 |
| `utils/httpclient/client_cache_test.go` | 251 | 是 | 无 |
| `utils/httpclient/client_review_test.go` | 88 | 是 | 重试用例没有带正文，也没有覆盖已收到响应的失败 |
| `utils/httpclient/client_race_test.go` | 59 | 是 | 只覆盖默认头与调试开关的隔离 |
| `utils/httpclient/client_redaction_test.go` | 75 | 是 | query 用例不含引号和尖括号 |
| `utils/httpclient/README.md` | 75 | 是 | r2-10 |

关注点中的 URL 与地址校验、JSON 提取、字符串截断、并发工具，本目录没有对应代码。

## 发现

复现测试：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/utils/client_r2_test.go` 与 `closer_r2_test.go`；完整输出在同目录 `out.txt`。在仓库根目录运行：

```bash
GOWORK=off go test -count=1 -v -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/utils/overlay.json -run '^TestR2' ./utils/ ./utils/httpclient/
```

`TestR2ObserveRedirectAndCookie` 只记录行为，预期通过；其余 `TestR2*` 在当前代码上预期失败。下文 resty 指 `go-resty/resty/v2@v2.17.2`。

### utils-r2-01 经 `Resty()` 改 TLS 或代理，会改到其他同配置客户端（P2，已复现）

- 位置：`utils/httpclient/client.go:414-426`、`:150`；出口 `:245-247`
- 触发：调用方甲用 `GetOrCreateClient(cfg)` 取得客户端，再调用 `Resty().SetTLSClientConfig(...)` 或 `Resty().SetProxy(...)`；乙用相同配置取客户端。
- 原因：两个 `*Client` 持有同一个 `*http.Transport`，resty 的这两个方法就地修改它；被改过的传输层还留在缓存里，影响之后所有同配置调用。
- 预期：godoc（`:395-397`）称返回“各自独立的 `*Client` 实例，避免并发 SetHeader/SetDebug 等修改彼此串味”，`Resty()` 又是公开的定制入口。README 与 godoc 都没有提示传输层设置会共享。
- 输出：
  ```
  TestR2SharedTransportTLS: 乙从未关闭证书校验，却接受了自签证书：200 OK
  TestR2SharedTransportProxy: 乙的请求经过了甲设置的代理，Authorization=Bearer 乙
  ```
  对照组（未修改传输层的客户端）拒绝同一张自签证书。
- 严重度：后果涉及证书校验与凭据，但要求双方配置（含请求头）完全相同，且一方主动改传输层；仓库内没有这样的调用，因此取 P2。
- 修复方向：在 `Config` 中提供 TLS 与代理选项并纳入缓存键，同时写明缓存客户端不得经 `Resty()` 修改传输层；或让缓存客户端使用不能就地修改的传输层包装。

### utils-r2-02 PUT 正文为 `io.Reader` 时，重试发出空正文并返回成功（P2，已复现，标题已暴露）

- 位置：`utils/httpclient/client.go:334-336`
- 触发：`RetryCount > 0`（默认 3），PUT 正文是不可重放的 `io.Reader`，首次请求遇到网络错误。
- 输出：`各次正文=["订单数据" ""]，调用方得到 err=<nil>`，状态码 200。远端内容被空正文覆盖，调用方无从得知。
- 修复方向：正文是 `io.Reader` 时不重试，或先缓冲正文。

### utils-r2-03 已收到响应、本地处理失败时仍重发 PUT/DELETE（P2，已复现，标题已暴露）

- 位置：`utils/httpclient/client.go:332-336`
- 触发：服务端已返回响应，随后 JSON 解析失败（`SetResult`），或重定向策略拒绝跳转。
- 原因：resty 用 `wrapNoRetryErr` 标记解析错误，默认不重试（`retry.go:124-125`），但随后把解包后的错误交给条件函数（`:127-128`），条件函数只看 `err != nil`。
- 预期：注释与 README 都写“只在网络错误时重试”，注释还称“与默认行为一致”。
- 输出：
  ```
  服务端已返回 200，PUT 仍执行 3 次，err=unexpected end of JSON input
  服务端已返回 303，PUT 仍执行 3 次，err=Put "/done": 禁止重定向
  ```
- 修复方向：`resp.RawResponse != nil` 时不重试，或只对 `net.Error`、EOF 类错误重试。

### utils-r2-04 `RetryCount` 为负时不发请求，返回 `(nil, nil)`（P2，已复现，标题已暴露）

- 位置：`utils/httpclient/client.go:131`、`:259-265`
- 原因：resty 只对 `RetryCount == 0` 走直接执行；负数进入 `Backoff`，循环一次也不执行（`retry.go:114`）。
- 输出：`返回 (nil, nil)，请求未发送`。调用方按 README 示例继续调用 `resp.StatusCode()` 时，得到的是状态 0 而不是错误。
- 修复方向：负数按 0 处理。

### utils-r2-05 `NewMultiCloser` 直接持有调用方切片，`Add` 会互相覆盖（P3，已复现）

- 位置：`utils/closer.go:118`、`:128`
- 触发：两个组合由同一个有剩余容量的切片展开构造（`NewMultiCloser(base...)`），之后各自 `Add`；或构造后调用方继续向原切片追加。
- 输出：`订单库连接 关闭 0 次，用户库连接 关闭 2 次，期望各 1 次`。一个资源泄漏，另一个重复关闭。
- 严重度：条件较窄，仓库内没有调用方，取 P3。
- 修复方向：构造时用 `slices.Clone`。

### utils-r2-06 原始 query 含引号、尖括号时，Debug 日志泄漏其后的密钥（P3，已复现，标题已暴露）

- 位置：`utils/httpclient/client.go:229`
- 原因：`urlToken` 遇到引号或尖括号就停止匹配，resty 打印的请求 URI 保留原始 query。
- 预期：README“日志脱敏”称去掉 query。
- 输出：`GET  /v1"a"&key=APISECRET`、`GET  /v1's&key=APISECRET`、`GET  /v1<b&key=APISECRET`。
- 修复方向：请求行单独按整段 URI 脱敏，不依赖通用正则。

### utils-r2-07 `Config()` 把大小写不同的同名请求头记成两条（P3，已复现，标题已暴露）

- 位置：`utils/httpclient/client.go:275`、`:287-289`
- 输出：`Config().Headers=map[X-Api-Key:新 x-api-key:旧]，重建 200 次得到 map[新:128 旧:72]`。用副本重建客户端时，会随机用回旧密钥。
- 修复方向：写入前用 `http.CanonicalHeaderKey` 规范化。

### utils-r2-08 `RetryWaitTime` 为负时，网络错误变成 panic（P3，已复现）

- 位置：`utils/httpclient/client.go:132`（未校验）
- 触发：`RetryCount > 0` 且 `RetryWaitTime < 0`，请求遇到网络错误。
- 原因：`jitterBackoff` 算出负的等待时间，传给 `rnd.Int63n`（`retry.go:213-218`、`:235`）。
- 输出：`网络错误变成 panic：invalid argument to Int63n`。
- 严重度：需要错误配置，取 P3；但它只在网络出错时才暴露，正常测试发现不了。
- 修复方向：与 r2-04 一起在构造时把负数归零。

### utils-r2-09 URL 解析失败时，重试日志泄漏密码（P3，已复现，标题已暴露）

- 位置：`utils/httpclient/client.go:205-214`
- 触发：密码含未转义的 `/` 或 `#`，且 `RetryCount > 0`。WARN 与 ERROR 级别默认可见。
- 输出：`parse "http://127.0.0.1/": invalid port ":S3cret" after host, Attempt 1`。含 `%zz` 的密码没有泄漏。
- 原因：`RedactURLError` 只改 `url.Error.URL`，内层错误文本仍带密码片段。含 `#` 时，`url.Error.URL` 已截成 `http://admin:S3cret`，没有 `@`，同样不会被脱敏。
- 修复方向：`Op == "parse"` 时丢弃内层错误文本。

### utils-r2-10 `Debug=true` 在默认配置下没有任何输出，README 仍称写到 stderr（P3，已复现）

- 位置：`utils/httpclient/client.go:189`、`:194-199`；`utils/httpclient/README.md:69`
- 触发：宿主未调整 `slog.Default()`，设置 `Config.Debug=true` 或 `SetDebug(true)`。
- 原因：调试日志以 `slog.LevelDebug` 写入 `slog.Default()`，其默认级别为 Info，日志被静默丢弃。
- 预期：README 称“resty 日志写到 stderr”，并把 `Debug` 说明为“resty 调试日志”，没有提到还要调低 slog 级别。`docs/architecture/ARCHITECTURE.md:148` 写的是经 `slog.Default()`，与 README 不一致。
- 输出：子进程保持默认 slog，`Debug=true，stderr 没有调试日志：""`。
- 修复方向：改 README，写明日志经 `slog.Default()` 且需启用 Debug 级别。

## 存疑

无。

## 已排除

- 缓存键拼接碰撞：头的值含 `,` 或 `:` 时，不同配置可能得到同一个键。但缓存只共享传输层，而传输层只取决于 `DisableKeepAlive` 与 `MaxIdleConnsPerHost`，两者固定在键的末段，碰撞时必然相同。
- 跨主机重定向保留 `X-Api-Key`：实测另一主机收到 `X-Api-Key="k"`，`Authorization` 已去掉。这是 net/http 的标准行为，README 没有承诺更严格的策略；`tools/http/api_tool.go` 自行限制了同源。
- `EnableGenerateCurlOnDebug` 会打印未遮蔽的请求头：须由调用方显式开启，resty 的 godoc 已警告会泄漏敏感数据。未运行验证。
- 淘汰的连接池不关闭空闲连接：CHANGELOG 已写明，`IdleConnTimeout` 90 秒后回收。
- 注入的 `HTTPClient` 忽略 `Timeout` 与 `Jar`：CHANGELOG 已写明。
- `SetTimeout` 等与在途请求并发修改：README 已写明不要这样用。
- 并发 `Close` 时，后到者在资源关完前就返回 nil：godoc 写明“之后的 Close 返回 nil”。
- `CloseWithError` 的 godoc 示例中 `file, err :=` 遮蔽命名返回值：两者在同一作用域，`:=` 复用原变量。

## 移交

- cookie 自动保存：`resty.New()`（`client.go:129`）自带 cookie jar，同一 `*Client`（含 `Default()` 单例）的所有调用共享登录态，实测第二次请求带上 `sid=zhangsan`。README 未说明。后果在 `tools` 子目录报告中已有记录，这里不重复计数；修复时可在本包默认关闭 jar。

- `errors`：`RedactURLError` 只替换 `url.Error.URL`，不处理内层错误文本。直接调用实测仍返回 `parse "http://127.0.0.1/": invalid port ":PWSECRET" after host`。`tools/http/api_tool.go:281` 也用它处理返回给调用方的错误，该路径未运行验证。

## 与第一轮对比

第一轮报告：[../bug-hunt/utils.md](../bug-hunt/utils.md)。补充测试在 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/utils/client_r2p2_test.go`，与前文使用同一个 `overlay.json`：

```bash
GOWORK=off go test -count=1 -v -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/utils/overlay.json -run '^TestP2' ./utils/httpclient/
```

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| utils-01（P2） | r2-02（P2） | 两轮一致（标题已暴露，非独立） | `TestR2PutReaderRetryEmptyBody`：两次正文为 `["订单数据" ""]`，返回 200 且无错误。维持 P2 |
| utils-02（P2） | r2-03（P2） | 两轮一致（标题已暴露，非独立） | `TestR2RetryAfterResponse`：JSON 解析失败与重定向拒绝各执行 3 次。维持 P2 |
| utils-03（P2） | r2-04（P2） | 两轮一致（标题已暴露，非独立） | `TestR2NegativeRetryCount`。**更正 r2-04**：正文说后续调用得到状态 0，是错的；响应指针为 nil，`TestP2NilRespPanics` 实测 `IsSuccess()` 直接 panic。第一轮正确，维持 P2。第一轮所说 `goagent-contrib` 的调用路径已读码核对：`tools/practical/api_caller.go:273` 用 `max_attempts - 1`，schema 无下限，默认值处理也只覆盖 0 |
| utils-04（P3） | r2-06（P3） | 两轮一致（标题已暴露，非独立） | `TestR2DebugQueryQuote`；第一轮多列的空格情形由 `TestP2QuerySpace` 复现。维持 P3 |
| utils-05（P3） | r2-05（P3） | 两轮一致（独立） | `TestR2MultiCloserAlias`：一个关闭 0 次，另一个 2 次。维持 P3 |
| utils-06（P3） | r2-07（P3） | 两轮一致（标题已暴露，非独立） | `TestR2HeaderCase`：重建 200 次，新值 128 次、旧值 72 次。维持 P3 |
| utils-07（P3） | r2-09（P3） | 两轮一致（标题已暴露，非独立） | `TestP2ParseLeak` 复现第一轮的引号与空格情形。**更正 r2-09 的根因**：日志路径上 `RedactURLError` 根本没有生效，因为 resty 的 `noRetryErr` 没有 `Unwrap`（`util.go:369-375`），第一轮的解释正确。但本轮的 `/`、`#` 情形还多一处泄漏：内层文本 `invalid port ":密码"`；只把引号内的整段 URL 脱敏（第一轮的修复方向之一）挡不住它，修复时须一并处理。维持 P3 |
| 无 | r2-01（P2） | 第二轮新增 | 见下方查重 |
| 无 | r2-08（P3） | 第二轮新增 | 第一轮只排除了 `RetryWaitTime` 为 0，没有检查负数；合并报告、架构审核和纪要中均无记录 |
| 已排除（Debug 默认无输出） | r2-10 | 改列已排除 | 行为可复现，但 `docs/architecture/ARCHITECTURE.md:148` 已写明日志经 `slog.Default()`，CHANGELOG 也有统一日志管线的条目，属有意设计。只需订正 `utils/httpclient/README.md:69` 的“写到 stderr”，不计 bug |

r2-01 查重：架构审核 K-14 记录的是并发 `SetHeader` 的数据竞争，标为已修复，修复后每次返回独立 `*Client`。r2-01 是修复后仍共享的传输层，K-14、合并报告与纪要都没有提到它的后果。README:65 和 CHANGELOG:118 写明复用底层 `*http.Transport`，但同时承诺独立实例“避免彼此串味”，没有提醒经 `Resty()` 改 TLS 或代理会波及他人，因此计为新增。`TestP2DisableKeepAliveControl` 另外证明，乙先取得客户端、甲后修改时同样受影响（测试名沿用草稿，实际检查的是代理）。

第一轮存疑项：无。第一轮“已排除”各条中，除负的 `RetryWaitTime` 不在其覆盖范围内，只按读码对照，没有逐条重跑，未发现需要推翻的结论。

## 主会话复核

- 重跑 `^Test(R2|P2)` 全部用例，结果与报告一致；只记录行为的 `TestR2ObserveRedirectAndCookie` 通过。
- 已对读 `client.go` 的传输层缓存、重试条件、日志脱敏与配置副本，以及 `closer.go:118`、`:128`，均与描述相符。
- 本目录盲审不完整：7 条“两轮一致”中只有 utils-05 是独立得出，其余 6 条的标题已事先暴露，不能当作两轮独立印证；结论依据是复现测试。
- 统一口径：成立 9 条（P2×4、P3×5），两轮一致 7，第一轮独有成立 0，否定 0，新增 2（r2-01、r2-08）。r2-10 改列已排除，只订正文档。
