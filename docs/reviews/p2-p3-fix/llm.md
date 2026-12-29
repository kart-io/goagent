# llm 组 P2/P3 修复明细

提交号为合入前 `p2/llm` 分支上的哈希。

## 1. 逐条结果

### llm（13）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| llm-r2-01 | P2 | 已修 | 区分网络超时与 ctx 到期，前者归为可重试 | 63caa3da | 拨号超时四家均得 `Reason:"canceled" Retryable:false`；DeepSeek Embed 重试 expected 2 actual 1 |
| llm-r2-02（=llm-02） | P2 | 已修（后续，v0.85.0） | `CacheIdentity` 计入客户端默认值摘要 | 30079405（仅文档） | 系统提示不同的两个客户端结果 `[甲 甲]`，模型只调用 1 次 |
| llm-r2-03（=llm-07） | P2 | 已修 | 重定向离开配置主机（或其子域）后不再重设自定义头 | 7c50a96a | 三家跨主机后收到 `Bearer 网关令牌` |
| llm-r2-04（=llm-03） | P2 | 已修 | 无结束原因即断开时，返回包装 `io.ErrUnexpectedEOF` 的可重试错误 | 017b7523 | 错误链上没有 `unexpected EOF` |
| llm-r2-05 | P2 | 已修 | 累积 `refusal`，结束时返回 KindRejected | 28c8cf4d | expected "rejected"，actual "" |
| llm-r2-06 | P2 | 已修（后续，v0.85.0） | 不再经 SDK 读取进程环境中的头与令牌 | 无 | 发往显式端点的请求带 `X-Corp-Token="corp-secret"` |
| llm-r2-07（=llm-06） | P2 | 已修 | `length`/`content_filter` 且已有工具调用时返回错误，不带 ToolCalls | ff3afe55 | 无错误的终止块带残缺参数 `{"路径":"/tmp/a` |
| llm-04 | P2 | 已修 | 流关闭时 ReadAll/ReadChunks/CollectDeltas 返回 `ctx.Err()` | 343d4a8e | 取消后 ReadAll 错误为 nil（随机，约半数） |
| llm-r2-08 | P3 | 已修 | 非 STOP 末帧先并入文本再报错；策略拦截仍不返回文本 | 04eb0fb5 | expected "前半后半"，actual "前半" |
| llm-r2-10（=llm-09） | P3 | 已修 | DeepSeek 流也检查响应是否为 SSE | a8abceed | 错误是 `unexpected EOF`，不含 SSE 原因 |
| llm-r2-11 | P3 | 已修 | OpenAI、DeepSeek 遇空向量报错 | 7268bf25 | An error is expected but got nil |
| llm-r2-12（=llm-10） | P3 | 已修 | 构造时去掉 BaseURL 尾斜杠 | 60602662 | actual `/v1//embeddings` |
| llm-11 | P3 | 已修 | ListModels 失败返回 ProviderError | a259498a | 错误链上没有 `*llm.ProviderError` |

### media（6）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| media-r2-02 | P2 | 已修 | HTTP 失败返回带状态码的 ProviderError；MiniMax 业务码按官方错误码表归类 | c4ef2a10 | openai HTTP 429 得 `kind=internal retryable=false`，共 13 个子用例失败 |
| media-r2-08 | P2 | 改文档 | 注释写明路径固定、不支持火山方舟；同时去掉未核实的 SiliconFlow 点名 | 2aed28c7 | 文档类 |
| media-03（=r2-03） | P3 | 已修 | 解码后为空的图片报错 | 9baaf8df | minimax `images=["hi" ""] err=nil` |
| media-04（=r2-04） | P3 | 已修 | 响应超限时明确报超限 | f066e56c | `unexpected end of JSON input` |
| media-05（=r2-05） | P3 | 已修 | 截断回退到字符边界 | 75c26e25 | 尾部为 `\xe9\x94...(truncated)` |
| media-02（=r2-07） | P3 | 已修 | 跨主机重定向时去掉 `x-goog-api-key`，宿主的 CheckRedirect 照旧生效 | 9d9ee2ba | 另一主机收到 `密钥-1` |

