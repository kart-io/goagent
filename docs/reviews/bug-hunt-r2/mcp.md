# mcp Bug 审核（第二轮）

## 结论

盲审发现 4 条：P0 0、P1 0、P2 2、P3 2，全部已复现；存疑 1 条（不计数）。

- 审核范围：`mcp/remote` 全部非测试代码；`mcp` 根目录没有 Go 源文件。版本 `83d5a128`，产品代码与基线 `093f5ff1` 无差异。
- 依赖核对：官方 `modelcontextprotocol/go-sdk` v1.8.0 源码、`core/durable`、`tools` 的相关路径。
- 盲审独立性：盲审期间没有打开第一轮报告、项目纪要、git 日志，也没有查询 claude-mem。会话压缩恢复时，钩子自动注入了 claude-mem 的历史标题（只有标题，如“Detailed P1 Bug Findings for Management, MCP, and Media Modules”，没有 mcp 的具体结论），已忽略。规程 README 中其他目录的第二轮进度统计也可见，不含 mcp 内容。

运行复现（失败的断言即发现，见各条说明）：

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go test -count=1 -timeout 120s \
  -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/mcp/overlay.json \
  -run '^TestR2' -v ./mcp/remote
```

复现文件：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/mcp/r2_test.go`、`/private/tmp/claude-501/s/907756126884/scratchpad/r2/mcp/r2b_test.go`。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `mcp/remote/client.go` | 477 | 是 | mcp-r2-01、02、03 |
| `mcp/remote/input.go` | 141 | 是 | mcp-r2-04 |
| `mcp/README.md`、`mcp/remote/README_CN.md` | — | 是 | 作为契约依据 |
| 测试：`audit_regression`、`client`、`durable_input`、`input`、`input_params`、`principal_filter`、`error_classification` | — | 是 | 未覆盖下列场景 |
| 测试：`trace_test.go`、`meta_helpers_test.go`；英文 `README.md` | 133、69、— | 否 | 非产品代码，未读 |

## 发现

### mcp-r2-01 持久等待期间调用方角色变化，恢复被拒且运行永久失败

- 严重度：P2；证据级别：已复现
- 位置：`mcp/remote/client.go:397-411`（意图取自整个 `request`）；`core/durable/operation.go` 的 `Do`（`InputHash` 不同且没有 `MigrateIntent` 时返回 `ErrOperationIntentChanged`）
- 触发条件：同时使用 `WithDurableInput` 与 `WithPrincipalPropagation`（或会保留角色等字段的 `WithPrincipalFilter`）；等待人工输入期间，同一主体的 Roles、AgentVersion 等字段发生变化，然后用新的 Principal 恢复。
- 原因：`Invoke` 先把 Principal 写入 `request.Meta`，`invokeDurable` 再对整个 request 求意图哈希。身份元数据因此成了 `mcp/call/N` 的意图。
- 预期：README 写明“恢复时已完成的远端调用从日志回放，只发送带输入的续接”。业务参数没有变，`mcp/call/0` 应回放。
- 实际：恢复报 `replay refused: operation intent or attempt policy changed`。这个错误把外层工具操作记为失败，之后换回原角色再恢复也只得到 `operation "tool/c1" needs host attention (execution)`，人工答案送不出去。
- 复现：`TestR2DurableResumeAfterRoleChange`。对照组（角色不变）通过，“角色增加”失败。
- 证伪：Dispatcher 自己的工具意图不含 Principal，审批意图只含主体、租户和委托链，所以外层放行、只有这里拒绝；README 没有把“角色变化不能恢复”写成取舍。远端没有重复执行，因此不是 P1。
- 修复方向：计算意图时去掉 `_meta` 中的 Principal；若要防止换人恢复，只纳入 Subject、TenantID 与 DelegationChain。已有记录可用 `MigrateIntent` 兼容。

### mcp-r2-02 持久输入中的大整数被静默改写后发给远端

