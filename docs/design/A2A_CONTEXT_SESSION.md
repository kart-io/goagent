# A2A contextId 与管理会话的映射

状态：owner 已确认五个决策点均选 a，已实现（提交 `98521b77`）。实现与方案的出入见文末「实现记录」。

## 背景

W-G 方案 A 要求客户端按会话派生 contextId 发给远端。a2a-go SDK 服务端会保留并强制校验客户端传入的 contextId，goagent 自家的 `management/a2a` 服务端却不会。它把 contextId 当作已有的管理会话 ID：

- `handler.go:313`：`Start(... SessionID: m.ContextID ...)`。contextId 为空时新建会话，并以会话 ID 作为 contextId 返回；不为空时按会话 ID 读取，读不到就返回 task not found。
- 会话只按租户与 `Authorizer` 鉴权（`TenantAuthorizer` 只看租户），不记录创建者 Subject。拿到同租户另一调用方的会话 ID，就能往那个会话里续写。
- `tasks/get`、`tasks/cancel`、`tasks/resubscribe` 与接续 send 都只经 `Service.Task` 校验租户与 agent，同样不看 Subject。

实测证据见会话暂存目录中的 `wg-probe-goagent-server.txt`。

## 已核实的现状

| 项 | 事实 | 位置 |
|---|---|---|
| 存储模型 | 文档存储，`(Kind, TenantID, ID)` 唯一，数据为 JSON | `management/types.go`、`memstore`、pgstore `mg_sessions` |
| 重复插入 | memstore 返回 `ErrManagementConflict`；pgstore 把 23505/23503 映射为 `ErrManagementConflict` | `memstore/store.go`、`pgstore/store.go:95` |
| 事务 | memstore 用一把锁串行化事务；pgstore 依靠主键约束保证并发插入只成功一次 | 同上 |
| pg 表约束 | 只校验 `data->>'id'` 与 `data->>'tenant_id'`，其余字段都在 `jsonb` 里 | `pgstore/schema.go:39` |
| ID 格式 | 由 `uuid.NewString()` 生成；表列为 `text`，没有长度约束 | `service.go:65` |
| 会话写回 | 删除、分叉、提交任务、worker 准备与回收都会把 `Session` 结构整体编码后 CAS 写回 | `session.go:179/285`、`task.go:155`、`worker.go:393/598` |
| 幂等记录 | `mutate` 的记录按 `IdempotencyRetention` 过期，不能用作永久的 contextId 映射 | `service.go:183` |
| 删除 | 先标记为 `deleting`，有活动任务或未完成分叉时冲突 | `session.go:138` |
| HTTP API | openapi 只描述请求参数，没有定义 Session 的响应结构，新增字段不需要改 openapi | `httpapi/openapi.yaml` |
| 其他入口 | MCP 服务端的 `session_id` 仍按原始会话 ID 使用，不在本单元范围内 | `mcpserver/server.go:91` |

## 方案

```mermaid
flowchart TD
  A[message/send] --> B{带 taskId?}
  B -- 否 --> C{contextId 为空?}
  C -- 是 --> C1["服务端按调用方与消息 ID 派生 ctx-…"]
  C -- 否 --> D
  C1 --> D["会话 ID = a2a. + sha256(Tenant, Subject, AgentID, contextId)"]
  D --> E{会话存在?}
  E -- 否 --> F["Insert 新会话<br/>context_id、owner 写入 JSON"]
  F -- 冲突，并发方已建 --> E
  E -- 是 --> G{"owner = Subject<br/>agent 与 context_id 一致?"}
  G -- 否 --> X[按不存在拒绝]
  G -- 是 --> H["protocol.Start(ContextID) 提交任务"]
  B -- 是 --> T[读任务与所属会话]
  T --> G2{"任务 agent 一致、任务提交者 = Subject<br/>会话 owner = Subject 且 ID 可重新推导<br/>contextId 为空或与会话一致?"}
  G2 -- 否 --> X
  G2 -- 是 --> H2[接续任务]
  H --> R[响应 contextId = 会话的 context_id，原样返回]
  H2 --> R
```

