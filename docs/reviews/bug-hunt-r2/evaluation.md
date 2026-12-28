# evaluation Bug 审核（第二轮）

## 结论

盲审发现 8 条：P0×0、P1×0、P2×2、P3×6（已复现 7 条，已确认 1 条）；另有存疑 2 条，不计数。

最重要的：

1. `evaluation-r2-01`（P2）：`BudgetClient` 把预算温度设为 0 时不生效，实际发出客户端自己的温度，评测条件与配置不符且没有提示。
2. `evaluation-r2-02`（P2）：`Meter` 在上游连接关闭后才记用量，SDK 收到 `[DONE]` 就能发下一请求，`ObservedTokens` 阈值可被绕过。

**对比后**：成立 9 条（P2×2、P3×7）。两轮一致 4 条，第一轮独有·成立 1 条（`evaluation-02`），第一轮独有·不成立 0 条、未定 0 条，第二轮新增 4 条（r2-04、r2-05、r2-06、r2-08）。r2-02 对比后按 P3 计，理由见对比表。对比后最重要的是 r2-01 和第一轮的 `evaluation-02`（`Meter` 使推理模型评测全部失败）。

**盲审期间的意外暴露**：读规程之前执行过一次 `git log --oneline | head -3`，看到 3 条第二轮进度类提交标题；会话恢复时钩子自动注入了 claude-mem 历史标题列表（各包审核的启动、完成记录）。两者都没有出现 `evaluation` 第一轮的具体发现，已忽略，也没有主动查询。

## 逐文件记录

| 文件（`evaluation/` 下） | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `budget.go` | 93 | 是 | r2-01；存疑 S2 |
| `retrieval.go` | 90 | 是 | 存疑 S1 |
| `errors.go` | 6 | 是 | 无 |
| `agentbench/meter.go` | 141 | 是 | r2-02、r2-04、r2-05 |
| `agentbench/run.go` | 283 | 是 | r2-03 |
| `agentbench/suite.go` | 249 | 是 | r2-03（校验侧） |
| `agentbench/lookup_case.go` | 119 | 是 | 无 |
| `agentbench/order_backend.go` | 52 | 是 | 无 |
| `agentbench/tool_contract.go` | 83 | 是 | 无 |
| `agentbench/cmd/run/main.go` | 79 | 是 | 无 |
| `agentbench/cmd/stress/main.go` | 227 | 是 | r2-06 |
| `executionbench/probe.go` | 194 | 是 | 无 |
| `executionbench/cmd/run/main.go` | 94 | 是 | 无 |
| `frameworkbench/runner.go` | 392 | 是 | 无 |
| `frameworkbench/cmd/runner/main.go` | 52 | 是 | 无 |
| `frameworkbench/python_runner.py` | 234 | 是 | r2-08 |
| `frameworkbench/run_comparison.py` | 93 | 是 | r2-07 |
| `hitlbench/cmd/run/main.go` | 293 | 是 | 无 |

各子目录的测试文件、`agentbench/testdata/*.json`、三个 README 与 `BUSINESS_EVALUATION.md` 已读。`frameworkbench/go.mod`、`requirements.lock` 只浏览了版本；`go.sum` 和根目录 `testdata/*.json` 未逐行核对。

## 发现

下文 `$D` 为 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/evaluation`。从仓库根目录运行全部 Go 复现：

```bash
D=/private/tmp/claude-501/s/907756126884/scratchpad/r2/evaluation
GOWORK=off go test -overlay=$D/overlay.json -count=1 -v -run '^TestR2' ./evaluation/ ./evaluation/agentbench/
```

以 `TestR2Observe` 开头的用例，以及 `TestR2PercentileFormulasAgree`、`TestR2WrongArgumentsThenCorrect`，是证伪或观察用，会通过；其余用例失败即表示复现。

### evaluation-r2-01 BudgetClient 的温度 0 不生效，实际使用客户端温度

- 严重度：P2。温度 0 是评测的常用值，而且偏差没有任何提示；仓库内除测试外没有调用方，只影响使用这个公开 API 的宿主，因此不定 P1。
- 证据级别：已复现
- 位置：`evaluation/budget.go:55`
- 触发条件：`Budget.Temperature` 为 0，被包装客户端的温度不是 0（不设置时为 `DefaultTemperature`），调用方请求没有自己设 `TemperatureSet`。
- 契约：`budget.go:12`“Budget fixes the model, temperature, call ceiling and per-call output ceiling”。
- 实际：只写了 `request.Temperature`，没有设 `request.TemperatureSet`。`llm/internal/common/base.go` 的 `ResolveTemperature` 此时把 0 当成“未设置”，退回客户端配置。`llm.CompletionRequest.TemperatureSet` 的注释写明必须靠它让 0 覆盖默认值。同目录的 `Meter` 则直接写入 `temperature`，0 能生效。
- 复现：`$D/budget_r2_test.go` 的 `TestR2BudgetTemperatureZeroIsApplied`，客户端温度 0.9，预算 0；对照组预算 0.2 正常。

```text
budget_r2_test.go:42: Budget.Temperature=0，实际发送 temperature=0.9
    Error: "0.9" is not less than "0.001"
