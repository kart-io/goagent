# examples Bug 审核（第二轮）

基线 `093f5ff1`（审核时 HEAD `5ef61d45`，`examples/`、`multiagent/`、`llm/`、`workflow/` 与基线无差异）。环境：Go 1.27.5，darwin/arm64。

## 结论

盲审：P0 0 条、P1 0 条、P2 2 条、P3 3 条、存疑 0 条，5 条均已复现。

1. `examples-r2-01`（P2）：`gemini-verify` 声明验证用量，实际不检查；上游不返回任何用量时仍报 `5/5 通过`、退出码 0。
2. `examples-r2-02`（P2）：Anthropic 示例的自定义端点只用于示例 1–2，示例 3–6 把网关密钥与提示词发往 `api.anthropic.com`。

对比第一轮（4 条，无存疑）：两轮一致 2 条，第一轮独有·成立 2 条，第一轮独有·不成立 0 条，未定 0 条；第二轮新增 3 条（`examples-r2-01`、`-03`、`-04`）。两轮合并 7 条：P2 3 条、P3 4 条。盲审漏掉了 `examples-01`（P2），并把它误列入“已排除”，见对比表。

盲审说明：阶段一没有看第一轮结果、纪要、提交记录与 claude-mem。会话恢复时钩子自动注入了 claude-mem 的历史标题（都是其他包第二轮审核的进度标题，没有 examples 的内容），已忽略。没有请求真实模型接口，网络用例全部使用本地假服务。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---:|---|---|
| `README.md` | 49 | 是 | 链接有效，命令可运行 |
| `error_handling/README.md`、`main.go` | 21、43 | 是 | 运行结果与说明一致 |
| `execution-governed/main.go` | 96 | 是 | 离线运行通过，重建后无新增请求与效果 |
| `execution-scope/main.go` | 60 | 是 | 离线运行通过 |
| `human-in-the-loop/README.md`、`main.go` | 30、136 | 是 | 启动、查询、错误审核人、错误决定、通过、拒绝、旧键重放、重复启动均与说明一致 |
| `human-in-the-loop-interrupt/README.md`、`main.go` | 16、93 | 是 | 无效输入保持等待、有效输入完成、旧键重放被拒，与说明一致 |
| `llm/anthropic/main.go` | 238 | 是 | `examples-r2-02`、`examples-r2-03` |
| `llm/gemini-verify/README.md`、`main.go`、`native.go` | 68、228、193 | 是 | `examples-r2-01`；两套件对假服务的请求数为 5 与 10（每次重复） |
| `llm/json-response/main.go`、`main_test.go` | 120、25 | 是 | 未发现问题 |
| `llm/kimi/main.go` | 50 | 是 | 未发现问题（只验证了无密钥时退出码 1） |
| `llm/minimax-verify/main.go`、`main_test.go` | 167、120 | 是 | 未发现问题 |
| `logging/slogx/README.md`、`main.go`、`main_test.go`、`go.mod` | 23、94、53、76 | 是 | 见“已排除” |
| `logging/slogx/go.sum` | 214 | 否（机器生成） | 用 `-mod=readonly` 构建、测试与 `go mod tidy -diff` 代替 |
| `multi-agent-patterns/README.md`、`main.go`、`main_test.go` | 20、609、45 | 是 | `examples-r2-04`、`examples-r2-05` |
| `task-workspace/main.go`、`main_test.go` | 143、15 | 是 | 未发现问题 |
| `workflow/main.go` | 135 | 是 | 默认与 `-stream` 均运行通过 |

`go build`、`go vet`、`go test -race ./examples/...` 与 slogx 模块的同类检查全部通过。

## 发现

