# llm Bug 审核

## 结论

> 主会话复核（12-28-2026 22:30:19）：01–10 均已重跑复现并对照源码，11 对照源码确认，成立。08 由 P2 上调为 P1：参数被静默改成另一个值，工具会操作错误的对象，与 tools-sub-02 同一标准；其余定级不变。

- 基线 `093f5ff1`，审核时 `llm` 与其一致。36 个非测试 `.go` 文件全部通读。
- 11 条发现：P0 0 条，P1 1 条，P2 7 条，P3 3 条；10 条已复现，1 条已确认（读码）。存疑 3 条。
- 最重要的三条：
  1. `llm-01`：工具返回空文本时，OpenAI 兼容请求的 `tool` 消息没有 `content` 字段。上游若因此拒绝，整次运行失败（上游行为未实测，证实后应升为 P1）。
  2. `llm-02`：客户端级系统提示、温度等不在缓存身份里，换了系统提示仍命中旧答案。
  3. `llm-03`：Anthropic 断流归为不可重试的内部错误；同类的 Gemini 缺陷（合并审计 K-18）已修，Anthropic 漏了。
- 只用本地 `httptest` 复现，没有访问真实模型服务。复现用例以 `-overlay` 注入，草稿在 `/private/tmp/claude-501/s/187260844782/scratchpad/llm/`（会话级目录，可能被清理），每条发现已写明重建所需的输入与输出。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---:|---|---|
| `llm/provider_error.go` | 236 | 是 | 无 |
| `llm/options.go` | 226 | 是 | 无 |
| `llm/temperature.go` | 101 | 是 | 无 |
| `llm/client.go` | 194 | 是 | 无 |
| `llm/tools.go` | 25 | 是 | 无 |
| `llm/reasoning.go` | 36 | 是 | 无 |
| `llm/complete.go` | 85 | 是 | 无 |
| `llm/doc.go` | 4 | 是 | 无 |
| `llm/capabilities.go` | 148 | 是 | 无 |
| `llm/stream_client.go` | 264 | 是 | llm-04 |
| `llm/errors.go` | 11 | 是 | 无 |
| `llm/internal/common/base.go` | 541 | 是 | llm-02 |
| `llm/internal/common/reasoning.go` | 40 | 是 | 无 |
| `llm/internal/common/utils.go` | 57 | 是 | 无 |
| `llm/internal/common/doc.go` | 3 | 是 | 无 |
| `llm/providers/provider_core.go` | 39 | 是 | 无 |
| `llm/providers/image_parts.go` | 210 | 是 | 无 |
| `llm/providers/minimax.go` | 124 | 是 | 无 |
| `llm/providers/provider_error.go` | 147 | 是 | 无 |
| `llm/providers/openai_sse.go` | 94 | 是 | 无 |
| `llm/providers/stream_watchdog.go` | 70 | 是 | 无 |
| `llm/providers/usage_evidence.go` | 102 | 是 | 无 |
| `llm/providers/gemini.go` | 507 | 是 | 无 |
| `llm/providers/gemini_native.go` | 246 | 是 | llm-05 |
| `llm/providers/openai_compatible.go` | 66 | 是 | llm-11 |
| `llm/providers/tool_schema.go` | 24 | 是 | 无 |
| `llm/providers/reasoning.go` | 75 | 是 | 无 |
| `llm/providers/openai_reasoning_models.go` | 38 | 是 | 无 |
| `llm/providers/anthropic.go` | 435 | 是 | llm-03 |
| `llm/providers/deepseek_stream.go` | 64 | 是 | llm-09 |
| `llm/providers/deepseek_dsml.go` | 107 | 是 | llm-08 |
| `llm/providers/deepseek.go` | 267 | 是 | llm-10 |
| `llm/providers/doc.go` | 4 | 是 | 无 |
| `llm/providers/openai.go` | 330 | 是 | llm-07 |
| `llm/providers/openai_stream.go` | 312 | 是 | llm-01、llm-06 |
| `llm/providers/openai_temperature.go` | 55 | 是 | 无 |

## 发现

### llm-01 空的工具结果在 OpenAI 兼容请求中丢失 `content` 字段
- 严重度：P2　证据级别：已复现（请求体缺字段）；上游是否拒绝未实测
- 位置：`llm/providers/openai_stream.go:59`
- 触发条件：工具成功且 `Result` 为空字符串（如命令没有输出），使用任一走 go-openai 的提供方（OpenAI、DeepSeek、MiniMax、Ollama 等）。
- 路径：`builder/tool_events.go:321` 把字符串结果原样作为正文 → `openai_stream.go:59` 赋给 `ChatCompletionMessage.Content` → go-openai v1.44.0 `chat.go:97` 的标签为 `content,omitempty`，空串被省略。
- 预期：发送 `"content":""`。实际（Builder 端到端，工具执行 1 次）：
  ```
  {"role":"tool","tool_call_id":"c1"}
  ```