1. **模型**：`Session` 新增两个字段，`ContextID string \`json:"context_id,omitempty"\``，以及 `Owner string \`json:"owner,omitempty"\``（创建者的 Subject）。只有经 A2A contextId 建立的会话会填写这两个字段。
2. **确定性会话 ID**：`a2a.` 加 `sha256` 摘要，摘要输入用长度前缀编码 Tenant、Subject、AgentID、contextId，与 `mutate` 的 digest 写法一致，避免拼接歧义。会话事件日志按 `LogID`（`management/session/<会话 ID>`）全局寻址、不分租户，租户必须进摘要，不能只靠 AgentID 是 UUID 间接区分。
   - 跨租户：会话文档按租户分区，会话 ID 与事件日志也因租户进摘要而不同，互不可见。
   - 跨 Principal：两边得到不同的会话 ID，即使用同一个 contextId 也不会复用对方的会话。
   - 映射不依赖会过期的幂等记录。
3. **取或建**：新增 `Service.ContextSession(ctx, a, agentID, contextID) (Session, error)`。
   - 鉴权与 `CreateSession` 相同（`session.write`，使用未发布版本时另需发布权限）。
   - 在事务内读取确定性 ID：已存在就校验 `Owner == a.Subject`、`AgentID`、`ContextID`，任一不符都按 `ErrManagementNotFound` 返回；不存在就按 `CreateSession` 的逻辑插入新会话，连同 `create_session` 命令与审计记录。会话的构造逻辑抽成 `CreateSession` 与本方法共用的内部函数。
   - 事务以 `ErrManagementConflict` 失败时，说明并发方先建成了，重读一次并走同样的校验，最多重试一次。
   - 并发时只有赢家的事务提交，所以命令与审计各只有一条。
4. **A2A handler**：
   - 新任务：contextId 为空时由服务端派生 `"ctx-" + protocol.Key(a, agentID, "context/"+messageID)` 的摘要部分。不用随机值：同一消息重试须落到同一会话，`protocol.Start` 的幂等提交才能取回原任务。随后以 `ContextID` 调用 `protocol.Start`。
   - 带 taskId 的接续 send，以及 `tasks/get`、`tasks/cancel`、`tasks/resubscribe`：经新增的 `Service.ContextTask(ctx, a, agentID, taskID)` 读出任务与所属会话，校验任务 agent、任务提交者 `Task.Actor.Subject == Subject`、会话 `Owner == Subject`、`AgentID` 一致且会话 ID 与按 `ContextID` 重新推导的值一致，任一不符按 task not found 拒绝，不返回任务内容。读取走 `GetTask`/`GetSession`，`Authorizer` 的拒绝同样映射为不存在。接续 send 同时校验 contextId 为空或等于会话的 `context_id`。
   - 响应里的 `contextId` 一律取会话的 `context_id`，即客户端传入的原值。
   - contextId 超过 256 字节时返回 `InvalidParams`，上限与 `Idempotency-Key` 一致。
5. **`protocol.Start`**：`StartRequest` 新增 `ContextID`，与 `SessionID` 互斥（同时设置返回 `ErrManagementInvalid`）；设置时经 `ContextSession` 解析会话。

## 数据库变更

不需要 DDL。新字段写在 `mg_sessions.data` 的 jsonb 里，现有 CHECK 只约束 `id` 与 `tenant_id`。也不需要回填数据，因此本单元没有需要 owner 在生产执行的 SQL。

## 兼容性影响（破坏性变更，写入 CHANGELOG）

1. 不再把 contextId 当作原始会话 ID 使用。经 HTTP API 或 MCP 建立的会话（没有 `owner`）不能再通过 A2A 的 contextId 续写；如果把这类会话 ID 当 contextId 发来，服务端会以它为 contextId 新建一个映射会话。仓库内受影响的有 `management/protocol/integration_test.go:263`（`context_id: se.ID`），以及 `a2a_durable_input_test.go` 中 contextId 的用法，需同步修改。
2. 经 A2A 访问没有 `owner` 的会话下的任务（`tasks/get`、`tasks/cancel`、`tasks/resubscribe`、接续 send）一律返回 not found。
3. 响应中的 contextId 从会话 ID 变为客户端传入的原值；客户端未传时为服务端派生的 `ctx-` 值，不再等于会话 ID。
4. 新建会话的 ID 从 uuid 变为 `a2a.` 加 64 位十六进制，共 68 个字符。日志 ID `management/session/<id>` 随之变长。

## 迁移风险

