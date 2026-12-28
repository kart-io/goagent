# errors Bug 审核

- 范围：`errors/` 全部 5 个非测试文件（871 行），无子目录；4 个测试文件也已读完，用于了解约定
- 对照契约：`docs/design/ERROR_SEMANTICS.md`、`errors/README_CN.md`、`CHANGELOG.md:2774-2776`
- 复现草稿：`/private/tmp/claude-501/s/187260844782/scratchpad/errors/`（`bh_test.go` 注入 `errors`，`api_test.go` 注入 `tools/http`，注入表 `o.json`），可能被清理，关键代码摘录在下文
- 包内现有测试：`go test -count=1 -race ./errors/` 通过

## 结论

> 主会话复核（12-28-2026 22:41:49）：4 条均已重跑复现并对照源码，成立；定级不变。移交 `core/middleware` 的 1 条已并入 [core.md](core.md)，编号 core-05。

P0×0、P1×0、P2×3、P3×1，存疑 1。

1. errors-01：地址的 query 或 fragment 含未转义的 `@`，且 `@` 之前出现过冒号（例如带端口）时，`RedactURL` 会把 `@` 之后的 query 当成主机名输出，密钥原样泄漏。已经由 `APITool` 端到端复现。
2. errors-02：`RedactURL` 按逗号切分多地址时，会泄漏含逗号密码的前半段，以及 query 中逗号之后的密钥。
3. errors-03：`RedactURLError` 处理被 `fmt.Errorf` 或 `errors.Join` 包装的错误时会丢掉 Kind 与故障分支，可重试变为不可重试，故障可能变成“取消”。

四条发现都在 `redact.go`。分类器、`*Error`、`PanicError` 未发现与契约不符的行为。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `errors/error.go` | 351 | 是 | 无 |
| `errors/classify.go` | 263 | 是 | 无（存疑 1） |
| `errors/redact.go` | 144 | 是 | errors-01、errors-02、errors-03、errors-04 |
| `errors/panic.go` | 50 | 是 | 无 |
| `errors/kind.go` | 63 | 是 | 无 |

## 发现

### errors-01 query 或 fragment 含 `@` 时，`RedactURL` 把其后的密钥当作主机名输出

- 严重度：P2（泄漏凭据，但要求 `@` 未转义且其前有冒号；`url.Values.Encode` 会转义 `@`，手写地址和服务端重定向地址不一定）
- 证据级别：已复现
- 位置：`errors/redact.go:68-69`；放大点 `errors/redact.go:39-47`
- 触发条件：authority 中没有 `@`；`@` 出现在路径、query 或 fragment；`@` 之前任意位置有冒号（端口，或 query 中的 `12:30`）；密钥参数在最后一个 `@` 之后。
- 预期：godoc 写明去掉 userinfo、query 与 fragment。
- 实际：`stripUserinfo` 的兜底分支假定密码含未转义的 `/?#`，丢弃最后一个 `@` 之前的全部内容，连同标志 query 开始的 `?` 一起丢掉。剩下的 `b.com&api_key=…` 被 `url.Parse` 当成主机名，不再有 query 可删。
- 与已声明取舍的区别：`CHANGELOG.md:2774` 只说明“路径含 `@` 的地址会被过度裁剪”，即丢失信息，没有说明会泄漏。
- 可达路径：`tools/http/api_tool.go:281` → `RedactURLError`（`errors/redact.go:116`）→ `RedactURL`，结果写入 `ToolOutput.Error` 与返回错误的文本。`utils/httpclient/client.go:201,209,211`、`tools/middleware/logging.go:122,141`、`core/middleware/middleware.go:380` 的日志也使用同一函数。工具返回 error 时，`builder` 的错误反馈只给模型 `PublicMessage`，所以这里不主张密钥会经该路径进入模型。

`RedactURL` 直接调用的输出：

```
对照 https://api.example.com:8443/v1?email=a&api_key=S3CRET
  -> https://api.example.com:8443/v1
in   https://api.example.com:8443/v1?email=a@b.com&api_key=S3CRET
out  https://b.com&api_key=S3CRET
in   https://api.example.com/v1?at=12:30&email=a@b.com&api_key=S3CRET
out  https://b.com&api_key=S3CRET
in   https://api.example.com:8443/cb#user=a@b.com&access_token=S3CRET
out  https://b.com&access_token=S3CRET
```

端到端（注入 `tools/http`，节选）：服务端把 `/start` 重定向到同源地址，随后中断连接。

```go
w.Header().Set("Location", "/dl?user=zhangsan@corp.cn&token=S3CRET")
w.WriteHeader(nethttp.StatusFound)
// /dl 处理函数 panic(nethttp.ErrAbortHandler)
out, err := NewAPITool(s.URL, 2*time.Second, nil).Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"url": "/start"}})
```

```
对照 user=zhangsan：out.Error="http request failed: Get \"http://127.0.0.1:54019/dl\": EOF: …"   PASS
user=zhangsan@corp.cn：out.Error="http request failed: Get \"http://corp.cn&token=S3CRET\": EOF: …"   FAIL
```