- 严重度：P2；证据级别：已复现
- 位置：`mcp/remote/client.go:428-434`（`decode` 解码为 `mcp.InputResponseMap`）、`client.go:442`
- 触发条件：`WithDurableInput` 下，宿主恢复值的 `content` 含绝对值大于 2^53 的整数（订单号、雪花 ID）。
- 原因：`ElicitResult.Content` 是 `map[string]any`，解码时数字变成 `float64`。
- 预期：人工填写的 `9007199254740993` 原样送达。同一适配器对工具参数保真（检查点把参数存为原始 JSON，已有测试覆盖该数值）。
- 实际：续接请求体为 `"content":{"order_id":9007199254740992}`，没有任何报错，远端会操作另一个编号。
- 复现：`TestR2DurableInputKeepsLargeInteger` 失败，断言取自服务端收到的原始 HTTP 请求体。对照 `TestR2ContinueKeepsLargeInteger`：直接 `Continue` 且传 `json.Number` 时保真。
- 证伪：丢失发生在 SDK 类型的解码中，但恢复值的原始 JSON 由本包持有，宿主按文档只能给 JSON，没有办法规避（改用字符串会改变类型）。
- 修复方向：校验后，用保留数字的解码方式重建各 `ElicitResult.Content`。

### mcp-r2-03 错误说明不在文本块中时丢失

- 严重度：P3；证据级别：已复现
- 位置：`mcp/remote/client.go:463-477`（`errorText` 只收集 `*mcp.TextContent`）
- 触发条件：远端返回 `isError: true`，说明放在 `structuredContent` 或内嵌资源的文本中。
- 预期：模型或调用方得到失败原因“余额不足”。
- 实际：结果为 `MCP tool refund returned an error: no error message`，原始结果也没有附带，原因无法取回。
- 复现：`TestR2ErrorDetailOutsideText` 的两个子测试均失败。
- 修复方向：没有文本块时，依次取内嵌资源文本和 `StructuredContent` 的 JSON，并限制长度。

### mcp-r2-04 重连后直接续接检查点，缺少参数头而被服务端拒绝

- 严重度：P3；证据级别：已复现
- 位置：`mcp/remote/input.go:68-86`（`Continue` 直接 `CallTool`）
- 触发条件：远端工具的 schema 带 `x-mcp-header` 标注；检查点从 JSON 恢复；在新会话上 `Continue`，此前没有在该会话上列过工具。
- 原因：SDK 从会话的工具列表缓存取工具定义（SDK `client.go:1293`、`streamable_headers.go:213`）来生成 `Mcp-Param-*` 头；缓存为空就不发送。检查点没有保存标注，文档也没有要求先列工具。
- 预期：服务端允许续接时，新会话上的 `Continue` 成功。
- 实际：`header mismatch: missing Mcp-Param-Region header for parameter "region"`，HTTP 400。
- 复现：`TestR2ContinueOnReconnectedSessionSendsParamHeaders`。对照组在新会话上先调用 `Tools`，同一检查点续接成功；未列工具时失败。
- 修复方向：文档写明重连后先列工具，或由 `Continue` 在会话没有该工具定义时先列一次。

## 存疑

- **nil 参数发成 `"arguments":null`**（不计数）。`client.go:337-345` 把带类型的 nil map 放进 `Arguments`，绕过 SDK 的 nil 检查；`TestR2NilArgsSentAsObject` 证实线上内容为 `"arguments":null`。Go SDK 服务端接受它。Dispatcher 会先拒绝 nil Args（`tools/dispatcher.go:550`），只有直接 `Invoke` 才会遇到。缺少的证据：有服务端拒绝 null，或仓库内有调用方会传 nil。最短验证：用按规范校验 schema 的非 Go 服务端调用一次无参工具。

## 已排除