--- FAIL: TestR2BudgetTemperatureZeroIsApplied
```

- 修复方向：同时设置 `request.TemperatureSet = true`。

### evaluation-r2-02 Meter 在上游关闭连接后才记用量，ObservedTokens 可被绕过

- 严重度：P2。每题至多多发出上游延迟关闭期间的请求，仍受 `MaxCalls` 限制；上游发完 `[DONE]` 立即关闭时窗口很小。
- 证据级别：已复现
- 位置：`evaluation/agentbench/meter.go:95-102`（defer 记账）、`:68`（预算检查）、`:115-129`（先转发 `[DONE]`，再继续读到 EOF）
- 触发条件：上游（或中间网关）发完 `[DONE]` 后没有立即结束响应体，且下一步很快，例如本地 `lookup` 工具。
- 契约：`meter.go:19`“Token 阈值只阻止后续请求”；README“最后一次请求可能超额”，即已报告的用量达到阈值后，后续请求应被拒绝。
- 实际：go-openai 读到 `[DONE]` 就结束流，下一请求到达时 `Usage` 仍是旧值，因此放行。README 的取舍只覆盖“最后一次请求”，不覆盖用量已报告后又放行的请求。
- 复现：`$D/agentbench_r2_test.go` 的 `TestR2ObservedTokensStopsNextCall` 走 `Run`、真实 SDK 和工具；`TestR2MeterObservedTokensDirect` 直接请求 Meter。阈值为 1，首个请求报告 50 Token。

```text
0s：    上游收到 1 次；TotalTokens:50  success=false（429 评测预算耗尽）
200ms： 上游收到 2 次；TotalTokens:100 success=true err=""
        expected: int(1)  actual: int32(2)
