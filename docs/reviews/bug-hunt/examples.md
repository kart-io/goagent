# examples Bug 审核

## 结论

> 主会话复核（12-28-2026 22:44:35）：4 条均成立，定级不变，均已对照源码并重跑复现；02 用本机假端点与拒绝连接的本机代理，没有真实外发。04 的三次改错中，“S5 不批准”改的是演示输入而不是逻辑，另两次改的是逻辑，结论不受影响。01、03 与 `main.go` 的演示账本同源，宜一起修。

P0×0、P1×0、P2×2、P3×2，存疑 0。

- **examples-01（P2，已复现）**：`multi-agent-patterns` 的演示账本按订单号沿用旧的争议判定，不比较金额。10 元登记过之后，同一订单的 800 元不再等待审核；若 10 元已退款，800 元会报“已退款”并给出旧回执，而不是 README 所说的“被拒绝”。
- **examples-02（P2，已复现）**：`llm/anthropic` 只有前两个示例读取 `ANTHROPIC_API_BASE_URL`。设置它之后，后四个示例仍把请求发往官方地址，其中三个带着用户的真实密钥。
- examples-03（P3，已复现）：退款提议缺金额、金额字段名不符或金额为负时，审批门禁按“无争议”自动退款。
- examples-04（P3，已复现）：`multi-agent-patterns` 的测试只检查完成标记，评审、合并或审批结果改错后仍然通过。

不需要真实模型的示例都已实际运行，两个人工介入示例的跨进程流程与 README 一致。

## 逐文件记录

29 个文件，共 3180 行，全部通读。

| 文件 | 行数 | 是否通读 | 结果 |
| --- | --- | --- | --- |
| `README.md` | 49 | 是 | 无发现；仓库内链接均存在 |
| `error_handling/README.md` | 21 | 是 | 无发现 |
| `error_handling/main.go` | 43 | 是 | 已运行，与 README 一致 |
| `execution-governed/main.go` | 96 | 是 | 已运行，无发现 |
| `execution-scope/main.go` | 60 | 是 | 已运行，无发现 |
| `human-in-the-loop-interrupt/README.md` | 16 | 是 | 无发现 |
| `human-in-the-loop-interrupt/main.go` | 93 | 是 | 已跨进程运行，与 README 一致 |
| `human-in-the-loop/README.md` | 30 | 是 | 无发现 |
| `human-in-the-loop/main.go` | 136 | 是 | 已跨进程运行，与 README 一致 |
| `llm/anthropic/main.go` | 238 | 是 | examples-02 |
| `llm/gemini-verify/README.md` | 68 | 是 | 无发现 |
| `llm/gemini-verify/main.go` | 228 | 是 | 已用假服务运行，无发现 |
| `llm/gemini-verify/native.go` | 193 | 是 | 已用假服务运行，无发现 |
| `llm/json-response/main.go` | 120 | 是 | 已离线运行，无发现 |
| `llm/json-response/main_test.go` | 25 | 是 | 测试通过 |
| `llm/kimi/main.go` | 50 | 是 | 只核对了环境变量与模型常量，无发现 |
| `llm/minimax-verify/main.go` | 167 | 是 | 无发现 |
| `llm/minimax-verify/main_test.go` | 120 | 是 | 测试通过 |
| `logging/slogx/README.md` | 23 | 是 | 无发现 |
| `logging/slogx/go.mod` | 76 | 是 | 见“已排除” |
| `logging/slogx/go.sum` | 214 | 是 | `go mod verify` 通过 |
| `logging/slogx/main.go` | 94 | 是 | 已离线运行，无发现 |
| `logging/slogx/main_test.go` | 53 | 是 | 测试通过 |
| `multi-agent-patterns/README.md` | 20 | 是 | examples-01 |
| `multi-agent-patterns/main.go` | 609 | 是 | 已运行；examples-01、examples-03 |
| `multi-agent-patterns/main_test.go` | 45 | 是 | examples-04 |
| `task-workspace/main.go` | 143 | 是 | 已运行，无发现 |
| `task-workspace/main_test.go` | 15 | 是 | 测试通过 |
| `workflow/main.go` | 135 | 是 | 已运行（含 `-stream`），无发现 |

## 发现

### examples-01 演示账本沿用旧判定而不比较金额，800 元退款跳过审核或误报已退款

- 严重度：P2
- 证据级别：已复现
- 位置：`examples/multi-agent-patterns/main.go:357`（申请 ID 只含订单号）、`:363-365`（已有判定直接返回）、`:395-404`（执行意图不含金额，已有回执直接返回）；说明在 `:356` 与 `examples/multi-agent-patterns/README.md:20`

**触发条件**：同一个 `refundBook`、同一申请 ID、两次持久运行，提议的金额不同。示例程序只跑一单，自身不会触发；照抄这段成员代码后可达。改用工单号作申请 ID 只能避开“两张工单”的情形，同一工单换运行 ID 重开、模型给出不同金额时仍会触发。

