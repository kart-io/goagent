# tools 子目录 Bug 审核

范围：`tools/` 下 compute、http、middleware、policy、search、shell、skill、spill、taskspace、toolargs 的非测试 `.go` 文件（根包见 `tools.md`）。这些文件自基线 `093f5ff1` 起未改动。

## 结论

> 主会话复核（12-28-2026 22:30:19）：14 条均已重跑复现并对照源码，成立；定级不变。01 维持 P1：`Rule.Command` 的 godoc 已写明拒绝规则可被绕过、不能当作安全边界。另并入 `core-taskspace` 移交的 1 条，编号 15（P2）。补充 05：`division by zero` 在默认配置下同样会中止 Agent 运行（附录 `TestAuditCalcLoop` 的 `1/0` 一行），改成返回计算错误只能让原因明确，要让模型能纠正须改用 `tools.Rejected`。
>
> 补记（12-28-2026 22:38:08）：并入 `cache` 移交的 1 条，编号 16（P3），已重跑复现。
>
> 补记（12-28-2026 22:41:49）：并入 `utils` 移交的 1 条，编号 17（P1），已重跑复现。

P0 0 条、P1 3 条、P2 7 条、P3 7 条，另有 2 条存疑。15 个文件全部通读，17 条发现均已复现（含移交并入的 3 条）。

1. `tools-sub-01`：拒绝或询问规则的首词写成路径（`./deploy.sh`、`/usr/local/bin/deploy`）时永不匹配，同一条命令落到放行规则或 `Default`。
2. `tools-sub-02`：HTTP 工具按 float64 解码响应，超过 2^53 的整数 ID 被静默改成另一个数后交给模型。
3. `tools-sub-17`：同一个 `APITool` 实例的多次调用共用 cookie，一个会话的登录态会带到另一个会话的请求里。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `tools/compute/calculator_tool.go` | 398 | 是 | tools-sub-04、tools-sub-05、tools-sub-10 |
| `tools/http/api_tool.go` | 560 | 是 | tools-sub-02、tools-sub-03、tools-sub-07、tools-sub-09、tools-sub-17，存疑-1 |
| `tools/middleware/caching.go` | 359 | 是 | tools-sub-16（补记） |
| `tools/middleware/doc.go` | 3 | 是 | 无 |
| `tools/middleware/logging.go` | 208 | 是 | 无 |
| `tools/middleware/middleware.go` | 16 | 是 | 无 |
| `tools/middleware/rate_limit.go` | 278 | 是 | 无 |
| `tools/middleware/wrap.go` | 98 | 是 | 无 |
| `tools/policy/policy.go` | 252 | 是 | tools-sub-01 |
| `tools/search/search_tool.go` | 309 | 是 | tools-sub-11、tools-sub-12 |
| `tools/shell/shell_tool.go` | 462 | 是 | tools-sub-14，存疑-2 |
| `tools/skill/tool.go` | 146 | 是 | 无 |
| `tools/spill/spill.go` | 511 | 是 | tools-sub-13 |
| `tools/taskspace/taskspace.go` | 296 | 是 | tools-sub-08、tools-sub-15 |
| `tools/toolargs/toolargs.go` | 374 | 是 | tools-sub-06 |

## 发现