- 影响：OpenAI 协议中 `tool` 消息的 `content` 是必填项。严格校验的服务会返回 400，此时工具已经执行，运行失败，重试同一历史仍会失败。这一步是依据协议的推断，本地服务器不校验。
- 修复方向：`tool` 消息内容为空时改用必定序列化 `content` 的形式，或填入明确的占位文本。

### llm-02 缓存身份遗漏客户端级请求配置，改了系统提示仍命中旧答案
- 严重度：P2　证据级别：已复现
- 位置：`llm/internal/common/base.go:224-230`
- 触发条件：两个客户端的提供方、地址、模型相同，但 `WithSystemPrompt`（或温度、MaxTokens、TopP、ResponseFormat、Reasoning、自定义头）不同；共用缓存、`Scope` 与会话 ID，且请求内容相同。典型场景是持久缓存在 TTL 内跨越一次改系统提示的发布，然后重跑同一请求。会话 ID 参与缓存键，所以不会跨会话串用。
- 预期：发往上游的内容不同就不命中。实际：`builder/model_cache_key.go:58-88` 只哈希 `CompletionRequest`、工具与 `CacheIdentity()`，而客户端默认值在提供方内部才合入（系统提示见 `openai_stream.go:55`、`gemini.go:73`、`anthropic.go:77`），两边都没有覆盖。
- 复现：Builder 加 `ModelCache`，会话 ID 固定为 `s`，依次用不同 `WithSystemPrompt` 的 OpenAI 客户端问同一问题，上游按系统提示返回不同答案。
  ```
  对照（同配置）=中文答案 上游请求=1
  A=中文答案 B=中文答案 上游请求=1      // B 的系统提示是“只用英文回答”
  ```
- 说明：godoc 写明身份包含提供方、地址与模型，并写明不含 API Key，但没有说明会忽略这些影响输出的配置。
- 修复方向：把影响输出的客户端默认值的摘要并入 `CacheIdentity`。

### llm-03 Anthropic 连接在结束事件前关闭时，被归为不可重试的内部错误
- 严重度：P2　证据级别：已复现
- 位置：`llm/providers/anthropic.go:414-422`、`:296-298`
- 触发条件：代理或上游在 `message_delta` 之前正常关闭连接（SDK 的 `stream.Err()` 为 nil）。
- 预期：与 OpenAI、Gemini 一致，包成带 `io.ErrUnexpectedEOF` 的 `ProviderError`，归为可重试的网络错误。实际：`StopReason` 为空，走到 `default` 分支。
  ```
  anthropic err=anthropic: incomplete response (stop_reason="") class={Reason:unknown Retryable:false}
  openai    err=模型请求失败 (openai/gpt-4-turbo-preview): unexpected EOF class={Reason:network Retryable:true}
  ```
- 影响：Builder 的 `RetryTransient` 不重试，瞬时断流直接让运行失败。
- 查重：合并审计 K-18 只涉及 `gemini.go` 且已修复，本条是另一提供方的同类缺陷。
- 修复方向：`StopReason` 为空时返回经 `wrap` 包装的 `io.ErrUnexpectedEOF`。

### llm-04 `StreamReader` 把取消、超时或截断的流当作成功
- 严重度：P2　证据级别：已复现
- 位置：`llm/stream_client.go:110-151`（`ReadAll`）、`:154-178`（`ReadChunks`）、`:181-206`（`CollectDeltas`）
- 触发条件：
  1. ctx 结束时消费方不在等待（例如正在处理上一块）。提供方不发终态直接关闭通道（`openai_stream.go:139-151`、`anthropic.go:383-394`），`select` 的两个分支同时就绪、随机选择，选到“已关闭”就返回 nil。
  2. 自定义客户端的流没有终止块就关闭，三个方法必然返回 nil 错误。
- 预期：`llm.Complete` 与 `builder/tool_events.go` 的 `readToolTurn` 都规定，关闭时先报 ctx 错误，否则报 `io.ErrUnexpectedEOF`。实际：返回部分或空内容加 nil 错误。
- 复现输出：
  ```
  ctx 已取消却返回 nil 错误（/1000）: map[CollectDeltas:490 ReadAll:503 ReadChunks:519]
  无终态关闭: "部分" err=<nil>
  真实 OpenAIProvider + ReadAll，超时后才读：超时却返回成功 95/200（text="" err=<nil>）
  真实 OpenAIProvider + ReadAll，一直在读：  超时却返回成功 0/200
  ```
