# llm Bug 审核（第二轮）

- 范围：`llm` 及全部子目录，36 个非测试 `.go` 文件，5287 行。
- 基线：复现最后一次运行在 HEAD `766a4d6a`；审核开始时为 `83d5a128`，两者间 `llm`、`builder`、`utils` 无差异。
- 盲审说明：SessionStart 钩子自动注入了历史观察标题，其中与 `llm` 有关的只有“LLM Providers README 文档漂移”一类标题，未打开内容，也未据此立项。盲审期间未读第一轮报告、纪要和提交记录。

## 结论

盲审：P0 0、P1 0、P2 7、P3 5，共 12 条，全部已复现；另有 2 项存疑。

最重要的三条：

1. `llm-r2-01`：拨号超时和 `http.Client.Timeout` 被当成调用方取消，`RetryTransient` 与 Embedding 重试都不生效，四个供应商全部受影响。
2. `llm-r2-02`：模型回答缓存的键不含客户端级系统提示、响应格式等默认值，两个配置不同的 Agent 会互相取到对方的回答。
3. `llm-r2-03`：自定义 `Authorization` 头在跨主机重定向后仍会发给新主机。

对比后：两轮一致 7 条；第一轮独有 4 条（成立 2、不成立 1、未定 1）；第二轮新增 5 条。合计成立 14 条：P0 0、P1 1（`llm-r2-09`，盲审定 P3，对比后采用第一轮的 P1）、P2 8、P3 5。盲审发现原文未改，更正只写在文末对比表。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `llm/capabilities.go` | 148 | 是 | 无发现 |
| `llm/client.go` | 194 | 是 | 无发现 |
| `llm/complete.go` | 85 | 是 | 无发现 |
| `llm/doc.go` | 4 | 是 | 无发现 |
| `llm/errors.go` | 11 | 是 | 无发现 |
| `llm/internal/common/base.go` | 541 | 是 | llm-r2-02 |
| `llm/internal/common/doc.go` | 3 | 是 | 无发现 |
| `llm/internal/common/reasoning.go` | 40 | 是 | 无发现 |
| `llm/internal/common/utils.go` | 57 | 是 | llm-r2-01 |
| `llm/options.go` | 226 | 是 | 无发现 |
| `llm/provider_error.go` | 236 | 是 | llm-r2-01 |
| `llm/providers/anthropic.go` | 435 | 是 | llm-r2-04、06 |
| `llm/providers/deepseek.go` | 267 | 是 | llm-r2-01、11、12 |
| `llm/providers/deepseek_dsml.go` | 107 | 是 | llm-r2-09 |
| `llm/providers/deepseek_stream.go` | 64 | 是 | llm-r2-10 |
| `llm/providers/doc.go` | 4 | 是 | 无发现 |
| `llm/providers/gemini.go` | 507 | 是 | llm-r2-08；文档漂移见移交 |
| `llm/providers/gemini_native.go` | 246 | 是 | 无发现 |
| `llm/providers/image_parts.go` | 210 | 是 | 无发现 |
| `llm/providers/minimax.go` | 124 | 是 | 无发现 |
| `llm/providers/openai.go` | 330 | 是 | llm-r2-03、11；存疑 A |
| `llm/providers/openai_compatible.go` | 66 | 是 | 无发现 |
| `llm/providers/openai_reasoning_models.go` | 38 | 是 | 无发现 |
| `llm/providers/openai_sse.go` | 94 | 是 | 无发现 |
| `llm/providers/openai_stream.go` | 312 | 是 | llm-r2-05、07 |
| `llm/providers/openai_temperature.go` | 55 | 是 | 无发现 |
| `llm/providers/provider_core.go` | 39 | 是 | 无发现 |
| `llm/providers/provider_error.go` | 147 | 是 | 存疑 B |
| `llm/providers/reasoning.go` | 75 | 是 | 无发现 |
| `llm/providers/stream_watchdog.go` | 70 | 是 | 存疑 A |
| `llm/providers/tool_schema.go` | 24 | 是 | 无发现 |
| `llm/providers/usage_evidence.go` | 102 | 是 | 无发现 |
| `llm/reasoning.go` | 36 | 是 | 无发现 |
| `llm/stream_client.go` | 264 | 是 | 已排除（ReadAll） |
| `llm/temperature.go` | 101 | 是 | 无发现 |
| `llm/tools.go` | 25 | 是 | 无发现 |

