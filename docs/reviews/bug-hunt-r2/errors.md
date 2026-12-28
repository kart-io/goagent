# errors Bug 审核（第二轮）

## 结论

盲审确认 10 条：P0×0、P1×0、P2×4、P3×6，全部已复现；存疑 1 条。

对比后成立 11 条：P2×6、P3×5。两轮一致 3 条，第一轮独有·成立 1 条，否定 0 条，新增 5 条（含第一轮存疑转成立 1 条）；另有 1 条（`errors-r2-01`）与第一轮移交的 `core-05` 同根因，不算新增，跨目录汇总时应与 `core-r2-03` 去重。本轮漏报了 `errors-01`，`errors-r2-06` 的定级由 P3 更正为 P2，详见末节。

最重要的三条：

1. `errors-r2-01`：错误链里有多个 `*url.Error` 时只脱敏第一个；第一个本来就干净时，内层密钥原样进入日志。
2. `errors-r2-02`：query 中先出现 `@`、后出现逗号时，`RedactURL` 会把逗号之后的 query（含 token）原样保留。
3. `errors-r2-03`：userinfo 含逗号（Go 的 `url.URL.String()` 不转义逗号）时，用户名和密码前半段原样保留。

分类器（`classify.go`）与 `docs/design/ERROR_SEMANTICS.md` 的规则逐条对照，只发现一处 nil 识别缺口（`errors-r2-09`）。

盲审独立性：阶段一没有打开 `docs/reviews/` 下的其他文件、项目纪要、git 提交说明或历史记忆；只读了本轮 README（含其他目录的条数汇总），并执行过一次只输出哈希的 `git log -1`。上下文中没有看到钩子注入的历史标题。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `errors/error.go` | 351 | 是 | 无确认缺陷；存疑 1 条 |
| `errors/classify.go` | 263 | 是 | r2-09 |
| `errors/redact.go` | 144 | 是 | r2-01 至 r2-08、r2-10 |
| `errors/kind.go` | 63 | 是 | 未发现问题 |
| `errors/panic.go` | 50 | 是 | 未发现问题 |
| 4 个测试文件 | 763 | 是 | 用于判断有意设计 |

该目录没有子目录。

## 复现方式

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/errors/overlay.json -run '^TestR2' -v ./errors/ ./core/middleware/
```

复现文件：

- `/private/tmp/claude-501/s/907756126884/scratchpad/r2/errors/r2_errors_test.go`
- `/private/tmp/claude-501/s/907756126884/scratchpad/r2/errors/r2_mw_test.go`

基线：`GOWORK=off go test ./errors/` 通过。上面的复现命令预期失败。其中 `TestR2ModelMessageJoin` 对应存疑项，`TestR2CanceledKindRetry` 只打印已排除项的行为，会通过。

## 发现

### errors-r2-01 错误链含多个 `*url.Error` 时只脱敏第一个

- 严重度：P2；证据：已复现（含 `core/middleware` 端到端）
- 位置：`errors/redact.go:112-120`、`errors/redact.go:131-133`
- 触发条件：`RoundTripper` 内部再发一次 HTTP 请求（如先取令牌），内层失败后外层 `http.Client` 再包一层 `*url.Error`；或 `errors.Join` 多个请求错误。
- 实际：`errors.As` 只取第一个。第一个 URL 无需脱敏时，第 117 行直接返回原错误；需要脱敏时，第 120 行仍引用原来的 `ue.Err`，内层 URL 保留。
- 预期：`core/middleware/middleware.go:376-378` 的契约是“URL credentials, query and fragment removed”，没有限定第一个。`RedactURLError` 自己的 godoc（第 109 行）写的是 “the first *url.Error”，所以函数与自身注释相符，缺陷体现在依赖它的日志与工具出口。
- 路径：`LoggingMiddleware.OnError`（`core/middleware/middleware.go:379-387`）直接输出返回值；`tools/http/api_tool.go:281-282` 把返回值写进工具错误文本。`tools/middleware/logging.go:122` 和 `utils/httpclient/client.go:201` 另对整段文本做了正则脱敏，不受影响。

```
TestR2MiddlewareLeaksInnerURL
日志泄漏: [[logging] Error: Get "https://api.example.com/v1": 取令牌: Get "https://auth.example.com/token?client_secret=INNERSECRET": EOF]
TestR2MultiURLError/Join_两个
泄漏 "SECRETB"：Get "https://a/": EOF
        Get "https://b/?k=SECRETB": EOF
