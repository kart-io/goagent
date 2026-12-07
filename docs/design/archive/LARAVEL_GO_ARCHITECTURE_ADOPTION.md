# 借鉴 Laravel for Go 设计思想的 GoAgent 架构优化方案

日期：2026-12-06。状态：设计提案（待分阶段实施）。

## 1. 背景与基线

本文对比 `go.laravel.com@v0.2.0`（及应用骨架 `laravel/go`）与 GoAgent 当前代码（commit `e5af700e` / `1e82b1dc` 之后）的**架构与设计哲学**，整理 GoAgent 下一阶段可落地的结构性优化方案。本文聚焦执行内核的抽象、装配、上下文传递、测试底座与 AI-First 工程体验，不涉及业务功能扩展。

### 1.1 已对齐的设计基线（无需重复建设）

GoAgent 近期 Clean-Break 重构已吸收了以下核心理念：

| 设计理念 | Laravel for Go 对应 | GoAgent 当前现状 |
| --- | --- | --- |
| 声明式装配与全量校验 | `laravel.Options` + `errors.Join` | `builder.Build(ctx, builder.Spec)` 一次性收集校验错误并以 `errors.Join` 返回 |
| 确定性插件合成 | `laravel.Package` + App 覆盖 Package | `plugin.Compose(ctx, host, hostSpec)` 按依赖顺序合成，`hostSpec` 恒定优先 |
| 极简错误内核与行为接口 | 标准 `error` + `StatusCode()` / `Respond()` + `Errors.Report` | 零依赖 `errors.Kind`（12 正交分类）+ 5 个行为接口 + `execution.Report(ctx, err)` |
| 类型安全持久等待 | `workflow.Token[T]` / `run.WaitFor[T]` | `core/durable` 泛型等待原语 |
| 隔离测试底座原型 | `laraveltest.Client` + `Travel` | `testing/agenttest.Harness` + `FakeClock` + `testing/mocks.ScriptedClient` |

### 1.2 明确不采纳的边界

GoAgent 是**可嵌入任意 Go 服务的 Agent 执行内核**，而非接管进程生命周期的全栈 Web 框架。以下 `laravel/go` 设计明确**不引入**：

1. **不引入应用级全局接管与隐式默认存储**：坚持“宿主拥有资源”原则，不提供类似 `laravel.Run` 的全局入口，不读取环境变量隐式创建 `Journal`/`Session`/`Budget` 存储，也不关闭宿主资源。
2. **不采用 `runtime.Goexit()` 挂起 goroutine**：`laravel/go` 的 Workflow 在全权托管的 worker goroutine 中用 `runtime.Goexit()` 挂起；GoAgent 嵌入在宿主调用栈中，直接 `Goexit` 会破坏宿主控制流与外层封装预期。继续坚持显式类型化的 `WaitError` / `WaitFor[T]` 返回契约。
3. **保留现有 8 层单向导入守卫与 `errors.Kind` 内核**：Agent 内核需要跨模型、工具、持久层传递 `Fault`、`Retryable` 与 `ModelVisible` 语义，现有零依赖错误内核比 HTTP 导向的 `StatusCode()` 更契合领域需求。

---

## 2. 核心设计优化方案（7 项）

### 优化一：单一运行态 Scope 载体 + 消费端最小接口断言

#### 现状问题
1. **多通道 `context.WithValue` 扇出**：全仓 40+ 文件各自维护私有 context key；`execution.Scope.Bind` 内部需连续套 8+ 层 `WithValue`（`scopeKey`、`tools.SessionID`、`durable.ExecutionKey`、`durable.Journal`、`observe.RunID/Observer/Tracer`、`budget.Bind`、`Authority`）。
2. **跨组件重复传参与事后冲突校验**：同一份 `durable.Store` 需重复传给 `budget.NewDurable`、`execution.Config{Journal}` 与 `workflow.DurableConfig{Store}`；`RunID` 需重复传给 `budget.Config{RootKey}`、`execution.Config{RunID}` 与 `workflow.RunRequest{RunID}`；`SessionID` 同时出现在 `ctx` 与 `Spec.Config.SessionID`。
3. **脱离 `Scope` 时静默降级**：`durable.HasJournal(ctx)` 要求同时绑定 `Journal` 和 `ExecutionKey`，漏掉任意一个不会报错，而是静默退化为非持久执行。