**实际与预期**：

| 情形 | 实际 | 预期 |
| --- | --- | --- |
| 10 元已登记、未执行，随后 800 元 | 沿用 `false`，不等待审核，直接执行 | 拒绝，或重新判定后等待审核 |
| 10 元已退款，随后 800 元 | 返回“已退款，回执 receipt-refund-A1”，实际没有第二次退款 | 拒绝 |

预期依据：README 与代码注释都写“同一订单的第二笔合法退款会被 `Register` 拒绝”；`docs/guides/MULTI_AGENT_PATTERNS_CN.md:178` 写 `Register` “遇到**同一意图**返回已有申请”。示例的登记只比较 ID，不比较意图。

文档声明过“账本只为演示”和“申请 ID 应取自工单”，但没有声明登记不核对金额，且描述的行为（拒绝）与实际相反，所以仍上报。因为有上述声明，没有定为 P1。

**复现**（`refund/repro_test.go`，调用示例自己的 `refundBook.member`；第二个用例直接写入 `verdicts["refund-A1"] = false`，与 10 元登记后的状态相同）：

```go
snap, err := propose(t, book, "t1", `{"order_id":"A1","amount_cents":1000}`)
snap, err = propose(t, book, "t2", `{"order_id":"A1","amount_cents":80000}`)
if !errors.Is(err, durable.ErrApprovalRequired) {
	t.Error("第二笔 800 元既未被拒绝也未等待审核")
}
```

```text
--- PASS: TestReproControl
    800 元（新账本）：等待审核=true err=durable step requires approval 输出=
--- FAIL: TestReproSecondRefund
    工单1 10 元：等待审核=false err=<nil> 输出=  [refund] 已退款，回执 receipt-refund-A1，审核人 rule:auto
    工单2 800 元：等待审核=false err=<nil> 输出=  [refund] 已退款，回执 receipt-refund-A1，审核人 rule:auto
    账本回执=map[refund-A1:receipt-refund-A1]
    第二笔 800 元既未被拒绝也未等待审核
--- FAIL: TestReproRegisteredOnly
    800 元：等待审核=false err=<nil> 输出=  [refund] 已退款，回执 receipt-refund-A1，审核人 rule:auto
    800 元沿用 10 元的判定，跳过审核并执行退款
```

**修复方向**：账本随判定保存提议（订单与金额），登记时提议不同就返回错误；`lookupVerdict` 与回执查询做同样比较。

### examples-02 anthropic 示例只有一部分使用自定义端点，其余请求带着密钥发往官方地址

- 严重度：P2
- 证据级别：已复现
- 位置：`examples/llm/anthropic/main.go:47`、`:83` 读取 `ANTHROPIC_API_BASE_URL`；`:115`、`:140`、`:186`、`:216` 没有传 `WithBaseURL`

**触发条件**：用户按示例注释“Optional: for custom endpoints”设置 `ANTHROPIC_API_BASE_URL` 和网关密钥后运行。

**实际与预期**：示例 1、2 走自定义端点，示例 3 至 6 发往 `api.anthropic.com`。其中 3、4、5 使用用户的密钥，6 使用写死的 `invalid-key`。预期全部走同一端点。Provider 实际支持的变量是 `ANTHROPIC_BASE_URL`（`constants/llm.go:28`，经 `llm/providers/anthropic.go:43` 与 `llm/internal/common/base.go:122-129` 回退读取）；`ANTHROPIC_API_BASE_URL` 在仓库内只出现在这两行。

**复现**（`net/net_test.go`，运行示例二进制；自定义端点是 httptest，本地代理只记录 `CONNECT` 目标并返回 403，请求没有离开本机）：

```text
ANTHROPIC_API_BASE_URL：err=<nil>
自定义端点 4 次：/v1/messages …
经代理外发 4 次：CONNECT api.anthropic.com:443（×4）
Example 3: Streaming Responses
Streaming error: 模型请求失败 (anthropic/claude-opus-5-5): Post "https://api.anthropic.com/v1/messages": Forbidden
设置 ANTHROPIC_API_BASE_URL 后仍有 4 个请求发往官方地址

ANTHROPIC_BASE_URL：err=<nil>
自定义端点 9 次，经代理外发 0 次
```

自定义端点收到的请求头含 `Authorization:[Bearer fake-gateway-key]`。代理在 TLS 之前拒绝，没有直接截到发往官方地址的请求头；“带密钥”由代码得出：SDK v2.14.0 的 `option.WithAPIKey`（`option/requestoption.go:600-605`）无条件设置该头，与目标地址无关。

**修复方向**：删除 `:47`、`:83` 两处 `WithBaseURL`，注释改为说明 `ANTHROPIC_BASE_URL` 由 Provider 自动读取。

### examples-03 退款提议缺少有效金额时，审批门禁按“无争议”自动退款