复现文件与 overlay 在 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/examples/`（`overlay.json`、`gem_test.go`、`anth_test.go`、`ma_test.go`）。以下命令在仓库根目录执行，`R2=/private/tmp/claude-501/s/907756126884/scratchpad/r2/examples`。

### examples-r2-01 gemini-verify 不检查用量，缺失时仍报通过

- 严重度：P2；证据：已复现
- 位置：`examples/llm/gemini-verify/main.go:225`（评分只比较 `42`）、`:170`、`:191`（用量为空时直接忽略）
- 触发条件：上游或 Provider 不返回用量，例如网关剥离 `usageMetadata`，或 Provider 回归后丢失用量。
- 预期：`examples/llm/gemini-verify/README.md:23` 声明 `CompleteStream` 验证“输出内容与用量”，`:25` 声明 `StreamWithContext` 验证“文本、完成事件与供应商用量”，`:27` 声明任一失败以非零状态退出。
- 实际：两项都通过，结果文件里 `usage_reported_cases` 为 0，退出码仍为 0。验证程序不能发现它声明要验证的回归。
- 复现：

```bash
GOWORK=off go test -count=1 -race -v -overlay=$R2/overlay.json -run '^TestR2Gemini' ./examples/llm/gemini-verify/
```

```text
--- PASS: TestR2GeminiBaseline
CompleteStream [1]: true
StreamWithContext [1]: true
5/5 通过
    r2_test.go:79: 无任何用量却全部通过：{ ... "passed": 5, ... "usage_reported_cases": 0 }
--- FAIL: TestR2GeminiMissingUsageMustFail
```

- 修复方向：这两个方法在 `r.Usage == nil` 或总量为 0 时判失败。

### examples-r2-02 Anthropic 示例的自定义端点只对前两个示例生效

- 严重度：P2；证据：已复现
- 位置：`examples/llm/anthropic/main.go:47`、`:83` 传入 `ANTHROPIC_API_BASE_URL`；`:115`、`:140`、`:186`、`:216` 没有传
- 触发条件：按 `:47` 的注释“for custom endpoints”设置 `ANTHROPIC_API_BASE_URL` 与网关密钥后运行。这个变量名仓库其他地方都不用，Provider 只回退读取 `ANTHROPIC_BASE_URL`。
- 预期：配置的端点对整个程序生效。
- 实际：示例 1–2 走网关，示例 3–6 发往 `https://api.anthropic.com`；其中示例 3–5 携带网关密钥与提示词，等于把网关凭据交给另一个服务方。改用 `ANTHROPIC_BASE_URL` 时六个示例都走网关，可以规避。
- 复现（代理只记录 CONNECT 目标并返回 502，没有外网流量）：

```bash
GOWORK=off go test -count=1 -race -v -overlay=$R2/overlay.json -run '^TestR2CustomEndpointMustApplyToAllExamples$' ./examples/llm/anthropic/
```

```text
配置了自定义端点，仍有 4 个请求发往 [CONNECT api.anthropic.com:443 ×4]
--- FAIL: TestR2CustomEndpointMustApplyToAllExamples
```

- 修复方向：删去示例 1–2 的 `WithBaseURL`，统一由 Provider 读取 `ANTHROPIC_BASE_URL`。

### examples-r2-03 Anthropic 示例全部请求失败仍以 0 退出

- 严重度：P3；证据：已复现
- 位置：`examples/llm/anthropic/main.go:64`、`:103`、`:123`、`:130`、`:157`、`:178`、`:199`，均为 `log.Printf` 后返回或继续；`main`（`:15`）不汇总错误
- 触发条件：密钥无效、限流或端点不可用。
- 预期：示例 1–5 是正常路径，失败时退出码非零，与 `llm/kimi`（`log.Fatalf`）一致；只有示例 6 的失败是预期的。
- 实际：本地服务对 8 个请求全部返回 401，退出码为 0，脚本或 CI 会当作成功。
- 复现：

```bash
GOWORK=off go test -count=1 -race -v -overlay=$R2/overlay.json -run '^TestR2AllRequestsFailedMustExitNonZero$' ./examples/llm/anthropic/
```

```text
exit=0 网关请求=8
全部请求失败，退出码仍为 0
--- FAIL: TestR2AllRequestsFailedMustExitNonZero
```

- 修复方向：各示例返回错误，`main` 汇总后以非零状态退出。

### examples-r2-04 S5 审核输入不按文档严格解码，缺少 approved 时直接终结为人工拒绝

- 严重度：P3；证据：已复现
- 位置：`examples/multi-agent-patterns/main.go:377`
- 触发条件：恢复输入为 `{}`、`null`，或字段拼错，如 `{"approver":"finance:li","aproved":true}`。演示自带的输入是固定的正确值，照搬这段代码的宿主才会遇到。
- 预期：`docs/guides/MULTI_AGENT_PATTERNS_CN.md` “登记后审核（S5）”第 3 条要求“validate 严格解码、拒绝未知字段”；示例自己的错误文本也写明“审核输入需要 approved”。拒绝后中断应保持等待，可以改正重交。
- 实际：输入被接受并固定，审核人的批准变成“人工拒绝”，运行终结，不能改正。方向是拒绝，不会误退款。
- 复现：

