# support 组逐条复核

goagent 基线 `3ac8cb77`。共 154 条（编号 141，存疑 13）：已解决 139、部分解决 4、未解决 2、有意不改 0、不成立 5、无法确认 4。两轮重复报告的问题各占一行；级别取各报告原值。 “无法确认”各条的后续结论见 RECHECK_REPORT 第 6 节，计数仍为复核时的数字。

| 来源文件 | 编号 | 级别 | 标题 | 判定 | 证据 |
|---|---|---|---|---|---|
| bug-hunt/llm.md | llm-01 | P2 | 空的工具结果在 OpenAI 兼容请求中丢失 `content` 字段 | 已解决 | llm/providers/openai_stream.go:77-79、openai_temperature.go:28-53；TestEmptyToolResultKeepsContentField |
| bug-hunt/llm.md | llm-02 | P2 | 缓存身份遗漏客户端级请求配置，改了系统提示仍命中旧答案 | 已解决 | llm/internal/common/base.go:230；TestCacheIdentityCoversClientDefaults |
| bug-hunt/llm.md | llm-03 | P2 | Anthropic 连接在结束事件前关闭时，被归为不可重试的内部错误 | 已解决 | llm/providers/anthropic.go:373,422；TestAnthropicTruncatedStreamIsRetryable |
| bug-hunt/llm.md | llm-04 | P2 | `StreamReader` 把取消、超时或截断的流当作成功 | 部分解决 | 取消与超时已返回错误（llm/stream_client.go:109-128,159-191；取消 300 次，0 次静默成功，实测）。剩余：上游既无 Done 也无错误就关闭通道时，仍把半截文本当成功返回（实测），p2-p3-fix/llm.md §2 声明为取舍 |
| bug-hunt/llm.md | llm-05 | P2 | Gemini 拒绝带有其他提供方 `ProviderState` 的历史 | 不成立 | llm/providers/gemini_native_test.go:148-156 断言必须报错，是设计；第二轮同结论 |
| bug-hunt/llm.md | llm-06 | P2 | OpenAI 兼容流因长度截断时仍交付半截工具调用 | 已解决 | llm/providers/openai_stream.go:178-184；TestTruncatedToolCallsAreNotReturned。原文只涉及 length；其他非正常终态见新发现 1 |
| bug-hunt/llm.md | llm-07 | P2 | 跨主机重定向时重新附加自定义头，泄漏 `Authorization` | 已解决 | llm/providers/openai.go:183-226；TestCustomAuthorizationStaysOnConfiguredHost。Gemini 见新发现 2 |
| bug-hunt/llm.md | llm-08 | P1 | DSML 恢复的工具调用把大整数舍入成另一个值 | 已解决 | llm/providers/deepseek_dsml.go:93；TestParseDSMLCallsKeepsNumberText |
| bug-hunt/llm.md | llm-09 | P3 | DeepSeek 流式缺少非 SSE 响应识别，配置错误被当成可重试断流 | 已解决 | llm/providers/openai_stream.go:108,169；TestDeepSeekStreamRejectsNonSSEBody |
| bug-hunt/llm.md | llm-10 | P3 | DeepSeek `Embed` 在基础地址带尾斜杠时请求双斜杠路径 | 已解决 | llm/providers/deepseek.go:88；TestDeepSeekEmbedTrimsBaseURLSlash；自测路径为 /v1/embeddings |
| bug-hunt/llm.md | llm-11 | P3 | `ListModels` 的失败没有归类 | 已解决 | llm/providers/openai_compatible.go:61；TestListModelsReportsProviderError |
| bug-hunt/llm.md | llm-存疑1 | 存疑 | 空字符串工具参数 | 无法确认 → 待 MiniMax 实测 | tools/toolargs/toolargs_test.go:37 有意拒绝空串；缺受支持服务无参工具调用的真实流 |
| bug-hunt/llm.md | llm-存疑2 | 存疑 | Anthropic 的空工具结果 | 无法确认 → 已修复（goagent#101，未合并） | 仍发空文本块；缺真实 Messages API 的接受或拒绝结果 |
| bug-hunt/llm.md | llm-存疑3 | 存疑 | Moonshot/Kimi 流内错误类型 | 无法确认 → 已修复（goagent#101，未合并） | llm/providers/provider_error.go:87-105 仍无 engine_overloaded_error、rate_limit_reached_error；缺真实流内错误帧 |
| bug-hunt/media.md | media-01 | P1 | OpenAI 默认模型 `gpt-image-1` 固定带上它不支持的 `response_format` | 已解决 | media/image/openai.go:65-68；TestOpenAIResponseFormatByModel |
| bug-hunt/media.md | media-02 | P3 | Google 密钥随跨主机重定向发给另一主机 | 已解决 | media/image/google.go:102-117,127；TestGoogleKeyStaysOnConfiguredHost |
| bug-hunt/media.md | media-03 | P3 | 空图片被当作成功返回 | 已解决 | media/image/provider.go:152-162；TestGenerateRejectsEmptyImage |
| bug-hunt/media.md | media-04 | P3 | 响应超过 40 MiB 时报成 JSON 损坏 | 已解决 | media/image/provider.go:116-125；TestGenerateReportsOversizedResponse |
| bug-hunt/media.md | media-05 | P3 | `TruncateError` 可能切断多字节字符 | 已解决 | media/image/provider.go:138-148；TestTruncateErrorKeepsValidUTF8 |
| bug-hunt/media.md | media-06 | P1 | Google 默认模型已关停 | 已解决 | media/image/google.go:88 改用 generateContent；constants/llm.go:80 默认 gemini-nano-banana-3。新模型名是否真实可用未联网核实 |
| bug-hunt/media.md | media-存疑1 | 存疑 | 火山方舟与硅基流动可能不可用 | 已解决 | media/image/openai.go:31-35 文档收窄 |
| bug-hunt/media.md | media-存疑2 | 存疑 | 默认 60 秒超时是否够用 | 不成立 | constants/defaults.go:11-13 有文档，可用 HTTPClient 覆盖；没有违反契约 |
| bug-hunt/observability.md | observability-01 | P2 | 默认配置改 `Environment` 不生效，导出的环境仍是 development | 已解决 | observability/telemetry.go:72-73；TestTelemetryProvider_EnvironmentFromDefaultConfig |
| bug-hunt/observability.md | observability-02 | P2 | 并发 `Shutdown` 会丢失未导出的 span，且两次都返回 nil | 已解决 | observability/telemetry.go:230-267；TestTelemetryProvider_ConcurrentShutdownKeepsPendingSpans |
| bug-hunt/observability.md | observability-03 | P2 | 采样器忽略上游的采样决定，跨服务链路残缺 | 已解决 | observability/telemetry.go:165；TestTelemetryProvider_FollowsUpstreamSamplingDecision |
| bug-hunt/observability.md | observability-04 | P2 | token 数、字节数作为标签，序列数随调用增长并挤掉其他指标 | 已解决 | observability/agent_metrics.go:70-74；TestAgentMetricsKeepsMeasurementsOutOfLabels |
| bug-hunt/observability.md | observability-05 | P2 | 直接向调用方的变参切片追加，并发时 span 带上别人的名字 | 已解决 | 追加前 slices.Clip；TestRecordingFunctionsDoNotWriteCallerAttributes |
| bug-hunt/observability.md | observability-06 | P3 | `AgentTracer.RecordError(ctx, nil)` 空指针 panic | 已解决 | TestAgentTracer_RecordErrorIgnoresNil |
| bug-hunt/observability.md | observability-07 | P3 | `TraceHTTPRequest` 遇到 `Header` 为 nil 的请求会 panic，并留下未结束的 span | 已解决 | observability/tracing_distributed.go:162-164；TestCrossServiceTracer_TraceHTTPRequestWithNilHeader |
| bug-hunt/observability.md | observability-08 | P3 | 以秒计的时长直方图使用毫秒量级的默认桶 | 已解决 | observability/agent_metrics.go:84；TestAgentMetrics_DurationBucketsDistinguishSeconds |
| bug-hunt/observability.md | observability-09 | P3 | 手动记录函数会在业务路径上 panic | 已解决 | observability/metrics.go:41-44；TestGetMetrics_RepeatsRegistrationConflict、TestRecordFunctions_AcceptInvalidUTF8Labels |
| bug-hunt/observability.md | observability-10 | P3 | 重放的失败模型调用仍计入时长直方图 | 已解决 | observability/observer_metrics.go:153；TestObserverMetrics_ReplayedErrorIsNotTimed |
| bug-hunt/observability.md | observability-11 | P3 | README 的分布式示例不结束 span，照抄则这些 span 不会导出 | 已解决 | observability/README.md:85-107 |
| bug-hunt/cache.md | cache-01 | P3 | 文档写"ttl <= 0 时取 5 分钟"，实际永不过期 | 已解决 | cache/simple_cache.go:113-114、README.md:39,42、docs/guides/CACHING_GUIDE*.md:16 |
| bug-hunt/cache.md | cache-02 | P3 | 并发写入时，条目上限淘汰会多删，也会在写入结束后仍超限 | 已解决 | cache/simple_cache.go:350-377；TestSimpleCacheMaxEntriesHoldsUnderOverwrite、TestSimpleCacheMaxEntriesKeepsEntriesUnderConcurrentInsert |
| bug-hunt/cache.md | cache-03 | P3 | 参数含非法 UTF-8 时，不同参数生成相同的键 | 已解决 | cache/base.go:67-76；TestGenerateKeyRejectsInvalidUTF8 |
| bug-hunt/cache.md | cache-存疑1 | 存疑 | 字节接口与调用方共享底层数组 | 已解决 | interfaces/cache.go:16-19 写明切片归属；行为不变，理由见 P2_P3_FIX §4.4 |
| bug-hunt/store.md | store-01 | P2 | 多条件过滤中的 nil 值匹配到缺少该字段的记录 | 已解决 | store/memory/memory.go:284-300，索引路径 :358,411；TestSearchNilFilterSkipsRecordsMissingField |
| bug-hunt/store.md | store-02 | P3 | 写入时间在锁外读取，并发写同一键时时间戳倒退 | 已解决 | store/memory/memory.go:85-89；TestPutReadsClockInCommitOrder |
| bug-hunt/store.md | store-03 | P3 | README 契约描述了已删除的接口和错误分类 | 已解决 | store/README.md 全文核对，已无不存在的接口与错误码 |
| bug-hunt/codec.md | codec-01 | P2 | `Convert` 数值越界时静默回绕 | 已解决 | codec/convert.go:157-192；TestConvertRejectsIntegerOverflow |
| bug-hunt/codec.md | codec-02 | P2 | `Convert` 不填充嵌入结构体的字段 | 已解决 | codec/convert.go:44-76；TestConvertFlattensEmbeddedStructsLikeJSON |
| bug-hunt/codec.md | codec-03 | P2 | 别名作映射键时，内部随机标记泄漏到结果 | 已解决 | codec/yaml/yaml.go:80,101-123；TestAliasedKeysUseSourceTextWithoutChangingValues |
| bug-hunt/codec.md | codec-04 | P2 | `!!binary` 解码得到错误内容 | 部分解决 | 非 UTF-8 内容已报错（codec/yaml/yaml.go:134-138；TestUnmarshalRejectsNonTextBinary）。剩余：解码结果恰为合法 base64 且目标为 []byte 时静默多解一次（实测），yaml.go:51 已声明 |
| bug-hunt/codec.md | codec-05 | P3 | 带锚点的标量键使别名值变成字符串 | 已解决 | codec/yaml/yaml.go:80,101-123；TestAliasedKeysUseSourceTextWithoutChangingValues |
| bug-hunt/codec.md | codec-06 | P3 | 经别名形成的重复键不报错 | 已解决 | codec/yaml/yaml.go:242-263；TestUnmarshalRejectsDuplicateKeyThroughAlias |
| bug-hunt/codec.md | codec-07 | P3 | `DecodeNext` 传入 opts 时丢掉 Decoder 上的解码钩子 | 已解决 | codec/json/json.go:136-146；TestDecodeNextKeepsCallerHooks |
| bug-hunt/codec.md | codec-08 | P3 | `Strict` 无法读回本包编码的部分时长 | 已解决 | TestStrictReadsBackStringifiedDurations |
| bug-hunt/codec.md | codec-09 | P3 | `0755` 按八进制解析，与声明的 YAML 1.2 不符 | 已解决 | 改文档：codec/yaml/yaml.go:1,50、mapping.go:18；TestUnmarshalReadsLeadingZeroAsOctal |
| bug-hunt/codec.md | codec-10 | P3 | 编码未给 YAML 1.1 六十进制形式的字符串加引号 | 已解决 | TestMarshalQuotesSexagesimalStrings |
| bug-hunt/codec.md | codec-11 | P3 | `Convert` 对部分 map 类型仍会给 `json:"-"` 字段赋值 | 已解决 | codec/convert.go:196-230；TestConvertSkipsDashFieldForAnyMapShape |
| bug-hunt/codec.md | codec-12 | P3 | `UseNumber` 不写入 `any` 中预置的指针 | 已解决 | codec/json/json.go:33-51；TestUseNumberWritesThroughPointerInAny |
| bug-hunt/constants.md | constants-01 | P3 | `DefaultModelResendAttempts` 的注释说默认共发 3 次，实际默认只发 1 次 | 已解决 | constants/execution.go:5-10 |
| bug-hunt/constants.md | constants-02 | P3 | `DefaultMemoryCommunityHubDegree` 的注释比实现少 1 | 已解决 | constants/memory.go:52 |
| bug-hunt/constants.md | constants-03 | P3 | A2A 与 HTTP 常量的 godoc 挂错对象，README 的文件清单与实际不符 | 已解决 | constants/http.go:30-39、a2a.go:3、doc.go:5、README.md:24-25,36、README_CN.md |
| bug-hunt/errors.md | errors-01 | P2 | query 或 fragment 含 `@` 时，`RedactURL` 把其后的密钥当作主机名输出 | 已解决 | errors/redact.go:71-112；TestRedactURL_Bypass |
| bug-hunt/errors.md | errors-02 | P2 | 按逗号切分多地址时泄漏密码前半段与 query 中的密钥 | 已解决 | errors/redact.go:20,32-53；TestRedactURL_Bypass |
| bug-hunt/errors.md | errors-03 | P2 | `RedactURLError` 丢失外层 Kind 与其他错误分支，分类结论改变 | 已解决 | errors/redact.go:237-305；TestRedactURLError |
| bug-hunt/errors.md | errors-04 | P3 | key=value 与 MySQL DSN 的部分合法写法未脱敏 | 已解决 | errors/redact.go:18,22,132-166；TestRedactURL_Bypass |
| bug-hunt/errors.md | errors-存疑1 | 存疑 | 指针形式、嵌入 nil *Error 的类型被判为非故障 | 已解决 | 同 errors-r2-09 |
| bug-hunt/utils.md | utils-01 | P2 | PUT 正文为 `io.Reader` 时，重试发出空正文并返回成功 | 已解决 | utils/httpclient/client.go canReplayBody；TestRetryNeverSendsDrainedBody |
| bug-hunt/utils.md | utils-02 | P2 | 已收到响应、本地处理失败时仍重发 PUT/DELETE | 已解决 | utils/httpclient/client.go:359-372；TestRetrySkipsRequestsThatGotAResponse |
| bug-hunt/utils.md | utils-03 | P2 | `RetryCount` 为负时不发请求，返回 `(nil, nil)` | 已解决 | utils/httpclient/client.go:132-134；TestNegativeRetrySettingsActAsZero |
| bug-hunt/utils.md | utils-04 | P3 | 原始 query 含引号、尖括号或空格时，Debug 日志泄漏其后的密钥 | 已解决 | utils/httpclient/client.go:226,235；TestRestyDebugLogRedactsQueryWithSpecialCharacters |
| bug-hunt/utils.md | utils-05 | P3 | `NewMultiCloser` 直接持有调用方切片，`Add` 会互相覆盖 | 已解决 | utils/closer.go；TestNewMultiCloser_DoesNotShareCallerSlice |
| bug-hunt/utils.md | utils-06 | P3 | `Config()` 把大小写不同的同名请求头记成两条，用它重建客户端时结果随机 | 已解决 | utils/httpclient/client.go:299-305；TestSetHeader_ReplacesNameDifferingOnlyInCase |
| bug-hunt/utils.md | utils-07 | P3 | URL 解析失败时，重试日志泄漏密码（默认日志级别即可见） | 已解决 | utils/httpclient/client.go:225,231；TestRestyRetryLogRedactsUnparsableURL |
| bug-hunt-r2/llm.md | llm-r2-01 | P2 | 拨号超时与客户端超时被判为“已取消”，不重试 | 已解决 | llm/provider_error.go:92,119,130-140；TestDialTimeoutIsRetryable、TestDeepSeekEmbedRetriesClientTimeout |
| bug-hunt-r2/llm.md | llm-r2-02 | P2 | 模型缓存键遗漏客户端级默认参数，不同配置互相串用回答 | 已解决 | llm/internal/common/base.go:230；TestCacheIdentityCoversClientDefaults |
| bug-hunt-r2/llm.md | llm-r2-03 | P2 | 自定义 Authorization 在跨主机重定向后泄漏给新主机 | 已解决 | llm/providers/openai.go:183-226；TestCustomAuthorizationStaysOnConfiguredHost。Gemini 见新发现 2 |
| bug-hunt-r2/llm.md | llm-r2-04 | P2 | Anthropic 流提前断开被判为不可重试的内部错误 | 已解决 | llm/providers/anthropic.go:373,422；TestAnthropicTruncatedStreamIsRetryable |
| bug-hunt-r2/llm.md | llm-r2-05 | P2 | OpenAI 的 refusal 被丢弃，拒答变成成功的空回答 | 已解决 | llm/providers/openai_stream.go:176-177,216；TestOpenAIRefusalIsRejected |
| bug-hunt-r2/llm.md | llm-r2-06 | P2 | ANTHROPIC_CUSTOM_HEADERS 环境变量被发往显式配置的第三方端点 | 已解决 | llm/providers/anthropic.go:53；TestAnthropicIgnoresSDKEnvironment |
| bug-hunt-r2/llm.md | llm-r2-07 | P2 | OpenAI/DeepSeek 因长度截断时，无错误的 Done 块带着残缺 ToolCalls | 已解决 | llm/providers/openai_stream.go:178-184；TestTruncatedToolCallsAreNotReturned。原文只涉及 length；其他非正常终态见新发现 1 |
| bug-hunt-r2/llm.md | llm-r2-08 | P3 | Gemini 以非 STOP 结束时丢弃末帧文本与结束原因 | 已解决 | llm/providers/gemini.go:153；TestGeminiIncompleteFinishKeepsLastFrame |
| bug-hunt-r2/llm.md | llm-r2-09 | P3 | DeepSeek DSML 工具参数的大整数失去精度 | 已解决 | llm/providers/deepseek_dsml.go:93；TestParseDSMLCallsKeepsNumberText |
| bug-hunt-r2/llm.md | llm-r2-10 | P3 | DeepSeek 收到非 SSE 响应时误报为可重试的断流 | 已解决 | llm/providers/openai_stream.go:108,169；TestDeepSeekStreamRejectsNonSSEBody |
| bug-hunt-r2/llm.md | llm-r2-11 | P3 | 空 Embedding 未被识别，返回成功的 nil 向量 | 已解决 | llm/providers/openai.go:297、deepseek.go:138；TestEmptyEmbeddingIsRejected |
| bug-hunt-r2/llm.md | llm-r2-12 | P3 | DeepSeek BaseURL 带尾斜杠时 Embed 请求路径出现双斜杠 | 已解决 | llm/providers/deepseek.go:88；TestDeepSeekEmbedTrimsBaseURLSlash；自测路径为 /v1/embeddings |
| bug-hunt-r2/llm.md | llm-r2-存疑A | 存疑 | 保活注释不算数据 | 已解决 | 计数上限已去掉：llm/providers/openai.go:104,141、deepseek_stream.go:27；TestStreamToleratesManyKeepAliveComments。空闲时限不因注释续期属有意不改（P2_P3_FIX §4.4） |
| bug-hunt-r2/llm.md | llm-r2-存疑B | 存疑 | 流内错误帧的数字 code 不识别 | 已解决 | TestOpenAIStreamErrorFrameClassifiedByTypeAndCode；实测 429 归为 rate_limit |
| bug-hunt-r2/media.md | media-r2-01 | P1 | OpenAI 默认模型携带不支持的 `response_format` | 已解决 | media/image/openai.go:65-68；TestOpenAIResponseFormatByModel |
| bug-hunt-r2/media.md | media-r2-02 | P2 | 上游失败没有错误分类 | 部分解决 | 非 200 与 MiniMax 业务码已分类（media/image/provider.go:129-134；TestUpstreamFailuresCarryKind）。剩余：openai.go:98-100 的 200 正文 error 与三家的连接失败仍为 internal、不可重试（实测） |
| bug-hunt-r2/media.md | media-r2-03 | P2 | 0 字节图片被当作成功结果 | 已解决 | media/image/provider.go:152-162；TestGenerateRejectsEmptyImage |
| bug-hunt-r2/media.md | media-r2-04 | P3 | 响应超过上限被报成 JSON 解析失败 | 已解决 | media/image/provider.go:116-125；TestGenerateReportsOversizedResponse |
| bug-hunt-r2/media.md | media-r2-05 | P3 | `TruncateError` 截断多字节字符 | 已解决 | media/image/provider.go:138-148；TestTruncateErrorKeepsValidUTF8 |
| bug-hunt-r2/media.md | media-r2-06 | P3 | 替换提供方后别名仍指向内置实现 | 不成立 | media/image/provider.go:70-73 说明；第二轮已撤回 |
| bug-hunt-r2/media.md | media-r2-07 | P3 | Google 密钥随跨主机重定向发出 | 已解决 | media/image/google.go:102-117,127；TestGoogleKeyStaysOnConfiguredHost |
| bug-hunt-r2/media.md | media-r2-08 | P2 | 文档声明支持的火山方舟无法调用 | 已解决 | media/image/openai.go:31-35 文档收窄，不再声称支持 |
| bug-hunt-r2/media.md | media-r2-存疑1 | 存疑 | 火山方舟端点不可达 | 已解决 | 同 media-r2-08 |
| bug-hunt-r2/media.md | media-r2-存疑2 | 存疑 | Imagen 默认模型可能已下线 | 已解决 | 同 media-06 |
| bug-hunt-r2/observability.md | observability-r2-01 | P2 | 默认配置的资源属性覆盖宿主设置的 Environment | 已解决 | observability/telemetry.go:72-73；TestTelemetryProvider_EnvironmentFromDefaultConfig |
| bug-hunt-r2/observability.md | observability-r2-02 | P2 | token 数、内存大小作为指标标签，耗尽序列上限后其他数据丢失维度 | 已解决 | observability/agent_metrics.go:70-74；TestAgentMetricsKeepsMeasurementsOutOfLabels |
| bug-hunt-r2/observability.md | observability-r2-03 | P2 | 并发 Shutdown 时后到者关闭连接，正在导出的 span 丢失且都返回 nil | 已解决 | observability/telemetry.go:230-267；TestTelemetryProvider_ConcurrentShutdownKeepsPendingSpans |
| bug-hunt-r2/observability.md | observability-r2-04 | P2 | 一个 span 含非法 UTF-8，整批 span 丢失 | 已解决 | observability/utf8_exporter.go、telemetry.go:163；TestTelemetryProvider_InvalidUTF8DoesNotDropBatch |
| bug-hunt-r2/observability.md | observability-r2-05 | P2 | AsyncObserver 丢弃事件后 goagent_inflight 永久偏离 | 未解决 | observability/observer_metrics.go:144-149 只按 start +1、end -1；实测丢 2 条后 inflight 停在 2。README.md:121 推荐放在 AsyncObserver 之后，方案文档漏列 |
| bug-hunt-r2/observability.md | observability-r2-06 | P2 | 向调用方切片的空余容量追加属性，造成数据竞争与属性串位 | 已解决 | 追加前 slices.Clip；TestRecordingFunctionsDoNotWriteCallerAttributes |
| bug-hunt-r2/observability.md | observability-r2-07 | P2 | 采样器忽略上游的采样决定，跨服务链路残缺 | 已解决 | observability/telemetry.go:165；TestTelemetryProvider_FollowsUpstreamSamplingDecision |
| bug-hunt-r2/observability.md | observability-r2-08 | P3 | 重放且带错误的生命周期按新失败计数并计时 | 已解决 | observability/observer_metrics.go:153；TestObserverMetrics_ReplayedErrorIsNotTimed |
| bug-hunt-r2/observability.md | observability-r2-09 | P3 | provider 与 model 共用一份 128 个值的配额 | 未解决 | observability/observer_metrics.go:85,196 仍共用 m.models（实测）；与 README.md:134 不符，方案文档漏列 |
| bug-hunt-r2/observability.md | observability-r2-10 | P3 | GetMetrics 首次注册冲突后永久返回 nil | 已解决 | observability/metrics.go:41-44；TestGetMetrics_RepeatsRegistrationConflict、TestRecordFunctions_AcceptInvalidUTF8Labels |
| bug-hunt-r2/observability.md | observability-r2-11 | P3 | 手动 Prometheus 函数遇非法 UTF-8 标签时 panic | 已解决 | observability/metrics.go:41-44；TestGetMetrics_RepeatsRegistrationConflict、TestRecordFunctions_AcceptInvalidUTF8Labels |
| bug-hunt-r2/observability.md | observability-r2-12 | P3 | 模型、记忆和链调用都计入 agent.requests.total | 已解决 | 增加 operation.type 标签；TestAgentMetrics_OperationTypeSeparatesSharedCounter |
| bug-hunt-r2/observability.md | observability-r2-13 | P3 | AgentTracer.RecordError 对 nil 错误 panic | 已解决 | TestAgentTracer_RecordErrorIgnoresNil |
| bug-hunt-r2/observability.md | observability-r2-14 | P3 | TraceHTTPRequest 对 Header 为 nil 的请求 panic | 已解决 | observability/tracing_distributed.go:162-164；TestCrossServiceTracer_TraceHTTPRequestWithNilHeader |
| bug-hunt-r2/observability.md | observability-r2-15 | P3 | HTTPCarrier 只读取第一个 baggage 头 | 已解决 | observability/tracing_distributed.go:86；TestHTTPCarrier_ReadsRepeatedBaggageHeaders |
| bug-hunt-r2/observability.md | observability-r2-16 | P3 | 包级追踪函数固定在第一次安装的 TracerProvider | 不成立 | OTel 全局 Provider 的通用行为，合并审计 §10.9 已排除 |
| bug-hunt-r2/observability.md | observability-r2-17 | P3 | README 分布式示例中的 HTTP 与消息 span 从不结束 | 已解决 | observability/README.md:85-107 |
| bug-hunt-r2/observability.md | observability-r2-18 | P3 | README 的 ServiceVersion 默认值与代码不符 | 已解决 | observability/README.md:35 |
| bug-hunt-r2/cache.md | cache-r2-01 | P2 | 字节值与缓存内部共享底层数组 | 已解决 | interfaces/cache.go:16-19 写明切片归属；行为不变，理由见 P2_P3_FIX §4.4 |
| bug-hunt-r2/cache.md | cache-r2-02 | P2 | `GenerateKey` 对含非法 UTF-8 的不同参数生成相同的键 | 已解决 | cache/base.go:67-76；TestGenerateKeyRejectsInvalidUTF8 |
| bug-hunt-r2/cache.md | cache-r2-03 | P3 | `WithMaxEntries` 的检查与淘汰不是原子的，并发时超限或多淘汰 | 已解决 | cache/simple_cache.go:350-377；TestSimpleCacheMaxEntriesHoldsUnderOverwrite、TestSimpleCacheMaxEntriesKeepsEntriesUnderConcurrentInsert |
| bug-hunt-r2/cache.md | cache-r2-04 | P3 | 惰性模式下读取不回收其他到期条目，与 godoc 不符 | 已解决 | cache/simple_cache.go:142-160,227-237；TestLazyCleanupReclaimsExpiredEntriesOnRead |
| bug-hunt-r2/cache.md | cache-r2-05 | P3 | README 写 `ttl <= 0` 取 5 分钟，实际永不过期 | 已解决 | cache/simple_cache.go:113-114、README.md:39,42、docs/guides/CACHING_GUIDE*.md:16 |
| bug-hunt-r2/store.md | store-r2-01 | P2 | 多字段过滤把“缺少字段”当成“字段为 nil” | 已解决 | store/memory/memory.go:284-300，索引路径 :358,411；TestSearchNilFilterSkipsRecordsMissingField |
| bug-hunt-r2/store.md | store-r2-02 | P3 | 时间戳在锁外读取，并发写同一键时 `Updated` 可倒退并早于 `Created` | 已解决 | store/memory/memory.go:85-89；TestPutReadsClockInCommitOrder |
| bug-hunt-r2/store.md | store-r2-03 | P3 | README 描述了不存在的接口和错误码 | 已解决 | store/README.md 全文核对，已无不存在的接口与错误码 |
| bug-hunt-r2/codec.md | codec-r2-01 | P2 | `yaml.Unmarshal` 静默改变 `!!binary` 的字节，Strict 也不报错 | 部分解决 | 非 UTF-8 内容已报错（codec/yaml/yaml.go:134-138；TestUnmarshalRejectsNonTextBinary）。剩余：解码结果恰为合法 base64 且目标为 []byte 时静默多解一次（实测），yaml.go:51 已声明 |
| bug-hunt-r2/codec.md | codec-r2-02 | P2 | 前导零整数按八进制读取，与“按 YAML 1.2 解析”不符 | 已解决 | 改文档：codec/yaml/yaml.go:1,50、mapping.go:18；TestUnmarshalReadsLeadingZeroAsOctal |
| bug-hunt-r2/codec.md | codec-r2-03 | P2 | `Convert` 静默丢弃嵌入结构体的字段 | 已解决 | codec/convert.go:44-76；TestConvertFlattensEmbeddedStructsLikeJSON |
| bug-hunt-r2/codec.md | codec-r2-04 | P2 | `Convert` 整数溢出时静默得到错误值 | 已解决 | codec/convert.go:157-192；TestConvertRejectsIntegerOverflow |
| bug-hunt-r2/codec.md | codec-r2-05 | P3 | 锚点横跨键与值时类型改变，或键名混入内部标记 | 已解决 | codec/yaml/yaml.go:80,101-123；TestAliasedKeysUseSourceTextWithoutChangingValues |
| bug-hunt-r2/codec.md | codec-r2-06 | P3 | 经别名产生的重复键不报错 | 已解决 | codec/yaml/yaml.go:242-263；TestUnmarshalRejectsDuplicateKeyThroughAlias |
| bug-hunt-r2/codec.md | codec-r2-07 | P3 | 超出范围的数字变成字符串或 0 | 已解决 | 改文档：codec/yaml/mapping.go:15-18、yaml.go:184,191；TestUnmarshalKeepsUnderflowText |
| bug-hunt-r2/codec.md | codec-r2-08 | P3 | `UseNumber` 与 v1 的 `Decoder.UseNumber` 不等价 | 已解决 | codec/json/json.go:33-51；TestUseNumberWritesThroughPointerInAny |
| bug-hunt-r2/codec.md | codec-r2-09 | P3 | `DecodeNext` 传入带钩子的选项时，调用方的 Strict 时长解析失效 | 已解决 | codec/json/json.go:136-146；TestDecodeNextKeepsCallerHooks |
| bug-hunt-r2/codec.md | codec-r2-10 | P3 | `Convert` 对部分输入仍会给 `json:"-"` 字段赋值 | 已解决 | codec/convert.go:196-230；TestConvertSkipsDashFieldForAnyMapShape |
| bug-hunt-r2/constants.md | constants-r2-01 | P3 | 注释称被打断的模型回合默认共发 3 次，实际默认只发 1 次 | 已解决 | constants/execution.go:5-10 |
| bug-hunt-r2/constants.md | constants-r2-02 | P3 | 枢纽阈值注释差一：恰有 12 条关系的实体不算枢纽 | 已解决 | constants/memory.go:52 |
| bug-hunt-r2/constants.md | constants-r2-03 | P3 | 三组导出常量的 godoc 是别处的说明 | 已解决 | constants/http.go:30-39、a2a.go:3、doc.go:5、README.md:24-25,36、README_CN.md |
| bug-hunt-r2/constants.md | constants-r2-04 | P3 | 两份 README 的文件表漏列 `a2a.go` 与 `taskspace.go` | 已解决 | constants/http.go:30-39、a2a.go:3、doc.go:5、README.md:24-25,36、README_CN.md |
| bug-hunt-r2/constants.md | constants-r2-05 | P3 | `ContentTypeOctetStream` 与 `HeaderUserAgent` 没有任何引用 | 不成立 | 第二轮已撤回；retired_api_test.go:78 固定保留 |
| bug-hunt-r2/constants.md | constants-r2-存疑1 | 存疑 | 默认模型名是否仍可用 | 无法确认 → 已核对官方文档 | constants/llm.go:60-109；缺用各家密钥请求 /models 的结果 |
| bug-hunt-r2/errors.md | errors-r2-01 | P2 | 错误链含多个 `*url.Error` 时只脱敏第一个 | 已解决 | errors/redact.go:179-215；TestRedactURLErrorWholeTree |
| bug-hunt-r2/errors.md | errors-r2-02 | P2 | query 中 `@` 之后出现逗号，剩余 query 原样保留 | 已解决 | errors/redact.go:44-49,57-59 |
| bug-hunt-r2/errors.md | errors-r2-03 | P2 | userinfo 含逗号时凭据被拆开并保留 | 已解决 | errors/redact.go:20,32-53；TestRedactURL_Bypass |
| bug-hunt-r2/errors.md | errors-r2-04 | P2 | URL 解析失败时密码片段仍在错误文本中 | 已解决 | errors/redact.go:223-226 |
| bug-hunt-r2/errors.md | errors-r2-05 | P3 | 顶层为 `*Error` 时 `Message` 中的同一 URL 不脱敏 | 已解决 | errors/redact.go:262-269 |
| bug-hunt-r2/errors.md | errors-r2-06 | P2 | 脱敏后丢失分类与其他错误分支 | 已解决 | errors/redact.go:237-305；TestRedactURLError |
| bug-hunt-r2/errors.md | errors-r2-07 | P3 | key=value DSN 的合法写法绕过脱敏 | 已解决 | errors/redact.go:18,22,132-166；TestRedactURL_Bypass |
| bug-hunt-r2/errors.md | errors-r2-08 | P3 | 无协议头地址的参数含 `://` 时凭据保留 | 已解决 | errors/redact.go:18,22,132-166；TestRedactURL_Bypass |
| bug-hunt-r2/errors.md | errors-r2-09 | P3 | 指向“嵌入 nil 语义值的结构体”的指针不被识别为 nil | 已解决 | errors/classify.go:133-147；TestClassifyPointerToNilEmbed |
| bug-hunt-r2/errors.md | errors-r2-10 | P3 | 链中有类型化 nil `*url.Error` 时 `RedactURLError` panic | 已解决 | errors/redact.go:201 |
| bug-hunt-r2/errors.md | errors-r2-存疑1 | 存疑 | ModelMessage 在多分支 Join 下取不到文本 | 已解决 | errors/error.go:265-290；TestModelMessageChecksEveryBranch |
| bug-hunt-r2/utils.md | utils-r2-01 | P2 | 经 `Resty()` 改 TLS 或代理，会改到其他同配置客户端 | 已解决 | utils/httpclient/client.go:383-391 pooledTransport；TestGetOrCreateClientIsolatesTransportSettings |
| bug-hunt-r2/utils.md | utils-r2-02 | P2 | PUT 正文为 `io.Reader` 时，重试发出空正文并返回成功 | 已解决 | utils/httpclient/client.go canReplayBody；TestRetryNeverSendsDrainedBody |
| bug-hunt-r2/utils.md | utils-r2-03 | P2 | 已收到响应、本地处理失败时仍重发 PUT/DELETE | 已解决 | utils/httpclient/client.go:359-372；TestRetrySkipsRequestsThatGotAResponse |
| bug-hunt-r2/utils.md | utils-r2-04 | P2 | `RetryCount` 为负时不发请求，返回 `(nil, nil)` | 已解决 | utils/httpclient/client.go:132-134；TestNegativeRetrySettingsActAsZero |
| bug-hunt-r2/utils.md | utils-r2-05 | P3 | `NewMultiCloser` 直接持有调用方切片，`Add` 会互相覆盖 | 已解决 | utils/closer.go；TestNewMultiCloser_DoesNotShareCallerSlice |
| bug-hunt-r2/utils.md | utils-r2-06 | P3 | 原始 query 含引号、尖括号时，Debug 日志泄漏其后的密钥 | 已解决 | utils/httpclient/client.go:226,235；TestRestyDebugLogRedactsQueryWithSpecialCharacters |
| bug-hunt-r2/utils.md | utils-r2-07 | P3 | `Config()` 把大小写不同的同名请求头记成两条 | 已解决 | utils/httpclient/client.go:299-305；TestSetHeader_ReplacesNameDifferingOnlyInCase |
| bug-hunt-r2/utils.md | utils-r2-08 | P3 | `RetryWaitTime` 为负时，网络错误变成 panic | 已解决 | utils/httpclient/client.go:132-134；TestNegativeRetrySettingsActAsZero |
| bug-hunt-r2/utils.md | utils-r2-09 | P3 | URL 解析失败时，重试日志泄漏密码 | 已解决 | utils/httpclient/client.go:225,231；TestRestyRetryLogRedactsUnparsableURL |
| bug-hunt-r2/utils.md | utils-r2-10 | P3 | `Debug=true` 在默认配置下没有任何输出，README 仍称写到 stderr | 已解决 | utils/httpclient/README.md:69 已订正 |

## 新发现

| 序号 | 建议级别 | 问题 | 证据 |
|---|---|---|---|
| 1 | P2 | DeepSeek 以 insufficient_system_resource 或 aborted 中断时，半截结果当作成功 | llm/providers/openai_stream.go:178,268-286、builder/tool_events.go:721-727；前者实测，aborted 走同一分支（读码） |
| 2 | P3 | Gemini 跨主机重定向泄漏密钥与自定义头 | llm/providers/gemini.go:44-53；实测 |
| 3 | P1 | contrib 的 api_caller、web_scraper 跨调用共用 cookie，与 tools-sub-17 同因 | goagent-contrib/tools/practical/api_caller.go:34、web_scraper.go:30；实测 |
| 4 | P2 | contrib 的 api_caller 响应缓存键不含认证与请求头，可返回别人的响应 | goagent-contrib/tools/practical/api_caller.go:442-449；实测 |
