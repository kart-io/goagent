# 任务级工作区（Task Workspace）设计

状态：owner 已裁决，§11 全部按推荐（ADR 0001 5A 第四项）；已按两轮独立复审修订。

术语：**工作区任务（SpaceTask）**指宿主给定、用于隔离 Space 的任务标识，与 `background.Task.ID`（调用级键）、planning 的 `Task.ID` 不是一回事。

简称：G = goagent，H = goagent-harness。证据格式 `路径:行号`。新概念名为 **Space**（包 `taskspace`），以避开 `state.PlanWorkspace`（G:core/state/planes.go:341）与 `coding.Workspace`（H:tools/coding/workspace.go:28）。

## 1. 问题

架构计划 §5.3 要求为 Agent 提供任务级工作空间（Plan、Notes、Findings、Artifacts、Logs、References），并要求：
- 任务级隔离；
- 持久化，进程重启后可恢复；
- 能引用文件与大型工具输出；
- 有访问权限控制；
- 不与 Memory 混存。

§8.2 要求多 Agent 场景有 Task Workspace 与 Result Reference，不直接共享可变上下文。§14 暂缓合并 Memory 与 Workspace。

能力矩阵把这一项判为 Partial：没有任务级、可恢复的统一内容存储（docs/architecture/capability-matrix.md）。

## 2. 现状

| # | 事实 | 证据 |
|---|------|------|
| F1 | `coding.Workspace` 是文件、命令与检查点工作区，同时在内存里持有 `todos` | H:tools/coding/workspace.go:28、:39 |
| F2 | `todo_write` 整表替换内存中的 todos，进程重启即丢失。`Todos()` 的调用方是压缩附注和示例。每个子 Agent 由 `build()` 单独装配，各有一份 todos | H:tools/coding/todo.go:26-77；H:preset/compaction.go:65；H:examples/coding-agent/main.go:121 |
| F3 | `exit_plan_mode` 只校验参数非空，然后按 session 置位退出；计划正文不落存储 | H:preset/plan.go:173-183 |
| F4 | harness 的 `planning.Plan`/`Artifact` 是 planning 图的 durable 状态，不是模型可写的自由内容区 | H:planning/model.go:136、:154 |
| F5 | `CompactionConfig.Annotate` 的签名是 `func(span []llm.Message) string`，没有 ctx，调用方只有 H | G:builder/contextpolicy/compaction.go:67、:300；H:preset/compaction.go:77 |
| F6 | 压缩作为带身份的 PreStep 运行，注释写明持久重放时不再请求摘要模型；是否也不调用 `Annotate` 没有测试固定 | G:builder/contextpolicy/compaction.go:84-91 |
| F7 | CallID 与运行键都非空时，Dispatcher 给工具的 `ExecutionKey` 是调用级键 `ChildKey(运行键, "tool/"+CallID)`。CallID 为空时它就是运行键本身，调用走 `runOnce`，不记日志 | G:tools/dispatcher.go:498-508、:467 |
| F8 | 持久运行中写工具默认 fail-closed，只有声明了持久策略或实现了 `ReconcilableTool` 才允许中断后重试；`ToolMetadata.Idempotent` 不参与这个判断 | G:tools/dispatcher_durable.go:19-56；G:tools/rejected.go:88 |
| F9 | `durable.Store` 只有 `Lock/Load/Save/SaveAll`，没有 List；`SaveAll` 要求调用方持有每个 ID 的锁，leasestore 对未持锁的 ID 返回 `ErrLeaseLost`；`Scoped` 提供命名分区，`RemoveScope` 后同名分区不可再用 | G:core/durable/runner.go:56-83、:122-127；G:core/durable/leasestore/store.go:366 |
| F10 | `contextpolicy.ResultStore` 写一次不可改，作用域是运行键；`spill` 按 session 目录存文件。两者的引用都不能跨运行或跨 session 读取 | G:builder/contextpolicy/store.go；G:builder/offload.go:43-57；G:tools/spill/spill.go |
| F11 | session 日志是对话恢复的依据，`rewind`/`history_rewrite` 事件会让区间失效 | G:constants/session.go；G:core/session |
| F12 | `memory.Memory` 自带 `durable.Store`，并强制使用命名空间 | G:memory/memory.go:56；G:memory/access.go:93 |
| F13 | `AuthorityScope.ResourceScopes` 唯一的消费者是写回闸门，判断方式是参数值相等，表达不了前缀，也区分不了读写 | G:tools/writeback.go:285-292 |
| F14 | H 的子 Agent 有三条运行路径：前台，每次 `subagentTool.Invoke` 复用同一个 child，并去掉日志；后台，由 `background.Manager` 恢复，只还原 `task.Session`；planning 成员，身份是“行 ID/成员 ID” | H:preset/subagent.go:150-168、:218-231；H:background/background.go:74-75；H:preset/planning.go:160 |