## 发现

复现文件在 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/llm/`：`providers_r2_test.go`、`llm_r2_test.go`、`builder_r2_test.go`，由 `overlay.json` 注入。全部用例的运行命令（仓库根目录）：

```bash
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/llm/overlay.json -run '^TestR2' -v ./llm/providers/ ./llm/ ./builder/
```

各条只列测试名和关键输出；单跑时把 `-run` 换成 `'^<测试名>$'`。

### llm-r2-01 拨号超时与客户端超时被判为“已取消”，不重试

- 严重度：P2　证据级别：已复现
- 位置：`llm/provider_error.go:108`、`llm/provider_error.go:198`、`llm/provider_error.go:83`；`llm/internal/common/utils.go:47-57`
- 触发条件：调用方 ctx 未到期，但 TCP 拨号超时（`http.DefaultTransport` 拨号上限 30 秒，默认配置即可达），或 `http.Client.Timeout` 到期（DeepSeek `Embed` 设 `WithTimeout`、注入带 Timeout 的 `WithHTTPClient`）。
- 原因：标准库的 `net.timeoutError` 与 `http.timeoutError` 对 `errors.Is(err, context.DeadlineExceeded)` 返回 true，这里先判 `DeadlineExceeded` 就返回，走不到后面的 `netErr.Timeout()`。
- 实际：`Reason:canceled Retryable:false`；`RetryTransient(2)` 只拨号 1 次；`WithEmbeddingRetries(3)` 只发 1 次请求。
- 预期：`ProviderError.Retryable` 的说明（`:97-101`）写明“network timeouts”可重试，只有“context deadlines”不可重试；`builder/loop_hooks.go:149-` 写明重试 connection errors。同一测试中连接被拒会拨号 3 次。
- 复现：`TestR2DialTimeout`、`TestR2DeepSeekEmbedTimeoutRetry`（`./llm/providers/`）、`TestR2RetryTransientDialTimeout`（`./builder/`）

```go
hc := &http.Client{Transport: &http.Transport{DialContext: (&net.Dialer{Timeout: time.Nanosecond}).DialContext}}
// Client 用 hc，Hooks 用 RetryTransient(2, 无等待)，MaxRequestRecoveries: 2
_, err = agent.AsRunnable().Invoke(context.Background(), "问题") // 预期拨号 3 次
```

```text
dial tcp 127.0.0.1:9: i/o timeout 分类={Reason:canceled Retryable:false ShouldCompress:false ShouldFallback:false}
请求 1 次 err=... context deadline exceeded (Client.Timeout exceeded while awaiting headers) 分类={Reason:canceled Retryable:false ...}
--- PASS: TestR2RetryTransientDialTimeout/连接被拒   拨号 3 次
--- FAIL: TestR2RetryTransientDialTimeout/拨号超时   拨号 1 次
```

- 修复方向：区分 ctx 自身的截止与网络层超时。例如先识别 `*net.OpError`、`*url.Error` 中 `Timeout()` 为真且错误链上没有 `context.DeadlineExceeded` 本身（用 `==` 逐层比较）的情况，或在包装处结合请求 ctx 的 `Err()` 判断。`IsRetryable` 同步修改。

### llm-r2-02 模型缓存键遗漏客户端级默认参数，不同配置互相串用回答

- 严重度：P2　证据级别：已复现
- 位置：`llm/internal/common/base.go:220-231`（`CacheIdentity` 只含供应商、BaseURL、模型）；`builder/model_cache_key.go:108-125`（采用该身份）、`:59-93`（组键）
- 触发条件：两个客户端的供应商、BaseURL、模型相同，仅 `WithSystemPrompt`、`WithResponseFormat`、温度等客户端默认值不同；共用同一 ModelCache 存储，且 Scope、会话 ID、消息、工具相同。
- 原因：客户端默认值在供应商内部才合并进请求，键里的 `Request` 看不到，身份里也没有。
- 实际：第二个客户端没有调用模型，直接返回第一个客户端的回答。
- 预期：`docs/guides/CACHING_GUIDE_CN.md:75` 写明键含“完整请求（含召回块、采样参数）……任何一项变化都不命中”。
- 复现：`TestR2CacheClientDefaults`（`./builder/`）

```go
llm.WithSystemPrompt("只答是") // 客户端一，服务端回“甲”
llm.WithSystemPrompt("只答否") // 客户端二，服务端回“乙”
```

```text
--- FAIL: TestR2CacheClientDefaults/SystemPrompt     模型调用 1 次，结果 [甲 甲]
--- FAIL: TestR2CacheClientDefaults/ResponseFormat   模型调用 1 次，结果 [甲 甲]
```

- 修复方向：把影响输出的客户端默认值（系统提示、响应格式、温度、TopP、MaxTokens、停止序列、推理强度等）的摘要并入 `CacheIdentity`。

### llm-r2-03 自定义 Authorization 在跨主机重定向后泄漏给新主机

- 严重度：P2　证据级别：已复现
- 位置：`llm/providers/openai.go:178-185`（`headerTimeoutTransport.RoundTrip`）；OpenAI、DeepSeek 流式和 Anthropic 都用它
- 触发条件：`WithCustomHeaders` 带 `Authorization`（网关鉴权的常见用法），上游对请求返回跨主机重定向（测试用 307）。
- 原因：标准库在跨主机重定向时会剥离 `Authorization`、`Cookie`，但 RoundTripper 对每一跳都重新 `Set` 自定义头，抵消了保护。
- 实际：第二主机收到 `Authorization="Bearer gw-auth"`。
- 预期：凭据只发给配置的主机。不带自定义头时标准库会剥离；Gemini 不经过这一层，测试中第二主机未收到 Authorization。
- 复现：`TestR2RedirectHeaders`（`./llm/providers/`）

```go
http.Redirect(w, r, "http://localhost:"+port+r.URL.Path, 307) // 首个服务在 127.0.0.1
llm.WithCustomHeaders(map[string]string{"Authorization": "Bearer gw-auth"})
```

```text
openai/deepseek/anthropic: 第二主机收到 Authorization="Bearer gw-auth" X-Gateway-Token="gw-secret"
gemini:                    第二主机收到 Authorization="" X-Gateway-Token="gw-secret"
```

  `X-Gateway-Token` 一类非标准头本来就不在标准库的剥离范围内，不计入本条。
- 修复方向：自定义头只在首跳设置，或在 RoundTrip 中比较目标主机与配置主机。

### llm-r2-04 Anthropic 流提前断开被判为不可重试的内部错误

- 严重度：P2　证据级别：已复现
- 位置：`llm/providers/anthropic.go:414-420`、`:277-299`
- 触发条件：连接在 `message_delta`（带 stop_reason）之前正常关闭，如代理截断或服务端重启。
- 实际：`anthropic: incomplete response (stop_reason="")`，不是 `ProviderError`，`Reason:unknown Retryable:false`。
- 预期：断流应为可重试的网络错误。`llm/providers/openai_stream.go:170-172` 对同一情形专门包成 `ProviderError(io.ErrUnexpectedEOF)`；`Retryable` 的说明也把“unexpected connection close”列为可重试。
- 影响：`RetryTransient` 在尚未输出正文时（例如刚收到 `message_start`）也不重试，本可恢复的运行直接失败。
- 复现：`TestR2AnthropicTruncated`（`./llm/providers/`；服务端只发 `message_start`、`content_block_start` 和一段文本后结束）

```text
err=anthropic: incomplete response (stop_reason="") 分类={Reason:unknown Retryable:false ShouldCompress:false ShouldFallback:false}
```

- 修复方向：流结束且 `StopReason` 为空时，用 `wrap(io.ErrUnexpectedEOF)` 报告。

### llm-r2-05 OpenAI 的 refusal 被丢弃，拒答变成成功的空回答

- 严重度：P2　证据级别：已复现
- 位置：`llm/providers/openai_stream.go:192-245`（只读 Content、ReasoningContent、ToolCalls、FunctionCall，没有读 `Delta.Refusal`）
- 触发条件：模型以 `refusal` 字段拒答。该字段在依赖库 `go-openai@v1.44.0/chat_stream.go:13` 中有定义。
- 实际：`Content` 为空、`FinishReason:stop`、`err=<nil>`。Builder 会把它当空回答处理：配置了 `EmptyAnswerRetries` 时再付费重问，否则按空回答报错，拒答原因丢失。
- 预期：`CHANGELOG.md:1021` 写明供应商的策略拒答统一返回 `KindRejected`；Anthropic、Gemini 已按此实现。
- 复现：`TestR2OpenAIRefusal`（`./llm/providers/`）

```text
data: {"choices":[{"index":0,"delta":{"refusal":"..."},"finish_reason":"stop"}]}   （服务端发送）
resp=&{ResponseModel: Content: Model: TokensUsed:0 FinishReason:stop Provider:openai Usage:<nil>} err=<nil>
```

- 修复方向：累积 `Delta.Refusal`，结束时非空则返回 `KindRejected` 并带上拒答文本。

### llm-r2-06 ANTHROPIC_CUSTOM_HEADERS 环境变量被发往显式配置的第三方端点

- 严重度：P2　证据级别：已复现
- 位置：`llm/providers/anthropic.go:51-57`（`anthropic.NewClient` 读取 SDK 的默认环境配置；依赖库 `client.go:82-89` 逐行加入该变量中的头）
- 触发条件：本机为 Anthropic 官方或公司网关设了 `ANTHROPIC_CUSTOM_HEADERS`（可含网关令牌），程序用显式 BaseURL 和 key 接入 MiniMax 等其他服务。
- 实际：该服务收到环境变量中的头。
- 预期：`docs/guides/MINIMAX_ANTHROPIC_CN.md:39` 写明显式传入模型、基地址和 key 后，其他供应商的 `ANTHROPIC_*` 默认配置不会替换这些值；`WithCustomHeaders` 是 goagent 唯一公开的加头方式，环境变量来源没有文档。
- 复现：`TestR2AnthropicEnv`（`./llm/providers/`）

```go
t.Setenv("ANTHROPIC_CUSTOM_HEADERS", "X-Corp-Token: corp-secret")
```

```text
Authorization="Bearer explicit" X-Corp-Token="corp-secret"
```

- 不确定处：文档原文是“不会替换这些值”，附加头严格说不是替换；按“凭据不外发”的意图判为缺陷。
- 修复方向：构造客户端时加 `option.WithoutEnvironmentDefaults()`。

### llm-r2-07 OpenAI/DeepSeek 因长度截断时，无错误的 Done 块带着残缺 ToolCalls

- 严重度：P2　证据级别：已复现
- 位置：`llm/providers/openai_stream.go:173-184`（任意非空 finishReason 都组装 ToolCalls，不校验参数是否为合法 JSON）
- 触发条件：直接调用 `CompleteToolsStream`，工具参数生成到一半达到 token 上限（`finish_reason=length`）。
- 实际：`Error` 为 nil，`ToolCalls` 中参数为 `{"path":"/tmp/a`。
- 预期：`llm/README.md:74` 让调用方只凭“无错误的 Done 块”判断 ToolCalls 完整；`docs/api/LLM_API.md:124` 写明结束原因只有 stop 或 tool_calls。Anthropic、Gemini 遇到同类截断都返回错误。
- 影响范围：Builder 在 `builder/tool_events.go:693-701` 拦截了 `length`，不受影响；只影响直接使用 `llm` 包的调用方。
- 复现：`TestR2OpenAILengthToolCalls`（`./llm/providers/`）

```text
finish="length" err=<nil> calls=[{ID:c1 Type:function Function:{Name:mock Arguments:{"path":"/tmp/a}}]
```

- 修复方向：finishReason 为 `length` 或 `content_filter` 且有工具调用时，不填 ToolCalls 并返回错误。

### llm-r2-08 Gemini 以非 STOP 结束时丢弃末帧文本与结束原因

- 严重度：P3　证据级别：已复现
- 位置：`llm/providers/gemini.go:171-177`（读 Parts 之前返回）、`:290-297`（错误块没有 FinishReason）
- 触发条件：末帧同时带文本和 `MAX_TOKENS`。
- 实际：错误块 `Content="前半"`，末帧的“后半”丢失，`FinishReason` 为空。
- 预期：错误块带已收到的全部文本，与 OpenAI 路径一致。
- 复现：`TestR2GeminiMaxTokensTail`（`./llm/providers/`）

```text
content="前半" finish="" err=gemini: incomplete response (finish="MAX_TOKENS")
```

- 修复方向：先解析 Parts 再判断结束原因，并在错误块中带上 FinishReason。

### llm-r2-09 DeepSeek DSML 工具参数的大整数失去精度

- 严重度：P3　证据级别：已复现
- 位置：`llm/providers/deepseek_dsml.go:92-98`
- 触发条件：DeepSeek 以 DSML 文本返回工具调用，`string="false"` 的参数是超过 2^53 的整数（如雪花 ID）。
- 实际：`9007199254740993` 变成 `9007199254740992`，工具会操作错误的对象。
- 预期：参数原样保留；同仓库的 schema 规范化处专门注明“数字按原文保留，避免超过 2^53 的整数经 float64 合并”（`builder/model_cache_key.go`，`canonicalSchema`）。
- 复现：`TestR2DSMLBigInt`（`./llm/providers/`），输出 `{"id":9007199254740992}`
- 修复方向：用 `json.RawMessage` 保存已校验的原文。

### llm-r2-10 DeepSeek 收到非 SSE 响应时误报为可重试的断流

- 严重度：P3　证据级别：已复现
- 位置：`llm/providers/deepseek_stream.go:26`（装饰链缺 `nonSSEDoer`；对照 `llm/providers/openai.go:128`）
- 触发条件：DeepSeek BaseURL 指向返回普通 JSON 或 HTML 的服务，状态码 200。
- 实际：`unexpected EOF`，`Reason:network Retryable:true`，会反复重试一个配置错误。
- 预期：与 OpenAI 相同，报“上游返回的不是 SSE 事件流”，不可重试。`openai_stream.go:165` 的共用循环已读 `nonSSE`，只是 DeepSeek 没有写入方。
- 复现：`TestR2NonSSE/deepseek`（`./llm/providers/`）

```text
err=模型请求失败 (deepseek/deepseek-chat): unexpected EOF 分类={Reason:network Retryable:true ...}
```

- 修复方向：DeepSeek 装饰链加上 `nonSSEDoer`。

### llm-r2-11 空 Embedding 未被识别，返回成功的 nil 向量

- 严重度：P3　证据级别：已复现
- 位置：`llm/providers/openai.go:275-278`（以 `out[d.Index] != nil` 判重，`null` 向量漏判）、`llm/providers/deepseek.go:140`（直接返回 `Data[0].Embedding`）
- 触发条件：兼容服务返回 `embedding:null`；OpenAI 还需同时有重复索引。
- 实际：OpenAI 返回 `[[1 2] []] <nil>`，DeepSeek 返回 `[] <nil>`。
- 预期：缺少向量应报错；OpenAI 路径已有索引校验，意图相同。
- 复现：`TestR2NullEmbeddingDuplicate`（`./llm/providers/`）
- 修复方向：检查 `len(d.Embedding) == 0`，DeepSeek 同样处理。

### llm-r2-12 DeepSeek BaseURL 带尾斜杠时 Embed 请求路径出现双斜杠

- 严重度：P3　证据级别：已复现
- 位置：`llm/providers/deepseek.go:157-158`（对照 `deepseek_stream.go:25` 有 `TrimRight`）
- 触发条件：`WithBaseURL(".../v1/")` 后调用 `Embed`。
- 实际：请求 `/v1//embeddings`，路由严格的服务会返回 404；同一客户端的对话请求正常。
- 复现：`TestR2DeepSeekTrailingSlash`（`./llm/providers/`），输出 `path=/v1//embeddings`
- 修复方向：同样去掉尾斜杠。

## 存疑

- **A. 保活注释不算数据。** `go-openai` 在单次 `Recv` 中累计超过 300 个非 data 行（含空行）就报 `too many empty messages`，分类为不可重试；空闲看门狗只在 `Recv` 返回后重置，因此持续有保活注释仍会报空闲超时。机制已复现（`TestR2KeepAliveCount`、`TestR2KeepAliveIdle`）。缺的证据：接入的服务是否会在首块前发出这么多注释；空闲时限是否应把注释算作数据，文档只写“两次数据的最长间隔”。最短验证：对长思考模型抓一次原始 SSE，统计首个 data 行之前的行数。
- **B. 流内错误帧的数字 code 不识别。** `llm/providers/provider_error.go:82-87` 只认字符串 code，`{"error":{"code":429,...}}` 得到 `Retryable:false`（`TestR2StreamErrorFrame/数字code`）。缺的证据：仓库内没有兼容服务以数字 code 发流内错误的依据。最短验证：在限流状态下抓取目标兼容服务的流内错误帧。

## 已排除

- `StreamReader.ReadAll` 对没有 Done 块就关闭的通道返回 nil 错误（`TestR2ReadAllTruncated`）：`llm/stream_writer_test.go` 固定了 `StreamWriter` 不发 Done、直接 Close 的用法；内置供应商断流时都会发带 Error 的终止块，取消时 300 次中 0 次静默成功（`TestR2ReadAllCancel`）。
- Anthropic 用 `Authorization: Bearer` 发送 key：`docs/guides/LLM_PROVIDERS_CN.md:29` 已写明。
- 显式 key 下环境中的 `ANTHROPIC_API_KEY`、`ANTHROPIC_AUTH_TOKEN` 混入：SDK 在有显式凭据时不读取。
- Gemini 拒绝其他供应商的 `ProviderState`：`gemini_native_test.go:148-150` 固定。
- Anthropic 用量重复累计：SDK `Accumulate` 对 `message_delta` 用覆盖而非相加，正确。
- OpenAI 响应头超时被误判为取消：`responseHeaderTimeoutError` 不满足 `Is(DeadlineExceeded)`，可正常重试。
- Gemini 流内 503 错误帧：正确分类为可重试（`TestR2GeminiStreamErrorFrame`）。
- 空数组 Embedding 加重复索引：被正确拒绝（`TestR2EmptyEmbedding`）。
- Builder 执行截断的 ToolCalls：`builder/tool_events.go:693-701` 已拦截。
- DeepSeek `Embed` 共用连接池串用密钥：`utils/httpclient/client.go:358-430` 的键含 BaseURL、全部请求头和超时重试参数，且每次返回独立 Client。

## 移交

- 文档：`llm/providers/README.md:57`、`README_CN.md:57`、`docs/guides/PROVIDER_BEST_PRACTICES.md:94` 及中文版写 Gemini 的 `WithTimeout` 限制整个流式请求；`llm/providers/gemini.go:50` 实际只限制响应头，且 `TestGeminiProviderLLMTestContractAndStreamTimeoutSemantics` 固定慢流不被截断。应改文档，代码无需改。

## 与第一轮对比

对照 `docs/reviews/bug-hunt/llm.md`。补充复现文件为 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/llm/compare_r2_test.go`（已并入同一 `overlay.json`）：

```bash
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/llm/overlay.json -run '^TestR2Cmp' -v ./llm/providers/
```

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| llm-01（P2） | — | 第一轮独有·未定 | 事实成立：`TestR2CmpEmptyToolResult` 中 OpenAI、DeepSeek 都发出 `{"role":"tool","tool_call_id":"c1"}`，没有 `content`。但危害取决于上游是否拒绝，仓库内无依据，按规程不计为成立。缺的证据：对目标服务发一次缺 `content` 的 `tool` 消息，看是否返回 400。若返回 400，应升 P1（工具已执行，历史无法再续）。盲审漏看了这一点。 |
| llm-02（P2） | llm-r2-02（P2） | 两轮一致 | `TestR2CacheClientDefaults`：模型只调用 1 次，结果 `[甲 甲]`。 |
| llm-03（P2） | llm-r2-04（P2） | 两轮一致 | `TestR2AnthropicTruncated`：`Reason:unknown Retryable:false`。 |
| llm-04（P2） | —（盲审列入已排除） | 第一轮独有·成立 | 盲审只测了持续读取，排除过宽。`TestR2CmpReadAllLate`：取消后才读，100 次中 51 次返回 nil 错误；供应商在 ctx 结束时不发终止块直接关闭通道，`ReadAll` 的 `select` 随机选中“已关闭”。同仓库 `builder/tool_events.go` 的 `readToolTurn` 在关闭时专门先查 ctx。严重度取 P2。其中“ctx 未取消、无终止块就关闭也应报错”这一半不采纳：`llm/stream_writer_test.go` 固定 `StreamWriter` 不发 Done 时 `ReadAll` 返回成功，修复时只应补 ctx 检查，或同时改该测试。 |
| llm-05（P2） | —（盲审列入已排除） | 第一轮独有·不成立 | 第一轮称“现有测试没有断言这一拒绝行为”，与事实不符：`llm/providers/gemini_native_test.go:148-150` 把 `ProviderState.Provider` 改成 OpenAI，并在 `:156` 断言必须报错，属于有意设计。现象本身存在：带 Anthropic 状态的历史切到 Gemini 会报 `gemini: invalid provider state`（`TestR2ForeignProviderState/gemini`），而 Anthropic 会忽略外来状态。是否放宽属于设计决定，可由维护者另议。 |
| llm-06（P2） | llm-r2-07（P2） | 两轮一致 | `TestR2OpenAILengthToolCalls`：`finish="length" err=<nil>` 且参数残缺；Builder 已拦截。 |
| llm-07（P2） | llm-r2-03（P2） | 两轮一致 | `TestR2RedirectHeaders`：第二主机收到 `Bearer gw-auth`。 |
| llm-08（P1） | llm-r2-09（P3） | 两轮一致，取 P1 | `TestR2DSMLBigInt`：`9007199254740993` 变成 `9007199254740992`。盲审定级偏低：参数被静默改成另一个合法值，写类工具会作用于错误对象且无报错，符合“可达场景下结果错误”。触发面窄（需 DSML 文本加超大整数），不影响后果定级。 |
| llm-09（P3） | llm-r2-10（P3） | 两轮一致 | `TestR2NonSSE/deepseek`：`unexpected EOF`，`Retryable:true`。 |
| llm-10（P3） | llm-r2-12（P3） | 两轮一致 | `TestR2DeepSeekTrailingSlash`：`path=/v1//embeddings`。 |
| llm-11（P3） | — | 第一轮独有·成立 | `TestR2CmpListModels`：429 时 `ProviderError=false`、`Reason:unknown Retryable:false`；`docs/api/LLM_API.md:171` 写明 HTTP 非 2xx 都构造 `ProviderError`。第一轮只读码确认，本轮已复现。盲审漏报。严重度取 P3。 |
| — | llm-r2-01（P2） | 第二轮新增 | 三个查重文件均无记录。第一轮对 `llm/provider_error.go`、`utils.go` 记为“无”。 |
| — | llm-r2-05（P2） | 第二轮新增 | 三个查重文件均无 refusal 相关记录。 |
| — | llm-r2-06（P2） | 第二轮新增（与第一轮结论相反） | 第一轮“已排除”写“`ANTHROPIC_CUSTOM_HEADERS` 是 SDK 文档写明的行为”。本轮维持：SDK 的行为不等于 goagent 的契约，goagent 没有说明会读取它，且实测会把头发给显式配置的第三方端点。文档没有逐字覆盖“附加头”，需维护者确认；若认可 SDK 行为，则应改为补文档。 |
| — | llm-r2-08（P3） | 第二轮新增 | 三个查重文件均无记录；K-18 只涉及 Gemini 断流与空流的重试。 |
| — | llm-r2-11（P3） | 第二轮新增 | 三个查重文件均无记录。 |

### 第一轮存疑项的结论

| 第一轮存疑项 | 结论 | 依据 |
|---|---|---|
| 空字符串工具参数使 Builder 报错 | 仍存疑 | `tools/toolargs/toolargs_test.go` 的 `TestParseRejectsNonObjects` 明确拒绝空串，拒绝是有意的；是否有受支持的服务对无参工具返回空串，仓库内无依据。需抓一次无参调用的流。 |
| Anthropic 的空工具结果 | 仍存疑 | 已看到请求体确实含 `{"text":"","type":"text"}`（`TestR2CmpEmptyToolResult/anthropic`）；接口是否接受须实测。 |
| Moonshot/Kimi 流内错误类型 | 仍存疑 | 对照表 `llm/providers/provider_error.go:71-79` 确实没有这两个值，未登记类型归为不可重试也有测试固定；它们是否会出现在流内帧，仓库内无依据。 |

### 对本轮存疑项的更正

- 存疑 B（流内错误帧的数字 code）改为**已排除**：`llm/providers/stream_error_status_test.go` 注明“只识别字符串 code；数字 code 落回按 type 查表”，未登记类型归为内部错误也有用例固定，属有意设计。第一轮结论正确。
- 存疑 A（保活注释）第一轮没有涉及，仍存疑。

## 主会话复核

- 重跑 `overlay.json`（含 `TestR2Cmp*`），结果与报告一致；`TestR2CmpReadAllLate` 本次 100 次中 50 次返回 nil 错误，报告为 51 次，属随机波动。失败的用例中，`TestR2ReadAllTruncated`、`TestR2ForeignProviderState/gemini`、`TestR2StreamErrorFrame/数字code` 对应已排除或不成立项，`TestR2KeepAlive*` 与 `TestR2CmpEmptyToolResult` 对应存疑或未定项，都不计数。
- 已对读源码：r2-01（`llm/provider_error.go:81-116`、`:198`，`llm/internal/common/utils.go:48`，都先判 `DeadlineExceeded`）；r2-09（`llm/providers/deepseek_dsml.go` 用 `any` 解码再编码）；r2-05（`llm` 的非测试代码没有读取 `Delta.Refusal`）；r2-06（`llm/providers/anthropic.go:51-55` 没有关闭环境默认值）。其余条目只经测试与报告核对，未逐行对读。
- llm-05 不成立的依据已核对：`llm/providers/gemini_native_test.go:148-156` 断言换供应商的 `ProviderState` 必须报错。
- 待维护者确认：r2-06 是否把 SDK 读取 `ANTHROPIC_CUSTOM_HEADERS` 视为认可的行为；若认可则改为补文档。llm-01 需实测上游是否拒绝缺 `content` 的 `tool` 消息，返回 400 则升 P1。
- 统一口径：合计 14 条，两轮一致 7，第一轮独有成立 2（llm-04、llm-11），否定 1（llm-05），未定 1（llm-01，不计入成立），新增 5。P1×1、P2×8、P3×5。