复现代码见文末[附录](#附录复现代码)。

### tools-sub-01 首词带路径的拒绝、询问规则永不匹配

- 严重度：P1
- 证据级别：已复现
- 位置：`tools/policy/policy.go:234-239`，由 `:123` 调用
- 触发条件：`Deny` 或 `Ask` 规则的 `Command` 首词含 `/`；同时有更宽的 `Allow` 规则，或 `Default` 为 `Allow`。
- 实际：`restrictedPrefix` 把命令首词换成 `path.Base`，规则首词不变，`deploy.sh` 与 `./deploy.sh` 不等，规则被跳过。`Allow` 规则要求首词完全相同，所以带路径的写法对 `Allow` 有效、对 `Deny` 与 `Ask` 无效。
- 预期：`Rule.Command` 的 godoc 写明命令以这些词开头即匹配。文档只说比较首词的文件名，没有要求规则不能带路径，也没有报错。
- 查重与边界：文档声明的绕过方式是 `env rm`、`sh -c`、脚本文件，不含逐字相同的命令。`Default` 为 `Ask` 且无放行规则命中时，结果只是由拒绝变为询问。
- 输出：

  ```
  Deny "/usr/local/bin/deploy" 对命令 "/usr/local/bin/deploy" => Allow
  Deny "./deploy.sh" 对命令 "./deploy.sh" => Allow
  Deny "scripts/deploy.sh prod" 对命令 "scripts/deploy.sh prod" => Allow
  Deny "deploy.sh" 对命令 "./deploy.sh" => Deny
  Allow ./deploy.sh + Ask ./deploy.sh prod => Allow
  ```

- 修复方向：原词序列与取文件名后的词序列任一匹配即命中。

### tools-sub-02 HTTP 响应中的大整数被改成另一个数

- 严重度：P1
- 证据级别：已复现
- 位置：`tools/http/api_tool.go:286-291`
- 触发条件：JSON 响应含绝对值超过 2^53 的整数，如雪花 ID、部分平台的订单号。
- 实际：`json.Unmarshal` 解码到 `any`，数字成为 float64 并舍入。调用仍然成功，模型拿错误的 ID 继续查询或修改。
- 预期：数字原样交给模型。仓库对方向相反的工具参数已专门处理（`tools/toolargs` 保留 `json.Number`，注释写明避免舍入后操作到错误对象）。
- 输出：

  ```
  服务端 id=9007199254740993 next=1790000000000000001; 交给模型 {"id":9007199254740992,"next":1790000000000000000}
  ```

- 修复方向：解码时传 `json.UseNumber`。结果中的数字类型会由 float64 变为 `json.Number`，直接断言类型的 Go 调用方受影响；可像 `toolargs.Parse` 那样只在丢精度时保留原文。

### tools-sub-03 模型可经 Host 请求头带着默认凭据访问其他虚拟主机

- 严重度：P2
- 证据级别：已复现
- 位置：`tools/http/api_tool.go:220-234`、`:246-248`；resty v2.17.2 `client.go:1225-1226`
- 触发条件：配置了 `baseURL`，默认请求头含凭据；`baseURL` 所在的网关或反向代理按 `Host` 分流；模型在 `headers` 中给出 `Host`。
- 实际：同源检查只看 URL。resty 把 `Host` 头写入 `RawRequest.Host`，同一入口上的其他虚拟主机会收到请求与默认 `Authorization`。
- 预期：`APITool` 的 godoc 写明“配置 baseURL 时只允许访问该 scheme 与主机（含重定向），默认请求头里的凭据不会发往其他主机”。
- 边界：TCP 连接仍到 `baseURL` 的地址，只能到达同一入口后的主机，故定 P2。
- 输出：

  ```
  baseURL=http://127.0.0.1:53065 收到 Host="admin.internal" Authorization="Bearer secret"
  ```

- 修复方向：拒绝参数中的 `Host` 头（比较时不区分大小写）。

### tools-sub-04 高级计算器不按 CalculatorOperations 限制操作

- 严重度：P2
- 证据级别：已复现
- 位置：`tools/compute/calculator_tool.go:236`、`:246-249`；`run` 从不读取 `a.operations`
- 触发条件：宿主只开放部分操作，如 `CalculatorOperations{Add: true}`。
- 实际：所有操作都可用，schema 的 `enum` 也列出全部 12 种。
- 预期：`tools/README_CN.md:24` 写明“由 `CalculatorOperations` 选择开放的操作”。
- 输出：`只开放 Add: power[2 10] => 1024 success=true err=<nil>`
- 修复方向：按配置生成 `enum` 并在 `run` 中检查。`sin`、`cos`、`tan`、`log`、`ln` 没有对应字段，需先定它们是否始终开放。

### tools-sub-05 计算溢出或无定义时以成功返回 Inf、NaN

- 严重度：P2
- 证据级别：已复现
- 位置：`tools/compute/calculator_tool.go:70`（基础）、`:393`（高级）；后果在 `builder/tool_events.go:323-324`
- 触发条件：`10^400`、`0^-1`、`(-8)^0.5`，或高级计算器的 `sqrt(-1)`、`ln(0)`。
- 实际：工具返回 `Success: true`，值为 Inf 或 NaN，JSON 无法编码。Agent 运行以编码错误中止；持久执行时该调用记为失败，恢复时要求宿主处理。
- 预期：像 `division by zero` 一样返回计算错误，说明原因。
- 边界：默认装配下 `1/0` 的错误同样会中止运行。差别在于这里报成功，错误文本与计算无关，直接使用返回值的 Go 调用方会拿到 Inf 或 NaN。
- 输出：

  ```
  "10^400" => +Inf success=true err=<nil> | 编码: json: unsupported value: +Inf
  Agent 循环 1/0:    err=calculation failed: division by zero
  Agent 循环 10^400: err=json: unsupported value: +Inf
  持久 第 1 次: out=<nil> err=json: unsupported value: +Inf
  持久 第 2 次: out=<nil> err=operation "tool/c1" needs host attention (execution)
  ```

- 修复方向：返回前检查 `math.IsInf` 与 `math.IsNaN`，返回计算错误。

### tools-sub-06 极小指数的数字使参数解析长时间占用 CPU

- 严重度：P2
- 证据级别：已复现
- 位置：`tools/toolargs/toolargs.go:193`、`:368`、`:372`，经 `Parse` → `restore`（`:286-295`）进入
- 触发条件：模型输出的工具参数含多个 `1e-999999` 这类数字，例如受不可信内容诱导。
- 实际：`big.Rat` 为每个数字构造约百万位的整数。`Float64` 对下溢返回 0 且不报错，前面的范围检查拦不住。解析与校验各约 11 ms/个，耗时随数字个数线性增长；两个函数都不接收 ctx，无法取消。
- 预期：解析耗时与参数长度相称。
- 输出：

  ```
  1e-999999 x200 原文 2007 字节 parse ok=true 2.251070166s validate 2.255919458s err=<nil>
  ```

  按此推算，100 KB 参数约需 200 秒以上（推断，未实测）。
- 可达性：`builder/durable_turn.go:280` 与 `builder/tool_events.go:217` 直接解析模型输出。
- 修复方向：构造 `big.Rat` 前限制指数绝对值，超出 float64 可表示范围的按无效参数处理。

### tools-sub-07 请求头的数字与 null 被改写

- 严重度：P2
- 证据级别：已复现
- 位置：`tools/http/api_tool.go:224-227`
- 触发条件：模型在 `headers` 中给出数字或 null。schema 只要求 `headers` 是对象，不限制值类型，校验会放行。
- 实际：`fmt.Sprint(float64)` 对 1000000 及以上的整数输出科学计数法，null 输出 `<nil>`，请求照常发出。
- 预期：发送数字原文；null 被拒绝或忽略。
- 输出：`X-Account="1.2345678e+07" X-Null="<nil>"`（模型给的是 `12345678` 与 `null`）
- 修复方向：schema 声明 `additionalProperties: {"type": "string"}`，`run` 中拒绝非字符串值。

### tools-sub-08 键无效的 workspace_write 崩溃后无法恢复

- 严重度：P2
- 证据级别：已复现
- 位置：`tools/taskspace/taskspace.go:192-199`；错误来自 `core/taskspace/store.go:166-171`，中止点在 `core/durable/operation.go:427-430`
- 触发条件：持久执行；模型给出无效键（如 `api//auth`）；进程在拒绝结果落盘前中断。
- 实际：`Reconcile` 调用 `Recall`，后者对无效键返回 `KindInvalidInput`。`Reconcile` 只把 `KindPermissionDenied` 当作“首次必被拒”，其余错误上抛，每次恢复都失败。
- 预期：同函数注释写明“参数无效时首次调用必然被拒、没有写入，交给 Dispatcher 重跑得到同样的拒绝”。同样崩溃点下，缺 `refs` 的 `finding` 能正常恢复。
- 输出：

  ```
  首次（落盘前崩溃）: crash before result was saved
  恢复 1: out=<nil> err=键 "api//auth" 无效：须为 1-256 字节的 UTF-8，不含控制字符，不以 / 开头或结尾，不含 //
  恢复 2、3：同上
  ```

- 修复方向：`KindInvalidInput` 与 `KindPermissionDenied` 同样处理。

### tools-sub-09 HTTP 超时的小数与超大值使请求立即超时

- 严重度：P3
- 证据级别：已复现
- 位置：`tools/http/api_tool.go:239-243`
- 触发条件：`timeout` 为 0 到 1 之间的小数（schema 要求整数，因此限于不经 Dispatcher 校验的调用），或约 9.2e9 以上的整数（schema 允许）。
- 实际：`time.Duration(timeoutSec)*time.Second` 先截断小数再相乘，得到 0；超大值相乘溢出为负。请求未等待响应就报超时。
- 预期：0.5 秒按 0.5 秒执行，超大值不短于客户端超时。
- 输出：`timeout=0.5 耗时 28.959µs`，错误为 `context deadline exceeded`；`timeout=1e10` 得到同样错误。
- 修复方向：先以浮点乘 `time.Second`，并对上限取截断值。

### tools-sub-10 计算器把空格隔开的两个数连成一个

- 严重度：P3
- 证据级别：已复现
- 位置：`tools/compute/calculator_tool.go:79`
- 触发条件：表达式漏写运算符，如 `1 2 + 3`。
- 实际：先删除全部空格，按 `12+3` 算出 15 并报成功。
- 预期：报表达式无效。
- 输出：`"1 2 + 3" => 15 success=true err=<nil>`
- 修复方向：在解析器中于词之间跳过空格，不预先删除。

### tools-sub-11 部分引擎正常返回空结果时误报全部失败

- 严重度：P3
- 证据级别：已复现
- 位置：`tools/search/search_tool.go:272-274`
- 触发条件：至少一个引擎成功但无结果，另一个失败。
- 实际：返回 `all search engines failed`，并丢弃各引擎的错误原因。
- 预期：代码注释为“如果所有引擎都失败，返回错误”，应比较失败数与引擎数。
- 输出：`一个空结果、一个失败: [] err=all search engines failed`
- 修复方向：`len(errors) == len(a.engines)` 时才报错，并用 `errors.Join` 保留原因。

### tools-sub-12 没有 URL 的搜索结果只剩一条

- 严重度：P3
- 证据级别：已复现
- 位置：`tools/search/search_tool.go:289-301`
- 触发条件：引擎返回多条 `URL` 为空的结果，如内部知识库。
- 实际：空 URL 被当作相同 URL，只保留分数最高的一条。
- 预期：只合并 URL 相同的重复结果。
- 输出：输入甲、乙两条，返回 `[{甲 ...}]`。
- 修复方向：URL 为空时不参与去重。

### tools-sub-13 并发清理落盘文件时 Prune 报错并提前停止

- 严重度：P3
- 证据级别：已复现
- 位置：`tools/spill/spill.go:268-279`
- 触发条件：两个进程或协程同时对同一目录执行 `Prune`，或遍历期间文件被其他程序删除。
- 实际：`d.Info` 或 `root.Remove` 返回文件不存在，遍历中止，剩余文件由另一方或下次清理处理。
- 预期：文件已不存在即目的达到，应继续。
- 输出：`轮 0: errs=[removeat 001.txt: no such file or directory <nil>] 剩余过期文件=0`（5 轮均有一方报错）
- 修复方向：忽略 `fs.ErrNotExist`。

### tools-sub-14 命令未启动时退出码报 0

- 严重度：P3
- 证据级别：已复现
- 位置：`tools/shell/shell_tool.go:234-237`
- 触发条件：白名单中的程序不存在，或因权限、工作目录等原因启动失败。
- 实际：`ProcessState` 为 nil，`exit_code` 保持 0，与正常成功相同。
- 预期：退出码不表示成功。
- 边界：`Success` 为 false 且返回错误，只影响直接读 `Result["exit_code"]` 的调用方。
- 输出：`result=map[... exit_code:0 output: truncated:false] success=false err=exec: "no-such-cmd-xyz": executable file not found in $PATH`
- 修复方向：未启动时置 -1 或不返回该字段。

### tools-sub-15 工作区锁失效时 workspace_write 返回业务拒绝，写入丢失且不重试

- 严重度：P2
- 证据级别：已复现（工具层）；`ErrScopeRemoved` 一支与经 Dispatcher 落日志由读码得出
- 位置：`tools/taskspace/taskspace.go` 的 `reject`（约 `:275`）
- 触发条件：写入提交前工作区锁失效（`durable.ErrLeaseLost`）或作用域已删除（`ErrScopeRemoved`）。
- 实际：两者都是 `KindConflict`，被当作模型可纠正的版本冲突转成拒绝结果，`err=nil`。写入没有发生，调用却记为完成，恢复时只重放、不重试。
- 预期：作为错误上抛。`tools/rejected.go:12-17` 写明未完成的调用应返回错误。
- 复现与输出：见 [core-taskspace.md](core-taskspace.md) 的“移交”第 1 条。
- 修复方向：先用 `errors.Is` 排除这两个错误，或只在带 `current_version` 属性时转成拒绝。

### tools-sub-16 参数含非法 UTF-8 时缓存撞键，返回另一组参数的结果

- 严重度：P3
- 证据级别：已复现
- 位置：`tools/middleware/caching.go:292-304`（`defaultCacheKeyFunc`）
- 触发条件：工具列入 `WithReadOnlyTools`，宿主直接以 Go 值传入仅非法字节不同的参数，如 `a\xe4` 与 `a\xe5`。从 JSON 解码的模型参数已替换非法字节，不受影响。
- 实际：`json.Marshal` 把两者都写成替换符，键相同；第二次不执行工具，返回第一次的结果。
- 预期：不同参数不共用缓存。该函数已约定参数无法序列化时返回空键、不缓存。
- 修复方向：发现非法 UTF-8 时同样返回空键。
- 复现与输出：见 [cache.md](cache.md) 的“移交”。

### tools-sub-17 `APITool` 跨调用共用 cookie，登录态串到其他会话

- 严重度：P1（工具实例通常由多个会话共用；需要目标服务用 `Set-Cookie` 维持登录态）
- 证据级别：已复现（同一实例连续两次调用；没有搭建两个会话的 Agent）
- 位置：`tools/http/api_tool.go:105`；`utils/httpclient/client.go:129` 的 `resty.New()` 自带 cookie jar
- 触发条件：同一工具实例先后服务两个会话，前一个会话的响应带 `Set-Cookie`
- 实际：后一次请求自动带上前一次的 cookie，服务端按前一个会话的身份处理。
- 预期：不同会话互不影响。源码、README 与指南都没有说明会保留 cookie。
- 复现：先请求返回 `Set-Cookie: sid=session-a` 的 `/login`，再请求回显 `Cookie` 头的 `/x`

```text
body:sid=session-a
```

- 修复方向：`APITool` 关闭 cookie jar；需要保持登录态的宿主自行配置 `Cookie` 请求头。

## 存疑

- **存疑-1 部分非公网地址被放行**（`tools/http/api_tool.go:318-369`）：`publicAddress` 对 `168.63.129.16`（Azure 平台地址）与 `fec0::/10`（已弃用的站点本地地址）返回 true（已实测），而 godoc 称默认拒绝云元数据地址。缺少的证据：在 Azure 虚拟机内能否经该工具取得敏感数据，该服务可能要求特定请求头或端口。最短验证：在 Azure 虚拟机内用未配置 `baseURL` 的工具请求 `http://168.63.129.16/?comp=versions`。
- **存疑-2 Shell 输出不标不可信**（`tools/shell/shell_tool.go`）：工具没有声明 `UntrustedOutput`。白名单含 `curl` 或可读外部文件的命令时，外部内容进入上下文不产生污点，后续写工具不触发污点审批。`interfaces/tool.go` 要求来自宿主控制之外的结果标为不可信，但 shell 输出是否属于此类取决于白名单，也可由宿主用 `MetadataOverrides` 声明，README 没有说明。需维护者确认是否为有意设计。

## 已排除

| 怀疑 | 排除理由 |
|---|---|
| 包装后丢失 `DurablePolicyProvider`、`ReconcilableTool`，导致 POST 重跑 | Dispatcher 用 `unwrapToolAs` 沿 `Unwrap` 查找，README 也声明包装层不转发 |
| 缓存包在 Dispatcher 工具外层绕过授权 | 审计 G-01，现已在装配时 panic |
| 默认缓存键忽略 `__` 前缀参数 | README 已声明 |
| 缓存键不含租户与角色 | README 已声明，要求用 `WithCacheKeyFunc` |
| HTTP 客户端自动重试 POST | `httpclient` 只重试幂等方法，且本工具的 `RetryCount` 为 0 |
| 构建后修改请求头 map 绕过默认头检查 | `cloneConfig` 已复制 |
| `@evil`、`//evil`、`http:@evil` 绕过同源检查 | 实测分别为补成本站路径、被拒绝、被拒绝 |
| 命令输出或响应含非法 UTF-8 时无法编码 | `codec/json` 默认按 v1 规则容忍 |
| Shell 单次超时过大时溢出 | 超过构造值即回落到构造值 |
| `ExecutePipeline` 元字符绕过 | 各段含 shell 控制符或换行时拒绝 |
| `find -exec`、`env`、`sh -c` 绕过白名单或拒绝规则 | README 已声明的取舍 |
| 聚合搜索取消后协程泄漏 | 结果与错误通道的缓冲等于引擎数 |
| 限流桶回收的竞态 | 只回收已补满的桶，最多多放行极少量请求 |
| 落盘文件的路径穿越、符号链接、跨会话读取 | 限定在 `os.Root` 内，并校验会话目录与文件名 |
| 计算器深层嵌套导致栈溢出 | 深度上限 64 |
| `-2^2` 得 -4 | 代码注释声明幂优先于一元负号 |

## 移交

无。

## 附录：复现代码

用 `go test -overlay` 注入各包，命令形式见 README 第 7 条；环境为 go1.27.5 darwin/arm64。

### tools/policy（01）

```go
package policy

import (
	"testing"

	"github.com/kart-io/goagent/tools"
)

func TestAuditPathRule(t *testing.T) {
	names := map[Decision]string{Ask: "Ask", Allow: "Allow", Deny: "Deny"}
	for _, rule := range []string{"/usr/local/bin/deploy", "./deploy.sh", "scripts/deploy.sh prod", "deploy.sh"} {
		p := &Policy{Rules: []Rule{{Tool: "*", Command: rule, Decision: Deny}, {Tool: "sh", Decision: Allow}}}
		cmd := rule
		if rule == "deploy.sh" {
			cmd = "./deploy.sh"
		}
		t.Logf("Deny %q 对命令 %q => %s", rule, cmd, names[p.Decide(&tools.Call{Tool: "sh", Args: map[string]any{"command": cmd}})])
	}
	p := &Policy{Rules: []Rule{{Tool: "sh", Command: "./deploy.sh", Decision: Allow}, {Tool: "sh", Command: "./deploy.sh prod", Decision: Ask}}, Default: Deny}
	t.Logf("Allow ./deploy.sh + Ask ./deploy.sh prod => %s", names[p.Decide(&tools.Call{Tool: "sh", Args: map[string]any{"command": "./deploy.sh prod"}})])
}
```

### tools/http（02、03、07、09，存疑-1）

```go
package http

import (
	"context"
	"fmt"
	nethttp "net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/interfaces"
)

func TestAuditHTTP(t *testing.T) {
	var host, auth, xn, xnull, path string
	srv := httptest.NewServer(nethttp.HandlerFunc(func(w nethttp.ResponseWriter, r *nethttp.Request) {
		host, auth, xn, xnull, path = r.Host, r.Header.Get("Authorization"), r.Header.Get("X-Account"), r.Header.Get("X-Null"), r.URL.String()
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"id":9007199254740993,"next":1790000000000000001}`)
	}))
	defer srv.Close()
	tool := NewAPITool(srv.URL, 5*time.Second, map[string]string{"Authorization": "Bearer secret"})
	run := func(args map[string]any) *interfaces.ToolOutput {
		out, err := tool.Invoke(context.Background(), &interfaces.ToolInput{Args: args})
		if err != nil {
			t.Logf("args=%v err=%v", args, err)
		}
		return out
	}
	out := run(map[string]any{"url": "/a"})
	b, _ := json.Marshal(out.Result.(map[string]any)["body"])
	t.Logf("服务端 id=9007199254740993 next=1790000000000000001; 交给模型 %s", b)
	run(map[string]any{"url": "/a", "headers": map[string]any{"X-Account": float64(12345678), "X-Null": nil}})
	t.Logf("X-Account=%q X-Null=%q", xn, xnull)
	run(map[string]any{"url": "/a", "headers": map[string]any{"Host": "admin.internal"}})
	t.Logf("baseURL=%s 收到 Host=%q Authorization=%q", srv.URL, host, auth)
	for _, u := range []string{"@evil.example/x", "//evil.example/x", "http:@evil.example/x", "?a=1"} {
		path = ""
		run(map[string]any{"url": u})
		t.Logf("url=%q 到达本服务 path=%q", u, path)
	}
	start := time.Now()
	run(map[string]any{"url": "/a", "timeout": 0.5})
	t.Logf("timeout=0.5 耗时 %v", time.Since(start))
	run(map[string]any{"url": "/a", "timeout": 1e10})
	for _, a := range []string{"168.63.129.16", "fec0::1", "192.88.99.1", "::127.0.0.1"} {
		t.Logf("publicAddress(%s)=%v", a, publicAddress(netip.MustParseAddr(a)))
	}
}
```

### tools/compute（04、05、10）

```go
package compute