缺口：
- todos 与批准后的计划不可恢复。
- Notes、Findings、Artifacts 清单完全没有。
- 没有 task 维度的隔离。
- 子 Agent 无法把结果以引用的形式交回父级。

Logs 与 References 已有等价物，见 §8。

## 3. 方案（已选 A）

| 方案 | 做法 | 结论 |
|---|---|---|
| **A** | G 新增 `core/taskspace`（存储与权限）和 `tools/taskspace`（模型工具），H 只负责装配 | 选用。持久化、重放与授权都留在 Runtime 层，直接用内核的宿主也能用 |
| B | 全部放在 H | 违背 module-boundaries 中“Harness 不负责持久化与重放” |
| C | 用文件约定 `.goagent/tasks/<id>/*.md` | 污染仓库与检查点；只读沙箱下不可写；没有 CAS，也不能幂等 |
| D | 写成 session 事件 | `rewind` 会让工作区内容跟着对话回退（F11） |

存储选用 `durable.Store` + `Scoped`。`ResultStore` 不可变，而且位于第 5 层，第 2 层的包导入不了。

## 4. 架构

```mermaid
flowchart LR
  subgraph Host[宿主：创建并拥有资源]
    ST[durable.Store<br/>须实现 Scoped]
    TID[SpaceTask]
  end
  subgraph G[goagent]
    CT[core/taskspace<br/>Space、数据模型、View]
    TT[tools/taskspace<br/>workspace_list / read / write]
    DI[tools.Dispatcher<br/>durable 操作日志]
    CP[contextpolicy.Compaction]
  end
  subgraph H[goagent-harness]
    PRE[preset 组件 taskspace]
    TODO[todo_write → plan/当前前缀 todos]
    PM[exit_plan_mode → plan/approved]
    ANN[Annotate：待办 + 条目索引]
    SUB[subagentTool.Invoke / 后台 Runner / planning 成员<br/>派生 View 与实例前缀]
  end
  ST --> CT
  TID --> CT
  CT --> TT --> DI
  PRE --> TT
  TODO --> CT
  PM --> CT
  CT --> ANN --> CP
  SUB -->|WithView 只能收窄| CT
  MEM[(Memory<br/>独立构造与记录前缀)] -.互不可见.- CT
```

## 5. API 与数据结构

### 5.1 分类表（写成数据，不写分支）

| Class | 可变 | 必须带 Ref | 系统键 | 说明 |
|---|---|---|---|---|
| plan | 是 | 否 | `approved` | `todos` 由 `todo_write` 整表替换；`approved` 每次获批时覆盖为新版本 |
| note | 是 | 否 | — | 工作笔记 |
| finding | 否 | 是（≥1） | — | 调查结论；要更正就新写一条，用 `Supersedes` 指向旧条 |
| artifact | 否 | 是（≥1） | — | 产物登记：名称、摘要、位置、SHA256；本体留在文件系统 |

代码中写成 `map[Class]ClassSpec{Mutable, RequireRefs, SystemKeys, MaxBody}` 字面量，校验逻辑只有一份。

不可变类同键重写时：
- Digest 相同，返回成功，版本不变。这让结果未知后的重试安全。
- Digest 不同，返回 `KindConflict`。

### 5.2 类型（示意，非最终签名）

