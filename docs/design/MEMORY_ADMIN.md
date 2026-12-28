# 长期记忆的管理功能：实现文档

日期：2026-11-11；状态于 2026-12-27 更新：第 1 节分页列表已实施（`memory/list.go`，与下文设计一致；游标另绑定排序版本，`Kinds` 顺序与重复不影响过滤摘要），第 2 节共享命名空间已改按 [MEMORY_SHARED_NAMESPACES.md](MEMORY_SHARED_NAMESPACES.md)（方案 C）实施，前置 [长期记忆的删除优先](MEMORY_GOVERNANCE.md) G2 已合并。第 2 节的原接口设计已被否决，现行 API 以方案 C 为准；已支持能力见[运行能力与后续验收](../guides/RUNTIME_READINESS_CN.md)。

本文的两项功能原本是删除优先文档的 G4、G5。它们与删除承诺无关，所以单独成文。本文沿用删除优先文档的存储与版本体系：命名空间 `state` 快照、作用域 ID、`Incarnation`、`Revision`，以及 `Update`。

## 1. 管理端分页列表

```go
type ListOptions struct {
    Kinds          []Kind
    IncludeInvalid bool
    Cursor         string
    Limit          int // 默认 DefaultMemoryListLimit（50），上限 MaxMemoryListLimit（200）
}

type Page struct {
    Records []Record
    Next    string
}

func (m *Memory) List(ctx context.Context, opts ListOptions) (Page, error)
```

- **读取**：读取当前作用域的 `state` 快照，在内存中过滤和排序。快照是一次性读出的，所以每一页内部是一致的。
- **排序**：固定为 `CreatedAt` 降序、`ID` 降序。`Remember` 只创建，`Update` 不修改 `CreatedAt`，所以排序键稳定。
- **游标**：编码了命名空间摘要、作用域 ID、过滤条件摘要、排序版本，以及上一页最后一条记录的 `CreatedAt` 和 `ID`。以下情况会返回 `KindInvalidInput`：
  - 拿到别的命名空间使用。
  - 换了过滤条件使用。
  - 在 `Purge` 之后使用（作用域已经变了）。
- **一致性**：分页之间是弱一致的。翻页期间新写入的记录可能不会出现；在两页之间被物理删除的记录会消失；已经出现过的记录不会再次出现，但同一个 ID 在物理删除后重建的情况除外，因为重建后的记录有新的实例号。
- **不新增模型工具。**

```mermaid
sequenceDiagram
    participant U as 用户
    participant P as 管理端页面
    participant M as memory.Memory
    U->>P: 打开"我的记忆"
    P->>M: List(Limit 50)
    M-->>P: Page{Records（带 Revision）, Next}
    U->>P: 修改一条内容
    P->>M: Update(id, expect = 页面上的 Revision, Patch)
    alt 修订号一致
        M-->>P: 新记录；派生数据已在同一次提交中重算
    else 期间被整理、遗忘或在别处修改
        M-->>P: KindConflict
        P->>M: Get(id)
        P-->>U: 显示最新内容，请用户确认后重试
    end
```

测试：
- 没有并发写入时，分页既不重复也不遗漏。
- 过滤条件生效。
- 游标被用于别的命名空间、别的过滤条件，或在 `Purge` 之后使用时，返回错误。

## 2. 私有加共享的多命名空间读取

> 本节原设计已被评审否决，替代方案见 [MEMORY_SHARED_NAMESPACES.md](MEMORY_SHARED_NAMESPACES.md)（方案 C，已实施）；以下仅保留作历史。

```go
// WithSharedNamespaces 追加只读的共享命名空间，如 {租户, 用户} 下多个 Agent 共用的偏好。
// 须与 WithNamespace 同时使用；写入、修改、遗忘只作用于 WithNamespace 绑定的写命名空间。
func WithSharedNamespaces(ctx context.Context, shared ...[]string) context.Context
```

```mermaid
flowchart LR
    Q[本轮输入] --> W[写命名空间<br/>tenant/user/agent]
    Q --> S1[共享命名空间<br/>tenant/user]
    W --> RW[候选与得分]
    S1 --> RS[候选与得分]
    W --> GW[图谱与社区<br/>只读写命名空间]
    RW --> MG[按 命名空间+ID 去重<br/>按得分合并，取前 RecallK]
    RS --> MG
    P[各命名空间的置顶记录] --> B[召回块]
    MG --> B
    GW --> B
    B -->|共享记录标注 共享| L[模型请求]
```

