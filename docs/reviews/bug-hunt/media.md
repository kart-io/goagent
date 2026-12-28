# media Bug 审核

- 范围：`media/` 全部 4 个非测试文件（463 行，均在 `media/image`）；`constants`、`codec/json`、`llm`、`a2a` 只读，用于核对约定
- 复现草稿：`/private/tmp/claude-501/s/187260844782/scratchpad/media/`（`media_test.go`、注入表 `o.json`），可能被清理，关键代码摘录在下文
- 复现命令：`go test -count=1 -overlay=<草稿目录>/o.json -run '^Test(Bug|Ctl)' -v ./media/image/`，只用本地 `httptest`
- 包内现有测试：`go test -count=1 -race ./media/...` 通过
- 审核时 HEAD 为 `374d2cf3`，`media/` 与基线 `093f5ff1` 无差异

## 结论

> 主会话复核（12-28-2026 22:41:49）：01–05 均已重跑复现并对照源码，成立；定级不变。01 补充联网证据：OpenAI [接口参考](https://developers.openai.com/api/reference/resources/images/methods/generate)写明 `response_format` 不支持 GPT 图像模型；社区有同一参数在 `/v1/images/edits` 返回 400 `Unknown parameter` 的[实例](https://community.openai.com/t/gpt-image-1-input-fidelity/1317640)。没有用真实密钥调用 `/v1/images/generations`。原存疑 1 已查实，改为 media-06（P1）。

P0×0、P1×2、P2×0、P3×4，存疑 2。

1. media-01：`openai` 提供方默认模型是 `gpt-image-1`，却固定发送该系列不支持的 `response_format`。真实服务端是否因此报错未在线验证；若报错，默认配置下的每次调用都失败。
2. media-02：Google 的 API 密钥放在自定义请求头里，上游返回跨主机重定向时，密钥会被发给另一主机。
3. media-06：Google 提供方的默认模型已于 2025-11-10 关停，不指定模型时无法生图。

任务中的几类重点风险在本目录没有对应代码：没有按地址下载图片、文件读写、解压、尺寸计算、异步任务轮询和自动重试。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `media/image/provider.go` | 123 | 是 | media-04、media-05；media-03 涉及 `DecodeBase64Image` |
| `media/image/minimax.go` | 110 | 是 | media-03、media-04 |
| `media/image/google.go` | 117 | 是 | media-02、media-03、media-04、media-06 |
| `media/image/openai.go` | 113 | 是 | media-01、media-03、media-04 |

测试文件 `image_test.go`（70 行）也已读完，用于了解约定，不计入上表。

## 发现

### media-01 OpenAI 默认模型 `gpt-image-1` 固定带上它不支持的 `response_format`

- 严重度：P1（默认配置即触发）
- 证据级别：已复现请求内容；服务端拒绝由本地 httptest 模拟，未在线验证
- 位置：`media/image/openai.go:63`；默认模型在 `constants/llm.go:76`
- 触发条件：`image.Generate(ctx, "openai", Config{APIKey: …}, …)`，不填模型或填任意 GPT 图像模型
- 调用路径：`provider.go:88` `Generate` → `provider.go:98-99` 填入 `gpt-image-1` → `openai.go:58-64` 无条件设置 `ResponseFormat: "b64_json"` → `openai.go:77` 发出。中间没有按模型去掉该字段的分支，`Config`/`Request` 也没有关闭它的选项。
- 预期：默认模型的请求只含该模型支持的参数。
- 依据：本机模块缓存中的官方 SDK `github.com/openai/openai-go/v3@v3.82.0/image.go:1315-1319`：

```
// Legacy response format parameter for retired image models. Unsupported for GPT
// image models, which always return base64-encoded images.
```

- 复现：本地服务按上述说明，对“`gpt-image*` 且带 `response_format`”返回 400。

```
请求体 {"model":"gpt-image-1","prompt":"画一只猫","n":1,"size":"1024x1024","response_format":"b64_json"}
默认模型调用失败: 生图接口返回 HTTP 400: {"error":{"message":"Unknown parameter: 'response_format'."}}   FAIL
```

- 现有测试没有发现：`image_test.go:35-43` 的假服务端不检查请求体。
- 未验证：官方接口对该字段是报错还是忽略。最短验证：用真实密钥对 `gpt-image-1` 发一次带该字段的请求（会产生费用）。若只是忽略，本条不成立。
- 修复方向：模型为 GPT 图像系列时不发送该字段；其他兼容端点继续发送。补一条检查请求体的测试。

### media-02 Google 密钥随跨主机重定向发给另一主机

- 严重度：P3（需要已配置的上游或中间代理返回跨主机重定向）
- 证据级别：已复现
- 位置：`media/image/google.go:78`、`google.go:81`；默认客户端 `provider.go:21` 没有 `CheckRedirect`
- 触发条件：使用默认客户端，或传入的 `HTTPClient` 没有重定向策略；上游返回 301/302/303/307/308，`Location` 指向另一主机
- 实际与预期：`net/http` 跨主机重定向时只去掉 `Authorization`、`Cookie` 等固定的几个头，不认识 `x-goog-api-key`，所以原样转发。预期密钥只发给配置的 `APIBase`，与另外两个提供方一致。仓库内 `a2a/remote/client.go:154-161` 已因同类问题只跟随同源重定向。
- 复现：上游为 `127.0.0.1`，重定向到 `localhost`。

```
302 google: 另一主机收到 x-goog-api-key="SECRET" Authorization=""                                   FAIL
307 google: 另一主机收到 x-goog-api-key="SECRET" body={"instances":[{"prompt":"内部提示词"}],…}       FAIL
302 openai: 另一主机收到 x-goog-api-key="" Authorization=""                                          （对照，未泄漏密钥）
```

- 附带现象：307/308 会把含提示词的请求体重发给另一主机，三个提供方都如此；这是 `net/http` 的标准行为，不单独定级。
- 修复方向：复制一份客户端，只跟随同源重定向，并保留宿主自己的 `CheckRedirect`。

### media-03 空图片被当作成功返回

- 严重度：P3（需要上游在成功响应里给出空图片，未见真实样例）
- 证据级别：已复现
- 位置：`media/image/minimax.go:102-107`；三个提供方共有的情形在 `provider.go:117-123`
- 触发条件：
  1. MiniMax：`image_base64` 含空字符串；
  2. 三个提供方：图片字段为 `data:image/png;base64,`，逗号后没有内容。
- 实际与预期：返回 `[][]byte{{}}` 与 `nil` 错误，调用方会保存或发送 0 字节文件。OpenAI 与 Google 对空字符串明确报错（`openai.go:103-105`、`google.go:107-109`），MiniMax 漏了这项检查；带前缀的空内容则三者都漏。
- 复现输出：

```
minimax enc=""                       图片数=1 err=<nil>                              FAIL
openai  enc=""                       图片数=0 err=生图接口未返回 base64 图片数据
google  enc=""                       图片数=0 err=上游 Google 生图未返回 base64 图片数据
minimax/openai/google enc="data:image/png;base64,"  图片数=1 err=<nil>               FAIL
```

- 修复方向：在 `DecodeBase64Image` 中对解码后长度为 0 的结果报错，一处覆盖三个提供方。

### media-04 响应超过 40 MiB 时报成 JSON 损坏

- 严重度：P3（只影响错误信息，不会返回错误的图片）
- 证据级别：已复现
- 位置：`media/image/openai.go:83`、`minimax.go:83`、`google.go:87`；上限在 `provider.go:16`
- 触发条件：成功响应超过 40 MiB，约合 30 MiB 原始图片，例如一次请求多张大图
- 实际与预期：`io.LimitReader` 截断后不报错，随后 JSON 解析失败，报 `unexpected end of JSON input`。上限本身是 godoc 写明的取舍，但预期错误应说明超过上限。现在的信息像是上游故障，调用方若据此重试，同样的请求会再次计费并再次失败。
- 复现：4 张 8 MiB 图片，编码后约 42.7 MiB。

```
图片数=0 err=解析生图响应失败: unexpected end of JSON input   FAIL
```

- 修复方向：读取 `MaxResponseBytes+1` 字节，超过时返回明确的超限错误；`revision/archive.go:217` 已有同样写法。

### media-05 `TruncateError` 可能切断多字节字符

- 严重度：P3
- 证据级别：已复现
- 位置：`media/image/provider.go:110-111`
- 触发条件：非 200 响应体超过 512 字节，且第 512 字节落在中文等多字节字符中间
- 实际与预期：按字节切片，错误文本末尾是不完整的字符。默认 `json.Marshal` 把它替换成乱码字符；`json.Strict` 直接返回错误。预期截断后仍是合法 UTF-8。
- 复现：`TruncateError([]byte(strings.Repeat("额度不足", 100)))`

```
尾部 "\x9d度\xe4\xb8...(truncated)"      FAIL
Strict 编码 err=jsontext: invalid UTF-8
```

- 修复方向：把截断点回退到字符边界（`utf8.RuneStart`）。

### media-06 Google 默认模型已关停

- 严重度：P1
- 证据级别：已确认（对照官方文档，没有用真实密钥调用）
- 位置：`constants/llm.go:81`（`ImagenDefaultModel = "imagen-3.0-generate-002"`），由 `media/image/google.go` 用作默认模型
- 触发条件：使用 `google` 提供方且不指定模型
- 实际与预期：Google 的[更新日志](https://ai.google.dev/gemini-api/docs/changelog)与[弃用表](https://ai.google.dev/gemini-api/docs/deprecations)都写明该模型于 2025-11-10 关停，默认配置下的调用应当失败。预期默认模型可用。
- 修复方向：更换默认模型。Imagen 4 系列在同一张表中的关停日期是 2026-08-17，也已过期；表中建议的替代是 Gemini 图像模型，它与现有 `:predict` 请求格式是否兼容需要另行核对，不能只改常量。

## 存疑

以下两项都取决于外部服务，尚未核实。

1. **`openai.go:32-33` 声明支持的火山方舟与硅基流动可能不可用**。请求路径固定为 `base+"/v1/images/generations"`，且只读取 `data[].b64_json`。凭记忆，方舟的路径在 `/api/v3` 下，硅基流动返回的是图片地址；仓库与模块缓存中没有找到可核对的资料。最短验证：对照两家当前的接口文档。
2. **默认 60 秒超时是否够用**（`constants/defaults.go:13`）。高质量或多张生成若超过 60 秒，请求会失败，而上游可能已计费。该默认值有文档，也可用 `HTTPClient` 覆盖；缺的是真实耗时数据。

## 已排除

- **响应中途断开被当作成功**：实测 `Content-Length` 大于实际内容时返回 `unexpected EOF`。
- **取消不生效**：响应头已到、正文未到时取消，101 毫秒返回 `context deadline exceeded`。
- **响应体未关闭**：三个提供方在 `Do` 成功后都立即 `defer Close`。
- **重复计费请求**：包内没有重试代码，一次 `Generate` 只调用一次 `Do`。
- **压缩炸弹**：上限加在 `resp.Body` 上，`net/http` 自动解压后的数据同样受限。
- **按地址下载导致的 SSRF**：只解码内嵌的 base64，不访问响应中的地址；`APIBase` 由宿主配置。
- **字节切片共享**：每张图片都由 `DecodeString` 单独分配。
- **注册表竞态**：`Register` 与 `Get` 都加锁；`init` 中直接写别名发生在包初始化阶段，此时没有并发。
- **替换 `openai`/`google` 后别名仍指向内置实现**：别名是独立条目，文档没有承诺联动；宿主可以用别名作为 `Name()` 再注册一次。
- **MIME 声明与内容不一致**：接口只返回原始字节，不返回也不承诺类型。
- **返回张数少于 `Count`**：接口没有承诺张数，调用方可以从切片长度得知。
- **`AspectRatio`/`Size` 在部分提供方被忽略**：`provider.go:42-43` 的字段注释写明了各自适用的提供方。
- **`APIBase` 带 `/v1` 时路径重复**：`constants/llm.go:73` 写明生图地址不含版本路径。

## 移交

无。
