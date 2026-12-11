# 错误语义：分类、公开文本与失败工件

`errors` 包的 `IsFault`、`KindOf`、`IsRetryable`、`PublicMessage` 与 `core.FailureArtifact` 对同一个错误必须给出同一套结论，且框架交给模型或外部的文本不得包含任何底层 `Error()` 原文。本文定义唯一的分类算法、信息边界与持久化往返规则。

范围：本文约束“框架出口”表列出的出口。`tools/skill` 的加载错误文本、`mcp/remote`、`core/durable` 等待拒绝原因、交接工具的参数错误等其他出口另行处理，不在本批改动内。

## 问题

- `IsFault` 只要错误树中任意位置出现 `context.Canceled` 就判为非故障，`PublicMessage` 则逐分支判定；`Join(Canceled, 内部故障)`、`Join(not_found, 普通错误)` 两者结论相反。
- `PanicError` 没有 Kind，`KindOf` 穿过 `Unwrap` 取到 panic 值的 Kind；panic 值为 `Canceled` 时 `IsFault` 返回 false。
- `NewFailureArtifact` 把 `err.Error()` 原文写入 `Message`，该字段经 `StreamEvent`、交接工具结果、`PlanStep.Error` 交给外部和模型；恢复后的 `Err()` 又把原文当作 `*Error.Message`，丢失故障与可重试语义。
- durable 并行节点首次运行把 live 错误交给 `Merge`，恢复后交给重建错误，同一检查点上 `Merge` 看到的输入不同。
- `ToolErrorFeedback` 与流式 `error` 事件直接使用 `err.Error()`。

## 唯一分类器

`errors` 包内部函数 `classify(err)` 返回每条分支的判定结果（决策节点、有效 Kind、是否故障、是否可重试）。`IsFault`、`KindOf`、`IsKind`、`IsRetryable`、`PublicMessage` 全部由它派生，不再各自遍历错误树。

```mermaid
flowchart TD
    E[err] --> TOP{err == nil?}
    TOP -- 是 --> Z[KindOf 返回空串, 其余返回零值]
    TOP -- 否 --> N[当前节点]
    N --> NIL{子节点为 nil 接口或 typed-nil?}
    NIL -- 是 --> F1[分支: internal, 故障]
    NIL -- 否 --> D{显式故障声明?<br/>PanicError / 自定义 Fault /<br/>*Error.FaultFlag / As 投影}
    D -- 是 --> DD[以声明为准<br/>取消不能推翻<br/>无自身 Kind 时为 internal]
    D -- 否 --> K{有 Kind?<br/>Kinded 或 As 投影}
    K -- 是 --> C{至少一个子分支<br/>且全部为取消?}
    C -- 是 --> CC[分支: canceled, 非故障]
    C -- 否 --> KD[分支: Kind, DefaultFault]
    K -- 否 --> P{Public 或可见 ModelVisible?}
    P -- 是 --> PN[分支: internal, 非故障]
    P -- 否 --> U{可 Unwrap?}
    U -- 单个 --> N
    U -- 多个 --> M[逐个子分支递归]
    U -- 否 --> L{叶子}
    L -- Canceled 或自身 Is Canceled --> CC
    L -- DeadlineExceeded 或自身 Is Deadline --> T[分支: timeout, 故障, 可重试]
    L -- 其他 --> F1
```

规则：

