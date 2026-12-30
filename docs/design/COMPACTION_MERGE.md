# 压缩实现合并

状态：已裁决（第 6 节三项均取推荐），已按独立设计审核修订（第 3.3–3.5 节、第 4 节第 5、6、8–10 条、第 5 节），已实施（goagent-harness v0.1.0 起由 `preset` 装配 `contextpolicy.Compaction`）。ADR 0001 第 5 项（5A）的第三步。

## 1. 问题

对话压缩现在有两套实现：

| | goagent `builder/contextpolicy/compaction.go` | goagent-harness `preset/compaction.go` |
|---|---|---|
| 接入方式 | `Spec.Compaction`，由 builder 装成 PreStep 和 RequestError 钩子 | 组件自己调 `AddPreStep`、`AddRequestError` |
| 钩子身份 | 版本号取配置指纹 `Identity()`，配置变了旧日志不再复用 | 只有名字 `<组件 id>/pre-step`，配置变了旧日志照样复用 |
| 超长后的恢复 | 已经输出过内容（`Emitted`）或在持久运行中时跳过 | 两种情况都不跳过，与它注释里写的“非持久运行”不符 |
| 摘要失败 | 可重试错误再试一次；耗尽预算的判断用 `budget.IsBudgetStop` | 不重试；只认 `ErrModelBudgetExceeded` |
| 失败时的说明 | 只写错误类别，并列出工具错误签名 | 用 `%v` 写出错误原文：供应方的原文会持久化，还会发给模型 |
| 目标锚点 | 原样保留 | 当普通消息压掉 |
| 图片 | 按 `ImageTokens` 计入估算 | 不计入 |
| 扩展点 | `Keep`、`Annotate`、`Prompts`、`Estimate`、`MaxRenderedRunes` | 无，计划、待办、停滞提示写死在实现里 |

harness 那份是早期从 goagent 分叉出来的。之后 goagent 修过的问题，harness 一项都没跟上，表里后四行就是这么来的。

## 2. 目标与不做

目标：harness 删掉自己的压缩实现，改用 `contextpolicy.Compaction`。harness 特有的行为全部通过 goagent 已有的扩展点实现。

不做：
- goagent 的代码一行不改，只改 `Keep` 的 godoc（裁决 1-1）。`Keep`、`Annotate`、`Prompts`、`KeepUserMessages`、`IsSummary` 在 v0.75.0 里都已提供，harness 不需要升级 goagent 依赖。
- 不处理零工具 Agent 不能用 `Spec.Compaction` 的问题。那属于 `CAPABILITY_TOPOLOGY_SEPARATION.md` 里 builder 零工具能力解耦，要先过 RFC。
- 不统一压缩、记忆召回、模型预算的 token 估算（capability-matrix 中“统一 token 预算”一行）。
- 不兼容旧格式的摘要（见第 4 节第 8 条）。

范围追加：plan 模式在压缩后的恢复缺口（第 3.4 节）。这是原来就有的 bug，与本次压缩的保留格式直接相关，一并修复。

## 3. 方案

```mermaid
flowchart LR
    subgraph harness["goagent-harness preset"]
        C["compaction 组件<br/>Validate：默认值与校验"] --> N["contextpolicy.NewCompaction"]
        K["Keep：最近一次计划模式切换<br/>+ KeepUserMessages（跳过 loop、verify 标记）"] --> N
        A["Annotate：停滞提示 + 当前待办"] --> N
        N --> AS["Assembly.Compaction"]
        AS --> CF["Configure：spec.Compaction = asm.Compaction"]
    end
    subgraph goagent["goagent builder"]
        CF --> B["Build：装成 HookCompaction<br/>与 HookCompactionRecover"]
    end
```

### 3.1 harness 改动

`preset/compaction.go` 只保留组件注册和三个函数：

- **配置**：`CompactionConfig` 的 YAML 字段不变，`Validate` 仍然负责补默认值（`MaxTokens` 默认 100000）。`Build` 时组出 `contextpolicy.CompactionConfig`：
  - `ID`：用组件的作用域名，例如 `compact`。
  - `Version`：用组件版本，由 `2` 升到 `3`。`Keep`、`Annotate` 是函数，进不了指纹，它们的行为一变就要改这个版本号。
  - 其余字段：`MaxTokens`、`KeepTokens`、`Instructions` 照搬；`Model` 取 `Host.CompactionModel`；`MaxRenderedRunes` 取 4000，即 harness 现在写死的值。