import (
	"context"
	"testing"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/interfaces"
)

func TestAuditCalc(t *testing.T) {
	c := NewCalculatorTool()
	for _, e := range []string{"1 2 + 3", "10^400", "0^-1", "(-8)^0.5", "2^-1", "-2^2", "1e308*10-1e308*10"} {
		out, err := c.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"expression": e}})
		_, merr := json.Marshal(out)
		t.Logf("%q => %v success=%v err=%v | 编码: %v", e, out.Result, out.Success, err, merr)
	}
	a := NewAdvancedCalculatorTool(CalculatorOperations{Add: true})
	for _, op := range []struct {
		op string
		n  []any
	}{{"power", []any{2.0, 10.0}}, {"sqrt", []any{-1.0}}, {"ln", []any{0.0}}} {
		out, err := a.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"operation": op.op, "operands": op.n}})
		_, merr := json.Marshal(out)
		t.Logf("只开放 Add: %s%v => %v success=%v err=%v | 编码: %v", op.op, op.n, out.Result, out.Success, err, merr)
	}
}
```

### tools/compute 持久执行（05）

```go
package compute

import (
	"context"
	"testing"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

func TestAuditDurable(t *testing.T) {
	j, _ := durable.NewFileStore(t.TempDir())
	reg := tools.NewRegistry()
	_ = reg.Register(NewCalculatorTool())
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), j)
	for i := range 2 {
		out, err := d.Invoke(ctx, tools.ToolRequest{Name: "calculator", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"expression": "10^400"}}})
		t.Logf("第 %d 次: out=%v err=%v", i+1, out, err)
	}
}
```

### builder（05 的 Agent 循环）

```go
package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/tools/compute"
)