1. 每条分支由最外层已分类节点决定，不再看其下更深的节点。节点已分类指：有显式故障声明、有 Kind、实现 `Public`、或实现 `ModelVisible` 且可见。
2. 显式故障声明：`*PanicError`、`*Error` 且 `FaultFlag != nil`、实现 `Fault` 的非 `*Error` 类型（含嵌入 `*Error` 的自定义类型）、经 `As` 投影得到的上述值。声明的结论不被取消推翻；有效 Kind 取节点自身 Kind，节点没有 Kind 时为 internal，不再向下查找。
3. 有 Kind 而无显式声明的节点：对其 `Unwrap` 得到的子树递归分类。至少有一个非 nil 子分支、且所有子分支的有效 Kind 都是 canceled 且非故障时，该分支降级为 canceled、非故障、不可重试（取消优先于 `Retry` 声明）；否则按 `Kind.DefaultFault()`。子树只用于这项判定，其中的文本不外出。
4. 只实现 `Public` 或可见 `ModelVisible` 的节点：非故障，有效 Kind 为 internal，可重试取其 `Retryable` 声明，没有则不可重试。同时带 Kind 的节点按第 3 条判故障，文本仍可取自 `Public`。
5. 未分类的包装（`%w`、自定义 `Unwrap() error`、`Unwrap() []error`）继续下钻；`nil` 子错误跳过。没有非 nil 子错误的节点按叶子处理。
6. 叶子：自身是 `context.Canceled`（含自身 `Is` 方法）为 canceled、非故障；自身是 `context.DeadlineExceeded`（含自身 `Is` 方法）为 timeout、故障、可重试；其他为 internal、故障。
7. 错误树内的子节点为 nil 接口、typed-nil 指针，或嵌入了 nil 错误语义值的结构体值（嵌入字段为实现 `error`、`Fault`、`Kinded`、`Retryable`、`Public`、`ModelVisible` 之一的指针或接口且为 nil，递归检查值类型的嵌入结构体）时按 internal 故障处理，分类器不调用其方法。外层自己重写了相应方法的这类类型同样按 nil 处理，这是保守取舍。顶层 `err == nil` 不属于此列：各函数返回零值，`KindOf` 返回空串。
8. 遍历按路径展开、不按节点去重：同一节点经多条路径到达时各算一次，叶子也计入节点数。深度上限 64、节点总数上限 4096，超限的节点按 internal 故障处理，宁可保守。已知取舍：钻石形 `Join` 即使只有少数不同节点也可能超限而被判为故障；超过 64 层 `%w` 包装的业务错误同样判为故障。这两种形状在正常代码中罕见，换来的是无需缓存、无需要求节点可比较。
9. `As` 投影：节点实现 `As(any) bool` 时，分别以 `*Kinded`、`*Fault`、`*Retryable` 为目标探测 Kind、故障声明与可重试声明。投影出的 `*Error` 仅在 `FaultFlag`/`Retry` 非 nil 时算显式声明。

由分支结果派生：

| 函数 | 规则 |
|---|---|
| `IsFault` | 任一分支为故障。取消分支不能掩盖其他分支。 |
| `KindOf` | 第一个故障分支的有效 Kind；无故障时第一个有效 Kind 不是 canceled 的分支；否则 canceled。nil 返回空串。 |
| `IsKind` | `KindOf(err) == kind`（定义不变，随 `KindOf` 变化）。 |
| `IsRetryable` | 所有分支都可重试。分支可重试取其决策节点的显式声明（`*Error.Retry`、非 `*Error` 的 `Retryable`、投影），否则取有效 Kind 的 `DefaultRetryable()`；按第 3 条降级为 canceled 的分支与 canceled 叶子不可重试。 |

典型结果：

| 错误 | IsFault | KindOf | IsRetryable |
|---|---|---|---|
| `Wrap(ctx.Err(), KindInternal)`，ctx 已取消 | false | canceled | false |
| `Wrap(Canceled, KindUnavailable)` | false | canceled | false |
| `&Error{Kind: internal, FaultFlag: &true, Err: Canceled}` | true | internal | false |
| `NewPanicError(op, Canceled)` | true | internal | false |
| `NewPanicError(op, New(KindNotFound, …))` | true | internal | false |
| `Join(Canceled, New(KindInternal, …))` | true | internal | false |
| `Join(New(KindNotFound, …), fmt.Errorf(…))` | true | internal | false |
| `Join(Canceled, New(KindNotFound, …))` | false | not_found | false |
| `Join(New(KindRateLimited, …), New(KindUnavailable, …))` | true | unavailable | true |
| `Join(Canceled, New(KindRateLimited, …))` | false | rate_limited | false |
| `Wrap(Join(Canceled, New(KindNotFound, …)), KindInternal)` | true | internal | false |
| `&Error{Kind: unavailable, Retry: &true, Err: Canceled}` | false | canceled | false |
| `&Error{Kind: internal, FaultFlag: &false}` 包装 `Canceled` | false | internal | false |
| `Join(New(KindInvalidInput, …), 普通错误)`（skill 加载） | true | internal | false |

## 信息边界

| 文本 | 用途 | 规则 |
|---|---|---|
| `Error()` | 本进程诊断：日志、`execution.Report`、宿主代码 | 框架不把它交给模型或外部 |
| `PublicMessage(err)` | 外部调用方与模型 | 唯一安全文本，见下 |
| `ModelMessage(err)` | 参数纠错 | 不变，仍只取 `ModelVisible` |

`PublicMessage`：

- 整体故障：在故障分支的决策节点中取第一个 `Public` 文本，没有则返回 `"internal error"`。不取 `ModelVisible`（它只承诺对模型可见，用于参数纠错），也不从非故障分支取文本，避免故障被 "not found" 一类文案掩盖。
- 整体非故障：在所有决策节点中依次取 `Public`、可见 `ModelVisible`、`*Error.Message`，都没有则返回 `KindOf(err)` 的名字。`*Error.Message` 只在该节点自身声明非故障时可取：`FaultFlag` 为 false，或无 `FaultFlag` 且自身 Kind 默认非故障。按第 3 条由取消降级的节点不取其任何文本（`Public`、`ModelVisible`、`Message` 都是作者为原 Kind 写的），只返回 `"canceled"`。