```

- 修复方向：遍历整棵错误树，收集全部 `*url.Error` 并逐个替换；`errors.As` 能取到的每个 `*url.Error` 也要是脱敏后的。同步修改 godoc。

### errors-r2-02 query 中 `@` 之后出现逗号，剩余 query 原样保留

- 严重度：P2；证据：已复现
- 位置：`errors/redact.go:28`（配合第 25-27、68-69 行）
- 触发条件：`https://h/p?email=a@b.com&ids=1,2&token=SECRET` 这类未转义的 URL。
- 实际：第 28 行把带协议头的整段传给 `stripUserinfo`。协议头里的冒号使第 68 行条件成立，于是截到 `@` 之后，`?` 随之消失，`inQuery` 误判为 false，逗号后的片段被当作新地址保留。
- 预期：现有测试“query 中逗号后的片段不保留”（`errors/redact_test.go:21`）。把 `a@b.com` 换成 `ab` 的对照断言通过。

```
泄漏 "APISECRET"：https://api.example.com/v1/users,2&token=APISECRET
泄漏 "APISECRET"：Get "https://api.example.com/v1/users,2&token=APISECRET": EOF   （经真实 http.Client 与 RedactURLError）
```

- 修复方向：计算 `inQuery` 前先去掉协议头，与 `redactSingleURL` 用同一套切分。

### errors-r2-03 userinfo 含逗号时凭据被拆开并保留

- 严重度：P2；证据：已复现
- 位置：`errors/redact.go:17-31`
- 触发条件：用户名或密码含逗号。`url.UserPassword("admin", "hunter2,tail")` 的 `String()` 输出就是未转义的逗号，属于合法 URL。
- 实际：先按逗号切分，前半段 `https://admin:hunter2` 没有 `@`，不会被识别为 userinfo。
- 预期：`RedactURL` 契约是去除 userinfo。

```
输入 https://admin:hunter2,tail@db.example.com/x
泄漏 "hunter2"：https://admin:hunter2,db.example.com/x
泄漏 "TOKENHEAD"：Get "https://TOKENHEAD,db.example.com/x": EOF   （经真实 http.Client）
```

标准库 `http.Client` 会把错误里的密码换成 `***`，但保留用户名，所以“令牌放在用户名位置”会经 `RedactURLError` 泄漏；密码则经直接调用 `RedactURL` 或文本脱敏的路径泄漏。

- 修复方向：只在逗号后是新地址时切分，或先识别首个地址的 userinfo 再切分。

### errors-r2-04 URL 解析失败时密码片段仍在错误文本中

- 严重度：P2；证据：已复现
- 位置：`errors/redact.go:120`（保留 `ue.Err` 原文）、`errors/redact.go:57-60`（遇空白停止查找 `@`）
- 触发条件：密码含未转义的 `/` 或空格，`http.NewRequest`/`url.Parse` 返回 `*url.Error`。
- 实际：含 `/` 时 URL 已脱敏，但底层原因 `invalid port ":hunter2"` 带着密码前半段；含空格时整个 URL 原样保留。
- 预期：`errors/redact_test.go:23` 明确要处理“密码含未转义斜杠”，`RedactURLError` 应给出同等保护。

```
泄漏 "hunter2"：parse "http://host/path": invalid port ":hunter2" after host
泄漏 "hunter2"：parse "http://user:hunter2 x@host/path": net/url: invalid userinfo
```

- 修复方向：`Op` 为 `parse` 时不输出底层原因原文，URL 无法解析时只保留协议头或固定占位。

### errors-r2-05 顶层为 `*Error` 时 `Message` 中的同一 URL 不脱敏

- 严重度：P3；证据：已复现
- 位置：`errors/redact.go:125-128`
- 触发条件：`Wrapf(urlErr, kind, "请求 %s 失败", rawURL)`。
- 实际：该分支只替换 `Err`，`Message` 原样；同样内容用 `fmt.Errorf` 包装时，第 131-132 行会替换全文。两种包装结果不同。
- 仓库内没有找到把 URL 拼进 `Wrapf` 消息的调用，影响限于使用方代码，因此定 P3。

```
泄漏 "APISECRET"：请求 https://h/v1?key=APISECRET 失败: Get "https://h/v1": EOF
```