已收到 [DONE] 后的第二次请求状态=200 上游=2
```

- 修复方向：解析到用量后、转发 `[DONE]` 之前就入账，并保证每个请求只计一次。

### evaluation-r2-03 标准答案带首尾空白时永远判失败

- 严重度：P3
- 证据级别：已复现
- 位置：`evaluation/agentbench/run.go:209`、`:213`；`evaluation/agentbench/suite.go:44`
- 触发条件：导入题集的 `answer` 带首尾空白或换行。直返题按说明把 `answer` 写成与 `evidence` 相同的完整文本时最容易出现。
- 契约：README“成功要求最终输出去除首尾空白后严格匹配”；`ValidateSuite` 的职责是在请求前拒绝无效样本。
- 实际：只对模型输出做 `TrimSpace`，再与未处理的 `c.Answer` 比较，两者不可能相等；`ValidateSuite` 却接受这种题。模型原样返回也计为失败，拉低通过率。
- 复现：`TestR2DirectAnswerWithTrailingNewline`

```text
标准答案="订单已发货。"   模型答案="订单已发货。" success=true
标准答案="订单已发货。\n" 模型答案="订单已发货。" success=false err=""
```

- 修复方向：比较时两侧都去除首尾空白，或在 `ValidateSuite` 拒绝这种标签。

### evaluation-r2-04 Meter 改写工具协议中的大整数

- 严重度：P3
- 证据级别：已复现
- 位置：`evaluation/agentbench/meter.go:44-57`
- 触发条件：`lookup.parameters` 的 schema 含超过 2^53 的整数，如订单号的 `enum`、`const`。
- 契约：`meter.go:49`“调用方提示词与工具协议保留原样”。
- 实际：请求体解码到 `map[string]any` 时没有用 `json.UseNumber`，数字经 float64 舍入后再发给模型。`equalArguments`（`lookup_case.go:62`）却按精确值评分，模型照着收到的 schema 填写会被判错。
- 复现：`TestR2MeterKeepsSchemaNumbers`（经 `Run`）、`TestR2MeterKeepsNumbersDirect`（直接请求 Meter，排除 SDK 改写）

```text
Meter 转发：{...,"tools":[{"enum":[9007199254740992]}]}      // 输入为 9007199254740993
```

- 修复方向：解码时加 `json.UseNumber`，或用 `map[string]json.RawMessage` 只替换预算字段。

### evaluation-r2-05 Meter 丢弃缓存与推理 Token，却标为用量完整

- 严重度：P3。总量、输入、输出正确，只有细分字段缺失。
- 证据级别：已复现
- 位置：`evaluation/agentbench/meter.go:103-110`
- 触发条件：OpenAI 兼容端点返回 `prompt_tokens_details.cached_tokens` 或 `completion_tokens_details.reasoning_tokens`。
- 契约：README“未知用量不补作已知零值”；`BUSINESS_EVALUATION.md`“费用需按实际价格及缓存计价计算”。
- 实际：直接解到 `interfaces.TokenUsage`，其标签是扁平的 `cached_tokens`、`reasoning_tokens`，嵌套字段被忽略。结果中这两项恒为 0，`usage_complete` 仍为 true，按结果文件算缓存计价会高估。
- 复现：`TestR2MeterCachedReasoningTokens`，上游报告缓存 24、推理 8

```text
usage={PromptTokens:30 CompletionTokens:20 TotalTokens:50 CachedTokens:0 ReasoningTokens:0 ...} complete=true
```

- 修复方向：按供应商的嵌套字段解析并映射到 `TokenUsage`。

### evaluation-r2-06 stress 输出到仓库内时，goagent_dirty 总是 true

- 严重度：P3
- 证据级别：已复现
- 位置：`evaluation/agentbench/cmd/stress/main.go:104`（建目录）、`:111`（写 `dataset.json`）、`:116`（查询状态）
- 触发条件：使用默认的 `-out stress-results`，或任何未被忽略的仓库内目录。`.gitignore` 没有排除它。
- 实际与预期：`goagent_dirty` 应反映被测代码是否有未提交改动；程序先写自己的输出再运行 `git status --porcelain`，干净工作区也记为 true，失去区分作用。
- 复现：在草稿目录新建只有一个空提交的 git 仓库，运行编译好的 stress，不带 `-live`，无网络请求。

```text
status before: []
默认 -out stress-results：  "goagent_dirty": true
-out 指向仓库外：           "goagent_dirty": false
```

```bash
GOWORK=off go build -o $D/stressbin ./evaluation/agentbench/cmd/stress
T=$(mktemp -d); cd $T; git init -q .
git -c user.name=t -c user.email=t@example.invalid commit -q --allow-empty -m init
$D/stressbin -model m -count 12 >/dev/null; grep goagent_dirty stress-results/manifest.json
```

- 修复方向：建输出目录之前先取版本与状态。

### evaluation-r2-07 框架对比脚本遇到超时或无效输出时不保留失败记录

- 严重度：P3
- 证据级别：已复现
- 位置：`evaluation/frameworkbench/run_comparison.py:75`、`:82-84`
- 触发条件：某个子进程超过 120 秒；或退出码为 0 但输出不是合法 JSON、样本数不对、asyncio 调试已开启。
- 契约：`frameworkbench/README.md:31`“Invalid operations stop the benchmark; failures are retained”。
- 实际：只有非零退出码会写 `failure.json`。超时直接抛出，已捕获的 stderr 也不落盘；无效输出不保存 stdout，也不写 `failure.json`。输出目录里看不出失败的是哪个任务。
- 复现：`$D/test_r2_comparison.py`，用 mock 代替子进程；非零退出码的对照用例通过。

```bash
PYTHONDONTWRITEBYTECODE=1 python3 $D/test_r2_comparison.py "$PWD/evaluation/frameworkbench"
```

```text
RuntimeError    [... 'failure.json', 'manifest.json', ...]          # 对照
TimeoutExpired  ['manifest.json', 'results.jsonl', 'schedule.json']
JSONDecodeError ['0-langgraph-branch_loop_8.stderr.log', 'manifest.json', 'results.jsonl', 'schedule.json']
Ran 3 tests ... FAILED (failures=2)
```

- 修复方向：把超时和输出校验失败也写入 `failure.json`，并保存已捕获的输出。

### evaluation-r2-08 Python 基准的 peak_rss_bytes 在 Linux 上小 1024 倍

- 严重度：P3。该值只进原始结果，不进 `summary.json`；README 声明 RSS 归因需另行评测。
- 证据级别：已确认（本机是 macOS，没有在 Linux 实跑）
- 位置：`evaluation/frameworkbench/python_runner.py:228`
- 触发条件：在 Linux 上运行任一 Python 框架场景。
- 实际与预期：字段名为字节，直接写入 `ru_maxrss`；该值在 macOS 是字节，在 Linux 是 KiB。路径为 `__main__` → `measure`（返回值）→ `print(json.dumps(...))` → `run_comparison.py:82-85` 原样写入 `results.jsonl`，中间没有换算。
- 修复方向：非 macOS 平台乘以 1024。

## 存疑

- **S1 `ScoreRetrieval` 的重复 ID 占用名额**（`retrieval.go:29-39`）：godoc 写“uses unique retrieved IDs”，实现只对命中去重，重复项仍占 K 名额和排名。实测 `[x x a]`、相关项 `a`：k=2 召回为 0，k=3 倒数排名为 1/3；若先去重应为 1 和 1/2。缺少的证据是 godoc 的本意：后半句“duplicate results do not increase recall”与现状相符。最短验证：由维护者确认，并补一条重复 ID 用例。
- **S2 `BudgetClient` 等锁时不响应取消**（`budget.go:40`）：另一条流未结束时，第二个调用即使 `ctx` 已取消也阻塞在 `mu.Lock()`。文档说明了持锁到流结束，没有说明等待者的取消行为。最短验证：确认这是否属于“串行化调用”的已知取舍。

## 已排除

- **P50/P95 口径不一致**：Go 整数式、Go 浮点式和 Python 浮点式都是 nearest-rank。枚举 n=1..200000，Go 两种写法与 Python 写法均一致；空数组有前置保护。
- **分母为零与 NaN**：空相关标签直接报错；没有引用时 validity、precision 保持 0；分组汇总至少有一条样本。
- **失败被算作通过**：执行错误、超时、无终态都会使 `Success=false`；汇总按全部样本计 `Total`。
- **先传错参数再传对被算作参数通过**：`TestR2WrongArgumentsThenCorrect` 实测两次参数都被记录，参数判定与调用契约均为失败。
- **工具调用轮的说明文字被算作答案**：终态会重置文本；它计入首次文本时间，与文档“首次文本时间”一致。
- **工具执行出错仍计次**（`run.go:99`）：字段记录调用次数；参数与次数由契约另行判定。
- **`big.Rat` 超大指数拖垮评分**：标准库拒绝绝对值超过一百万的指数；`1e999999` 实测约 12 毫秒。
- **超出 int 范围的引用编号合并为 0**（`retrieval.go:69-71`）：只在同一答案同时出现多个荒谬编号时少计一个无效引用，没有实际场景。
- **`BudgetClient` 漏计失败流**：错误终止块同样是 `Done` 且带用量，会入账。`llm.Client` 没有能绕过预算的其他方法。
- **`executionbench` 的 `mode=none` 仍可见宿主预算**：godoc 写明保留其他上下文值。
- **`hitlbench` 用 `!=` 比较审批错误**：`workflow` 直接返回 `durable.ErrApprovalRequired`；只在失去租约时合并其他错误，那时本就不应算成功。
- **`cmd/run` 有任务失败仍返回 0**：README 的非零退出码只针对 stress。
- **直接运行 `test_statistics.py` 会漏跑 `EnvironmentTest`**：README 指定用 `-m unittest`，会全部运行。

## 移交

无。

## 与第一轮对比

盲审部分写完后才读第一轮报告，之后没有改动盲审发现，只在“结论”中补了对比后数量。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| evaluation-01（P2） | r2-01（P2） | 两轮一致 | `budget.go:55` 没有设 `TemperatureSet`；本轮用客户端温度 0.9 复现，第一轮用默认值 0.7 |
| evaluation-02（P2） | — | 第一轮独有·成立（P2） | 见下方复现。`meter.go:51-53` 无条件写 `max_tokens`、`temperature` 并删除 `max_completion_tokens`；`llm/providers/openai_reasoning_models.go` 对 `o1`、`o3`、`o4`、`gpt-5` 前缀的要求正好相反。`evaluation/` 的文档没有声明不支持推理模型。上游行为按仓库注释模拟，没有请求真实服务 |
| evaluation-03（P3） | r2-02（盲审 P2） | 两轮一致，取 P3 | 根因相同。盲审定 P2 时只有个别样本；补测频率后（见下表）只是偶发，且 `MaxCalls` 仍生效、最终用量完整，因此取第一轮的 P3 |
| evaluation-04（P3） | r2-03（P3） | 两轮一致 | `run.go:209`、`:213` 只处理一侧，`suite.go:44` 放行；本轮独立复现 |
| evaluation-05（P3） | r2-07（P3） | 两轮一致 | 超时与无效输出两条路径本轮均已复现，后者第一轮只是读码确认 |
| — | r2-04（P3） | 第二轮新增 | 查重无记录 |
| — | r2-05（P3） | 第二轮新增 | 查重无记录 |
| — | r2-06（P3） | 第二轮新增 | 查重无记录；第一轮对 `cmd/stress/main.go` 记“无” |
| — | r2-08（P3） | 第二轮新增 | 查重无记录；第一轮对 `python_runner.py` 记“无” |

查重范围：`docs/reviews/BUG_HUNT_REPORT.md`、`docs/reviews/GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md`、`doc/项目纪要-costa.md`，按关键字检索，未见这四条被记录为有意推迟或取舍。

**evaluation-02 的核实**：`TestR2ReasoningModelThroughMeter`，上游拒绝 `max_tokens` 与 `temperature`，同一 Provider 分别直连和经过 `Meter`；`o3` 结果相同。

```text
gpt-5 不经 Meter：answer="42" err=<nil> max_tokens=<nil> max_completion_tokens=64 temperature=<nil>
gpt-5 经 Meter：success=false err="... status code: 400 ..." max_tokens=64 max_completion_tokens=<nil> temperature=0
```

盲审漏掉它的原因：看过推理模型的参数限制，但没有与 `Meter` 的字段改写对照。

**r2-02 的触发频率**：`TestR2ObserveOverrunRate`，每档 100 次，连跑两轮，表中为两轮各自越过阈值的次数。

| `[DONE]` 后上游停留 | 上游感知断开即结束 | 上游睡满停留时间 |
|---|---|---|
| 0 | 0、0 | 0、0 |
| 1 毫秒 | 6、8 | 8、5 |
| 5 毫秒 | 2、9 | 6、15 |
| 50 毫秒 | 7、8 | 15、9 |

`TestR2ObservedTokensStopsNextCall` 的 200 毫秒子用例每次新起进程，单独运行 10 次均复现，用它验证修复比较稳定；它不代表长期运行时的频率。

**第一轮存疑项**：无。

**第一轮移交 `builder` 的一条**（裸工具参数不经校验）：没有编号。第一轮主会话已按记录在案的取舍判为不成立；`tools/README_CN.md` 把参数校验列为 `Dispatcher` 的职责，本轮没有发现反证。

**本轮存疑项与第一轮的关系**：S2 在第一轮列为已排除，依据是 `budget.go:38` 与 CHANGELOG 已声明整条流期间持锁。本轮核对两处原文，它们只写持锁和“放弃读取时必须取消 ctx”，没有写等待者的取消行为，因此仍存疑，不计数。S1 第一轮没有讨论重复 ID 占用名额，仍存疑。

**现有测试**：`GOWORK=off go test -count=1 ./evaluation/...` 全部通过，即上述问题都没有被现有用例覆盖。`frameworkbench` 的 Go 测试、`test_python_runner.py`、真实跨框架对比、`hitlbench` 与 `executionbench` 的命令入口本轮没有运行。

## 主会话复核

- 结论：成立 9 条（P2×2、P3×7），存疑 2 条（S1、S2）。两轮一致 4、第一轮独有成立 1、否定 0、新增 4。
- 重跑：Go 复现用例、`test_r2_comparison.py` 与 stress 的两种输出目录都已重跑，结果与报告一致。
- evaluation-r2-02 定 P3 同意：本次重跑，上游停留 0 时越过阈值 0/100，停留 1–50 毫秒时为 6/100 至 9/100，且 `MaxCalls` 始终生效。
- 源码核对：`budget.go:55` 只写 `Temperature`，没有写 `TemperatureSet`；`meter.go` 解码到 `map[string]any` 且无条件写 `max_tokens`、`temperature`；`run.go:213` 只有答案一侧去除空白；stress 先写 `dataset.json` 再查 git 状态；`run_comparison.py` 只有非零退出码写 `failure.json`。
- evaluation-02（推理模型）的上游行为是按仓库注释模拟的，没有请求真实服务。evaluation-r2-08 只读码确认，没有在 Linux 实跑。