- 影响：`llm/README.md:67` 推荐 `ReadAll`。持续读取时没有触发，所以没有评为 P1。
- 修复方向：通道关闭时先查 `ctx.Err()`，再返回 `io.ErrUnexpectedEOF`。

### llm-05 Gemini 拒绝带有其他提供方 `ProviderState` 的历史
- 严重度：P2　证据级别：已复现
- 位置：`llm/providers/gemini_native.go:127-130`
- 触发条件：历史含 Anthropic 产生的助手消息（带 `ProviderState`），之后换成 Gemini。`docs/guides/PROVIDER_BEST_PRACTICES.md:60-68` 的 `chatWithFallback` 就是把同一份 `messages` 交给备用客户端。
- 预期：忽略外来状态，用文本与工具调用重建，`anthropic.go:210` 就是这样处理的。实际：
  ```
  Anthropic 状态 → Gemini：   gemini: invalid provider state
  Gemini 状态 → Anthropic：   <nil>
  ```
- 影响：故障转移必然失败，会话切换到 Gemini 后每次请求都失败。现有测试没有断言这一拒绝行为。
- 修复方向：只有 `state.Provider` 是 Gemini 时才回放，否则走重建分支。

### llm-06 OpenAI 兼容流因长度截断时仍交付半截工具调用
- 严重度：P2　证据级别：已复现
- 位置：`llm/providers/openai_stream.go:172-184`
- 触发条件：生成工具参数时达到输出上限，`finish_reason=length`，调用方直接使用 `CompleteToolsStream`。
- 预期：`llm/stream_client.go:28-30` 规定 `ToolCalls` 是完整的工具调用，且只出现在成功的终止块；Anthropic（`:296-298`）与 Gemini（`gemini.go:345-346`）截断时都会清空。实际：
  ```
  reason="length" err=<nil> calls=[{ID:c1 Type:function Function:{Name:save Arguments:{"路径":"/da}}]
  ```
- 影响：Builder 不受影响，`readToolTurn` 遇到 `length` 会报错。直接消费者只检查 `Error` 时会拿到损坏的参数；截断若恰好发生在并行调用之间，还会静默少执行后面的调用。
- 修复方向：只在 `stop`/`tool_calls` 结束时填 `ToolCalls`。

### llm-07 跨主机重定向时重新附加自定义头，泄漏 `Authorization`
- 严重度：P2　证据级别：已复现
- 位置：`llm/providers/openai.go:180-186`（`headerTimeoutTransport.RoundTrip`；Anthropic、DeepSeek 流式共用）
- 触发条件：用 `WithCustomHeaders` 设置 `Authorization` 或 `Cookie`（常见于网关鉴权），上游把请求重定向到另一主机，且没有注入自定义的 `CheckRedirect`。
- 预期：`net/http` 跨主机重定向会去掉这些敏感头。实际：头在传输层逐跳写回，绕过了这层保护。复现为 `127.0.0.1` 以 307 重定向到 `localhost`：
  ```
  custom=false 目标 Authorization=""
  custom=true  目标 Authorization="Bearer gateway-secret"
  ```
- 限制：需要所配置的上游发出跨主机重定向。`x-api-key` 一类非标准头，`net/http` 本来就不会去掉，不计入本条。
- 修复方向：在发起请求时写头（`Client.Do` 之前），或在传输层只对初始主机写入。

### llm-08 DSML 恢复的工具调用把大整数舍入成另一个值
- 严重度：P1　证据级别：已复现
- 位置：`llm/providers/deepseek_dsml.go:92-98`
- 触发条件：DeepSeek 把工具调用以 DSML 文本写进正文，且 `string="false"` 的参数是超过 2^53 的整数（如订单号）。
- 预期：参数原样传递，`tools/toolargs/toolargs.go:21-26` 专门为此保留 `json.Number`。实际：解码到 `any` 变成 `float64`，后面的保护已来不及。
  ```
  输入 9007199254740993 → Arguments:{"id":9007199254740992}
  ```
- 影响：工具对错误的对象执行，且没有任何报错。
- 修复方向：校验后以 `json.RawMessage` 保留原文，或用 `json.UseNumber` 解码。