- 修复方向：副本的 `Message` 做同样的文本替换。

### errors-r2-06 脱敏后丢失分类与其他错误分支

- 严重度：P3；证据：已复现
- 位置：`errors/redact.go:133`、`errors/redact.go:142-144`
- 触发条件：`*Error` 外面还有一层 `fmt.Errorf`，或 `*url.Error` 与其他错误 `Join`。
- 实际：`urlRedactedError` 只把 `Is` 委托给原错误，`Unwrap` 直接跳到 `*url.Error`。`KindOf`、`IsFault`、`IsRetryable`、`PublicMessage` 的结论改变，`errors.As` 取不到 `*PanicError` 等其他节点。
- 预期：`errors/redact_test.go:118` 要求“Error 包装后 Kind 判断保持”，多包一层不应改变结论。
- 仓库内的日志调用点不再对返回值分类，`tools/http/api_tool.go:282` 会重新包成 `KindInternal`，因此定 P3。

```
前 kind=permission_denied fault=false public="无权访问"；后 kind=internal fault=true public="internal error"
脱敏改变了可重试性
脱敏后 errors.As 取不到其他分支
```

- 修复方向：重建错误树时只替换 `*url.Error` 节点，保留其余节点。

### errors-r2-07 key=value DSN 的合法写法绕过脱敏

- 严重度：P3；证据：已复现
- 位置：`errors/redact.go:75`、`errors/redact.go:78-85`、`errors/redact.go:96-103`
- 触发条件与实际：
  - `host = db password = hunter2`：libpq 语法允许等号两侧有空格，首个字段没有 `=`，不被识别为 DSN，原样返回。
  - 任意值含 `://`：第 75 行直接判为非 DSN。
  - 引号值含空格与 `host=`：按空白切分后，密码片段被当作 `host` 保留。

```
泄漏 "hunter2"：host = db password = hunter2 dbname = app
泄漏 "hunter2"：host=db password=hunter2://x dbname=app
泄漏 "hunter2"：host=db host=hunter2' dbname=app
```

- 仓库内没有把 DSN 传给 `RedactURL` 的调用，因此定 P3。
- 修复方向：按 libpq 规则解析键值（引号、转义、等号旁空格）；先判断键值形式，再判断 `://`。

### errors-r2-08 无协议头地址的参数含 `://` 时凭据保留

- 严重度：P3；证据：已复现
- 位置：`errors/redact.go:36-39`
- 实际：把第一个 `://` 之前的全部内容当作协议头前缀，前缀里的 `user:password@` 不处理。

```
RedactURL("admin:hunter2@tcp(db:3306)/app?x=http://y")    → admin:hunter2@tcp(db:3306)/app
RedactURL("admin:hunter2@h/cb?next=https://y/z")          → admin:hunter2@h/cb
```

- 预期：`errors/redact_test.go:33` 要求去掉 MySQL DSN 的凭据。
- 修复方向：只有 `://` 之前是合法协议名时才当作协议头。

### errors-r2-09 指向“嵌入 nil 语义值的结构体”的指针不被识别为 nil

- 严重度：P3；证据：已复现
- 位置：`errors/classify.go:136-145`
- 触发条件：自定义错误嵌入 `*Error`（经别名）或 `Fault` 等接口，字段为 nil，并以指针形式返回；或经嵌入的非 nil 指针间接嵌入 nil。
- 实际：指针只检查自身是否为 nil，不看所指结构体。嵌入 nil `*Error` 时，`IsFault` 返回 false，故障不会经 `execution.Report` 上报；嵌入 nil `Fault` 接口时，`IsFault` 直接 panic。
- 预期：`errors/classify.go:129-130` 的注释说明不调用这类节点的方法，避免把 nil 接收者的提升方法当作声明。设计文档规则 7 的措辞是“结构体值”，指针形式没有写成取舍。
- 仓库内没有这样的嵌入类型，因此定 P3。

```
*errors.embPtr kind=internal fault=false public="internal"
指向嵌入 nil Fault 的结构体：panic runtime error: invalid memory address or nil pointer dereference
```

- 修复方向：对非 nil 指针解引用后再检查嵌入字段，并递归处理嵌入指针。

### errors-r2-10 链中有类型化 nil `*url.Error` 时 `RedactURLError` panic