- **远端自报的只读或风险标注被采信**：适配层不读 `Annotations`，只声明 `Remote`；`tools/dispatcher.go:344-345` 按高危、不可信处理。
- **远端结果没有标为不可信**：Dispatcher 与 `tools/ungoverned.go` 都经 `labelUntrusted`，拒绝结果也包含在内。
- **恢复或重连时重复执行有副作用的调用**：本包没有自动重连；非只读工具默认不重跑；`WithDurableInput` 的子调用 `MaxAttempts` 为 1，结果未知时交宿主处理。
- **取消不生效**：`TestR2CancelClosesRemoteRequest` 通过，调用立即返回 `context.Canceled`，远端 HTTP 请求断开，且只发送一次。测试服务端的工具 handler 收不到取消，属于 SDK 服务端在无状态 JSON 模式下的行为，与本包无关。
- **工具列表过期、重连后不刷新、会话由谁关闭**：README 写明列表是快照，会话由调用方持有和关闭。
- **同名冲突**：Registry 与 Dispatcher 拒绝重名；`WithToolName` 可改名。
- **非文本成功内容丢失**：完整 `*mcp.CallToolResult` 作为结果返回。
- **`structuredContent` 大整数丢精度**：`TestR2StructuredLargeInteger` 直接用 SDK 也会丢，本包拿不到原始 JSON，属 SDK 限制。
- **恢复的检查点不带过滤后的 Principal；`_meta` 未签名；没有处理器仍声明 elicitation**：README 写明。
- **远端每页返回同一 cursor**：`TestR2RepeatedCursorTerminates` 显示 3 秒内请求 33507 次，直到 ctx 超时才停。循环在 SDK 的 `paginate` 中，受调用方 ctx 约束；README 写明分页由 SDK 负责。没有截止时间的 ctx 会一直循环，建议宿主设置超时。
- **远端返回 nil 工具导致 panic**：SDK 的 `filterValidTools` 已剔除。
- **连接初始化失败泄漏会话**：SDK 在失败时关闭。

## 移交

无。

## 与第一轮对比

以下为阶段二，写在盲审结果之后；上文的盲审发现未删改，更正只写在这里。第一轮的复现测试已在当前代码上全部重跑，结果与原报告一致：

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go test -count=1 -timeout 100s \
  -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/mcp/overlay_r1.json \
  -run '^Test(BH|Main)' -v ./mcp/remote