离开进程的错误文本只有四类，全部由作者显式声明可公开：`Public` 文本、可见 `ModelVisible` 文本、非故障 Kind 的 `*Error.Message`、验收探针的 `AcceptanceResult.Reason`。这些文本不得拼接 DSN、文件路径、IP、凭据或上游原始响应；需要引用地址时用 `RedactURL`。

框架出口：

| 出口 | 文本 |
|---|---|
| `FailureArtifact.Message`（流式 `branch_end`、检查点、交接工具结果、`PlanStep.Error`） | `PublicMessage(err)` |
| `ToolErrorFeedback` 交给模型的工具结果 | `工具执行失败（<KindOf>[，可重试]）：<PublicMessage>` |
| `builder.AgentEvent.Message`（JSON 字段 `error`） | `PublicMessage(err)`；`AgentEvent.Error` 仍是原错误，供本进程使用 |
| `examples/multi-agent-patterns` 写入对话的成员失败 | `PublicMessage(r.Err)`（非 durable 并行拿到的是 live 错误） |

`ToolErrorFeedback` 保留 Kind 与可重试提示，模型在看不到原文时仍能区分"重试"与"换工具"。公开文本与 Kind 名相同时省略冒号后的部分，即 `工具执行失败（not_found）`。

## PanicError

`*PanicError` 新增 `ErrorKind() Kind`，恒为 `KindInternal`；`IsFault()` 恒为 true，属于显式声明，不被取消推翻。保留 `Unwrap`：`errors.Is/As` 仍能取到 panic 值用于诊断与重抛识别，但分类不再穿过它。

## FailureArtifact

```go
type FailureArtifact struct {
    Branch    string `json:"branch"`
    Code      string `json:"code"`
    Message   string `json:"message"`
    Attempt   int    `json:"attempt"`
    Expected  bool   `json:"expected,omitzero"`
    Retryable bool   `json:"retryable,omitzero"`
    Public    bool   `json:"public,omitzero"`
}
```

- `NewFailureArtifact(branch, err, attempt)`：`Code = KindOf(err)`、`Message = PublicMessage(err)`、`Expected = !IsFault(err)`、`Retryable = IsRetryable(err)`、`Public = true`。不保存 `err.Error()`；诊断原文由调用方在本进程记录。原先按 `errors.Is` 覆盖 Code 的逻辑删除，由分类器统一给出。
- `Err()` 返回 core 包内部类型，实现 `Kinded`、`Fault`、`Public`、`Retryable`；`Error()` 与公开文本都是 `Message`；`Public` 为假时两者都是 `"internal error"`。
- `err == nil` 是调用方错误：`Code` 为空串，durable 并行写入检查点前的 `Code` 校验会拒绝它。
- 往返不变式：对任意非 nil 错误 `err`，`a := NewFailureArtifact(b, err, n)`，`a.Err()` 以及 `a` 经 JSON 编解码后的 `Err()`，其 `IsFault`、`KindOf`、`IsRetryable`、`PublicMessage` 都与 `err` 相同。
- `Expected` 取反向语义：零值即故障。升级前写入的检查点没有该字段，恢复后一律按故障处理，旧的非故障失败（如取消、业务拒绝）因此被当作故障，CHANGELOG 记录这一点。
- `Public` 标记 `Message` 来自 `PublicMessage`，只有构造函数会置真。升级前的检查点没有该字段，其 `Message` 是 `err.Error()` 原文，解码（`UnmarshalJSONFrom`）时即把它替换为 `"internal error"`，恢复出的 `BranchResult.Failure`、`StepFailure.Failure` 等字段因此不含原文；恢复错误对手工构造而未置 `Public` 的工件同样只给出 `"internal error"`。安全性由字段结构保证，不依赖排空在途运行。未置 `Public` 而 `Expected` 为真的工件（只可能手工构造）仍按非故障分类，公开文本为 `"internal error"`。

使用点：