#### 目标设计
- 在第 1 层新增零内部依赖的 `internal/execscope`（仅依赖标准库 `context` 与第 0 层 `interfaces`），参考 `go.laravel.com/internal/scope` 的模式：
  - `ctx` 只携带**一个**不可变运行态视图载体（由 `execution.Scope.Bind` 写入）。
  - 下游第 2–5 层包（`core/durable`、`core/budget`、`core/observe`、`core/session`、`tools`、`workflow`、`builder`）通过泛型最小接口读取能力：
    ```go
    // 示例：消费端只声明自己需要的最小接口，零循环依赖
    if s, ok := execscope.Find[interface{ Clock() interfaces.Clock }](ctx); ok { ... }
    ```
  - 保留底层单包独立测试/嵌入能力（`Find` 找不到单载体时回退到单包显式绑定或默认行为），但消除 `Scope.Bind` 的 8 层嵌套拷贝。
- **消除重复传参**：
  - `execution.Scope` 成为 `RunID`、`SessionID`、`Journal`、`Clock` 的唯一真源；提供从 `Scope` 派生或自动继承 `Journal`/`RunID` 的 `workflow` 与 `budget` 绑定路径，避免同一 ID/Store 传三遍再互检。
  - 修复静默降级：若 `ctx` 绑定了 `Journal` 却缺少 `ExecutionKey`（或反之），`durable.Do` 应显式返回 `KindInvalidConfig` 错误，而非静默跳过日志。

#### 导入层级与 Clean-Break 约束
- `internal/execscope` 归属第 1 层 `internal`，可被第 2–7 层所有包合法导入，完全满足 `scripts/apicheck` 8 层单向边界。
- 直接替换旧的重复校验/绑定样板，不保留双轨兼容层。

---

### 优化二：重划 `Spec`（定义态）与 `Scope`（运行态）的配置归属

#### 现状问题
- `builder.Spec`（15 字段）内嵌 `builder.AgentConfig`（32 字段），合计 47 个配置项扁平堆叠，阅读与构造心智负担重。
- 宿主基础设施归属割裂：`Journal`、`Budget`、`Observer`、`Tracer`、`Clock`、`Principal` 在 `execution.Config` 中；同属运行环境的 `SessionLog`、`LongTermMemory`、`ModelCache`、`Logger` 却留在 `AgentConfig` 中；`SessionID` 与 `Timeout` 跨两边重复；`Clock` 未透传进 `builder`。

#### 目标设计
以**生命周期归属**作为唯一划线原则：

| 归属 | 语义定义 | 典型成员 |
| --- | --- | --- |
| **定义态（`builder.Spec`）** | 描述“这个 Agent 是什么”，可静态校验、序列化指纹、跨多次 Run 复用 | `Client`、`SystemPrompt`、`Tools`/`Dispatcher`、`Loop`（迭代上限、并发工具、停止条件）、`Hooks`（5 类 Loop Hooks + Prompt）、`Context`（Compaction、Offload、Retrieval、Images）、`Memory`（Recall/LongTerm 策略）、`Identity`（`AgentID`、`DurableScope`） |
| **运行态（`execution.Scope`）** | 描述“这一次执行在什么宿主环境下跑”，由宿主按请求/任务生命周期创建并经 `ctx` 绑定 | `RunID`、`SessionID`、`Journal`、`SessionLog`、`Budget`、`Observer`、`Tracer`、`Clock`、`Logger`、`Principal`/`Authority`、`Timeout`、`Errors` |

- 将 `builder.AgentConfig` 的 32 个平铺字段收敛为 4–5 个语义清晰、零值友好的子结构体（如 `LoopConfig`、`ContextConfig`、`HookConfig`、`CacheConfig`），降低 `Spec` 顶层与二级字段噪音。
- `builder` 运行期优先通过 `execscope` 从 `ctx` 读取 `Clock`、`Logger`、`SessionLog`、`SessionID` 等运行态资源，减少 `Spec` 与 `Scope` 的交叉配置。