```go
// core/taskspace：第 2 层，只依赖 interfaces、errors、codec、constants、core/durable
type Entry struct {
	Class      Class
	Key        string   // 同 Class 内唯一
	Version    int64    // 每次成功写入 +1
	Body       string   // UTF-8，超过 ClassSpec.MaxBody 拒绝
	Refs       []Ref
	Supersedes string   // "key@version"
	Author     []string // interfaces.PrincipalFrom 的委托链；没绑定 Principal 时为空
	Digest     string   // Body+Refs 的 SHA256
}

type Ref struct {
	Kind    RefKind // file | entry | spill | context_result | url
	Locator string  // entry 为 "class/key@version"
	SHA256  string  // file 必填；entry 填目标的 Digest
}

type Put struct {
	Class          Class
	Key            string
	Body           string
	Refs           []Ref
	Supersedes     string
	ExpectVersion  *int64 // nil 表示不做 CAS
	WriteKey       string // 空表示不登记账本
	System         bool   // 只能由宿主代码设置；workspace_write 恒为 false
}

type Space interface {
	Read(ctx context.Context, c Class, key string) (Entry, error)
	List(ctx context.Context, c Class, prefix string) ([]Summary, error) // 不含正文
	Write(ctx context.Context, p Put) (Result, error)
	Release(ctx context.Context, task string) error
}

func New(store durable.Store, cfg Config) (Space, error) // Store 未实现 Scoped 时报配置错误
func WithTask(ctx context.Context, task string) context.Context
func WithView(ctx context.Context, v View) (context.Context, error) // 只能收窄
type View struct{ Read, Write []string } // 键前缀，须以 "/" 结尾；"" 表示全部
```

- **任务隔离**：SpaceTask 只从 ctx 读取，由宿主提供，与 session ID、运行键解耦。Space 不生成任何 ID，也不读时钟。ctx 没有 SpaceTask 时一律返回 `KindPermissionDenied`。
- **宿主拥有资源**：Store 由宿主创建和关闭。`Release` 由宿主在任务结束、不再恢复时调用；调用后同一个 SpaceTask 不能再用（F9）。墓碑由宿主定期调用 `PruneRemoved` 清理，清理窗口须大于最长恢复时间。`Release` 会等正在进行的写入释放锁，Space 内部不得在持锁期间调用它。
- **不存挂钟时间**：重放结果必须一致。条目顺序用清单里的单调 `Seq` 表示；`core/` 本来也禁止读系统时钟。

### 5.3 存储布局

- 作用域：`Scoped.Scope("taskspace/"+task)`。
- 记录：`goagent/taskspace/manifest` 与 `goagent/taskspace/entry/<class>/<sha256(key)>`。前缀与 memory 的不同；`New` 不接收 `*memory.Memory`。
- 清单 manifest：`{Seq, Entries: classKey→{Version, Digest}}`，大小只随条目数增长。
- 条目记录：`{Entry, Recent: [{WriteKey, Version, Digest}]}`，只保留最近 K 次写入（`Config.LedgerSize`，默认 32）。重试时参数相同，必然落到同一条目，所以账本放在条目上就能命中。同一条目在“写入成功”到“重试”之间被写入超过 K 次，需要同一前缀的单写者在一次崩溃恢复窗口内连续写同一键 32 次以上，这种情况视为不会发生。万一发生，被淘汰的重试会按普通写入再写一次：可变类会覆盖，不可变类因 Digest 相同而返回成功。带 `expect_version` 的重试此时得到 Conflict，不会静默成功。这一限制写进 godoc。

### 5.4 写入：幂等、加锁与并发

```mermaid
sequenceDiagram
  participant M as 模型
  participant D as Dispatcher
  participant T as workspace_write
  participant S as Space
  participant DS as durable.Store
  M->>D: workspace_write(class, key, body, expect_version?)
  D->>D: 操作日志已有结果？→ 重放，不调用工具
  D->>T: Invoke(CallID, ExecutionKey)
  T->>S: Write(Put{WriteKey: 有日志且 CallID、input.ExecutionKey 非空 ? input.ExecutionKey : ""})
  S->>DS: Lock(manifest)，再 Lock(entry)
  S->>DS: Load manifest、entry
  alt entry.Recent 含 WriteKey
    S-->>T: 上次结果
  else View、保留前缀、ClassSpec、系统键或版本校验失败
    S-->>T: PermissionDenied / InvalidInput / Conflict(当前版本)
  else 通过
    S->>DS: SaveAll(entry+Recent, manifest)
    S-->>T: Result{Version}
  end
  T-->>D: 结果写入操作日志
  Note over D,S: 崩溃在 SaveAll 之后、日志之前：Reconcile 按 WriteKey 命中，返回 found=true<br/>崩溃在 SaveAll 之前：Reconcile 返回 found=false，Dispatcher 重跑
```