- `workflow` durable 并行：`Merge` 收到的失败分支错误一律是 `branchError(name, failure.Err())`，首次运行与恢复后一致；节点整体失败时返回的错误（`failureError`）在同一进程内仍用 live 错误，保留 `errors.Is` 哨兵识别。`BranchResult` 只有一个 `Err` 字段，因此 `failureError` 改为另收按分支下标索引的 live 错误（`map[int]error`），有 live 错误的分支用它，恢复的分支用重建错误。非 durable 并行不变。
- `workflow` 计划复核驳回：改为 `NewFailureArtifact(stepID, New(KindRejected, "复核未通过："+结论), attempt)`，属于非故障业务结论。
- 计划步骤失败写入 `PlanStep.Error` 的是公开文本；缺少失败工件时的回退构造保持 `Expected` 与 `Public` 零值，即故障且只给出 `"internal error"`，不再引用 `PlanStep.Error`。
- `multiagent` 交接工具把成员失败的 `PublicMessage(f.Err())` 交给监督模型；输出字段不变，不新增 `expected`/`retryable`。

## errors.Is / errors.As 的保留范围

- 本进程路径完整保留：非 durable 并行的 `BranchResult.Err`、durable 节点整体失败错误、成员运行错误、`execution.Report`、`AgentEvent.Error`。
- 跨持久化边界只保证 Kind、故障、可重试、公开文本四项；哨兵身份不跨持久化保留。恢复后用 `errors.IsKind`、`errors.IsFault`、`errors.IsRetryable`、`errors.PublicMessage` 判断。框架的 `ErrBranchCanceled` 由未持久化的取消分支直接携带，不受影响。不引入全局哨兵注册表。

## 兼容性

按仓库零兼容原则直接替换，记录在 `CHANGELOG.md`：

- `KindOf`/`IsKind`/`IsFault`/`IsRetryable`/`PublicMessage` 对上表所列组合的结论改变。其中：含取消的 `Join` 里的故障分支不再被取消掩盖，`execution.Report` 会上报它；`Join(业务错误, 普通错误)` 的 `KindOf` 从业务 Kind 变为 internal，影响 `tools/skill` 的加载错误分类与 `workflow` 计划的冲突判定；`builder` 的 `ToolAttempt.Code` 会出现 canceled、internal 取值。
- 同一节点同时实现 `Public` 与 `Fault` 时，以 `Fault` 声明为准：`IsFault` 返回 true 的公开错误由非故障变为故障，`PublicMessage` 仍返回其 `Public` 文本。
- 故障错误的 `PublicMessage` 不再返回可见 `ModelVisible` 文本。
- `PanicError` 的 Kind 固定为 internal。
- `FailureArtifact` 新增 `Expected`、`Retryable`、`Public` 三个字段，`Message` 改为公开文本，升级前检查点的 `Message` 解码时替换为 `"internal error"`，`Err()` 返回的具体类型改变；以 `errors.As(*errors.Error)` 判断恢复错误的代码需改用分类函数。
- durable 并行 `Merge` 的失败分支错误在首次运行时也不再携带哨兵身份。
- `ToolErrorFeedback` 与 `AgentEvent.Message` 不再包含原始错误文本。

## 测试

全部为表驱动测试：

1. 分类器：上文典型结果表及多层 `%w`、自定义 `Unwrap() []error`、As 投影的 `FaultFlag=false`、Public 带 internal Kind、typed-nil、DeadlineExceeded 叶子、自引用 `Unwrap`、钻石形 `Join`（不死循环、不爆内存），逐项断言四个函数。
2. FailureArtifact：对分类器表中每个错误验证往返不变式（`Err()` 与 JSON 往返），断言 JSON 不含 `Error()` 原文；旧格式 JSON 恢复为故障，且 `Error()`、`PublicMessage` 都不含旧 `message` 原文；带 `Public` 文案的故障往返后文案不变。
3. workflow：durable `Merge` 首次运行与恢复收到的错误等价；节点整体失败错误仍匹配原哨兵；复核驳回为 rejected、非故障；`PlanStep.Error` 不含原文。
4. multiagent：成员失败结果中只有公开文本。
5. builder：`ToolErrorFeedback` 对未分类故障、带公开文案的非故障、可重试故障的输出；panic、预算停止、等待仍不反馈。流式 `error` 事件的 `Message` 为公开文本。
6. 泄漏回归：错误树中放入 DSN、内网 IP、文件路径与 token，断言上述所有出口都不包含这些片段。

## 已知遗留

以下问题在本批范围外，留待后续批次：

- 工具错误反馈对故障会出现重复文案，如 `工具执行失败（internal）：internal error`，后续统一优化反馈文案。
- `FailureArtifact` 解码遇到类型不匹配时，错误信息带内部类型名 `core.plain`。
- JSON `null` 解码进值类型 `FailureArtifact` 得到 `Message` 为 `"internal error"`、其余字段为零值；解码进 `*FailureArtifact` 时仍为 nil。
- D4-2：`tools/skill/tool.go` 第 110、114 行在 `Join` 下的 `errors.Is` 判断，`core/durable/interrupt.go:100`，`mcp/remote`，`multiagent/handoff_tools.go:122`。