- 严重度：P3；证据：已复现
- 位置：`errors/redact.go:113-116`
- 实际：`errors.As` 命中 nil 指针后读取 `ue.URL`。同一错误经 `fmt` 打印是安全的（输出 `w: <nil>`），加了脱敏反而崩溃。
- 预期：分类器对类型化 nil 有明确保护，脱敏函数用在错误日志路径上，不应引入 panic。

```
原文本: w: <nil>
panic: runtime error: invalid memory address or nil pointer dereference
```

- 修复方向：`ue == nil` 时按没有命中处理。

## 存疑

- `errors/error.go:264-270`，`ModelMessage` 用 `errors.As` 取第一个 `ModelVisible`。`*Error` 总是实现该接口，所以 `Join(未标记的 *Error, 已标记的参数错误)` 返回 `"", false`，而 `PublicMessage` 返回 `"id 必填"`；调换顺序后 `ModelMessage` 能取到文本。缺的证据是契约：文档没有规定多分支时如何取值，仓库内也没有调用方。最短验证步骤：由维护者确认混合 `Join` 是否应返回可见文本。

## 已排除

- `Join` 中取消掩盖故障、`Kind` 节点的取消降级、`PanicError` 包装取消、显式 `FaultFlag`：代码与 `ERROR_SEMANTICS.md` 规则 1-9 及结果表一致，现有测试覆盖。
- `&Error{Kind: canceled, Retry: &true}` 判为可重试：`IsRetryable` 的 godoc 写取消分支从不重试，但设计文档只限定降级分支与取消叶子，显式声明优先，按设计处理。
- 深度 64、节点 4096 的上限以及钻石形 `Join` 判为故障：规则 8 写明的取舍。实测恰好 64 层包装即为故障，与“深度上限 64”相符。
- `http://h:8080/p?email=a@b.com` 输出 `http://b.com`：结果丢失主机但不泄密。为覆盖“密码形似端口”和“密码含未转义问号”（`errors/redact_test.go:24-25`）而有意从严。
- `RootCause`、`ErrorChain` 遇到自引用 `Unwrap` 不终止：标准库 `errors.Is` 同样如此，违反 `Unwrap` 约定的实现不在契约内。
- `MarkModelArgument(err)` 对 `fmt.Errorf` 包装原样返回：godoc 只承诺处理作为 `error` 返回的 `*Error`。
- 类型化 nil `*Error`、`*PanicError`：方法均有 nil 接收者处理或不解引用，现有测试覆盖。
- `isSelf` 比较不可比较类型时 panic：两侧动态类型不同，Go 直接返回 false。
- `embedCache` 并发：`sync.Map` 存只读切片，重复计算结果相同。
- 失败工件往返：`core/failure.go` 的 `restoredFailure` 显式声明全部语义，分类四项与原错误一致。

## 移交

无。`errors-r2-01` 的受影响出口在 `core/middleware` 与 `tools/http`，根因在本目录。

## 与第一轮对比

阶段二的验证命令（同一注入表，新增 `tools/http` 端到端）：

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/errors/overlay.json -run '^TestR2' -v ./errors/ ./core/middleware/ ./tools/http/
```

新增文件：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/errors/r2_api_test.go`；`r2_errors_test.go` 末尾追加了 `TestR2Phase2Round1`。

### 第一轮编号

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| errors-01（P2） | 无 | 第一轮独有·成立 | `errors/redact.go:68-69`。`TestR2Phase2Round1` 重跑三个输入，均输出 `https://b.com&api_key=S3CRET` 一类结果，经真实 `http.Client` 与 `RedactURLError` 也泄漏。**更正本轮“已排除”第 4 项**：本轮看到了主机被换成 `b.com`，却只用 `@` 后没有密钥的输入判断“不泄密”，结论错误。CHANGELOG 只声明路径含 `@` 时过度裁剪，不包括泄漏。维持 P2 |
| errors-02（P2） | errors-r2-03（P2） | 两轮一致 | `errors/redact.go:21-31`，密码含逗号的情形相同。第一轮还发现 query 中逗号后的片段含 `://` 时会被保留（第 25 行），本轮漏了这一支，已复现：`https://h/authorize,b&client_secret=S3CRET&redirect_uri=https://app/cb` |
| errors-03（P2） | errors-r2-06（P3） | 两轮一致 | `errors/redact.go:133,143`。应取 P2：本轮没有测到 `Join(内部故障, 取消的 *url.Error)`，重跑后故障变为 `canceled`，把它交给 `execution.Report` 会被跳过；这是公开函数，且测试与 CHANGELOG 都要求保留分类。仓库内没有依赖脱敏后分类的调用方，不升 P1 |
| errors-04（P3） | errors-r2-07、errors-r2-08（均 P3） | 两轮一致 | 第一轮合为一条，本轮按根因拆成键值解析与协议头识别两条。输入与输出一致，维持 P3 |