1. **新旧实例混跑会丢字段（高）**：旧版本把 `Session` 整体编码后 CAS 写回，会丢掉不认识的 `context_id` 与 `owner` 字段。例如旧 worker 把会话从 preparing 改成 ready，写回后 `owner` 就没了；之后新实例校验时按不存在拒绝，这段对话就断了。管理服务与 worker 必须一次性全部升级，不能滚动混跑；或者先停掉旧 worker 再启动新版本。
2. **混跑期间请求失败（中）**：旧实例收到新客户端发来的派生 contextId，会按会话 ID 查找并返回 not found。先升级服务端，再发布 W-G 客户端。
3. **旧会话不可达（低）**：升级前经 A2A 建立的会话没有 `owner`，升级后无法再通过 A2A 续写，客户端开新对话即可，数据本身保留。
4. **回滚（低）**：回滚到旧版本后，旧版本把 `a2a.` 开头的会话当普通会话处理，读写都正常，但新客户端的 contextId 不再能对应上。

## 测试矩阵（先在旧代码上跑红并留证据）

| 用例 | 期望 |
|---|---|
| 同租户、同 Subject、同 contextId 连续两次 send | 同一个会话，响应 contextId 原样返回 |
| 同 Subject、不同 contextId | 两个不同会话 |
| 同租户、不同 Subject、同 contextId | 两个不同会话；B 用 A 的 taskId 做 get、cancel、resubscribe、接续 send 都得到 not found，拿不到任务内容 |
| 不同租户、同 Subject、同 contextId | 互不可见 |
| 重复创建（第二次走已存在分支） | 不新增会话、命令或审计记录 |
| N 个协程并发以同一 contextId 发送 | 恰好一个会话、一条 `create_session` 命令，所有请求都落到这个会话 |
| 把 HTTP API 建立的会话 ID 当 contextId | 新建映射会话，不进入原会话 |
| contextId 超过 256 字节 | `InvalidParams` |
| 接续 send 带的 contextId 与任务所属会话不一致 | `InvalidParams`，与现状一致 |
| 同租户其他主体经管理接口往调用方会话提交任务 | 经 A2A get、cancel、resubscribe、接续 send 都得到 not found |
| 会话已标为 deleting、尚未删净时以同一 contextId 发送 | `protocol.Start` 返回冲突（A2A 层翻译为 `UnsupportedOperation`），不新建会话 |

并发用例在 memstore 上跑；pgstore 的冲突映射已由 23505 → `ErrManagementConflict` 覆盖，在 contrib 的 storetest 上另加一条“重复 Insert 返回冲突”的契约用例。

## 待确认的决策点

1. **原始会话 ID 作为 contextId**：(a) 不再识别，统一按 contextId 映射（推荐：满足“已存在必须校验 Principal”的要求，旧会话本来就没有 owner，无从校验）；(b) 先按会话 ID 查找，查到没有 owner 的会话就拒绝。b 多一次读取，对调用方也没有实际收益。
2. **任务级 Subject 校验放在本单元**：(a) 是（推荐：只校验会话不校验任务，B 拿到 A 的 taskId 仍能读写，授权边界不闭合）；(b) 留给 W-G 客户端校验。b 防不住直接调用服务端的其他客户端。
3. **会话删除后用同一 contextId 再次发送**：(a) 新建一个空会话（推荐：语义简单，原对话已被显式删除）；(b) 留墓碑，永久拒绝。b 需要新增记录类型与清理策略。
4. **contextId 为空时**：(a) 服务端生成随机 contextId 并建立映射会话（推荐：所有 A2A 会话都有 owner，后续校验路径只有一条）；(b) 维持现状，以会话 ID 作为 contextId。b 会留下没有 owner 的 A2A 会话，与决策 2 冲突。
5. **contextId 长度上限 256 字节**：(a) 采用（推荐：与 Idempotency-Key 一致）；(b) 不设上限。

## 实现记录