- **加锁**：所有写者都先锁 manifest，再锁 entry，顺序固定，不会死锁。`SaveAll` 涉及的每个 ID 都持有锁（F9）。`Lock` 不可重入，`Write` 持锁期间不调用其他会加锁的方法。manifest 锁是任务级的，同一任务下各实例的写入因此串行执行，这只影响吞吐，不影响正确性。
- **WriteKey**：只在 `durable.HasJournal(ctx)` 为真、`CallID` 非空且工具输入的 `input.ExecutionKey` 非空时使用 `input.ExecutionKey`，其余情况为空、不登记账本（F7）。下文称这三个条件为“可重放条件”。ctx 中的执行键是运行键（dispatcher.go:489-491），不能代替 `input.ExecutionKey`。前台子 Agent 去掉了日志，它的写入不登记；父级崩溃恢复后子 Agent 会重跑，模型生成新的 CallID，带 `expect_version` 的写入得到 Conflict 是预期行为。
- **SaveAll 结果未知**：重新 `Load` manifest 与 entry，比对 Digest 和版本，判断是否已写入，再决定是否重试。
- **取消与超时**：调用方 ctx 只约束获取锁和加载阶段，取消后 `Write` 不再开始提交，条目与清单都不变。进入 `SaveAll` 后，提交与结果未知时的重读都使用 `context.WithoutCancel(ctx)`：文件后端（`txnlog.Commit`）在 rename 前检查 ctx，若让取消落在提交与应用之间，调用方将无法判断是否已写入。因此“取消”之后返回的结果只有两种，已写入并返回成功，或确认未写入并返回原错误，重试按账本与 `expect_version` 判重。不另设提交超时：超时会把“仍在途的提交”变成调用方看到的失败，重读可能读到旧状态，造成重复写入；提交的耗时上限由后端自身的操作超时负责（如 `leasestore.Config.OpTimeout`）。Write 持锁期间若后端卡住，持锁时间随之延长，由宿主为后端配置超时。测试见 `TestWriteCancellation`。
- **`expect_version`**：可省略，省略时直接覆盖。每个前缀只有一个写者（§6）；工具不声明 `ConcurrentSafe`，同一轮的并行调用由 Dispatcher 串行执行。提供时做 CAS。账本命中的判断先于 CAS。
- **重试门槛**：工具实现 `ReconcilableTool`（F8），不靠 `Idempotent` 元数据。

### 5.5 模型工具（`tools/taskspace`，第 4 层）

| 工具 | 参数 | 元数据 |
|---|---|---|
| `workspace_list` | `class?`、`prefix?` | ReadOnly、ConcurrentSafe |
| `workspace_read` | `class`、`key`、`offset?`、`limit?` | ReadOnly、ConcurrentSafe；按 UTF-8 边界分页；输出标为不可信 |
| `workspace_write` | `class`、`key`、`body`、`refs?`、`expect_version?`、`supersedes?` | 实现 `ReconcilableTool` |

条目可能由子 Agent 或早先的 session 写入，是一条跨 session 的间接注入通道，所以 `workspace_read` 的输出走现有的不可信标记（G:tools/dispatcher.go:462）。

`todo_write` 保留工具名和输入校验（至多一项 in_progress），存储改为当前前缀下 plan 类的 `todos` 键。

## 6. 权限与多 Agent

```mermaid
flowchart TD
  R[根 Agent<br/>写：除 agents/ 外的全部键] -->|WithView 收窄| A[子 Agent 实例<br/>读：父任务全部　写：agents/名/实例/]
  R -->|WithView 收窄| B[另一实例<br/>写：agents/名/实例2/]
  A -->|返回 Ref kind=entry| R
  B -->|返回 Ref kind=entry| R
  A -.写 agents/名/实例2/ .-> X[(PermissionDenied)]
```