按第一轮编号计，两轮一致 3 条；`errors-r2-07`、`errors-r2-08` 按本轮编号计 2 条。

### 第一轮存疑与移交

| 项 | 第二轮编号 | 结论 |
|---|---|---|
| 存疑 1：指针形式、嵌入 nil `*Error` 的类型被判为非故障 | errors-r2-09 | 成立，P3。规则 7 只写了“结构体值”，但 `errors/classify.go:129-130` 说明的保护目的对指针同样落空；本轮新增证据是嵌入 nil `Fault` 接口时分类函数直接 panic，这不能解释为取舍 |
| 移交 `core/middleware`（core-05，P3） | errors-r2-01（P2） | 成立，同一根因，不算新增。第一轮只有 `Join` 情形；本轮补充了 `http.Client` 嵌套情形，此时第一个 URL 干净也会泄漏，并有中间件日志输出。取 P2，与 `docs/reviews/bug-hunt-r2/core.md` 的 `core-r2-03` 定级一致 |

第一轮把“`ModelMessage` 在外层未标记时取不到内层文本”列为已排除，理由是由最外层决定。单链上同意；`Join` 的各分支没有内外层之分，本轮仍列存疑。

### 第二轮新增

已在 `docs/reviews/BUG_HUNT_REPORT.md`、`docs/reviews/GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md` 和 `doc/项目纪要-costa.md` 中查重，没有找到推迟或取舍记录。

| 编号 | 严重度 | 说明 |
|---|---|---|
| errors-r2-02 | P2 | 与 errors-01、errors-02 相邻但触发条件不同：不需要端口或其他冒号，逗号后也不需要 `://`；出错点是第 28 行传入了协议头。`APITool` 端到端复现，`ToolOutput.Error` 含 `http://localhost./v1,2&token=S3CRET` |
| errors-r2-04 | P2 | `APITool` 端到端复现，`ToolOutput.Error` 含 `invalid port ":S3CRET" after host`。CHANGELOG 第 2776 行写明解析错误也统一脱敏。本轮 `utils` 报告的移交项记录了同一现象，汇总时按本条计 |
| errors-r2-05 | P3 | 顶层 `*Error` 的 `Message` 中的 URL 不替换 |
| errors-r2-09 | P3 | 第一轮存疑转成立 |
| errors-r2-10 | P3 | 类型化 nil `*url.Error` 导致 panic |

`APITool` 的两条证据只说明密钥进入 `ToolOutput.Error` 与返回错误的文本，没有验证它会不会进入模型。

### 修复时的注意点

errors-01、errors-r2-02、errors-r2-03、errors-r2-07、errors-r2-08 都来自 `RedactURL` 的字符串切分；errors-r2-01、errors-r2-04、errors-r2-05、errors-r2-06、errors-r2-10 都来自 `RedactURLError`。逐条打补丁容易互相影响，建议各作为一组处理，并把本报告的全部输入加入回归测试。

## 主会话复核

- 重跑三个包的 `^TestR2`，结果与报告一致；包括 `APITool` 与日志中间件的端到端泄漏。
- 已对读 `redact.go` 全文，切分与错误替换路径均与描述相符。
- `errors-r2-01` 与已计入 `core` 的 `core-r2-03`（第一轮 core-05）同根因，本目录不计数；修复位置在本目录。
- `errors-r2-04` 计在本目录，`utils` 的同名移交不另计。`ModelMessage` 在 `Join` 下的取值仍存疑，待维护者确认。
- 统一口径：成立 10 条（P2×5：errors-01、errors-03、r2-02、r2-03、r2-04；P3×5：r2-05、07、08、09、10）。两轮一致 3（对应本轮 4 条，errors-04 拆成 r2-07、r2-08），第一轮独有成立 1，否定 0，新增 5。