- **Keep**：从被压缩的区间找出最近一次成功的计划模式切换，即 `enter_plan_mode` 或 `exit_plan_mode` 的调用加上 `plan_mode` 为 `entered`/`exited` 的结果，保留为两条消息：发起调用的 assistant 消息和原样的结果。那条 assistant 只有这一个调用、且整条估算（含提供方状态，按其字节数的三分之一计）不超过 `limit/2` 时原样保留，`ReasoningContent` 与 `ProviderState` 随之保留；否则派生一条只含这次调用的消息，保留 `ReasoningContent`，丢弃正文与 `ProviderState`（Gemini、Anthropic 的转换会校验状态与正文、调用一一对应），计划参数与推理各截断到约 `limit/2` 个估算 token（按 UTF-8 字符边界，重写参数时不转义 HTML 字符）。切换的估算从 `limit` 中扣除，余下的交给 `contextpolicy.KeepUserMessages`，`skip` 跳过 loop-detect 和 verify-before-stop 的标记。约束：
  - 返回值按原始顺序排列，切换插在结果所在的位置。
  - 不把计划改写成用户文本。plan 模式恢复只认 plan 工具的结果，用户文本伪造不了；之后再进入计划模式时，保留的是进入那次切换，旧计划不会把模式改回已退出。
  - 再次压缩时，上次保留的切换仍在区间里，会被同样识别，区间里始终只有一份。
  - DeepSeek 思考模式要求同一轮里带工具调用的 assistant 回传 `reasoning_content`，Gemini 3 要求同一轮的 functionCall 带签名；保留的切换常与尾部同处一轮，所以推理与提供方状态能保留就保留。派生消息没有提供方状态：在 Gemini 3 上续接同一轮、或开启 Anthropic thinking 且它恰是最后一条 assistant 时，可能被服务端拒绝，属已知限制，发版前在真实 API 上各验一次。截断带标记，再次压缩时先去掉旧标记，结果不变。
  - 切换本身不受 `limit` 约束：切换的固定开销超过 `limit` 时（只在 `keepTokens` 很小时出现）仍保留它，用户原话让位。
  - loop-detect 的警告（`[loop-detect:`）在区间里会被丢弃，不保留。压缩排在 loop-detect 之后，本步刚产生的警告也可能落进区间。
- **Annotate**：停滞提示（`stalledStreak`）和当前待办，拼成一段附注返回。

`Assembly` 新增 `Compaction *contextpolicy.Compaction` 字段。compaction 已经是单例组件，一个 Assembly 至多一个。`Configure` 的写入规则见第 3.5 节。

要删掉的代码：`compactor`、`compactKeeping`、`summarize`、`chat`、`fallbackSummary`、`renderTranscript`、`summaryBody`、`truncateRunes`、`estimateTokens`、`messageTokens`，以及重复的提示词常量。这些函数只在压缩相关的文件里被引用（已用 grep 确认）。

### 3.2 停滞计数在新格式下怎么读

`Annotate` 的输出会接在 `annotationMark`（`\n\n[附注]\n`）后面。`contextpolicy` 把旧摘要交给摘要模型之前会去掉附注，所以过时的待办和停滞提示不会被抄进新摘要。这正是 harness 原来靠 `todoHeader`、`thrashCount` 手工剥离想做到的。

`stalledStreak` 仍然从区间里最后一条旧摘要的全文（含附注）中解析“连续 N 次”。计数沿用旧实现：上一次压缩以来有工具调用、但没有修改文件或提交时，在旧摘要记下的次数上加一，旧摘要没有记录时按 1 算，所以第一次提示就是 2（把第一次压缩之前也算作停滞）。计划模式与纯调研任务本就不改文件，也会收到这条提示，属已知限制。上次压缩保留下来的计划模式切换也在旧摘要之后，`enter_plan_mode` 与 `exit_plan_mode` 不计入调用次数。识别摘要改用 `contextpolicy.IsSummary`。持久运行恢复时，同一区间得到的计数相同。

摘要正文（模型输出、省略说明里的工具错误原文）自带附注标记时，写入前在标记中插入反斜杠，`SummaryBody` 不会从那里截断，后面的正文在下一次压缩时保留。

### 3.3 子 Agent

`subagent.go:505` 与 `planning.go:44` 也调用 `Configure`。只有 preset 里含 compaction 组件时才受影响（`eval/swebench/agent.go`、`examples/plan-agent/main.go`）。

- `PlanningBuilderFactory` 每次分派复用同一个 `asm`，`asm.Compaction` 因此被多个子 Agent 共享。`contextpolicy.Compaction` 只持有模型与配置，钩子闭包不写共享状态，可以共享；待办由 Annotate 每次从 `Workspace()` 读取。
- 子 Agent 继承的是父 Agent 的工具管线（调用前钩子），不继承 `spec.Hooks`。builder 内置的 `compaction` 钩子名在每个 Agent 的 Spec 内唯一，不会与父 Agent 重名。加一个带压缩组件的子 Agent 用例，断言 `Build` 成功。

### 3.4 plan 模式在压缩后的恢复