第二行的主机名也变成了 `corp.cn`，会误导排查。

- 修复方向：兜底分支裁剪后，如果被丢弃的部分含 `?` 或 `#`，剩余部分只能保留到主机为止，并且不得含 `&`、`=`；无法判断时宁可只输出 scheme 与占位符。须保留现有“密码含未转义 `/?#`”的测试。

### errors-02 按逗号切分多地址时泄漏密码前半段与 query 中的密钥

- 严重度：P2（逗号在 userinfo 与 query 中都是合法的未转义字符；`url.URL.String()` 也不转义密码里的逗号）
- 证据级别：已复现（`RedactURL` 直接调用）
- 位置：`errors/redact.go:21-31`
- 触发条件与原因：
  - 密码含逗号：先切分再去 userinfo，第一段 `redis://app:S3CRET` 里没有 `@`，不会被识别为凭据。
  - query 中逗号之后的片段含 `://`（例如未转义的 `redirect_uri=https://…`）：第 25 行只看片段是否“包含” `://`，把它当作新地址输出，而不是要求片段以 `scheme://` 开头。
- 预期：userinfo 与 query 全部去除；`CHANGELOG.md:2774` 声明“query 中逗号之后的片段一并丢弃”。
- 实际输出：

```go
(&url.URL{Scheme: "redis", User: url.UserPassword("app", "S3CRET,x9"), Host: "db:6379", Path: "/0"}).String()
```

```
in   redis://app:S3CRET,x9@db:6379/0
out  redis://app:S3CRET,db:6379/0
in   amqp://app:S3CRET,x9@mq:5672/
out  amqp://app:S3CRET,mq:5672/
in   https://h/authorize?scope=a,b&client_secret=S3CRET&redirect_uri=https://app/cb
out  https://h/authorize,b&client_secret=S3CRET&redirect_uri=https://app/cb
```

- 影响边界：net/http 产生的 `*url.Error` 已自行遮蔽密码，所以密码这一支主要影响日志文本中的 DSN（`tools/middleware/logging.go:201` 的正则会匹配逗号，整段交给 `RedactURL`）与宿主直接调用；这一路径由读代码得出，未单独运行。
- 修复方向：只在逗号后紧跟 `scheme://`，或当前段已经完成 userinfo 识别时才切分；含 `://` 的判断改为匹配片段开头的 scheme。

### errors-03 `RedactURLError` 丢失外层 Kind 与其他错误分支，分类结论改变

- 严重度：P2（公开函数，结果会改变重试与上报；仓库内目前没有依赖脱敏后分类的调用方，见影响边界）
- 证据级别：已复现
- 位置：`errors/redact.go:131-143`
- 触发条件：错误顶层既不是 `*url.Error` 也不是 `*Error`，例如 `fmt.Errorf("…: %w", Wrap(urlErr, …))`、`errors.Join(…)`、包装过的 `*PanicError`，并且其中的 URL 确实需要脱敏。
- 预期：只改 URL 文本。现有测试“Error 包装后 Kind 判断保持”（`errors/redact_test.go:118`）与 `CHANGELOG.md:2776`（外层错误的 Code 不受影响）都要求保留分类；`ERROR_SEMANTICS.md` 要求取消不得掩盖其他分支的故障。
- 实际：`urlRedactedError.Unwrap` 直接返回脱敏后的 `*url.Error`，跳过中间的 `*Error`、`*PanicError` 和 `Join` 的其他分支。`Is` 委托给原错误，因此 `errors.Is` 正常，但分类器和 `errors.As` 走 `Unwrap`，看不到它们。
- 复现：对脱敏前后的错误分别调用四个分类函数。

```go
fmt.Errorf("查询: %w", errors.Wrap(urlErr(refused), errors.KindUnavailable, "上游不可用"))
fmt.Errorf("查询: %w", errors.Wrap(urlErr(refused), errors.KindRejected, "额度不足"))
stderrors.Join(errors.New(errors.KindInternal, "写库失败"), urlErr(context.Canceled))
fmt.Errorf("w: %w", errors.NewPanicError("op", urlErr(context.Canceled)))
```

```
对照：直接 *Error（不经 fmt）  前后一致                                             PASS
1 前 kind=unavailable fault=true  retry=true    后 kind=internal fault=true  retry=false  FAIL
2 前 kind=rejected    fault=false 额度不足       后 kind=internal fault=true  internal error FAIL
3 前 kind=internal    fault=true                后 kind=canceled fault=false               FAIL
4 前 kind=internal    fault=true（panic）        后 kind=canceled fault=false               FAIL
```

第 3、4 种情况中，`execution.Report` 会因 `IsFault` 为 false 而跳过真实故障（`execution/errors.go:47`）。