- **View 与保留前缀**：读写范围由 View 表达，不复用 `ResourceScopes`（F13）。保留前缀相对各级可写前缀：对 View 中的每个可写前缀 W，`W + "agents/"` 都是保留前缀，除非 View 中另有更长的前缀显式授权，否则一律拒绝写入。根 Agent 的 W 为空，所以它不能写 `agents/`；子 Agent 也不能写自己下面孙级的 `agents/`。前缀必须以 `/` 结尾，所以 `agents/A/` 不会命中 `agents/AB/`。
- **实例前缀**：子级可写前缀 = 父级可写前缀 + `agents/<名>/<实例>/`。根 Agent 的父级可写前缀为空，因此嵌套子 Agent 的视图总在父级视图内，`WithView` 只做收窄。实例的取值由 H 决定，G 不生成：
  - 前台：满足可重放条件时，取 `input.ExecutionKey` 的 SHA256 前 16 个十六进制字符；其余情况（包括持久运行但 CallID 为空）用随机 ID，因为这些调用不会被重放。
  - 后台：要求 CallID 与 `input.ExecutionKey` 都非空，否则拒绝 spawn（CallID 为空时调用级键就是运行键，同一运行里的第二次 spawn 会撞上第一次的记录）。实例取 `input.ExecutionKey` 的 SHA256 前 16 个十六进制字符，spawn 时算出子级的最终视图，持久化到 `background.Task`。恢复时直接读取，不重新推导。
  - planning 成员：名取 `planning-members` 组件的行 ID，实例取 `AttemptKey` 的 SHA256 前 16 个十六进制字符。只读成员同一批次可领到多个任务，按成员分前缀会互相覆盖，所以每次尝试一个前缀；同一尝试重放时不变。行 ID 不能含 `/`，装配时拒绝。
  - 同名子 Agent 的多次调用各有前缀，单写者由结构保证。
- **结果引用**：子 Agent 完成时返回 entry 引用，父级决定是否整理进自己的条目，不修改子级的条目。
  - H 在委派成功后用父级 ctx 列出子级写前缀下的条目，父级读不到的不返回。前台放进工具结果，后台在子工作完成后由状态查询返回：子级结束后它的前缀没有其他写者，查询时列出的就是完成时的条目；查询方的任务与记录的 `SpaceTask` 不同时不返回。
  - 至多 16 条，与 `Put.Refs` 上限一致，父级可原样写入自己的条目；孙级条目也在子级前缀下，一并计入；多出时留最近写入的并标记截断。列出失败只附原因，不让已完成的委派失败重跑。
  - 写前缀可以不在读范围内，这时父级读不到的子级条目不返回、也不计数：要计数就得绕过视图，等于向父级暴露它读不到的键名。委派失败时不返回引用，已写的条目留在前缀下。
  - planning 成员不返回引用：成员结果是交给图的结构化 `TaskResult`，不经父模型；成员条目在 `agents/<行 ID>/<实例>/` 下，可按前缀列出。
- **H 接入点**：View 不能在 `childSettings` 里派生，那是构建期装配。按三条路径处理：
  - 前台：在 `subagentTool.Invoke` 中，对本次调用的 ctx 调用 `WithView`。
  - 后台：`background.Task` 与 Session 并列持久化 `SpaceTask`、子级读前缀列表（JSON）与子级写前缀（只读时为空）。Runner 的 ctx 不带父级 View，所以子级视图必须持久化，不能从根重新派生。`WithView` 一次只能进入一层 `agents/<名>/<实例>/`，Runner 按写前缀中的这些段逐层收窄，最后设为持久化的视图。
  - planning 成员：在成员执行器调用成员工具前派生。
- **内核接入点**：宿主在 `IsolationPolicy.IsolateEnv` 中调用 `WithView`，不改 `IsolationPolicy` 的定义。只读子 Agent 还可以设 `RoleScope.DeniedTools=[workspace_write]`。
- **子 Agent 的 `todo_write`**：写到自己前缀下的 `todos`。压缩附注读取当前 ctx 前缀下的 todos。

## 7. 与现有机制的关系

