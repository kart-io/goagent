# 裸工具的调用时检查

状态：已裁决（2026-12-16，Q1 选 3、Q2 选 1、Q3 选 1、Q4 选 2，见第 6 节），已实现，与本文设计的差异见第 8 节。依据 [ADR 0001](../architecture/adr/0001-agent-architecture-evolution.md) 第 5 项（5A 第二项），缺口记录见 [current-state.md](../architecture/current-state.md#裸工具)。

## 1. 问题

裸工具指没有注册到 `tools.Dispatcher`、直接交给 builder Agent 的工具。审计时，它在 `builder/configurable_agent.go:220` 的 `callTool` 里只扣根预算，然后直接 `Invoke`；现在的行为见第 8 节。

和 Dispatcher 工具相比，它在调用时少了三项检查：

| 检查 | Dispatcher 工具 | 裸工具 |
|------|-----------------|--------|
| 调用时重查 `AuthorityScope`（`tools/dispatcher_admission.go:191`） | 有 | 无，只在交给模型前查一次（`tools/exposure.go:43`） |
| 结果带 `UntrustedOutput` 或 `trust=untrusted` 时记污点（`dispatcher_admission.go:268`） | 有 | 无，声明被忽略 |
| 运行已有污点时，调用非只读工具要审批（`dispatcher_admission.go:196`） | 有 | 无 |

后两项合起来构成一条绕行路径：一个 `UntrustedOutput` 的裸工具（如抓网页）把外部内容带进上下文，但没有留下污点，之后 Dispatcher 里的高风险工具也就不会因此要求审批。这是本设计要堵的主要缺口。

第一项的实际收益有限。ctx 里的 `AuthorityScope` 不可变，嵌套绑定只能收窄（`interfaces/authority.go:328`），一轮之内只有 `ExpiresAtUnix` 会随时间失效，比如同一批次里前面的慢工具把时间推过期限。补上它属于纵深防御。

审计原文“被吊销的复查”不准确：`AuthorityScope` 没有吊销机制，代码里的 `RevokeGrants` 撤销的是 Dispatcher Pipeline 的会话授权（`tools/pipeline_grants.go:305`），和裸工具无关。实现时一并改正 `current-state.md`。

### 已核实的范围

- 工具执行只有一个入口：`tool_events.go` 的 `invoke` 闭包 → `invokeToolCall` → `callTool`。流式循环、并发批次、direct-return 都走它；`llm` 包不直接调用工具。
- 模型请求未提供的工具名，在 `prepareToolCalls` 就被拒绝，不会到达 `callTool`。
- 持久执行要求每个工具声明 `DurableCalls`（`builder/durable_turn.go:303`）。
- `multiagent.HandoffTools` 返回的工具对 builder 而言就是裸工具，元数据为零值，即非只读。
- `isDispatchedTool` 能穿过 `middleware.Wrap` 识别 Dispatcher 工具，但目前没有测试固定这一行为。

## 2. 方案比较

| 方案 | 安全收益 | 破坏性 | 复杂度 |
|------|----------|--------|--------|
| **A. 调用时补最小检查**（推荐） | 堵住污点绕行；调用时重查过期 | 无 API 签名变化；只在“已过期”或“已有污点且调用非只读裸工具”时行为变严 | 低：tools 新增一个导出函数，`callTool` 改一行 |
| B. builder 自动把裸工具包进内部 Dispatcher | 最高，获得完整 Layer 2 | 结果形状、预算、事件都会变；builder 要隐式创建 Dispatcher，和“宿主拥有资源”冲突 | 高 |
| C. 禁止裸工具 | 消除缺口 | `Spec.Tools` 语义变化，`HandoffTools` 和多个示例要重写 | 中高 |
| D. 只写文档 | 无 | 无 | 最低，但挡不住绕行 |

需要完整治理的宿主已经有 `execution.NewGovernedSpec`，它拒绝混入裸工具。所以 B、C 的收益可以由宿主按需获得，不必现在强推。

## 3. 设计（方案 A）

### 3.1 接口

在 `tools`（第 4 层）新增一个导出函数，builder（第 5 层）向下导入，分层不变：

```go
// UngovernedPolicy configures InvokeUngoverned. The zero value is the strict
// default: a tool that is not ReadOnly is denied once the run is tainted.
type UngovernedPolicy struct {
	// AllowAfterTaint lets tools that are not ReadOnly run after the run
	// has been tainted.
	AllowAfterTaint bool
}

// InvokeUngoverned invokes a tool that is not behind a Dispatcher with the
// call-time checks the Dispatcher would apply ...
func InvokeUngoverned(ctx context.Context, t interfaces.Tool, in *interfaces.ToolInput, policy UngovernedPolicy) (*interfaces.ToolOutput, error)
```

builder 在 `LoopConfig` 新增 `AllowTaintedUngovernedCalls bool`，原样传给 `UngovernedPolicy.AllowAfterTaint`。零值是拒绝，宿主要放行必须显式打开。放行时只是不拦，污点照常记录，Dispatcher 工具的污点审批也照常生效。

不单独导出 `checkAuthorityScope`，避免调用方只做一半检查。函数复用 tools 包里已有的私有实现，不复制逻辑。

### 3.2 流程

```mermaid
flowchart TD
    A[callTool] --> B{isDispatchedTool?}
    B -- 是 --> C[tool.Invoke，Dispatcher 自己检查]
    B -- 否 --> E[InvokeUngoverned]
    E --> F{checkAuthorityScope 拒绝?}
    F -- 是 --> X[PermissionDenied]
    F -- 否 --> G{已有污点 且 工具非只读 且 未开 AllowAfterTaint?}
    G -- 是 --> X
    G -- 否 --> D[ReserveTool 扣根预算]
    D --> H[t.Invoke]
    H --> I{成功 且 UntrustedOutput 或 trust=untrusted?}
    I -- 是 --> J[AddTaint tool:名称 / source:来源]
    I -- 否 --> K[返回结果]
    J --> K
```

要点：

- 元数据取 `interfaces.DescribeTool(t)` 再经 `governedMetadata`。`AuthorizeExposure` 对裸工具只取 `DescribeTool`，两者对 `Remote` 工具的风险等级不同，见第 8 节。
- `Remote` 工具按 Dispatcher 的默认规则处理：直接调用现有的 `governedMetadata(meta, nil, name)`（`tools/dispatcher.go:290`），视为 `DangerHigh`、非只读、`UntrustedOutput`。
- 拒绝返回 `KindPermissionDenied`，与 Dispatcher 的 `authDenied` 相同。之后的处理沿用现有路径：开了 `ToolErrorFeedback` 就作为拒绝结果喂回模型（`builder/tool_events.go:575`），否则中止本轮。
- 污点只记在 ctx 绑定的 `UnifiedState` 上；没有绑定就不跟踪，与 `runTaint` 相同。
- 并发批次中多个裸工具同时写污点，`UnifiedState.AddTaint` 自带锁，不需要额外同步（实现时用 `-race` 确认）。
- 预算改由 `InvokeUngoverned` 在两项检查通过之后扣，与 Dispatcher 先授权再预留的顺序一致，被拒的调用不消耗工具额度。builder 不再自己扣。

### 3.3 不做的事

- 不给裸工具加审批通道。裸工具没有审批所需的执行键和日志；需要审批就注册到 Dispatcher。
- 不做带参数的授权 Provider 裁决。Provider 属于 `DispatchConfig`，裸工具没有。
- “裸工具自报 `DurableCalls` 时预算键每次随机，崩溃重放会重复扣额度”（现位于 `tools/ungoverned.go` 的 `ReserveTool`）是另一个问题，单独登记，不在本次范围内。

## 4. 影响

- **公开 API**：`tools` 新增 `InvokeUngoverned` 与 `UngovernedPolicy`，`builder.LoopConfig` 新增一个字段，都属于加法。
- **行为变化**（稳定包 builder，记入 `CHANGELOG.md` 行为变更）：
  - ctx 绑定的 `AuthorityScope` 在调用时已过期 → 裸工具被拒。
  - 运行已有污点后调用非只读裸工具 → 默认被拒，`LoopConfig.AllowTaintedUngovernedCalls` 可放行。包括 `HandoffTools`，因为它的元数据是非只读。
  - `UntrustedOutput` 裸工具的结果现在会留下污点，之后 Dispatcher 的非只读工具会要求审批。
- **没有 scope、也没有不可信来源的宿主**：行为不变。
- **下游**：
  - goagent-harness、goagent-contrib：生产路径都用 Dispatcher，不受影响（`preset/build.go:508`、`management/examples/host/main.go:89`）。
  - goagent-examples：裸工具示例（`orchestration/plugin`、`ops/scoped-lookup`、`live/delegation`）不声明 `UntrustedOutput`，也不绑定会过期的 scope，预计不受影响；实现时用临时 go.work 编译并跑一遍确认。

## 5. 测试

先提交固定现状的测试，再改实现，让这些测试按预期翻转。全部表驱动。

| 用例 | 现状 | 改后 |
|------|------|------|
| scope 在交给模型后、调用前过期（注入 execscope 时钟） | 调用成功 | PermissionDenied |
| 直接调用 `callTool`，scope 不允许该工具 | 调用成功 | PermissionDenied |
| 裸工具声明 `UntrustedOutput` | 无污点 | `TaintedBy` 含 `tool:名称` |
| 裸工具结果带 `trust=untrusted` 和 `source` | 无污点 | 含 `tool:` 与 `source:` |
| 失败结果带不可信声明 | 无污点 | 仍无污点 |
| 已有污点 + 非只读裸工具 | 调用成功 | PermissionDenied |
| 已有污点 + 非只读裸工具 + `AllowTaintedUngovernedCalls` | 调用成功 | 调用成功，污点仍记录 |
| 已有污点 + 只读裸工具 | 调用成功 | 调用成功 |
| 已有污点 + `Remote` 自报只读 | 调用成功 | PermissionDenied |
| 裸工具留下污点后调用 Dispatcher 非只读工具 | 直接执行 | 进入污点审批 |
| Dispatcher 工具（含 `middleware.Wrap` 包装） | 不经过新检查 | 不经过新检查，污点不重复记 |
| 开启 `ToolErrorFeedback` 时被拒 | — | 拒绝结果喂回模型，本轮继续 |
| 无 scope、无污点 | 调用成功 | 调用成功，输出不变 |
| 多个裸工具并发 | — | `-race` 通过 |

另补 `isDispatchedTool` 的四种形态：裸工具、Dispatcher 工具、`Wrap(Dispatcher 工具)`、`Wrap(裸工具)`。

## 6. 裁决结果

| 问题 | 选择 | 落地 |
|------|------|------|
| Q1 已有污点时非只读裸工具怎么处理 | 3：加配置项由宿主选择 | `LoopConfig.AllowTaintedUngovernedCalls`，零值拒绝 |
| Q2 裸工具自报 `ReadOnly` 是否可信 | 1：可信，`Remote` 按 Dispatcher 默认规则 | 复用 `governedMetadata(meta, nil, name)` |
| Q3 导出形式 | 1：一个完整调用函数 | `tools.InvokeUngoverned` |
| Q4 禁止裸工具是否进路线图 | 2：登记为后续破坏性变更 | 见第 7 节 |

## 7. 后续工作（已登记，不在本次范围）

1. **禁止裸工具**（破坏性，实施前另写设计并报批）：`Spec.Tools` 只接受 Dispatcher 工具，`multiagent.HandoffTools` 改为经 Dispatcher 注册，示例同步改写。届时 `InvokeUngoverned` 与 `AllowTaintedUngovernedCalls` 随裸工具一起删除。
2. **裸工具自报 `DurableCalls` 时预算键随机**（`tools/ungoverned.go` 的 `ReserveTool`）：崩溃重放可能重复扣工具额度。目前是读代码的推断，先写复现测试确认。若第 1 项先落地，这个问题随裸工具一起消失。

## 8. 实现与设计的差异

1. **失败结果不吸收工具自带的 `trust` 标签**：Dispatcher 会把 `Success=false` 的结果转成错误，不会走到污点吸收；裸工具的失败结果原样交给模型。实现只在 `labelUntrusted` 真正打过标签时才吸收污点，否则失败结果自带的 `trust=untrusted` 也会留下污点。
2. **不可信结果返回打过标签的副本**：与 Dispatcher 一致，加 `trust=untrusted`、`tool=名称`，工具返回的原始对象不修改。
3. **预算移到检查之后扣**：原设计让 builder 先扣预算再调用 `InvokeUngoverned`，复审发现被拒的调用也会消耗额度，开了 `ToolErrorFeedback` 时模型反复重试会耗尽工具配额。改为 `InvokeUngoverned` 在检查通过后自己扣，builder 删掉原来的预留。
4. **交给模型前与调用时的元数据不同**：`AuthorizeExposure` 对裸工具只用 `DescribeTool`，没有套 `governedMetadata`，因为它同样处理被 `middleware.Wrap` 包装的 Dispatcher 工具，再套一次会让 `MetadataOverride` 失效。结果是作用域设了 `MaxRiskLevel` 时，自报低风险的 `Remote` 裸工具仍会展示给模型，调用时才被拒。这是从严方向的不一致，不影响安全。
5. **自定义包装须实现 `Unwrap`**：`isDispatchedTool` 沿 `Unwrap` 链识别 Dispatcher 工具。宿主自写的包装如果不实现 `Unwrap`，里面的 Dispatcher 工具会被当成裸工具：多扣一次预算，元数据为零值（非只读），有污点后被直接拒绝而不是进入审批。`middleware.Wrap` 实现了 `Unwrap`。另外，`middleware.Wrap` 不带中间件时原样返回工具，测试里的包装须至少给一个中间件。
6. **同一批并行调用受执行顺序影响**：先执行完的不可信工具留下污点后，同批后执行的非只读裸工具会被拒。这与 Dispatcher 在调用时检查污点的语义一致，第 5 节“多个裸工具并发”的测试因此只用只读工具。需要稳定结果的宿主应改用 Dispatcher。