func TestAuditCalcLoop(t *testing.T) {
	for _, expr := range []string{"1/0", "10^400", "(-8)^0.5"} {
		for range 1 {
			reg := tools.NewRegistry()
			require.NoError(t, reg.Register(compute.NewCalculatorTool()))
			d, err := tools.NewDispatcher(reg, tools.DispatchConfig{ReturnArgumentErrors: true})
			require.NoError(t, err)
			ts := d.Tools()
			model := nativeModel(
				[]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: []llm.ToolCall{nativeCall("a", "calculator", `{"expression":"`+expr+`"}`)}}},
				[]*llm.StreamChunk{{Delta: "结果过大"}, {Done: true, FinishReason: "stop"}},
			)
			agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: ts, Loop: LoopConfig{MaxIterations: 4}}))
			require.NoError(t, err)
			out, err := agent.AsRunnable().Invoke(context.Background(), "计算")
			t.Logf("%s: out=%v err=%v 模型轮数=%d", expr, out != nil, err, len(model.requests))
		}
	}
	_ = interfaces.ToolInput{}
}
```

### tools/toolargs（06）

```go
package toolargs

import (
	"strings"
	"testing"
	"time"
)

func TestAuditArgs(t *testing.T) {
	s, err := Compile(`{"type":"object","properties":{"a":{"type":"array","items":{"type":"number","minimum":0}}}}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, num := range []string{"1e-999999", "1.0000000000000000000001e-999999"} {
		n := 200
		raw := `{"a":[` + strings.TrimSuffix(strings.Repeat(num+",", n), ",") + `]}`
		st := time.Now()
		args, ok := Parse(raw)
		p := time.Since(st)
		st = time.Now()
		err = s.Validate(args)
		t.Logf("%s x%d 原文 %d 字节 parse ok=%v %v validate %v err=%v", num, n, len(raw), ok, p, time.Since(st), err)
	}
}
```

### tools/taskspace（08）

```go
package taskspace_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	tstools "github.com/kart-io/goagent/tools/taskspace"
)

func TestAuditReconcileInvalidKey(t *testing.T) {
	for _, args := range []map[string]any{
		{"class": "note", "key": "api//auth", "body": "b"},
		{"class": "finding", "key": "api/auth", "body": "缺 refs"},
	} {
		journal, err := durable.NewFileStore(t.TempDir())
		require.NoError(t, err)
		ctx := taskCtx(durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), &crashResultSave{Store: journal}))
		reg := tools.NewRegistry()
		require.NoError(t, reg.Register(tstools.WriteTool(newSpace(t))))
		d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
		require.NoError(t, err)
		req := tools.ToolRequest{Name: constants.ToolWorkspaceWrite, Input: &interfaces.ToolInput{CallID: "c1", Args: args}}
		_, err = d.Invoke(ctx, req)
		t.Logf("首次（落盘前崩溃）: %v", err)
		for i := range 3 {
			out, err := d.Invoke(ctx, req)
			t.Logf("恢复 %d: out=%v err=%v", i+1, out, err)
		}
	}
}
```

### tools/search（11、12）

```go
package search

import (
	"context"
	"errors"
	"testing"
)

type stub struct {
	r []SearchResult
	e error
}

func (s stub) Search(context.Context, string, int) ([]SearchResult, error) { return s.r, s.e }

func TestAuditSearch(t *testing.T) {
	r, err := NewAggregatedSearchEngine(stub{}, stub{e: errors.New("引擎乙限流")}).Search(context.Background(), "北京天气", 5)
	t.Logf("一个空结果、一个失败: %v err=%v", r, err)
	r, err = NewAggregatedSearchEngine(stub{r: []SearchResult{{Title: "甲", Score: 2}, {Title: "乙", Score: 1}}}).Search(context.Background(), "x", 5)
	t.Logf("两条无 URL 结果: %v err=%v", r, err)
}
```

### tools/spill（13）

```go
package spill

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func TestAuditPrune(t *testing.T) {
	for round := range 5 {
		s, err := New(t.TempDir(), 10)
		if err != nil {
			t.Fatal(err)
		}
		old := time.Now().Add(-time.Hour)
		for i := range 500 {
			p := filepath.Join(s.Dir(), fmt.Sprintf("%03d.txt", i))
			_ = os.WriteFile(p, []byte("x"), 0o600)
			_ = os.Chtimes(p, old, old)
		}
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { errs[i] = s.Prune(time.Minute) })
		}
		wg.Wait()
		left, _ := os.ReadDir(s.Dir())
		t.Logf("轮 %d: errs=%v 剩余过期文件=%d", round, errs, len(left))
	}
}
```

### tools/shell（14）

```go
package shell

import (
	"context"
	"testing"
	"time"

	"github.com/kart-io/goagent/interfaces"
)

func TestAuditShell(t *testing.T) {
	s := NewShellTool([]string{"no-such-cmd-xyz"}, time.Second)
	out, err := s.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"command": "no-such-cmd-xyz"}})
	t.Logf("result=%v success=%v err=%v", out.Result, out.Success, err)
}
```