- **压缩**：
  - 附注内容：停滞提示，当前前缀的 todos，`plan/approved` 摘要，条目索引（class/key/version，有条数上限，不含正文）。正文由模型用 `workspace_read` 取回。
  - 签名改为 `Annotate func(ctx, span) string`。读存储出错或 ctx 没有 SpaceTask 时，只省略工作区部分，保留停滞提示，压缩不因此失败。
  - 先加 G 侧测试，固定“持久重放时 `Annotate` 调用次数为 0”（F6）。非日志路径的 Recover 会重新计算附注，读到的是当前存储，这是可接受的。
  - H 的 `compactionVersion` 从 "3" 升到 "4"。
- **计划模式**：
  - exit 获批后，宿主代码以 `System: true` 写入 `plan/approved`，WriteKey 规则同 §5.4，`exitTool` 实现 `ReconcilableTool`。
  - 每次获批都覆盖为新版本，同一个 SpaceTask 在不同 session 获批时取最新一版。
  - 计划模式白名单加入 `workspace_list/read/write`。系统键模型写不了。
  - COMPACTION_MERGE 中“保留切换调用对”属于 `Keep`，与此不冲突。
- **planning**：`planning.Plan` 不进 Space，避免两份真相。
- **Memory**：构造入口、记录前缀、工具名都独立；不做 Space→Memory 的自动提升（§14）。
- **大结果引用**：
  - file：只记路径与 SHA256，Space 不读文件。
  - entry：可以在 Space 内校验 Digest。
  - spill 与 context_result：只记标识，标为不可移植（F10）。

## 8. 不做的部分

| 项 | 理由 |
|---|---|
| Logs 分类 | session 日志（恢复）、observe（观察）、durable 操作日志（副作用台账）已有三套 |
| References 分类 | 引用没有独立的生命周期，作为 `Entry.Refs` 字段即可 |
| Space 内存放大对象或二进制 | 超限拒绝，大内容放文件，再登记为 artifact |
| 条目物理删除 | finding、artifact 只追加；note、plan 覆盖；整体由 `Release` 清理 |
| 订阅与事件推送 | 没有读者 |
| 依赖 `PlanExecutor`、`state.PlanWorkspace` | ADR 2D 另行处理 |

## 9. 测试设计

全部表驱动，按调用方的方式调用，断言调用方看得到的结果，跑 `-race`。

| # | 用例 | 位置 |
|---|---|---|
| T1 | 分类表：可变性、必须带 Ref、系统键（模型写被拒、`System` 写通过）、MaxBody，每种违规一行；不可变类同 Digest 重写成功且版本不变，不同 Digest 返回 Conflict | G core |
| T2 | CAS：并发以 `expect_version=0` 写同一键，恰有一个成功，另一个 Conflict；WriteKey 已命中时即使版本不符也返回上次结果 | G core |
| T3 | 幂等：同一 WriteKey 写两次，版本只加 1；持久运行中 CallID 非空时登记账本；同一运行键下 CallID 为空的两次不同写入都生效且不登记；无日志 ctx 不登记；账本超过 K 时淘汰最旧的一项，淘汰后的重试按 §5.3 的规则处理 | G core + tools |
| T4 | 原子与加锁：SaveAll 失败时条目和清单都不变；使用会校验锁的 Store（leasestore 或会校验持锁的假 Store），确认每个 ID 都持有锁；SaveAll 结果未知时走重读判定 | G core |
| T5 | 任务隔离：A 的条目在 B 中不可见；ctx 没有 SpaceTask 时全部拒绝 | G core |
| T6 | Release：之后读写报分区已移除；同一个 SpaceTask 再次使用被拒；与 Write 并发时，等写入完成或让写入报分区已移除，不死锁；Store 未实现 Scoped 时 New 报错 | G core |
| T7 | 持久运行：在 SaveAll 之前和之后各注入一次崩溃，恢复后条目只有一份，结果与未崩溃时一致；Reconcile 的 found=true 与 found=false 两个分支都覆盖；同一 CallID 恢复时，Reconcile 拿到的 class/key 与首次一致 | G tools |
| T8 | View：放宽视图返回错误；写父级或兄弟前缀被拒；根 Agent 写 `agents/` 被拒；子 Agent 写自己前缀下的 `agents/`（孙级）被拒；`agents/A/` 不命中 `agents/AB/`；两个实例并发写各自前缀无冲突 | G core |
| T9 | Result Reference：子级返回的 entry 引用在父级校验通过；条目更新后，旧引用的 Digest 校验失败，不会读到新内容 | G core |
| T10 | Memory 隔离：同一个 Store 同时挂 Memory 与 Space，互相 List 与 Release 不受影响 | G |
| T11 | 不可信标记：`workspace_read` 的输出带有不可信标记 | G tools |
| T12 | 分层：apicheck 新增 `core/taskspace` 第 2 层用例；`verify_imports.sh` 0 findings | G |
| T13 | 大小：超过 MaxBody 被拒；`workspace_read` 分页不切断 UTF-8 字符 | G tools |
| T14 | E2E：工具调用 → 写 note/finding/artifact → 重启恢复 → 最终答复引用条目 | G examples |
| T15 | 压缩：持久重放时 Annotate 调用次数为 0；无 task 或存储出错时附注只保留停滞提示 | G contextpolicy |
| T16 | H 压缩：重启后首次压缩的附注含当前前缀的 todos 与条目索引 | H preset |
| T17 | 计划模式：获批后 `plan/approved` 存在，模型写该键被拒；同一 SpaceTask 的两个 session 先后获批，读到最新一版；exit 崩溃重试不重复写 | H preset |
| T18 | `todo_write`：重启后 todos 仍在；至多一项 in_progress 的校验不变；子 Agent 写入自己的前缀；没有 taskspace 组件时不注册 | H |
| T19 | 子 Agent 路径：前台、后台、planning 成员三条路径各一例，重启恢复后仍是同一个 SpaceTask 和同一个前缀；持久运行但 CallID 为空的两次前台调用前缀不同；嵌套子 Agent 的前缀在父级前缀之内，后台嵌套恢复后也不越出；CallID 为空的后台 spawn 被拒；planning 同一尝试前缀不变、不同尝试前缀不同；前台结果与后台完成后的状态查询返回子级条目引用，父级按引用 Resolve 通过，超过 16 条时截断，其他任务查询不返回 | H |