- 严重度：P3
- 证据级别：已复现
- 位置：`examples/multi-agent-patterns/main.go:345-355`（解码后不校验）、`:366`（只判断 `> 50000`）

**触发条件**：模型输出 `{}`、把字段写成 `amount`，或给出负数。

**实际与预期**：金额取零值或负数，判定为无争议，以 `rule:auto` 执行退款。预期返回错误或转人工。指南 `docs/guides/MULTI_AGENT_PATTERNS_CN.md:178` 对同一流程的要求是“不以零值放行”（原文针对重跑时读不到判定）。登记的金额也是零或负数，不会按 800 元付款，所以定为 P3。

**复现**（同一测试文件的 `TestReproMalformedProposal`）：

```text
{} 自动通过并退款，账本=map[refund-:receipt-refund-]
{"order_id":"A1","amount":80000} 自动通过并退款，账本=map[refund-A1:receipt-refund-A1]
{"order_id":"A1","amount_cents":-80000} 自动通过并退款，账本=map[refund-A1:receipt-refund-A1]
```

**修复方向**：解码后要求订单号非空且金额大于 0，否则返回错误。

### examples-04 multi-agent-patterns 的测试不检查场景结果

- 严重度：P3
- 证据级别：已复现
- 位置：`examples/multi-agent-patterns/main_test.go:42-44`

**触发条件**：场景仍能跑完，但结果错误。

**实际与预期**：测试只要求出现“S1 完成”等标记，而标记在场景函数未返回错误时就会打印。用 overlay 把示例改错三次，测试都通过：

| 改动 | 错误输出 | 测试 |
| --- | --- | --- |
| `REJECT` 当作通过 | S2 停在被拒的初稿 | `ok` |
| 合并时丢弃并行结果 | S3 只剩最后回答，三个来源消失 | `ok` |
| S5 回应改为不批准 | 输出“人工拒绝：核实无误”，没有退款 | `ok` |

**修复方向**：断言各场景的关键输出行，例如 S2 的二稿与 `PASS`、S3 的三个来源、S5 的等待审核与审核人。

## 存疑

无。

## 已排除

- **中断示例把等待审批当成功返回，可能掩盖被拒的输入**：实跑输入 `-1`、空输入、错误的 key、已消费的 key，退出码都是 1；`-1` 之后用原 key 重交 `120` 成功，与 README 一致。
- **`human-in-the-loop/main.go:129` 直接比较哨兵错误**：首次运行与等待中重复 `start` 都正常输出，当前实现返回未包装的哨兵错误。README 所述的错误 reviewer、错误决定、重复 `start`、原 Key 再次使用、`reject` 保留原文均逐项核对一致。
- **S5 续跑时金额可能变化**：模型结果有持久记录，续跑沿用原提议；示例脚本只有一条提议回复，续跑没有再次请求。
- **gemini-verify 的 `model_calls` 类型比较可能恒假、请求数与说明不符**：假服务下 provider 套件 10/10、请求 10 次；native 套件 12/12、请求 20 次；结果文件权限 0600，不含密钥。
- **minimax-verify“不重试网络错误”**：Provider 已设置 `option.WithMaxRetries(0)`（`llm/providers/anthropic.go:54`）。
- **slogx 示例的事件、级别与输出流**：离线输出与 README 表格一致，日志走标准输出，答案走标准错误；错误级别映射见 `core/observe/log.go:75-97`。
- **slogx 的 `go.mod` 不整洁**：`go mod tidy -diff` 会删除 `klauspost/compress` 间接依赖及若干 `go.sum` 行；`-mod=readonly` 下构建与测试通过，没有功能影响。
- **anthropic 示例循环内 `defer cancel()`、失败时退出码为 0**：循环只有三次，错误都已打印，属于演示写法。

## 移交

无。

## 复现文件

目录：`/private/tmp/claude-501/s/187260844782/scratchpad/examples/`（会话草稿目录，可能被清理）。

- 编译、运行环境：`env.sh`（清除密钥、端点、代理等变量，`GOPROXY=off`、`GOWORK=off`、`-mod=readonly`）
- examples-01、03：`go test -count=1 -v -overlay=<目录>/refund/o.json -run '^(TestRepro.*)$' ./examples/multi-agent-patterns`
- examples-02：在 `net/` 下 `EXAMPLE_BIN=<目录>/bin/anthropic go test -count=1 -v net_test.go`
- examples-04：`mut/*.go` 为改错后的 `main.go`；`mut/o.json` 依次指向其中一个，再运行 `go test -count=1 -overlay=<目录>/mut/o.json ./examples/multi-agent-patterns`
- gemini-verify 假服务：在 `gem/` 下 `go run main.go <目录>/bin/gemini-verify <目录>/gem`

基线检查：`go vet ./examples/...` 与 `go test -count=1 -race ./examples/...` 通过；slogx 独立模块的 `go vet` 与 `go test -race` 通过。