- **决策 4 的出入**：未传 contextId 时没有用随机值，而是按调用方与消息 ID 派生。随机值会让同一消息的重试落进另一个新会话，`protocol.Start` 的幂等键虽相同，但会话不同，取不回原任务。派生值同样只属于该调用方，每个 A2A 会话仍有 owner。
- **MCP 用例改写**：`protocol/integration_test.go` 原用例经 A2A 接续 MCP 建立的任务，现改为断言 A2A `tasks/get` 对该任务返回 `ErrTaskNotFound`，审批视图改由 `Describe` 取得。
- **存储契约**：`storetest.RunInsertConformance` 覆盖并发重复 Insert 只有一个赢家、顺序重复 Insert 冲突、不同租户同 ID 互不冲突，以及 CAS、Delete 修订号过期或行不存在时返回 `ErrManagementConflict`、Get 不存在返回 `ErrManagementNotFound`；memstore 已接入。contrib `management/pgstore` 暂未接入：contrib 的 `durable/pgstore` 引用了本仓库已删除的错误哨兵（`ErrScopeRemoved` 等），对当前 goagent 编译不过，待 contrib 升级 goagent 时一并接入，测试结束清理 `DELETE FROM mg_outbox WHERE tenant_id LIKE 'storetest-insert%'`。
- **测试**：`management/context_session_test.go`（并发创建、键推导与拼接歧义、拒绝路径、任务归属、拒绝型 Authorizer 下不泄露存在性），`management/protocol/a2a_context_session_test.go`（A2A 端到端矩阵，含删除后重建）。
- **复审后补充**：
  - 任务级校验加上提交者（决策 2 已采纳并补全）：同租户其他主体经 HTTP API 往调用方的 `a2a.` 会话里 `SubmitTask` 的任务，经 A2A 不可见（先写用例在旧实现上跑红）。
  - 会话处于 `deleting`、尚未删净时，同一 contextId 的新消息由 `protocol.Start` 返回冲突；删净后才建新会话。用例 `TestStartContextIDWhileSessionDeleting` 固定此行为。
  - 隔离边界只在 A2A 入口：`ResourceRef` 不含 owner，HTTP API 与 MCP 在 `TenantAuthorizer` 下仍可让同租户其他主体分叉、删除 `a2a.` 会话或往其中提交任务；`owner` 与 `context_id` 随会话输出对有 `session.read` 的主体可见。已由下文「会话所有权纳入资源授权」修复。
  - 同一 messageId 先后换 contextId 重发时，第二次的 `SubmitTask` 因幂等请求不一致返回冲突，已建出的空会话保留；会话数量没有单独配额。与改动前每条无 contextId 的消息都建会话的情况同类，未在本单元处理。

## 会话所有权纳入资源授权（2026-12-10，审查 R-02）

owner 已定方向（2026-12-08）：同租户不代表有会话操作权，HTTP API、MCP 的读取、分叉、删除与任务提交都须遵循会话所有权。

**方案**

- `ResourceRef` 增加 `Owner`：资源为会话时取会话的 `owner`；资源挂在会话下（任务、审批、命令）时取所属会话的 `owner`。无主会话（`CreateSession` 建出的）`Owner` 为空，行为不变。
- `TenantAuthorizer` 在租户一致之外再要求 `Owner` 为空或等于 `Actor.Subject`，不一致返回 `ErrManagementNotFound`，与跨租户一样不暴露存在性。宿主自定义的 `Authorizer` 自行决定如何使用 `Owner`（例如允许管理员）。
- 所属会话读不到时按不存在处理（fail-closed）：详情返回 `ErrManagementNotFound`，列表跳过该项。
- 列表：`Authorizer` 对某一项返回 `ErrManagementNotFound` 时跳过该项，其余拒绝仍让整页失败。因此一页可能少于 `Limit` 条甚至为空，游标照常推进，翻页以 `NextCursor` 为空判断结束。
- `ForkSession`：子会话继承源会话的 `Owner`（不继承 `ContextID`，A2A 不会路由到它）。子会话复制了源会话历史，归属不能因分叉而放宽。
- 工作器在执行恢复、审批命令前的复检也带上 `Owner`。

```mermaid
flowchart LR
  R[HTTP / MCP / A2A 请求] --> S[Service.auth / getAuthorized / listAuthorized]
  S --> REF[resourceRef：解析资源，按 session_id 取会话 owner]
  REF --> A{Authorizer.Authorize}
  A -->|租户不符或 Owner≠Subject| NF[ErrManagementNotFound，列表中跳过]
  A -->|通过| OK[执行]
```

**兼容性**：`ResourceRef` 新增字段（增量）；默认授权对有主会话收紧（行为破坏性），写入 CHANGELOG。

**测试**：`management/session_owner_test.go` 覆盖他人读取、历史、分叉、删除、提交、读取与取消任务、两类列表，分叉继承归属，无主会话不受影响；`TestOrphanTaskHiddenWithoutFailingList` 覆盖所属会话已不存在的任务；`TestSessionOwnerIsolatesChildResources` 覆盖审批、命令、运行记录与他人审批决定、任务恢复；`TestListSkipsItemsAuthorizerHides` 覆盖自定义 Authorizer 隐藏项与空页翻页。先在旧代码上跑红。