---

### 优化三：收敛扩展与拦截范式（从 5 套抽象做减法）

#### 现状问题
当前框架内并存 5 套形态各异的扩展机制：
1. `core/middleware.Middleware`（面向对象 4 方法接口 + `sync.Pool` + `any`）；
2. `core.Callback`（生命周期观察回调）；
3. `builder` 5 类 Loop Hooks（泛型 `HookRule[F]` + `tools.HookSpec`）；
4. `tools.Pipeline`（5 态裁决 `PreHook` / `Guard` / `Around` / `PostHook`）；
5. `tools/middleware.ToolMiddlewareFunc`（函数式洋葱装饰器）。

调用方难以快速判断一个新需求应落在哪一层。

#### 目标设计
按**副作用与控制权**收敛为 3 个正交原语：
1. **只读观察（Observation）**：统一收口到 `core/observe.Observer`。审计 `core.Callback` 的剩余调用点，将纯观察语义迁移至 `Observer`，避免观察链路双轨并存。
2. **洋葱拦截（Interception）**：评估将 `core/middleware` 从 4 方法面向对象接口收敛为类型化的轻量函数中间件（消除 `MiddlewareRequest.Input any` 装箱与对象样板），并与 `tools/middleware` 保持同构心智模型；支持按 `HookSpec.Name` 或类型在 `Spec`/`Plugin` 合成阶段显式替换或移除（借鉴 `laravel/go` 的 `Replace`/`Remove`）。
3. **声明式治理与循环扩展（Governance & Loop Hooks）**：保留 `tools.Pipeline`（工具准入与裁决）与 `builder` Loop Hooks（模型回合扩展）的清晰分工，统一复用 `tools.HookSpec`（Name/Version/Owner）进入持久意图签名。

---

### 优化四：确定性时钟全核一等公民化（区分业务时钟与租约墙钟）

#### 现状问题
- `interfaces.Clock` 仅在 4 个生产文件中使用；全仓仍有 **79 个非测试文件、158 处裸调 `time.Now()`**，包括 `core/observe/event.go`、`core/session/event.go`、`core/session/store.go`、`core/middleware/`、`core/state/planes.go`、`builder/configurable_agent.go`、`builder/config_options.go`、`cache/simple_cache.go`。
- `testing/agenttest` 的 `Freeze`/`Travel` 对绝大多数核心子系统实际不生效。

#### 目标设计
1. **统一时间读取入口**：在 `internal/execscope` 提供 `Now(ctx context.Context) time.Time`（无 Scope 或未配置 Clock 时默认 `time.Now()`），所有核心路径（`core/*`、`builder`、`tools`、`workflow`、`cache`）禁止裸调 `time.Now()`，改由 `ctx` 读取时钟。
2. **显式区分两类时钟契约**（借鉴 `go.laravel.com/workflow/store.go` 的关键经验）：
   - **业务与事件时钟（`execscope.Now(ctx)`）**：用于会话事件时间戳、观测事件时间戳、记忆过期、模型缓存 TTL、持久等待截止时间、默认 SessionID 生成等——受 `agenttest.Travel` / `Freeze` 控制，保证回放与测试 100% 确定性。
   - **租约与单调墙钟（系统时钟 `time.Now()`）**：仅用于分布式 Lease 续约/过期、进程内超时与本地退避（如 `core/durable/leasestore`），防止测试快进业务时钟导致活跃租约被误判过期。
3. **静态守卫**：在 `scripts/apicheck` 中增加针对核心包的裸 `time.Now()` 检查（白名单仅允许明确声明使用墙钟的文件/注解），防止回退。

---

### 优化五：测试底座“狗食化（Dogfooding）”与标准契约测试套件

#### 现状问题
- `testing/agenttest`（`Harness` + `FakeClock`）已经实现，但**全仓业务包测试采用率为 0**；`builder/` 下 74 个测试文件与 `execution/` 集成测试仍在重复手写 30–80 行的 Store / Registry / Dispatcher / MockLLM 装配样板。
- 缺少给宿主与第三方实现复用的存储/模型契约测试套件。