变异检查：去掉账本判重、去掉 CAS、放宽 View、去掉保留前缀、Release 后仍可读、只锁 manifest、去掉 `HasJournal` 条件，七个变异都须被测试杀死。

## 10. 交付批次

每批经独立复审、修复、提交后，才进入下一批。

1. G：`core/taskspace` + `tools/taskspace` + apicheck 分层表、IMPORT_LAYERING、CHANGELOG，测试 T1–T14。只新增包，要通过 `check_api_compat.sh`，并决定是否列入稳定包清单（默认不列，作为实验包）。
2. G：`Annotate` 增加 ctx（破坏性），测试 T15。批次 1 和 2 合并进 master 后由 auto-tag 发版。
3. H，依赖 G 新版本：
   - 3a：preset 组件、`todo_write` 迁移、压缩附注、`compactionVersion` 升到 4，测试 T16、T18。
   - 3b：计划模式 `approved`、子 Agent 三条路径的 View、`SpaceTask` 与父级前缀的持久化、`examples/coding-agent` 同步，测试 T17、T19。
4. 文档：更新能力矩阵与 current-state。

## 11. 裁决记录（owner 已全部按推荐裁决）

1. 命名：包 `core/taskspace`，类型 `Space`，工具 `workspace_*`。
2. 方案：A。
3. 分类：plan、note、finding、artifact 四类；finding 必须带证据且不可改。
4. spill 与 context_result 的引用：只记标识，标为不可移植。
5. `Annotate` 改为 `func(ctx, span)`（G 破坏性）。
6. 计划模式放行 `workspace_write`；`plan/approved` 是系统键。
7. 没有 taskspace 组件时不注册 `todo_write`。
8. 子 Agent 可读父任务全部内容，只写自己的前缀。按复审定稿，前缀为“父级可写前缀 + `agents/<名>/<实例>/`”（§6）。
9. note 的 MaxBody 默认 100000 字节；每个任务的条目数由宿主配置，默认不限。账本已移入条目并有上限，manifest 只随条目数增长。
10. H 直接替换 `coding.Workspace.Todos()` 与 `todo_write`，不留过渡。
11. 实现 3b 时补充裁决：后台子 Agent 缺 CallID 时拒绝 spawn（H 行为变更，记为破坏性）；planning 成员的实例取 `AttemptKey` 哈希，名取行 ID（§6）。