### codec（13）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| codec-01（=r2-04） | P2 | 已修 | Convert 整数越界报错 | 7cc9ee33 | 300 写入 int8 未报错 |
| codec-02（=r2-03） | P2 | 已修 | Convert 按 JSON 规则展平嵌入结构体 | 916ea9c2 | Retries 0、Timeout 0、OwnerInfo nil |
| codec-03（=r2-05 部分） | P2 | 已修 | 用字符串键副本，不改锚点原节点 | e8015f61 | 键为 `\x00number:…:123456789012345678901` |
| codec-04（=r2-01） | P2 | 已修 | 非 UTF-8 的 `!!binary` 报错 | d71f54d1 | An error is expected but got nil |
| codec-05（=r2-05 部分） | P3 | 已修 | 同 codec-03 | e8015f61 | 默认值变成字符串 "8080"；布尔别名键报错 |
| codec-06（=r2-06） | P3 | 已修 | 同 codec-03，别名造成的重复键报错 | e8015f61 | An error is expected but got nil |
| codec-07（=r2-09） | P3 | 已修 | DecodeNext 合并调用方的解码钩子 | 7fadd717 | `unable to unmarshal JSON string into Go time.Duration` |
| codec-08 | P3 | 已修 | Strict 在 `,string` 字段与 map 键处接受整数纳秒 | 4160ff73 | `missing unit in duration "30000000000"` |
| codec-09（=r2-02） | P3 | 改文档 | 注释写明前导零按八进制读取，并用测试固定 | bb4276a3 | 文档类 |
| codec-10 | P3 | 已修 | 形如 12:30:45 的字符串加引号 | cea6bd64 | 输出 `a: 12:30:45`，无引号 |
| codec-11（=r2-10） | P3 | 已修 | map 指针与 `map[any]any` 同样跳过 `json:"-"` | f9736e84 | `Secret:"密钥"` 被赋值 |
| codec-12（=r2-08） | P3 | 已修 | UseNumber 写入 any 中已有指针的目标；命名空接口不生效只写进注释 | 6d4e6bf1 | expected 1，actual 5 |
| codec-r2-07 | P3 | 已修 | 下溢数字保留原文；上溢 `1e400` 只改注释 | f897ff52 | `1e-2000000` 得到 "0" |

### constants（3）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
|---|---|---|---|---|---|
| constants-01（=r2-01） | P3 | 改文档 | 说明 DefaultModelResendAttempts 是旧默认值；同步迁移指南双语 | 9e8209df | 审核测试 expected 3 actual 1 |
| constants-02（=r2-02） | P3 | 改文档 | 枢纽阈值改为“超过才排除” | 81b7613d | 文档类 |
| constants-03（=r2-03、r2-04） | P3 | 改文档 | 更正挂错的注释与 README 文件表 | 01c8d29d | 文档类 |

不计数的附带修正：f247cc2a，文档误称 Gemini 的 `WithTimeout` 限制整个流式请求，实际只限制等待响应头（`llm/providers/gemini.go:49`）。

## 2. 需拍板或推迟

1. **llm-r2-02（P2，已在 v0.85.0 修复，以下为首轮分析）**：客户端级默认值（系统提示、响应格式、温度等）不进缓存键，端点与模型相同的客户端共用缓存时会串答案。
   - 选项 A（建议）：仅在配置了非零默认值时，把其摘要追加到 `CacheIdentity`；未配置者的键不变，已配置者升级后旧缓存一次性不命中。
   - 选项 B：维持现状，依赖文档。
   - 理由：它是持久缓存键 SHA-256 的输入，命中停手规则。两份缓存指南与 godoc 已写明限制。
2. **llm-r2-06（P2，已在 v0.85.0 修复，以下为首轮分析）**：Anthropic SDK 会读取 `ANTHROPIC_CUSTOM_HEADERS`，并把头发给显式配置的第三方端点。
   - 选项 A（建议）：加 `option.WithoutEnvironmentDefaults()`；依赖该环境变量的宿主须改用 `WithCustomHeaders`。实施前要确认它还会关掉哪些环境默认值。
   - 选项 B：补文档，认可 SDK 行为。
3. **llm-01（不计数，已在 PR #89 修复）**：发送前为缺 `content` 的 tool 消息补空字符串，未对真实服务实测。首轮分析：空工具结果发给 OpenAI、DeepSeek 时，tool 消息缺 `content` 字段，已在当前代码复现请求体。须对真实服务实测是否返回 400；若是，应按 P1 修。
4. **codec-04 残留**：`!!binary` 的内容解码后恰好也是合法 base64 时（如 `YWJjZA==`），解到 `[]byte` 字段仍会再解一次，得到错误字节。完整修复要新增导出符号或让 codec/yaml 直接依赖 json/v2，代价大于问题；已写明 `[]byte` 字段应直接写 base64 字符串。仓库内没有非测试调用方。
5. **codec-02 残留**：多个嵌入结构体含同名字段时，全部赋值，而 JSON 规则是都忽略；已写进注释。
6. **无 Done 就关闭的流**：ctx 未结束时 ReadAll 仍视为成功，`llm/stream_writer_test.go` 固定了该用法，未改。
7. **OpenAI 生图在 200 正文内返回 error**：没有状态码可用，仍归 internal；传输层错误也未包装成 ProviderError。

第二轮的存疑与不成立项（保活注释、流内数字 code、Gemini 拒绝外来 ProviderState）不在 35 条内，未动，其复现测试仍失败。