#### 目标设计
1. **将 `testing/agenttest` 升级为一线默认测试入口**：
   - 提供类似 `agenttest.New(t, opts...)` 的极简构造器，默认自动装配内存 `Journal`/`SessionStore`、`FakeClock`、`Observer` 录制器、错误上报捕获器与 `t.Cleanup` 自动回收，测试一行拿到隔离的 `ctx` + `Scope` + `ScriptedClient`。
   - 为核心包提供带真实编解码验证的子系统测试辅助（确保 Fake 仍经过 `codec/json` 序列化校验与持久意图校验，不绕过真实契约）。
2. **全仓分批 Dogfood**：优先迁移 `execution/` 与 `builder/` 中最冗长的端到端测试（如 `durable_turn_test.go`、`handle_durable_test.go`、`integration_test.go`），以真实测试摩擦反向打磨 `agenttest` API。
3. **公开契约测试套件（Contract Suites）**：
   - `testing/contract`（或对应子包测试套件）提供 `RunDurableStoreContract(t, factory)`、`RunSessionStoreContract(t, factory)`、`RunToolStreamClientContract(t, factory)`，覆盖并发租约、幂等重放、等待/唤醒不丢失与错误分类不变量，同时用于本仓库内置实现与外部宿主驱动。

---

### 优化六：拆瘦“上帝包 `builder`”，收敛导出表面积

#### 现状问题
- `builder/` 根目录承载了 **36 个生产文件、6,580 行代码、46 个导出类型 + 43 个导出函数**，将声明式 `Spec` 校验、原生工具循环、Handle 收件箱并发控制、模型调用重试/缓存、持久回合回放、会话日志推导、图片解析、长时记忆召回、用量统计全部堆在单一包内。
- 导出面过大导致用户和 AI 代理难以区分“稳定入口契约”与“内部执行机制”。

#### 目标设计
在不改变现有 8 层导入层级（`builder` 仍在第 5 层）的前提下，进行**壳层与内核分离**：
1. **`builder` 根包只保留薄壳与稳定公共契约**：`Spec`、`Build`、`ConfigurableAgent`、`Handle`、`AgentOutput`、`AgentEvent`、Loop Hook 签名及必要预设函数。
2. **内部执行引擎下沉至 `builder/internal/...`**：
   - `builder/internal/loop`：原生工具循环状态机、迭代边界与持久回合编排；
   - `builder/internal/modelcall`：模型请求组装、重试决策、响应缓存与用量归属；
   - `builder/internal/inbox`：`Handle` 并发排队、Steer/Inject/Followup/Redirect 收件箱与持久回放；
   - `builder/internal/sessionsync`：会话日志推导、历史改写与状态恢复。
3. **目标量化指标**：将 `builder` 根包的导出类型从 46 个收敛至 ~20 个以内，内部细节彻底不可见。

---

### 优化七：AI-First 工程导航体系（`AGENTS.md` + 任务型 Skills + 精炼索引）

#### 现状问题
- 仓库有 **222 份 `.md` 文档**（大量中英双份长篇维护成本高），但根目录仅有 37 行 `CLAUDE.md`，缺少 `AGENTS.md` 与面向不同开发任务的结构化 Skill 路由。
- 无论是本仓贡献者还是下游宿主接入方，AI 代理在 148 个包和 222 份文档中检索准确契约的成本偏高。

#### 目标设计
借鉴 `laravel/go` 的“版本随行文档 + 领域化 Skills”理念：
1. **新增根目录 `AGENTS.md`**：与 `CLAUDE.md` 对齐核心工程原则、包分层路由表、验证命令及 Skill 索引，确保各类 AI 工具开箱识别。
2. **建设面向下游与本仓的任务型 `.agents/skills/`**（按需加载，不膨胀常驻上下文）：
   - `building-agents`：声明式 `builder.Spec`、`execution.Scope` 宿主装配与配置边界；
   - `writing-tools-and-plugins`：`interfaces.Tool`、`tools.Dispatcher`、`tools.Pipeline` 与 `plugin.Compose`；
   - `durable-execution-and-workflows`：`core/durable`、`core/session` 与 `workflow.Graph` / `CompileDurable`；
   - `testing-goagent`：`testing/agenttest`、`ScriptedClient`、`FakeClock` 与契约测试；
   - `goagent-architecture-guardrails`：本仓 8 层导入分层、`codec/json` 约束、`errors.Kind` 与 Clean-Break 规范。
