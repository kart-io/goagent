# media Bug 审核（第二轮）

## 结论

- 盲审：P0×0、P1×1、P2×2、P3×4，共 7 条；存疑 2 条。
- 对比后的数量见文末“与第一轮对比”。
- 最重要的：
  1. OpenAI 默认模型 `gpt-image-1` 固定携带它不支持的 `response_format`，默认配置不可用（media-r2-01）。
  2. 三个提供方的失败全部没有分类，429/503 被判为不可重试的内部故障（media-r2-02）。
  3. MiniMax 返回空串图片时，0 字节图片被当作成功结果（media-r2-03）。
- 本目录只有文生图提供方，没有 MIME 识别、图片解码、缩放重编码、远程图片下载或内容寻址代码，这几项关注点无审核对象。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `media/image/provider.go` | 123 | 是 | 03、04、05、06 |
| `media/image/openai.go` | 113 | 是 | 01、02、03、04 |
| `media/image/minimax.go` | 110 | 是 | 02、03、04 |
| `media/image/google.go` | 117 | 是 | 02、03、04、07 |
| `media/image/image_test.go` | 70 | 是（测试） | 只覆盖成功路径与 ASCII 截断 |

## 发现

复现文件：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/media/media_r2_test.go`。全部复现一次运行：

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go test -count=1 -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/media/overlay.json -run '^TestR2' -v ./media/image/
```

`TestR2CancelKind` 是对照测试，应通过；其余 7 个测试应失败。各条只列自己的 `-run` 名称。

### media-r2-01 OpenAI 默认模型携带不支持的 `response_format`

- 严重度：P1。证据级别：已确认（请求体已实测；上游拒绝没有联网验证）。
- 位置：`media/image/openai.go:63`，默认模型 `constants/llm.go:76`。
- 触发条件：`Generate(ctx, "openai", Config{APIKey: …}, Request{Prompt: …})`，或显式使用任一 `gpt-image-*` 模型。
- 路径：`provider.go:88` `Generate` → `:98-99` 填入默认模型 `gpt-image-1` → `openai.go:58-64` 无条件设置 `ResponseFormat: "b64_json"` → `:70-77` 发出。中间没有按模型区分，`Config`、`Request` 也没有关闭它的字段。
- 契约依据：本机模块缓存中的官方 SDK `openai-go/v3@v3.82.0/image.go:1315-1319` 写明该参数 “Unsupported for GPT image models, which always return base64-encoded images”。
- 实际与预期：预期默认配置可用；实际发出不受支持的参数，OpenAI 会以 400 拒绝。
- 复现：`-run '^TestR2OpenAIDefaultModelResponseFormat$'`。测试服务端按上述说明拒绝该参数，400 响应是模拟的，请求体是真实的：
  ```
  请求体: map[model:gpt-image-1 n:1 prompt:一只猫 response_format:b64_json size:1024x1024]
  默认配置应成功: 生图接口返回 HTTP 400: {"error":{"message":"Unknown parameter: 'response_format'."}}
  ```
- 证伪尝试：现有测试的 OpenAI 服务端不检查请求体，因此没有发现；`omitempty` 不起作用，因为值固定非空。
- 修复方向：GPT 图片模型不发送 `response_format`，其他兼容模型保留。

### media-r2-02 上游失败没有错误分类

- 严重度：P2。证据级别：已复现。
- 位置：`openai.go:79,88,95`、`minimax.go:79,88,95`、`google.go:83,92,99`。
- 触发条件：上游返回任何非 200 状态，或响应体内报错。
- 路径：`provider.go:88` → `p.Generate` → 上述 `fmt.Errorf` 直接返回，没有 Kind，也没有可供 `errors.As` 取出的状态码。
- 实际与预期：`docs/guides/ERROR_HANDLING_MIGRATION_CN.md:28` 要求调用方用内核分类函数而不是匹配文案；`errors/README_CN.md` 称分类面向全仓。同层 `llm/provider_error.go` 把 429 映射为 `rate_limited`、5xx 映射为 `unavailable`，两者可重试。这里一律为 `internal`、故障、不可重试：限流和暂时不可用不会重试，参数错误会被当成系统故障上报。
- 复现：`-run '^TestR2ErrorKinds$'`，三个提供方各 4 种状态全部不符，节选：
  ```
  openai HTTP 429: KindOf=internal IsFault=true IsRetryable=false，预期 rate_limited
  openai HTTP 503: KindOf=internal IsFault=true IsRetryable=false，预期 unavailable
  ```