```bash
GOWORK=off go test -count=1 -race -v -overlay=$R2/overlay.json -run '^TestR2ReviewInput' ./examples/multi-agent-patterns/
```

```text
输入={} err=<nil> out=[refund] 人工拒绝：
输入=null err=<nil> out=[refund] 人工拒绝：
输入={"approver":"finance:li","aproved":true} err=<nil> out=[refund] 人工拒绝：
--- FAIL: TestR2ReviewInputWithoutApprovedMustBeRejected
```

- 修复方向：`approved` 解码为 `*bool` 并要求非空，用 `DisallowUnknownFields` 解码。

### examples-r2-05 S5 退款提议缺金额、零或负金额时跳过人工审核并退款

- 严重度：P3；证据：已复现
- 位置：`examples/multi-agent-patterns/main.go:353`（解码后不校验）、`:366`（唯一规则 `AmountCents > 50000`）、`:403`
- 触发条件：模型输出 `{"order_id":"A1"}`、`{}`、金额为 0 或为负。演示脚本固定输出 80000，自带运行不触发；换成真实模型即可到达。
- 预期：同一指南第 1–2 条把模型输出定位为“提议”，争议判定由业务规则决定；“不以零值放行”是该流程反复强调的原则。没有有效金额时应报错或转人工。
- 实际：缺失的金额按零值判为“无争议”，不经审核就写入退款回执，连订单号为空也会退款。
- 复现：

```bash
GOWORK=off go test -count=1 -race -v -overlay=$R2/overlay.json -run '^TestR2RefundInvalidAmount' ./examples/multi-agent-patterns/
```

```text
提议={"order_id":"A1"} err=<nil> receipts=map[refund-A1:receipt-refund-A1] out=[refund] 已退款 ...，审核人 rule:auto
提议={"order_id":"A1","amount_cents":-80000} err=<nil> receipts=map[refund-A1:...] ...
提议={} err=<nil> receipts=map[refund-:receipt-refund-] ...
--- FAIL: TestR2RefundInvalidAmountMustNotAutoExecute
```

- 修复方向：登记前校验 `order_id` 非空、`amount_cents > 0`，不满足时把结果写回状态或转人工。

## 存疑

无。

## 已排除

- S7 委派失败却打印“S7 完成”：`TestR2DelegationReachesMembers` 证实两个成员都执行，且结果回到 Supervisor。现有测试只查标记，属测试强度问题。
- S5 同一订单第二笔退款被合并：README 已写明是演示取舍。
- slogx README 的事件表没有列出 `model_attempt_start`（DEBUG）：表格没有声明完整，无功能影响。
- slogx 的 `go.mod`、`go.sum` 不够整洁（`go mod tidy -diff` 有输出）：`-mod=readonly` 构建与测试通过，无功能影响。
- `json-response` 在解析失败时以 0 退出：程序目的就是对比有无 JSON 模式的输出。
- `human-in-the-loop` 等待期间换文本重复启动，返回原检查点：符合持久运行语义，README 已说明重复启动只返回保存的结果。
- `gemini-verify` 全部结束后才写结果文件，中途终止会丢失结果：README 只承诺单项失败写入 JSON，单项失败确实写入。
- `minimax-verify`、`gemini-verify` 重试导致超出请求预算：SDK 重试已关闭，假服务计数与声明一致。

## 移交

- `docs/guides/MULTI_AGENT_PATTERNS_CN.md:9` 与 `docs/guides/MULTI_AGENT_PATTERNS.md:9` 引用的 `examples/advanced/multi-agent-*` 在本仓库不存在。

## 与第一轮对比

