# 多 Agent 预置模式

[English](MULTI_AGENT_PATTERNS.md) | [中文](MULTI_AGENT_PATTERNS_CN.md)

`multiagent` 包在 `workflow` 之上提供三个图构造器（`Sequential`、`Loop`、`RouterSupervisor`）、并行组合件 `ParallelStep`、结构化交接与子代理隔离（`HandoffPacket`、`IsolateMember`、`IsolatedStep`、`HandoffTools`）。构造器返回未编译的 `*workflow.Graph[T]`，宿主自己选择 `Compile` 或 `CompileDurable`，持久语义直接继承 `workflow`。本包不新增运行时、调度器或消息投递。

图起止和路由完成标识统一导入 `github.com/kart-io/goagent/constants`，使用 `WorkflowStart`、`WorkflowEnd` 和 `MultiagentFinish`；原 `workflow.START/END` 与 `multiagent.Finish` 入口已删除。

本包与 v0.17 删除的旧 `multiagent` 同名，但 API 与语义不兼容，旧代码不能直接迁移。设计依据见多 Agent 预置模式设计，离线示例见 [`examples/multi-agent-patterns`](../../examples/multi-agent-patterns/README.md)。`goagent-examples` 仓库的 `advanced/multi-agent-*` 四个示例演示手写拓扑，本包演示预置模式。

## 选择模式

| 场景 | 模式 | 要点 |
|---|---|---|
| S1 工单分流 | `RouterSupervisor` + 类型化 `Next` | 宿主路由读取分流 Step 写回的结构化路由结论；`MaxRounds` 限制成员执行次数 |
| S3 多源并行查询 | `Sequential` 中放 `ParallelStep` | `Clone` 深拷贝 T，`Merge` 接收含失败分支在内的全部 `[]workflow.BranchResult[T]` |
| S4 固定流水线 | `Sequential` + `AgentStep` | 类型化状态；`out` 返回错误即节点失败 |
| S5 高风险操作审批 | `RouterSupervisor`，退款成员为自定义 `Step.Run` | 登记 → 审核 → 执行分段，每段由持久操作固定 |
| S6 向客户追问 | 自定义 `Step.Run` 内 `durable.Await[T]` | 格式校验放进 validate |
| S7 复杂咨询由模型委派 | `HandoffTools` | 主 Agent 传结构化 `HandoffPacket` 给隔离的专家成员 |
| S8 超限转人工 | `MaxRounds` / `MaxIterations` | 返回 `workflow.ErrWorkflowMaxSteps`，换运行 ID 与新根预算 |
| S9 判断无效转人工 | `RouterConfig.Fallback`、`LoopConfig.Fallback` | 路由无效时执行兜底 Step 后结束 |

两种 Supervisor 的取舍：`RouterSupervisor` 的每一步都是图节点，有节点检查点、可列入 `ApprovalNodes`、步数有硬上限，路由由宿主代码决定；`HandoffTools` 把成员做成接收结构化 `HandoffPacket` 的隔离模型工具，自动按 `ParentScope ∩ RoleScope ∩ DelegatedScope` 收窄权限，灵活但受 Agent 的 `MaxIterations`、成员链不重复规则与根预算约束，成员调用不是图节点，不能经 `ApprovalNodes` 单独审批。

## 状态设计

一张图只有一个状态类型 T。持久图首次执行也会对状态做 JSON 往返，并行分支的输出在 `Merge` 前同样经过 JSON 往返，因此 T 只用导出字段，不放 `any` 内的具体类型、依赖指针身份的数据，或数字类型会被改变的值。

所有步骤统一使用宿主自定义的类型化状态 T（或 `HandoffPacket`）搭配 `AgentStep`。`AgentStep` 的 `in`、`out`，以及 `Until`、`Next`、`Merge` 都必须是纯函数：它们会在恢复后重复执行，`in` 的结果还进入模型请求意图。需要模型判断的逻辑放进 Step，由路由读取 Step 写回状态的结果。

## 步数与轮数上限

| 模式 | `MaxSteps` |
|---|---|
| Sequential | 步数 n |
| Loop | `MaxIterations × n` |
| RouterSupervisor | `2 × MaxRounds + 1` |