- **约束**：共享命名空间必须合法，且不能与写命名空间相同，数量不超过 `MaxMemorySharedNamespaces`（4）。每个命名空间各读一份快照。
- **快照与授权**：
  - 共享命名空间在轮次开始时记入 `TurnMemory.Read`。
  - 快照中的引用会带上各自的命名空间和作用域 ID。
  - 恢复运行时，宿主按当前身份重新绑定命名空间；`Hydrate` 会丢掉命名空间已经不在当前绑定内的引用，也就是说授权一旦被移除，对应内容就不会再发给模型。
- **身份与去重**：召回结果、快照引用和 `memory_search` 的输出，都用 `(命名空间, ID)` 来标识记录，去重也按这对值进行。
- **写入只针对写命名空间**：
  - Worker 整理时只读写命名空间，共享记录不会成为整理目标。
  - `Get`、`Update`、`Forget` 只在写命名空间中查找。用共享记录的 ID 调用时，如果写命名空间里没有同 ID 的记录，就返回未找到；如果有，操作的是写命名空间里的那一条。
- **图谱只读写命名空间。** 跨空间的实体合并需要单独设计。
- **授权以宿主为准。** 命名空间只是宿主给出的字符串，本包不判断授权。

测试：
- 两个空间的记录按得分合并。
- 同 ID 不同空间的记录互不干扰。
- Worker 不修改共享记录。
- 写命名空间里没有同 ID 时，`Forget` 共享记录的 ID 返回未找到。

### 2026-12-27 独立评审结论：不能直接实施，须先修正

由未参与设计的独立评审 agent 对照现有实现得出（B1、B3 的代码依据已由作者复核）。以下阻断项修正前不得实施本节：

- **B1 授权撤销在恢复时不生效。** `CheckTurn` 只比较 `Write`（`memory/recall.go:98-103`），`BindTurn` 恢复时原样返回已存的 `Read`（`memory/builder_contract.go:34`），`Hydrate` 用快照里持久化的 `Read` 判定授权（`memory/recall.go:377`）。与上文「恢复时宿主按当前身份重新绑定，授权移除后内容不再发给模型」相反：被移出共享空间的用户恢复旧轮次，仍会读到共享内容；会话日志中的 `Read` 被篡改还可越权。修正：有效读集 = 持久化 `Read` ∩ 宿主当前 `WithSharedNamespaces`，在 `BindTurn`、`Hydrate`、`memory_search` 三处统一执行；新增授权不在已开始的轮次中生效。
- **B2 共享记录经抽取变成私有副本，遗忘或 Purge 后无法级联。** 模型回复里复述的共享内容会被抽取进写空间，`RecordRef` 无命名空间字段（`memory/graph.go:42`）。须二选一：对含共享引用的轮次在抽取时标注或排除并写明「被复述即脱离级联」；或给派生依赖加命名空间字段。
- **B3 去重、置顶、记录行与工具标识按裸 ID。** `memory/recall.go:293-296` 的去重与置顶按 `r.ID`；召回行与 `memory_search` 输出不带命名空间，模型无法区分来源，`memory_forget(id)` 可能误删同 ID 的私有记录。修正：全部改为 `(命名空间, ID)`，输出带「共享」标记，`memory_replace`、`memory_forget` 命中共享 ID 时返回「只读共享记录」而非「未找到」。
- **B4 访问追踪会写共享空间，且共享内容是注入通道。** 多空间召回只对写命名空间调用 `touch`（`memory/access.go:88`），共享记录新近性按 `CreatedAt` 算；宿主把 memory 列入 `TrustedSources` 时共享内容会绕过审批，文档须提示。

实施前还须决定：共享空间读取失败时失败关闭还是丢弃该空间（`Hydrate` 现为整体失败）；多空间置顶顺序与配额（`RecallRunes`/`CoreRunes` 为单一余额）；时间过滤候选每空间各 `K*16`，5 个空间即 5 倍查询量；每空间一份快照读取的容量与延迟（最多 5 个满载空间约 100 MiB 缓存占用，为推断，未实测）；测试清单补：授权撤销后恢复、篡改 `Read`、共享空间 Purge 后 `Hydrate`、跨空间同 ID 的 Forget 与 Replace、共享置顶挤占、共享读取失败、复述后抽取、`touch` 不写共享空间、缓存键随共享空间变更失效。

较稳妥的替代：第一期只做「共享只读召回」——不进入抽取，轮次整体标记，不做级联，在文档中明确宿主承担复述风险。

未验证：`Update` 只改正文时模型缓存键是否失效；回退到旧版本后含共享引用的轮次行为。