以上各节是盲审原文，阶段二没有改动（“结论”中的对比一段除外）；更正写在本节。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| examples-01（P2） | 无 | 第一轮独有·成立 | 自写用例 `TestR2SecondRefundWithLargerAmount` 复现：同一账本先登记 10 元，800 元不等待审核，直接得到旧回执；清空回执模拟“已登记、未执行”，800 元也以 `rule:auto` 退款。原因是 `main.go:357` 的 ID 只含订单号，`:363-365` 直接返回旧判定，`:395` 的执行意图不含金额。指南要求登记只在“同一意图”时返回已有申请，README 说第二笔会“被拒绝”，都与实际相反。定级 P2 同意 |
| examples-02（P2） | examples-r2-02（P2） | 两轮一致 | 位置、触发条件与现象相同，定级一致 |
| examples-03（P3） | examples-r2-05（P3） | 两轮一致 | 位置、触发条件与现象相同，定级一致 |
| examples-04（P3） | 无 | 第一轮独有·成立 | `main_test.go:42-44` 只查完成标记。自做两次改错：S5 回应改为不批准（改的是演示输入）、退款成员丢弃结果（改的是逻辑），`TestMultiAgentPatternsDemo` 都通过。定级 P3 同意 |

第一轮没有存疑项。

**对盲审“已排除”的更正**

- “S5 同一订单第二笔退款被合并：README 已写明是演示取舍”不成立。README 说的是会被拒绝，而实际是沿用旧判定、跳过审核。以 `examples-01` 为准。
- “现有测试只查标记，属测试强度问题”只适用于 S7 委派本身；测试发现不了场景结果错误这一点，按 `examples-04` 成立处理。

**第二轮新增的查重**

已对照 `docs/reviews/BUG_HUNT_REPORT.md`、`docs/reviews/GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md` 与 `doc/项目纪要-costa.md`，都没有记为有意推迟或取舍。

- `examples-r2-01`：第一轮用假服务跑过 `gemini-verify`，但假服务始终返回用量，所以没有发现。
- `examples-r2-03`：第一轮在“已排除”中写“失败时退出码为 0……属于演示写法”。本轮仍列为新增，因为这是审核判断，不是项目记录的取舍，而且退出码有消费方：`scripts/verify_all_examples.sh:61`、`:71` 只按退出码计通过，密钥失效时该示例会计为 PASS。是否采纳由主会话裁定。
- `examples-r2-04`：第一轮没有提及。

核实命令：

```bash
GOWORK=off go test -count=1 -race -v -overlay=$R2/overlay.json -run '^TestR2SecondRefund' ./examples/multi-agent-patterns/
# examples-04：两次改错都应输出 ok
GOWORK=off go test -count=1 -overlay=$R2/mut1.json -run '^TestMultiAgentPatternsDemo$' ./examples/multi-agent-patterns/
GOWORK=off go test -count=1 -overlay=$R2/mut3.json -run '^TestMultiAgentPatternsDemo$' ./examples/multi-agent-patterns/
```

```text
首单已执行=true：800 元未等待审核 err=<nil> turns=[{refund 已退款，回执 receipt-refund-A1，审核人 rule:auto}]
首单已执行=false：800 元未等待审核 err=<nil> turns=[{refund 已退款，回执 receipt-refund-A1，审核人 rule:auto}]
--- FAIL: TestR2SecondRefundWithLargerAmount
```

## 主会话复核

- 结论：成立 7 条（P2×3、P3×4）。两轮一致 2、第一轮独有成立 2、否定 0、新增 3。
- 重跑：三个包的 `TestR2*` 用例均以 `-race` 重跑，2 个基线用例通过，其余 6 个用例失败，与报告一致。examples-04 的两次改错（`mut1.json`、`mut3.json`）也已重跑，`TestMultiAgentPatternsDemo` 都通过；已用 `diff` 确认两处改动与报告描述相符。
- `examples-r2-03` 裁定：采纳，P3。第一轮按“演示写法”排除，但退出码有消费方：`scripts/README.md:29` 登记的 `verify_all_examples.sh` 在退出码为 0 时直接记 PASS，不检查输出，因此全部请求失败也会记为 PASS。影响有限：该脚本对命中关键字的配置类错误本来也计入通过总数，只是状态另标 CONFIG。
- `examples-r2-04`：`docs/guides/MULTI_AGENT_PATTERNS_CN.md:179` 明确要求“validate 严格解码、拒绝未知字段”，`main.go:377` 用普通 `json.Unmarshal`，与文档不符。定级 P3 同意。
- `examples-r2-01`：`examples/llm/gemini-verify/README.md` 的验证项写明包含用量，且任一失败以非零状态退出。定级 P2 同意。
- 待更正文档：`docs/guides/MULTI_AGENT_PATTERNS.md:9` 与 `MULTI_AGENT_PATTERNS_CN.md:9` 引用的 `examples/advanced/` 目录不存在，已核对。不计入本目录的 bug 数。