每个 `ParallelStep` 计 1 步。`MaxSteps` 由构造器计算，`cfg.MaxSteps` 必须为 0；`cfg.MaxConcurrency` 照常传给并行节点。构造器返回的图只应直接编译：继续 `AddNode` 不会报错，但步数上限不再准确。

执行器只为节点计步，路由不计步，最后一个允许的节点执行后仍会路由，路由到 `END` 即成功：

- Loop 第 `MaxIterations` 轮结束时 `Until` 为真，正常结束；为假时返回 `workflow.ErrWorkflowMaxSteps`。
- Router 第 `MaxRounds` 次成员执行后 Supervisor 还会再执行一次（再发一次模型请求）：返回 `FINISH` 正常结束，选择成员返回 `workflow.ErrWorkflowMaxSteps`。
- Fallback 不增加步数：Router 的 Fallback 占用一次成员轮数，Loop 的 Fallback 占用下一轮第一步的位置。最后一次判断无效时，配置了 Fallback 返回 `workflow.ErrWorkflowMaxSteps`（与超限同样转人工），没有配置返回 `multiagent.ErrInvalidRoute`。
- 需要“固定跑 N 轮后正常结束”时，在 T 中记录轮数，由 `Until` 判断。

超限转人工（S8）：持久运行返回 `workflow.ErrWorkflowMaxSteps` 后，检查点停在 `Next == MaxSteps`，同一运行 ID 再 `Run` 仍报错。转人工或重新处理时使用新运行 ID，并为它创建新的根预算：原根预算的用量不会因换运行 ID 而重置（单次运行内，持久图会继承已绑定根预算的 `RootKey` 作为根运行 ID，图内 Agent 不再因两者不同而报根预算冲突）。

```go
runID := ticketID + "/human-1"
c, err := budget.NewDurable(budget.Config{RootKey: runID, Version: "v1", MaxModelRequests: 30}, budgetStore)
if err != nil {
    return err
}
snap, err := graph.Run(budget.WithController(ctx, c), runID, initial, "")
```

## 路由失败与兜底

持久图提交节点输出后，恢复时用同一份已提交状态重新执行路由。`Next`、`Until` 是纯函数，无效输入每次恢复都得到同样的错误，所以兜底由包装路由完成，而不是靠重试：

- 自定义 `Next`、`Until` 判定输入无效时应包装 `multiagent.ErrInvalidRoute`。
- `GuardRoute` 依次：`Next` 返回包装 `ErrInvalidRoute` 的错误且配置了兜底时转兜底，其他错误原样返回；`FINISH` 映射为 `END`；不在成员集合中的名字（Supervisor 名、兜底名、`"__end__"`）按无效处理；否则返回成员名。
- 兜底 Step 执行后结束，它收到的状态里有无效的那次输出，可据此转人工。没有配置兜底时，`ErrInvalidRoute` 对该运行 ID 是终态，换运行 ID 与新根预算重新处理。
- 本包不做“重问一次”：需要时写进 Supervisor Step 自身。

## 结构化交接（C4）与隔离（C5）