- 影响边界：仓库内 `api_tool.go:281` 收到的是 resty 返回的错误，通常顶层就是 `*url.Error`；其余调用只写日志。受影响的是把脱敏后的错误继续返回的宿主代码。
- 修复方向：在 `urlRedactedError` 上保留原错误的分类（例如用原错误的分类结果实现 `Kinded`、`Fault`、`Retryable`、`Public`），同时仍让 `errors.As(*url.Error)` 只取到脱敏后的值。

### errors-04 key=value 与 MySQL DSN 的部分合法写法未脱敏

- 严重度：P3（仓库内的调用方只传入 `*url.Error` 的地址或正则匹配出的 URL，不会传入这类 DSN；只影响宿主直接调用公开函数）
- 证据级别：已复现
- 位置：`errors/redact.go:74-92`（识别）、`errors/redact.go:94-107`（按空白切分）、`errors/redact.go:36-39`（`://` 不在开头也当作 scheme）
- 触发条件：值中含 `://`；libpq 允许的等号两侧空格；引号内的值含 `host=` 等保留键；MySQL DSN 的参数含 `://`。
- 预期：godoc 写明支持 key=value DSN，`CHANGELOG.md:2774` 写明只保留 `host`、`port`、`dbname`。
- 实际输出：

```
in   host=db password=S3CRET://x dbname=app
out  host=db password=S3CRET://x dbname=app
in   host = db password = S3CRET dbname = app
out  host = db password = S3CRET dbname = app
in   host=db password='x host=S3CRET y' dbname=app
out  host=db host=S3CRET dbname=app
in   user:S3CRET@tcp(db:3306)/app?cb=http://x
out  user:S3CRET@tcp(db:3306)/app
```

- 修复方向：key=value DSN 按 libpq 的引号与空格规则解析；`://` 只在它前面是合法 scheme 且位于开头时才当作 URL。

## 存疑

1. **以指针形式使用、嵌入 nil `*Error` 的自定义类型被判为非故障**。`struct{ *errors.Error }{}` 的值形式为故障，取地址后 `IsFault` 为 false、`KindOf` 为 internal（已实测）。原因是 `isNilError` 对非 nil 指针不检查其指向的结构体（`errors/classify.go:137-145`），提升的 `(*Error)(nil).IsFault()` 返回 false，被当作显式声明。`ERROR_SEMANTICS.md` 规则 7 的文字只覆盖“结构体值”，所以现状不违反字面契约，但规则的理由对指针同样成立。仓库内没有嵌入 `*Error` 的产品类型。缺少的是设计意图；最短验证步骤是由维护者确认规则 7 是否应包含指向这类结构体的指针。

## 已排除

| 怀疑 | 排除理由 |
|---|---|
| `Wrap` 对带类型的 nil 返回非 nil 错误 | godoc 只承诺 nil 接口返回 nil；分类器按故障处理带类型的 nil，与规则 7 一致 |
| 取消掩盖其他分支的故障 | 规则 3、6 与 `Join`、多 `%w`、自定义 `Unwrap() []error` 的测试一致；只有经 `RedactURLError` 后才会发生，见 errors-03 |
| 超过 64 层或 4096 个节点时业务错误变为故障 | `ERROR_SEMANTICS.md` 规则 8 已声明的取舍 |
| `ErrorChain`、`RootCause` 遇到自引用 `Unwrap` 不会结束 | 标准库 `errors.Is` 对这类错误同样不结束；契约只要求分类器有上限；仓库内没有产品代码调用这两个函数 |
| `ModelMessage` 在外层 `*Error` 未标记时取不到内层已标记的文本 | 实测返回 `("", false)`；与“由最外层决定”的原则一致，且偏保守；仓库内没有产品代码调用 |
| 已标记但 `Message` 为空的错误，`PublicMessage` 返回空串 | 实测如此；空文本由作者显式声明可见，文档没有规定此时回落到 Kind 名 |
| `MarkModelArgument` 改写共享哨兵 | 返回浅副本，已有测试；副本与原值共用 `Attrs` 底层数组，但包内没有代码追加或改写它 |
| `LogValue` 输出 `cause` 原文 | `Error()` 与日志按设计用于本进程诊断 |
| `PanicError` 泄漏 panic 值 | `Error()` 只含位置；panic 值为带类型的 nil `*PanicError` 时重新包装，不会崩溃 |
| 空白之后的 `@` 不脱敏 | 现有测试明确保留该行为 |
| 路径中的凭据不脱敏 | `CHANGELOG.md:2774` 已声明 |

## 移交

- `core/middleware`（P3，机制已复现，日志出口由读代码确认）：`LoggingMiddleware.OnError` 的 godoc 承诺去除错误中 URL 的凭据、query 与 fragment（`core/middleware/middleware.go:376-378`），但它只调用 `RedactURLError`（同文件 `:380`），而后者按 godoc 只处理第一个 `*url.Error`。`errors.Join` 两个 `*url.Error` 后实测输出为 `Get "https://h/p": …` 与 `Get "https://h2/p?key=SECOND": …`，第二个密钥会写入日志。`tools/middleware/logging.go:122` 对文本又做了一次 `redactURLsInText`，不受影响。