### llm-09 DeepSeek 流式缺少非 SSE 响应识别，配置错误被当成可重试断流
- 严重度：P3　证据级别：已复现
- 位置：`llm/providers/deepseek_stream.go:26`
- 触发条件：基础地址配错或网关返回 200 的 JSON/HTML 而不是 SSE。
- 预期：与 `openai.go:128` 一样经过 `nonSSEDoer`，给出明确且不可重试的错误。实际，同一响应：
  ```
  deepseek err=... unexpected EOF           retry=true
  openai   err=... 上游返回的不是 SSE 事件流  retry=false
  ```
- 影响：无意义的重试，且错误信息误导排查。
- 修复方向：在 `nativeStreamProvider` 的 doer 链中加入 `nonSSEDoer`。

### llm-10 DeepSeek `Embed` 在基础地址带尾斜杠时请求双斜杠路径
- 严重度：P3　证据级别：已复现
- 位置：`llm/providers/deepseek.go:158`（值来自 `:88`）
- 触发条件：`WithBaseURL(".../v1/")` 后调用 `Embed`。
- 预期：与聊天路径（`deepseek_stream.go` 的 `strings.TrimRight`）一致。实际：请求路径为 `/v1//embeddings`。不合并斜杠的服务会返回 404，此时聊天正常而向量失败。
- 修复方向：构造 `baseURL` 时去掉尾斜杠。

### llm-11 `ListModels` 的失败没有归类
- 严重度：P3　证据级别：已确认
- 位置：`llm/providers/openai_compatible.go:57-60`
- 路径：公开方法 `OpenAIProvider.ListModels` 直接返回 go-openai 的错误，中间没有经过 `openAIProviderError`/`wrapProviderError`。
- 预期：`llm/README.md:118` 写明每个提供方都构造 `ProviderError`，`docs/api/LLM_API.md:171` 写明 HTTP 非 2xx 与连接错误都如此。实际：`errors.As` 找不到 `*ProviderError`，429/5xx 不能识别为可重试。
- 修复方向：套用与聊天相同的包装。

## 存疑

- **空字符串工具参数。** 上游对无参工具返回 `arguments:""` 时，OpenAI 兼容路径原样传出，Builder 报“工具 clean 的参数必须为 JSON 对象”并终止运行（已运行看到）；Anthropic 路径会补成 `{}`（`anthropic.go` 的 `anthropicResult`）。`toolargs_test.go:37` 明确拒绝空串，可能是有意为之。缺少的证据：哪个受支持的服务真的这样返回。最短验证：对目标服务抓一次无参工具调用的流。
- **Anthropic 的空工具结果。** `anthropic.go` 对空正文也调用 `NewToolResultBlock`，会发出空文本块，Messages API 是否接受未验证。最短验证：对真实接口发一次空 `tool_result`。
- **Moonshot/Kimi 流内错误类型。** `engine_overloaded_error`、`rate_limit_reached_error` 不在 `provider_error.go:71-79` 的表中，流内出现时会归为不可重试。缺少的证据：它们是否会出现在流内帧，而不是 HTTP 状态码。最短验证：查供应商文档或抓取真实错误帧。

## 已排除

- 流内错误帧的数字 `code` 不映射：`stream_error_status_test.go` 有专门用例和注释，是有意设计。
- Anthropic SDK 读取环境变量：显式传入的 API Key 与地址优先；`ANTHROPIC_CUSTOM_HEADERS` 是 SDK 文档写明的行为。
- Gemini 的 `CompletionTokens` 不含思考 token：`docs/design/TOKEN_USAGE_EXPLAINABILITY.md` 写明不能假设各供应商组成一致，总量保留供应商值。
- `Complete` 在 ctx 结束后误报断流：每次收块后先查 `ctx.Err()`，正确。
- DeepSeek `StreamWithMetadata` 取消后没有 `error` 事件：文档只对截断的流承诺 `error`，取消由调用方发起，`finish` 也不会误发。
- 提供方协程泄漏：发送处都监听 `ctx.Done()`，流体由 defer 关闭；提前停读须取消 ctx，已写入契约。
- 缺少 `[DONE]` 被当成功：没有 `finish_reason` 时会报 `io.ErrUnexpectedEOF`。
- HTTP 客户端缓存键遗漏字段：`utils/httpclient` 的键已含超时、重试、头等，且只共享传输层。
- Anthropic 回放 `ProviderState` 时忽略改过的正文：核对的仓库内调用点都是正文与状态一起写入，没有找到单独改写正文的路径。
- `providers/README.md` 对 Gemini 超时范围与 MiniMax 推理配置的描述与代码不符：只是文档漂移，行为没有出错。

## 移交

- 无需其他目录单独处理的问题。修 `llm-02` 时须同时核对 `builder/model_cache_key.go`，该处依赖 `CacheIdentity` 的完整性。