- **`HandoffPacket`**：承载不可变 `state.GoalAnchor`、`Artifacts`、`Decisions`、`RejectedPaths`、`OpenQuestions`、`DelegatedScope`、`Visited` 与 `MaxHops`（仅供宿主携带：框架不检查它，`HandoffTools` 会清零；`HandoffTools` 靠已访问链阻止回环）。`HandoffPacketFromLoopExhausted` 将 `*builder.LoopExhaustedError` 转为升级交接包。
- **`IsolationPolicy` 与 `IsolateMember`**：`Member` 内嵌 `IsolationPolicy`（`RoleScope`、`IsolateEnv`、`RevokeGrants`），`AgentStep` 与 `IsolatedStep` 使用同一类型。`AgentStep(name, factory, policy, in, out)` 强制调用方显式给出 `policy`（零值 `IsolationPolicy{}` 不额外收窄权限，但仍经 `IsolateMember` 把节点名追加到 `Principal.DelegationChain`），并支持继续叠加 `IsolatedStep` 做按状态动态收窄 `scopeOf`（不重复追加委托链）。
- **`IsolatedStep`**：用于自定义非 Agent 节点，或为 `AgentStep` 叠加按状态计算的动态 `scopeOf`。没有包装的自定义 `Step.Run` 沿用调用方的全部权限。见[隔离图节点](#隔离图节点)。

### `AgentStep` 与 `HandoffTools` 治理差异

| 维度 | `AgentStep`（图节点路径） | `HandoffTools`（工具委派路径） |
|---|---|---|
| `IsolationPolicy` | 构造时显式必填（允许零值），自动经 `IsolateMember` 执行 | `Member` 内嵌字段，自动经 `IsolateMember` 执行 |
| `Principal.DelegationChain` | 自动追加节点名（与 `HandoffTools` 一致） | 自动追加成员名 |
| `AuthorityScope` 收窄 | `ParentScope ∩ RoleScope`（叠加 `IsolatedStep` 时再交 `scopeOf(state)`） | `ParentScope ∩ RoleScope ∩ HandoffPacket.DelegatedScope` |
| 根预算要求 | 按宿主是否在 `ctx` 绑定预算（持久模型运行要求持久根预算） | 注册为 `ModelInvoking: true` 模型工具，调用时强制要求根预算 |
| 污点传播 | 经运行级污点上下文跨图步骤与检查点传递（并行分支收敛并入） | 随工具结果持久化并归并回父 Agent 状态 |
| 会话隔离 | `AgentFactory` 每次节点访问新建独立实例；`ctx` 已带会话 ID（如 `execution.Scope`）时，每次节点访问使用独立会话，看不到前面节点的对话（见[节点会话](#节点会话)） | 每次委派使用独立的成员会话，不继承父对话历史（见[成员会话](#成员会话)） |
| 节点级审批与中途中止 | 支持 `ApprovalNodes`、`durable.Await` 与 `graph.Resume` | 成员不是图节点，不走 `ApprovalNodes` |
| 运行中 `Handle` 控制（K-04） | 不支持（图经 `core.Runnable` 调用成员；人工介入请用 `ApprovalNodes` / `durable.Await`） | 不支持（工具委派经 `core.Runnable` 调用成员） |

### 接入自定义 Agent

`AgentFactory` 只要求成员返回 `*builder.AgentOutput`，不要求它由 `builder.Build` 创建。自研内核或其他框架的 Agent 包一层即可，同一个工厂可用于 `AgentStep` 与 `HandoffTools`：

```go
factory := func(context.Context) (tools.OwnedRunnable[any, *builder.AgentOutput], error) {
	return tools.OwnedRunnable[any, *builder.AgentOutput]{
		Runnable: core.NewRunnableFunc(func(ctx context.Context, in any) (*builder.AgentOutput, error) {
			text, err := kernel.Run(ctx, in) // 宿主自己的执行内核
			if err != nil {
				return nil, err
			}
			return &builder.AgentOutput{Result: text, Timestamp: time.Now()}, nil
		}),
		Close: func(context.Context) error { return nil }, // 必填；没有资源时返回 nil
	}, nil
}
```

工具授权、根预算计费、持久操作记录和污点上报由 Builder 的 Agent 在内部完成；自定义内核不经过它们时，须自行实现或复用 `tools.Dispatcher` 等组件。

### 节点会话

`ctx` 已带会话 ID 时，`AgentStep` 的每次节点访问有自己的会话 ID（前缀 `step-`）。持久图中由执行键与节点名派生，重试与恢复时不变；否则随机生成。`ctx` 没有会话 ID 时不生成。

- 节点之间只经图状态传递内容。节点要跨循环或跨运行保留对话时，设置 `Identity.SessionID`；并行分支不能共用同一个会话。
- 缓存、溢写结果、A2A `contextId`、会话级审批授权与 `env.Observed` 都按节点会话区分。`env.Checkpointed` 仍按图会话归集改动。
- 前面的节点获得过共享记忆命名空间时，后面节点的记忆写工具被拒绝，抽取只取用户消息。该限制随图状态保存，恢复后仍有效；宿主把一次运行的输出送入另一次运行时，须自己继续传入共享授权。
- 配置了会话日志时，每次节点访问都会多出一个会话，由宿主清理。

### 隔离图节点

```go
review, err := multiagent.IsolatedStep(reviewStep, multiagent.IsolationPolicy{
    RoleScope:    interfaces.AuthorityScope{AllowedTools: []string{"order_query"}},
    RevokeGrants: revokeSessionGrants, // 可选
}, func(c Case) (interfaces.AuthorityScope, error) { return c.ReviewScope, nil }) // 可为 nil
```

- 节点的权限是 `ParentScope ∩ RoleScope ∩ scopeOf(state)`，调用方有 Principal 时，`Step.Name` 追加到 `Principal.DelegationChain`。兄弟节点互不继承权限与委托链，循环中重复访问也不累积。`scopeOf` 必须是纯函数，返回空范围表示不额外限制。
- `AuthorityScope` 由 `tools.Dispatcher` 检查，所以节点内 Agent 的工具必须来自 `Dispatcher.Tools()`。
- 节点的流关闭之后才执行清理，成功、失败、取消和 panic 时都会执行。清理出错时节点失败。
- 节点因 `durable.Await` 暂停时也会退出：环境被释放，恢复时重新调用 `IsolateEnv`。环境要跨暂停保留时，用 `workflow.DurableKey(ctx)` 作键，它在同一次节点访问内不变。暂停时清理失败，运行返回该错误而不是暂停；用同一运行 ID 重跑可回到暂停。
- 不能包装 `ParallelStep`，请分别包装各分支。图状态不会被复制，分支之间的状态隔离仍由 `ParallelConfig.Clone` 负责。

## 持久接入契约

`multiagent` 不能检查 Agent 内部的配置，以下要求由宿主满足。

**Agent 侧**：

- 每个 Agent 通过 `IdentityConfig.DurableScope` 设置稳定的非空 scope，日志键为“节点执行键 → `agent/<scope>` → 模型或工具操作键”。每个 Step 是独立节点，循环中每次访问的执行键包含步数，互不冲突。同一节点内第二次调用 Agent 必须换 scope。作用域规则见[原生编排：多 Agent 作用域与入口约束](NATIVE_ORCHESTRATION_CN.md#多-agent-作用域与入口约束)。
- 带工具时，模型客户端必须实现 `llm.ToolStreamClient`，工具必须经 `Dispatcher.Tools()` 包装；否则在模型调用前失败。
- 会话由 `AgentFactory` 每次新建。记忆、检索结果、当前时间、随机示例、render 等任何非确定性内容在恢复时变化，都会使已完成请求的意图不一致而报错，不会静默回放。

**模型请求中断**：模型请求默认只允许一次尝试。恢复时按日志记录处理：

| 发生了什么 | 记录 | 默认 | `LoopConfig.InterruptedModelResends: 2` |
|---|---|---|---|
| 请求发出后、终态落盘前崩溃（或终态保存失败） | pending（`ambiguous`） | 拒绝 | 尝试次数 < 3 时重发 |
| 运行 ctx 被取消 | failed（`canceled`） | 拒绝 | 尝试次数 < 3 时重发 |
| 错误链含 `context.DeadlineExceeded`（运行超时或根预算截止） | failed（`deadline`） | 拒绝 | 尝试次数 < 3 时重发 |
| 模型返回其他错误 | failed（`execution`） | 拒绝 | 拒绝 |

“拒绝”指节点以 `*durable.OperationError` 失败（`errors.Is(err, durable.ErrOperationAttention)`），同一运行 ID 无法继续。3 次是持久尝试次数，不是请求次数：每次尝试内 `HooksConfig.RequestErrorHooks` 还可原样重试，同一回合最多发出 `3 × (1 + maxRecoveries)` 个请求（`builder/model_resend_test.go` 的 `TestModelResendWithRequestRetries`）。模型客户端把超时包装成取消时，超时也会记为 canceled 并可能被重发。重发可能重复计费；开关在运行的整个生命周期内必须一致，否则恢复时报策略变更。deadline 与 execution 的分类见 `core/durable/operation_test.go`。

**持久并行中的 Agent 分支模型失败（K-03）**：`ParallelStep` / `AddParallel` 重跑失败分支时分支执行键保持不变。若某 Agent 分支在模型调用中记录了终态失败（如上游返回 503，记为 `failed/execution`），内核不会在后续重跑同一 `runID` 时自动重发模型请求，因此即使兄弟分支已成功，同一 `runID` 再次运行仍会返回 `durable.ErrOperationAttention`。应对方式：对瞬时 429/5xx 错误在 Agent 上配置 `Hooks.RequestErrorHooks`（如 `builder.RetryTransient`）与 `Loop.MaxRequestRecoveries` 做回合内重试；若业务允许部分分支失败，配置 `ParallelConfig.Completion`（如 `MinSuccess`）并在 `Merge` 中处理失败分支；否则更换新的 `runID` 与新根预算重新发起运行。

**预算**：

- `HandoffTools` 的成员是模型工具，调用时 ctx 必须带根预算；持久运行必须是 `budget.NewDurable` 创建的持久预算。
- 持久模型请求的意图包含预算配置。恢复时必须复用原来的预算存储与完全相同的配置：复用存储但配置变化时 `budget.NewDurable` 报 `budget configuration or record changed`；换用新存储且配置也变时已完成的请求报意图不一致；换用新存储、配置相同时回放报 `usage has no reservation`；如果续跑时没有需要回放的请求，则完全拦不住，用量从零计数。预算存储必须与图存储一起持久化，恢复时总是复用。
- 成员 Agent 不得使用 Supervisor 或任何祖先调用的 Dispatcher，否则触发 `tools.ErrDispatcherReentry`；成员之间互不嵌套时可以共用一个。

## 人工等待

### 向客户追问（S6）

`AgentStep` 的 `in`、`out` 不接收 ctx，不能暂停。需要在 Agent 输出后向人要输入时写自定义 `Step.Run`：

```go
orderIDToken := durable.WaitToken[string]("order-id")
step := multiagent.Step[Case]{Name: "extract", Run: core.NewRunnableFunc(func(ctx context.Context, c Case) (Case, error) {
    fields, err := extractOnce(ctx, c) // Agent 配置 IdentityConfig.DurableScope = "extract"，恢复时从日志回放
    if err != nil || fields.OrderID != "" {
        c.OrderID = fields.OrderID
        return c, err
    }
    orderID, err := durable.Await(ctx, orderIDToken, json.RawMessage(`{"question":"请提供订单号"}`), validateOrderID)
    if err != nil {
        return c, err // 等待会让图暂停，Snapshot.Interrupts 给出中断键
    }
    c.OrderID = orderID
    return c, nil
})}
```

- 订单号的格式校验必须放进 validate。validate 拒绝时中断保持等待，`Resume` 返回 `*workflow.ResumeRejectedError`，宿主用同一中断键提交修正值；validate 接受的输入就此固定，之后提交不同的值报 `workflow.ErrInterruptAnswered`。
- validate 必须是输入的纯函数，它的错误文本会持久化并对外暴露，不得包含敏感信息。
- 依赖外部数据的核对（如订单是否存在）不能与 `durable.Await` 放在同一节点，否则重入时外部数据变化会走另一条分支。核对做成下一个节点，结果写进状态，不通过时路由回追问节点；每次访问追问节点都是新的节点执行，中断互不冲突：

```go
g := workflow.NewGraph[Case](workflow.Config{MaxSteps: 1 + 2*maxAsks})
_ = multiagent.AddStep(g, askStep)   // 追问
_ = multiagent.AddStep(g, checkStep) // 核对订单是否存在，写入 c.OrderFound
_ = g.AddEdge(constants.WorkflowStart, "ask")
_ = g.AddEdge("ask", "check")
_ = g.AddBranch("check", func(_ context.Context, c Case) (string, error) {
    if c.OrderFound {
        return constants.WorkflowEnd, nil
    }
    return "ask", nil
}, "ask", constants.WorkflowEnd)
```

### 登记后审核（S5）

`ApprovalNodes` 的审批发生在节点执行之前，只适合“是否进入某流程”这类粗粒度门禁。要审批 Agent 决定的具体动作（退款金额与订单），在节点内按“提议 → 登记 → 审核 → 执行”分段：

1. 调用退款 Agent 得到结构化提议，Agent 的工具只读。申请 ID 应取自工单：示例用 `"refund-"+订单号` 只为演示，同一订单的第二笔合法退款会因申请 ID 相同而出错：金额不同时被登记拒绝，金额相同时被当作重复提交而返回原申请。
2. `durable.Do(ctx, "refund/register", intent, policy, run)` 登记申请并计算争议判定。意图只含申请 ID 与提议，不含规则阈值或时间；登记与判定在同一事务内写入（经 `refund.Service.OnRegister` 钩子：仅在新插入申请时、同一事务内调用，出错整体回滚）；`Reconcile` 只有在申请与判定都存在时才补记完成，避免以零值“无争议”补记而绕过审核。判定由业务规则决定，Agent 只能把“无争议”升级为“有争议”。判定随操作记录固定，等待期间规则阈值或订单事实变化也不会翻转。登记按申请 ID 幂等（`refund.Service.Register` 遇到同一意图返回已有申请、不再调用钩子），策略设 `MaxAttempts: 3, RetryInterrupted: true`：记录停在 pending 且未核对到、或因取消或超时而失败时允许重跑；重跑读不到判定时报错，不以零值放行。
3. 有争议时 `durable.Await(ctx, durable.WaitToken[ReviewDecision]("refund-review"), info, validate)`。info 含订单号、金额、判定理由与解析审核人所需的提交人；输入为 `{"approved": bool, "note": string, "approver": string, "reason": string}`，`approver` 由宿主认证后填入，批准时必须非空；`reason` 可选，超时输入为 `{"approved": false, "reason": "timeout"}`，validate 严格解码、拒绝未知字段。拒绝时不执行退款，把“人工拒绝”写回状态。
4. `durable.Do(ctx, "refund/execute", ...)` 的策略设 `MaxAttempts: 3, RetryFailed: true`，并提供按回执核对的 `Reconcile`。`Reconcile` 在记录被中断（停在 pending 或因取消、超时而失败）时先行核对，查到回执即补记完成、不再执行 run；退款已提交而调用返回其他错误时记录为 failed，默认策略下 failed 是终态，续跑只会得到操作错误，`RetryFailed` 才让续跑在尝试次数内重跑 run。run 先按申请 ID 查回执，已有回执直接返回；否则批准并退款。`refund.Service.Approve` 校验有效期与订单事实，重跑时若先比对订单或 `Approve`，退款后订单变化或审批过期会把已完成的退款误报为失败。`refund.Service.Refund` 自身也先返回已提交回执，再在同一事务内检查累计额度，是第二道防线。审核期间订单事实变化时，把“订单已变化，需重新申请”作为业务结果写回状态，而不是节点错误。执行操作也提供按回执核对的 `Reconcile`。

不要把退款放进可中断工具：可中断工具只允许一次尝试且没有对账钩子，“退款已生效、记录未落盘”时崩溃会留下 pending，恢复被拒；续跑还会整体重跑工具，审核人已拒绝的申请可能被重新判为无争议直接退款。业务实现复用 `goagent-examples/workflow/refund.Service`，审核人解析与转人工交接由[客服编排案例](https://github.com/kart-io/goagent-examples/blob/main/docs/superpowers/specs/2026-11-05-customer-service-design.md)定义。

### 等待时限与预算截止时间

每次预留模型请求都会检查根预算的 `DeadlineUnixMilli`，而预算配置在运行生命周期内不能改。有人工等待的流程，截止时间必须覆盖全部等待窗口（业务默认每次等待 48 小时，一个运行可能先追问再审核，设为全部等待时限之和加余量），或者不设截止时间，改用 `MaxModelRequests` 控制花费、由宿主实现运行 TTL：快照 `Waiting` 为真且超过时限即放弃，换运行 ID 转人工。按单次请求时长设截止时间时，客户隔几小时回复，续跑中的模型请求必然以 `context.DeadlineExceeded` 失败。超时由宿主以 `{"approved": false, "reason": "timeout"}` 回应中断，流程按拒绝分支结束。

其他中断规则：Agent 工具内的中断需要工具声明可中断（`ToolMetadata.Interruptible`），或是声明 `Resumable` 的 Runnable 工具；Agent 调用的子图如果是纯审批等待，在外层持久图里按节点失败处理。审批与中断的通用语义见[人工介入](HUMAN_IN_THE_LOOP_CN.md)。

## HandoffTools

每个成员包装为 `tools.NewRunnableToolFactory`，接收结构化 `HandoffPacket`（`goal.objective` 必填）；每次调用经 `IsolateMember` 收缩权限、追加 `DelegationChain` 并在退出/失败时回收临时授权，调用方角色与已访问链只取自嵌套 `HandoffTools` 调用形成的上下文链，不取模型参数，schema 拒绝 `from_role`、`visited` 与 `max_hops`；`delegated_scope` 只接受 `allowed_tools`、`denied_tools`、`resource_scopes`、`max_risk_level`、`expires_at_unix`，其他字段按参数错误拒绝。顶层调用没有调用方，`CanHandoffTo` 不约束 Supervisor 模型；嵌套调用校验调用方的 `CanHandoffTo`（不通过返 `ErrHandoffDenied`；nil 表示不限制，非 nil 的空切片表示禁止全部交接），成员已在链中即升级（返 `ErrHandoffEscalated`），交接深度因此不超过成员数。`CanHandoffTo` 中出现本集合以外的成员名时，`HandoffTools` 返回 `KindInvalidConfig`。链按 `HandoffTools` 集合隔离，成员内另建的一套从顶层起算。结果为 `{"output": <AgentOutput.Result>}`（字符串原样，其他类型在其中按 JSON 编码）；成员失败时工具仍算成功，返回 `{"output": null, "failure": {"branch", "code", "message", "attempt"}}`，由模型看到失败后决定下一步。等待、审批/关注请求、租约丢失、运行锁不可用、执行范围被撤销、持久操作意图已变化（`ErrOperationIntentChanged`）、等待不可恢复（`ErrWaitNotResumable`）、交接回环升级（`ErrHandoffEscalated`）、取消、panic、预算耗尽与会话工厂错误不转换，仍让 Supervisor 这一轮失败；`Version` 必填，随成员的行为、提示词或工具集变化而提升；`Timeout` 只在经 Dispatcher 调用时生效，0 继承 Dispatcher 默认；`Resumable` 的前提与 `RunnableToolConfig.Resumable` 相同，成员内所有效果都记在派生键下，只能在带持久日志的调用中使用。

### 成员会话

- 每次委派有自己的会话 ID（前缀 `handoff-`）。持久运行中由工具调用的执行键派生，恢复时沿用同一会话；否则随机生成。成员设了 `Identity.SessionID` 时改用该会话，并跨委派保留历史。
- 工厂每次调用应返回新的 Agent。复用未设 `Identity.SessionID` 的实例时，它仍绑定在第一次委派的会话上，下一次委派报会话冲突。
- 缓存、溢写结果、A2A `contextId`、会话级审批授权与观测的 `SessionID` 都按成员会话区分；父会话批准过的授权不适用于成员。
- `env.Checkpointed` 按最外层委派方的会话归集改动，父 Agent 可列出并回滚成员的改动。`env.Observed` 按成员会话判断：成员须自己读过文件才能修改。
- 共享记忆的限制随委派传递：任一委派方会话读过共享命名空间时，成员的记忆写工具被拒绝，抽取只取用户消息。前提是父子使用同一个 `memory.Config.Sessions` 存储。
- 配置了会话日志时，每次委派都会多出一个会话，由宿主清理。

宿主把返回的工具注册到 Supervisor Agent 的 Dispatcher，再经 `Dispatcher.Tools()` 交给 Agent。参数不合法时持久运行默认拒绝整个模型回合；要把参数错误交还模型改正，在 Supervisor 的 Dispatcher 上开启 `ReturnArgumentErrors`。用量归属与成员身份见[多 Agent 用量](MULTI_AGENT_USAGE_CN.md)。

## 并行分支的事件

两种编译方式都不转发并行分支内 Agent 的中间事件：普通 `Compile` 经分支函数直接执行，持久模式只发出 `branch_start`、`branch_end`（失败或被取消的分支带 `Failure`），只有合并后的结果。分支名只需在本并行节点内唯一，不是图节点：`ApprovalNodes` 只能填 `ParallelStep` 的外层名，填分支名会被 `CompileDurable` 拒绝。

## 支持的组合

| 组合 | 是否支持 |
|---|---|
| `ParallelStep` 作为 Sequential、Loop、RouterSupervisor 的一步或 Router 成员 | 支持 |
| 普通 `Compile` 的图用 `AddRunnable` 嵌进另一个普通图 | 支持 |
| 持久图经 `AsChildRunnable` 包装成 `Resumable` 工具交给 Agent | 支持 |
| 构造器之间嵌套（如 Sequential 的一步是 Loop） | 不提供，手写图 |
| 已编译的图作为节点放进持久图 | 不支持 |
| `IsolatedStep` 作为一步、Router 成员或 `ParallelStep` 的分支 | 支持 |
| 用 `IsolatedStep` 包装 `ParallelStep` | 不支持，构造报错 |
| `ParallelStep` 的分支再是 `ParallelStep` | 不支持，构造报错 |

“抽取 → 写作⇄评审循环 → 合规”这类组合用 `workflow.NewGraph` 手写拓扑，用 `AddStep` 加入本包的 Step，用 `GuardRoute` 包装自己的路由以复用兜底，并自行设置 `MaxSteps`。循环后面还有节点时，总步数不能约束中间的循环（第 N 轮评审不通过后，留给合规的那一步会被第 N+1 次写作用掉），所以评审出口路由从状态推出轮数：

```go
const reviewRounds = 3 // MaxSteps = 1 + 2*reviewRounds + 1

reviewExit := func(ctx context.Context, c CaseState) (string, error) {
    passed, err := parseVerdict(c) // 无法解析时返回包装 multiagent.ErrInvalidRoute 的错误
    if err != nil {
        return "", err
    }
    if passed {
        return "compliance", nil
    }
    rounds := 0
    for _, t := range c.Turns {
        if t.Agent == "review" {
            rounds++
        }
    }
    if rounds >= reviewRounds {
        return "", fmt.Errorf("%w: review loop limit %d", workflow.ErrWorkflowMaxSteps, reviewRounds)
    }
    return "write", nil
}
g := workflow.NewGraph[CaseState](workflow.Config{MaxSteps: 1 + 2*reviewRounds + 1})
// AddStep 加入 extract、write、review、compliance 与兜底 human，连边后：
route, targets, err := multiagent.GuardRoute(reviewExit, []string{"write", "compliance"}, "human")
if err != nil {
    return err
}
err = g.AddBranch("review", route, targets...)
```

`multiagent.ErrInvalidRoute` 转兜底，`workflow.ErrWorkflowMaxSteps` 原样返回；持久运行停在评审节点的路由位置（`Routing` 为真），同一运行 ID 再 `Run` 仍报错。因为合规节点留有一步，第 N 轮判断无效时兜底能执行，这与 Loop 构造器“末轮无效返回 `workflow.ErrWorkflowMaxSteps`”不同。路由闭包里的 N 不进计划摘要，只有由 N 算出的 `MaxSteps` 进入，所以用同一个常量计算两者。

## 版本与迁移

持久图的计划摘要包含 `DurableConfig.Version` 与整个 `workflow.Config`（含 `MaxSteps`、`MaxConcurrency`），恢复时同时校验。并行节点非零值的 `Completion` 也进摘要（默认策略不改变摘要），修改它会拒绝旧检查点；需要按新策略判定已保存的分支结果时，声明 `MigrationCompatible` 规则并用 `FromPlan` 固定旧摘要，没有保存结果的分支会重跑，其外部效果须幂等。修改 `MaxIterations`、`MaxRounds`、`MaxConcurrency`、步骤列表或审批节点后，旧运行不能交给新图恢复，提升 `Version` 也不行。宿主保留旧版本的构造参数编译旧图，处理未完成的旧运行；新版本只接收新运行。检查点自带版本，按版本分流：

```go
graphs := map[string]*workflow.DurableGraph[multiagent.Conversation]{
    "v1": mustCompile(buildRouter(3), "v1"), // 旧参数：MaxRounds 3
    "v2": mustCompile(buildRouter(5), "v2"),
}
cp, err := store.Load(ctx, runID)
switch {
case errors.Is(err, os.ErrNotExist):
    return graphs["v2"].Run(ctx, runID, initial, "")
case err != nil:
    return nil, err
}
graph, ok := graphs[cp.Version]
if !ok {
    return nil, fmt.Errorf("运行 %s 的版本 %s 已下线", runID, cp.Version)
}
return graph.Run(ctx, runID, initial, approvalKey)
```

## 运营监控

从节点事件统计：Fallback 节点（如 `human`）的执行率、`workflow.ErrWorkflowMaxSteps` 与 `multiagent.ErrInvalidRoute` 的发生率。用量超过阈值的提示用 `budget.WithUsageHook`，事件含累计统计；`MaxModelRequests` 必须 ≥ 1，设为宽松的防失控上限，触达时与轮数超限一样转人工。