- 证伪尝试：取消能正确识别（`TestR2CancelKind` 通过），所以问题只在 HTTP 与业务错误。
- 修复方向：按状态码赋 Kind，保留原因与状态码；MiniMax 业务码另行映射。

### media-r2-03 0 字节图片被当作成功结果

- 严重度：P2。证据级别：已复现。
- 位置：`minimax.go:102-107`（缺空值检查）；`provider.go:117-123`（空 data URI 解码为空且无错误）。
- 触发条件：MiniMax 的 `image_base64` 含空串；或任一提供方返回只有前缀的 `data:image/png;base64,`。
- 路径：`minimax.go:97` 只检查数组长度 → `:103` `DecodeBase64Image("")` 返回空切片和 nil → `:107` 加入结果。OpenAI（`openai.go:103`）和 Google（`google.go:107`）拒绝空串，但拦不住空 data URI。
- 实际与预期：预期与另外两家一致，返回“未返回图片数据”；实际 `err=nil`，调用方会保存或转发空图片。
- 复现：`-run '^TestR2EmptyImageIsSuccess$'`，服务端对请求的 2 张图返回 `["aGk=",""]`：
  ```
  minimax空串: 第 1 张图为 0 字节，err=nil
  openai空dataURI: 第 0 张图为 0 字节，err=nil
  google空dataURI: 第 0 张图为 0 字节，err=nil
  ```
- 修复方向：在 `DecodeBase64Image` 中对解码后长度为 0 的结果返回错误。

### media-r2-04 响应超过上限被报成 JSON 解析失败

- 严重度：P3。证据级别：已复现。
- 位置：`openai.go:83`、`minimax.go:83`、`google.go:87`。
- 触发条件：响应体超过 `MaxResponseBytes`（40 MiB），例如一次生成多张大图。
- 实际与预期：`io.LimitReader` 静默截断，随后报“解析失败”，看不出是本地上限所致。上限本身是设计，问题在于截断没有被识别。
- 复现：`-run '^TestR2OversizeReportedAsParseError$'` → `err=解析生图响应失败: unexpected end of JSON input`
- 修复方向：多读 1 字节判断是否超限，返回明确的超限错误。

### media-r2-05 `TruncateError` 截断多字节字符

- 严重度：P3。证据级别：已复现。
- 位置：`provider.go:110-112`。
- 触发条件：错误正文超过 512 字节，且第 512 字节落在多字节字符中间。中文错误正文容易触发。
- 实际与预期：错误文本变成非法 UTF-8，写入日志或 JSON 时出现乱码或被替换。
- 复现：`-run '^TestR2TruncateErrorUTF8$'` → `截断后不是合法 UTF-8，尾部 "\x99错\xe9\x94...(truncated)"`
- 修复方向：回退到字符边界再截断。

### media-r2-06 替换提供方后别名仍指向内置实现

- 严重度：P3。证据级别：已复现。
- 位置：`provider.go:63-66`、`:70-77`。
- 触发条件：宿主用 `Register` 替换 `google` 或 `openai`，再按 `gemini`、`imagen` 或 `openai_compat` 调用。
- 实际与预期：注释把后三个名称称为别名，`CHANGELOG.md:279` 一节写明可用 `image.Register` 替换提供方。实际别名是独立的登记项，仍走内置实现；宿主替换实现时加的代理、审计或测试桩会被绕过。宿主可另行登记同名提供方规避，因此定为 P3。
- 复现：`-run '^TestR2ReplaceLeavesAlias$'` → `"gemini" 仍指向 image.GoogleProvider`、`"imagen" 仍指向 image.GoogleProvider`
- 修复方向：别名只映射到规范名称，查找时再解析。