`plan.go` 的 `restore` 每步用 `lastPlanSwitch` 找最后一次成功的 enter/exit 工具结果。旧实现压缩后，`exit_plan_mode` 的调用与结果被摘要吞掉，只剩一条 `[已获批的计划]` 用户消息，`lastPlanSwitch` 认不出它。新进程恢复时找不到切换记录，回退到初始值（默认在计划模式里），Agent 被重新关进计划模式。

修法：Keep 保留最近一次切换的调用与结果（第 3.1 节），`lastPlanSwitch` 不改。

复审否决了先前的修法（`lastPlanSwitch` 把 `[已获批的计划]` 用户消息视为 exited）：
- 区间里先获批退出、后又进入计划模式时，压缩只留下计划消息，`restore` 每步都会据此把模式改回已退出，计划模式被静默解除。
- 以该前缀开头的用户文本（第三方内容、记忆历史）可以绕过 `exit_plan_mode` 的审批。

### 3.5 Configure 的写入规则

`Configure` 返回 `builder.Spec`，不返回 error；它对 `SystemPrompt` 也是直接覆盖。为不改签名，规则定为：

| `asm.Compaction` | 宿主的 `spec.Compaction` | 结果 |
|---|---|---|
| nil | 任意 | 保留宿主的设置 |
| 非 nil | nil | 用 preset 的 |
| 非 nil | 非 nil | 用 preset 的，覆盖宿主的；godoc 写明 |

## 4. 对 harness 用户的行为变化

签名不变，但下面这些行为会变：

1. **超长后的恢复更保守**：持久运行中，或者已经向调用方输出过内容时，不再压缩重试，直接返回原错误。这修正了现有实现与其注释不符的问题。
2. **摘要失败时**：说明里只写错误类别，不再带供应方原文；可重试的错误会多请求一次摘要；任何预算停止都会中止运行，不再退化成省略说明。
3. **目标锚点**（`contextpolicy.AnchorMessage`）不再被压掉。
4. **摘要格式**：待办和停滞提示改放在 `[附注]` 标记之后。依赖摘要原文格式的外部解析需要调整。
5. **钩子名字与位置**：PreStep 钩子名由 `<作用域>/compact/pre-step` 改为 `compaction`，Owner 为 goagent。它的位置从组件在列表中的顺序，改为排在所有 PreStep 钩子之后（builder 在 `Build` 时追加），这样压缩看到的是其他钩子改完之后的对话。prompt-submit、plan restore、loop-detect 因此看到的是未压缩的对话，loop-detect 的检测窗口不再被摘要截断。恢复钩子排在 `RetryTransient` 之后。两者不会抢同一个错误：按错误文本识别的超长错误只设 `ShouldCompress`；按状态码 413 识别的，`ProviderError.Retryable()` 在状态码非 0 时返回 false（`llm/provider_error.go:91`）。会话授权按 `HookSpec.Name` 持久化，但只作用于工具管线的调用前钩子（`tools/pipeline_grants.go`），压缩钩子改名不影响授权。
6. **在途的持久运行**：恢复会失败，原因有两处，按 Clean Break 原则都不做兼容：
   - builder 的 `hookIntent` 是全部 PreStep 钩子 `name@version` 的列表。删掉组件钩子、追加 `compaction`，整个列表都变了；同一组件后续钩子的 `#n` 后缀也会前移。恢复时报意图不符。
   - 组件 `Version` 由 2 升到 3，进入装配清单摘要，`PinManifest`（`preset/build.go:608`）恢复时返回 `ErrManifestChanged`。父 Agent 的清单含子 Agent 的摘要（`subagent.go:150`），父 Agent 的在途运行同样受影响。

   CHANGELOG 写明：升级前跑完或放弃全部在途持久运行。
7. 估算会把图片算进去。原来没算图片，带图的对话会更早触发压缩。
8. **旧格式摘要**：已落盘的会话里，旧摘要的待办（`当前待办：`）和停滞提示没有 `[附注]` 标记，升级后第一次压缩会把它们当成摘要正文交给摘要模型。只发生一次，之后的摘要都是新格式。
9. **摘要失败说明里的工具错误**：`omitted()` 会列出工具错误签名，最多 20 条，每条错误信息截到 200 字符。这些错误本来就在对话里、主模型已经看过，不算新的外泄；供应方返回给摘要请求的错误原文不再出现。
10. **持久运行遇到超长错误直接失败**：恢复压缩在持久运行中不做，只能靠 PreStep 的预防性压缩兜底，`MaxTokens` 要比模型上下文窗口留足余量。
11. **计划的保留形式**：不再生成 `[已获批的计划]` 用户消息，改为保留最近一次模式切换的调用与结果；过长的计划被截断；切换所在 assistant 消息有其他调用时，正文与提供方状态不保留。已落盘会话里的旧计划消息按普通用户消息处理。

## 5. 测试与验证