3. **提供版本匹配文档定位方式**：下游项目可通过 `go list -m -f '{{.Dir}}/docs' github.com/kart-io/goagent` 精确读取当前依赖版本的契约文档，逐步合并/归档 `docs/guides/` 中的重复长篇指南。

---

## 3. 分阶段实施路线图

按“架构收益 / 破坏性风险”分为三个独立可交付波次（每波次独立验收、独立提交，严格遵循零兼容层原则）：

| 波次 | 范围 | 主要产出 | 风险等级 |
| --- | --- | --- | --- |
| **Wave 1：确定性底座与工程体验** | 优化四（Clock 全核化）+ 优化五（`agenttest` Dogfood + 契约测试）+ 优化七（`AGENTS.md` & Skills） | 核心包清零裸 `time.Now()`（含 `apicheck` 守卫）；`builder`/`execution` 重点测试迁至 `agenttest`；新增 `DurableStore`/`SessionStore` 契约测试；上线 `AGENTS.md` 与 5 个核心 Skills | 低（不改公开业务 API 形状） |
| **Wave 2：统一运行态 Scope 与配置划线** | 优化一（`internal/execscope` 单载体 + 消除静默降级）+ 优化二（`Spec` 与 `Scope` 归属重划 + `AgentConfig` 分组收敛） | `Scope.Bind` 单载体化；消除 `Journal`/`RunID`/`SessionID` 跨组件重复传参；`builder.Spec` 按定义态子结构分组收敛 | 中（涉及 `builder.Spec` 与 `execution.Config` Clean-Break 调整） |
| **Wave 3：扩展范式收敛与 `builder` 拆瘦** | 优化三（观察/拦截范式做减法）+ 优化六（`builder/internal/*` 内核下沉） | 收口纯观察至 `Observer`；统一轻量函数拦截与按身份替换；`builder` 导出符号面减半 | 中高（涉及 `core/middleware`、`core.Callback` 与 `builder` 包结构重构） |

---

## 4. 验证与验收门禁

每个波次交付前必须全部通过以下本地与 CI 门禁：

```bash
bash scripts/verify_imports.sh          # 8 层导入分层、codec 与时钟守卫（0 findings）
go test ./scripts/apicheck/             # apicheck 规则回归测试
go vet ./...                            # 静态分析
go test -race ./...                     # 全仓并发与回归测试
make fmt                                # gofumpt + gci 格式化与导入排序
bash scripts/check_api_compat.sh        # 稳定包 API 兼容检查（Wave 2/3 Clean-Break 时显式使用 ALLOW_BREAKING_API=1 并同步 CHANGELOG.md）
```

### 各波次专项验收标准
- **Wave 1**：核心非测试包（`core/*`、`builder`、`tools`、`workflow`、`cache`）裸 `time.Now()` 除白名单墙钟外归零；`agenttest.Travel` 可确定性驱动会话/观测/缓存/预算时间戳；`DurableStore` 与 `SessionStore` 契约测试全绿。
- **Wave 2**：`Scope.Bind` 仅绑定单一运行态载体；`durable.Do` 在缺 `ExecutionKey` 或缺 `Journal` 时显式报 `KindInvalidConfig` 而非静默降级；宿主接入一个完整可观测、持久、带预算与工具治理的 Agent 装配代码量显著下降且无重复 ID/Store 传递。
- **Wave 3**：`builder` 根包导出类型数量收敛至 20 个以内；`core.Callback` 与 `observe.Observer` 职责不再重叠；全仓文档与示例同步更新无旧符号残留。