### media-r2-07 Google 密钥随跨主机重定向发出

- 严重度：P3。证据级别：已复现。
- 位置：`google.go:78,81`，默认客户端 `provider.go:21`。
- 触发条件：`APIBase` 返回指向另一主机的重定向（307/308 时提示词正文也会一并重发）。
- 实际与预期：`net/http` 跨主机重定向时会去掉 `Authorization`，但不会去掉自定义的 `x-goog-api-key`。OpenAI 与 MiniMax 不泄露，Google 会把密钥发给重定向目标。需要已配置的端点主动重定向，该端点本来就持有密钥，因此定为 P3。
- 复现：`-run '^TestR2RedirectKey$'`，`openai`、`minimax` 子测试通过，`google` 失败：`跨主机重定向后另一主机收到密钥 "sk-secret"`
- 修复方向：默认客户端拒绝跨主机重定向，或在重定向时删除该头。

## 存疑

1. **火山方舟端点不可达**：`openai.go:33` 的 godoc 称可用于 Volcengine Ark，但 `:70` 固定拼接 `/v1/images/generations`。据审核者所知 Ark 的路径是 `/api/v3/images/generations`，任何 `APIBase` 都拼不出来。缺：Ark 的接口文档，仓库与模块缓存中都没有。最短验证：查官方文档的路径，或用真实密钥请求一次。
2. **Imagen 默认模型可能已下线**：`constants/llm.go:81` 为 `imagen-3.0-generate-002`。缺：Google 当前的模型列表。最短验证：调用一次 `GET /v1beta/models`。

## 已排除

- 响应体释放：三处都在 `Do` 成功后立即 `defer Close`。
- 取消：请求使用 `NewRequestWithContext`；读取响应体期间取消，`KindOf` 为 `canceled`（`TestR2CancelKind` 通过）。
- 注册表竞态：运行期读写都持锁；`init` 中不加锁的写入发生在并发开始之前。上述测试以 `-race` 运行，没有竞态报告。
- 默认超时 60 秒：`constants/defaults.go:11-13` 写明，可用 `HTTPClient` 覆盖。
- `APIBase` 带 `/v1` 时路径重复：`constants/llm.go:73` 写明基址不含版本路径。
- MiniMax、Google 忽略 `Size`，OpenAI 忽略 `AspectRatio`：`provider.go:42-43` 的字段注释标明了适用的提供方。
- `Register` 接受只含空白的名称并登记为空串：没有正常调用路径受影响。
- 非标准 base64（URL 安全字母表、无填充）：返回解码错误，不会静默出错；没有证据表明这几家上游会返回这种格式。

## 移交

无。`media-r2-01` 涉及的默认模型在 `constants/llm.go`，但应在 `media/image/openai.go` 修复。

## 与第一轮对比