- harness 的 `compaction_test.go`、`compaction_stream_test.go`、`c_test.go` 改为经 `Build`/`Configure` 后跑 builder Agent 来断言，不再直接构造 `compactor`。现有用例按行为逐条迁移：计划保留、待办附注、旧待办不进入新摘要、停滞提示计数、流式摘要、取消与预算耗尽、空摘要退化。
- 迁移时的注意点：
  - `SkipsSummaryOnlySpan` 的阈值按旧语义写，goagent 的 limit 是 `KeepTokens/2`，要重算，保证它仍测“只有旧摘要的区间不请求摘要”。另补“区间只有旧摘要加一次切换”的用例。
  - `KeepsApprovedPlan` 里对 `transcriptClose+"摘要不超过 20 字"` 和对话定界格式的断言删掉（提示词已按 2-1 换成 goagent 的），保留“连续压缩两次切换只有一份、位置不变”的断言。
  - 两处泄漏断言（`摘要生成失败（503）`、`tc.want.Error()`）反过来写成不出现原文；取消与预算耗尽仍中止，预算断言改用 `budget.IsBudgetStop`。
  - 停滞计数走真实的 Annotate 加 `IsSummary` 路径，连续压缩三次断言 2、3，改文件后清零；保留“附注不回传给摘要模型”的断言。
  - `c_test.go` 与 `planning_test.go` 里引用 `summaryPrefix`、`planPrefix` 等被删符号的地方一并改。
- 新增：
  - 持久运行和 `Emitted` 时不做恢复压缩；失败说明里不出现错误原文；目标锚点保留。
  - 持久运行里压缩后重放，摘要模型调用次数为 0。
  - 超长错误（文本识别与 413 两种）触发压缩，不被 `RetryTransient` 消耗额度。
  - 压缩后重建 Agent，plan 模式仍为 exited；获批退出后又进入，压缩后仍为 entered（第 3.4 节）。
  - 以 `[已获批的计划]` 开头的用户文本不算计划；超长计划被截断，切换占用的预算从用户原话中扣除；截断落在多字节字符中间时退回到字符边界，预算为 0 时只留截断标记，参数不转义 HTML 字符；单调用的切换消息连同推理与提供方状态原样保留，派生消息保留推理、过长时截断；上次保留的切换不计入停滞。
  - `Configure` 三种情形的表驱动测试（第 3.5 节）。
  - 带压缩组件的子 Agent 能 `Build`（第 3.3 节）。
  - 组件 Version 进入 `Identity()`。
  - 旧格式摘要升级后第一次压缩的行为（第 4 节第 8 条）；摘要正文含 `[附注]` 时的截断行为（第 3.2 节）。
- 变异各跑一次，确认测试都能抓到：去掉切换保留；不区分切换成功与否；去掉计划截断；切换不占预算；保留同一消息里的其他调用；去掉字符边界回退；改回转义 HTML；不整条保留单调用消息；派生消息不带推理；推理不截断；停滞计数算入保留的切换；去掉 Annotate 中的停滞计数；去掉 Annotate 中的待办。
- 在 harness 里跑 `go vet`、`go test -race ./...`；用临时 go.work 对比 goagent-examples 和 oncall-agent 的编译与测试结果，与改动前一致。

## 6. 裁决

owner 裁决：三项均取推荐，即 1-1、2-1、3-1。

1. **Keep 能否返回区间里没有的消息？** godoc 写的是从区间里“挑选”消息原样保留；harness 的计划消息是由工具调用和结果拼出来的新消息。
   - 1：goagent 只改 godoc，写明 Keep 可以返回由区间派生的消息（文档改动，不是 API 变更）。复审后计划改为保留切换的调用与结果（第 3.4 节），派生的是只含一次调用、参数与推理可能被截断的 assistant 消息，godoc 相应写明。
   - 2：harness 不经 Keep 保留计划，改由 `planMode.restore` 在每步补回计划。
   - 推荐 1：改动最小，`contextpolicy.compact` 本来就不检查 Keep 的返回值是否出自区间。
2. **摘要提示词用哪套？**
   - 1：沿用 goagent 默认提示词（多一句“旧摘要须并入新摘要”），harness 把“文件路径、命令”放进 `Instructions` 的固定前缀。
   - 2：harness 用 `Prompts.SystemPrompt` 保留自己的原文。
   - 推荐 1：两套提示词只差这两处，没必要维护两份。
3. **代码放在哪个分支？** harness 是独立仓库。
   - 1：harness 从 main 开 `refactor/compaction-on-contextpolicy` 分支，本地提交，推送和发版由 owner 决定。本文档和审计文档的更新留在 goagent 当前分支。
   - 2：等 goagent 当前分支合并发版后再动 harness。
   - 推荐 1：harness 不需要新版 goagent，两边互不阻塞。