```

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| mcp-01（P1） | mcp-r2-02（P2） | 两轮一致，取 P1 | 恢复值部分两轮都复现。第一轮范围更大，还含 `structuredContent` 与 Schema 边界；`TestR2StructuredLargeInteger`、`TestBH3BigIntDispatcher`、`TestBHBigInt` 都证实改写。盲审把 `structuredContent` 列为“SDK 限制，已排除”，现更正：根因虽在 SDK，但 README 承诺返回完整结果且没有写明限制，用户拿到错误编号而无报错，应计为 bug |
| mcp-02（P1） | — | 第一轮独有·成立，P1 | `client.go:366-371` 把 `Continue` 的一切传输错误与旧 `pending` 合并。`TestBHContinueUnknownOutcome` 重跑：按 README 再次续接，付款 2 次 |
| mcp-03（P2） | — | 第一轮独有·成立，P2 | `client.go:403,435` 的键只有轮次。`TestBHKeyCollision` 重跑：第二次相同调用没有发到远端却报成功，不同工具报意图冲突。经 Dispatcher 调用不受影响，维持 P2 |
| mcp-04（P2） | — | 第一轮独有·成立，P2 | SDK `protocol.go` 的 `InputRequestMap` 解码直接读 `raw.Method`，对 null 是空指针。`TestBH2ContinuePanics`、`TestBHNullInputRequest` 重跑仍 panic；经 Dispatcher 会转为错误 |
| mcp-05（P3） | mcp-r2-03（P3） | 两轮一致，P3 | 触发条件与位置相同 |
| mcp-06（P1） | — | 第一轮独有·成立，P1 | `client.go:385-388` 没有包装 `ErrEffectUnknown`；`docs/guides/EXECUTION_CONTRACT.md:188` 要求包装。`TestMainLostReplyRetryFailed` 重跑：默认工具付款 2 次，`WithDurableInput` 为 1 次 |
| 存疑 1 | mcp-r2-01（P2） | 两轮一致，由存疑升为成立，P2 | 见下 |
| — | mcp-r2-04（P3） | 第二轮新增 | 第一轮报告、`BUG_HUNT_REPORT.md`、合并审计、纪要与变更记录中均无 `x-mcp-header` 或 `Mcp-Param` 相关记录 |

盲审“已排除”中“重复执行有副作用的调用”一项也要更正：它只在默认策略与 `WithDurableInput` 子调用下成立。宿主设 `RetryFailed`（mcp-06）或按 README 再次续接（mcp-02）时会重复执行。

### 第一轮存疑项结论

1. **外发身份变化后无法恢复：成立，P2**（即 mcp-r2-01）。纪要 12-28-2026 19:46:27 的第 ③ 点只为 `a2a/remote` 定了“外发身份计入持久发送意图”，没有提到 MCP。`mcp/README.md` 则承诺恢复时回放已完成的调用，且一次身份不符会永久作废等待，换回原身份也救不回来。若维护者决定把该口径用于 MCP，需要补文档，但“永久作废”仍应修复。
2. **空参数发出 `"arguments":null`：成立，P3**。用本机已有的官方 TypeScript SDK 1.30.0 建 stdio 服务，`TestR2NilArgsAgainstTypeScriptServer` 中，空对象与直接用 SDK 不传参数两个对照都成功，只有适配器的 nil Args 被拒绝：`Invalid input: expected record, received null`。Args 为 nil 且不经 Dispatcher 时触发，Dispatcher 会先拒绝。Builder 的裸工具经 `builder/configurable_agent.go:221-233` 把 `call.Input` 原样传入，也不检查 nil；模型调用能否产生 nil 的 `call.Input` 未验证。修复方向：Args 为 nil 时不要把带类型的空 map 放进 `Arguments`。盲审的同一存疑项随之了结。该测试依赖 `null_args.mjs` 中写死的本机 SDK 路径。
3. **订阅失败时连接未关闭：不成立**。SDK `shared.go:161` 对该请求走 `callSubscriptionsListen`（`transport.go:283`），只发送、不等待应答，服务端拒绝不会让 `Connect` 返回错误。`TestR2ListenRejectedStillReturnsSession` 通过：在内存管道流上（不是真实子进程），服务端拒绝订阅后仍正常得到会话，`Close` 后连接关闭。

### 合并后的有效结果

- P1 3 条：mcp-01、mcp-02、mcp-06。
- P2 3 条：mcp-03、mcp-04、mcp-r2-01。
- P3 3 条：mcp-05、mcp-r2-04、空参数（第一轮存疑 2）。
- 第一轮的 6 条正式发现没有被否定的；存疑 3 不成立。没有遗留存疑。

文档同步：只新增本报告，未改产品代码、README 或纪要。

## 主会话复核

- 重跑 `overlay.json` 与 `overlay_r1.json`，结果与报告一致。`TestR2RepeatedCursorTerminates` 失败对应已排除项，不计数；`TestR2ListenRejectedStillReturnsSession` 通过，支持存疑 3 不成立。
- 已对读源码：mcp-02，`Invoke` 把 `Continue` 的任何传输错误与旧 `pending` 合并返回，调用方分不清答案是否已送达；mcp-03，持久键只有轮次；mcp-06，`call` 不包装 `durable.ErrEffectUnknown`，违反 `docs/guides/EXECUTION_CONTRACT.md:188`；r2-01，`invokeDurable` 对含身份元数据的整个 request 取意图；r2-04，`Continue` 直接 `CallTool`。
- r2-01 与纪要 12-28-2026 19:46:27 的 A2A 口径③相近，但那条只针对 A2A，且要求换回原身份后能恢复；这里一次不符就永久作废，因此仍计为 bug。
- 统一口径（存疑转成立计入新增）：合计 9 条，两轮一致 2（mcp-01、05），第一轮独有成立 4（mcp-02、03、04、06），否定 0，新增 3（r2-01、r2-04、空参数）。P1×3、P2×3、P3×3。