盲审部分在查看第一轮报告之前写完，发现条目未作改动，更正只写在本节。阶段一没有查询 claude-mem，也没有看到钩子注入的历史标题；读取的本轮 README 进度表不含 `media` 的发现内容。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| media-01（P1） | media-r2-01（P1） | 两轮一致，取 P1 | `openai.go:63` 固定携带该字段；SDK 注释写明不支持。上游拒绝仍未用真实密钥验证 |
| media-02（P3） | media-r2-07（P3） | 两轮一致，取 P3 | 307 跳转后另一主机收到 `x-goog-api-key`；另两家不泄露密钥 |
| media-03（P3） | media-r2-03（P2） | 两轮一致，取 P3 | 复现相同。没有证据表明真实上游会在成功响应里给出空图片，本轮的 P2 偏高 |
| media-04（P3） | media-r2-04（P3） | 两轮一致，取 P3 | 复现相同，错误为 `unexpected end of JSON input` |
| media-05（P3） | media-r2-05（P3） | 两轮一致，取 P3 | 复现相同 |
| media-06（P1） | 存疑 2 | 第一轮独有·未定 | `constants/llm.go:81` 与 `google.go:48-51` 确认默认使用 `imagen-3.0-generate-002`。关停日期只见于第一轮引用的官方页面，本轮按规程不联网，无法独立核实；本地也没有反证（`genai@v1.79.1` 的生图示例用的是 `imagen-4.0-generate-001`）。最短验证：打开第一轮引用的弃用表。属实则成立，定 P1 |
| —（第一轮未提） | media-r2-02（P2） | 第二轮新增 | 在合并报告、合并审计（含 §10）和项目纪要中按 media、生图、错误分类查重，没有相同记录 |
| 已排除项“替换后别名仍指向内置实现” | media-r2-06（P3） | 本轮撤回，改列已排除 | 行为属实，但 `Register` 的 godoc 只承诺替换“该名称”的提供方，没有承诺别名联动。同意第一轮的排除理由，不计入成立数量 |

第一轮存疑项：

| 第一轮存疑 | 结论 | 依据 |
|---|---|---|
| 1. 火山方舟、硅基流动可能不可用 | 仍存疑 | 代码只拼 `/v1/images/generations`、只读 `b64_json`，这一点已确认；两家接口的实际路径和返回格式，在仓库和已检查的模块缓存中都没有资料。最短验证：对照官方接口文档 |
| 2. 默认 60 秒超时是否够用 | 不成立 | `constants/defaults.go:11-13` 写明默认值及适用条件，`Config.HTTPClient` 可覆盖，属于文档写明的取舍；是否调大是产品选择 |

对比后数量：成立 6 条（P1×1、P2×1、P3×4），即 media-r2-01、02、03、04、05、07；未定 1 条（media-06，属实则 P1×2）。两轮一致 5，第一轮独有成立 0、否定 0、未定 1，第二轮新增 1，本轮撤回 1。

## 主会话复核

- 重跑 `^TestR2` 全部用例，结果与报告一致；源码已对读。
- **media-06 由未定改为成立（P1）**：联网查官方[弃用表](https://ai.google.dev/gemini-api/docs/deprecations)，`imagen-3.0-generate-002` 的关停日期为 2025-11-10，`imagen-4.0-generate-001` 为 2026-08-17，均已过；Imagen 页面写明该系列已关停。没有用真实密钥调用。修复不能只换常量：替代模型走 `generateContent`，与现有 `:predict` 请求格式不同。
- 媒体错误分类（media-r2-02）取 P2，采纳。

### media-r2-08 文档声明支持的火山方舟无法调用（P2，已确认）

- 来源：第一轮存疑 1 的方舟部分，本次查实后转为成立，按统一口径计入“新增”。
- 位置：`media/image/openai.go:32-33`（声明）、`:70`（路径固定为 `/v1/images/generations`）。
- 依据：[方舟官方文档](https://www.volcengine.com/docs/82379/1541523)页面原文为 `POST https://ark.cn-beijing.volces.com/api/v3/images/generations`。
- 实际与预期：`APIBase` 不论填什么，末尾都会多出 `/v1`，拼不出该地址。预期 godoc 点名支持的端点可用。
- 证据限制：没有用真实密钥调用。不带密钥请求时，正确与错误的路径都返回 401，不能用来区分。
- 修复方向：允许 `APIBase` 自带版本路径或单独配置请求路径；否则从 godoc 中去掉方舟。
- 硅基流动仍存疑：官方接口页返回 404，没有查到响应格式。

统一口径：成立 8 条（P1×2、P2×2、P3×4），两轮一致 5，第一轮独有成立 1，否定 0，新增 2。
