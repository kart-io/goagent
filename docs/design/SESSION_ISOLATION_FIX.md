# 会话与作用域隔离修复方案（第 4 批 P1，7 条）

状态：技术口径由 AI 定稿，在 `fix/isolation` 分支实现；合并须用户许可。
基线：`fix/duplicate-effect`（PR #85，未合并）。
来源：`docs/reviews/BUG_HUNT_R2_REPORT.md` 第 5 节。

## 1. 问题与修法

| 编号 | 问题 | 修法 | 位置 |
|---|---|---|---|
| `tools-sub-01` | 拒绝、询问规则只比较首词的文件名，规则自身写成带路径的命令时永不命中 | 先按原词比较，再按文件名比较，任一命中即算 | `tools/policy/policy.go` `restrictedPrefix` |
| `tools-sub-17` | API 工具实例自带 cookie jar，甲会话的登录态会随乙会话的请求发出 | 工具的客户端不保存 cookie | `tools/http/api_tool.go` |
| `builder-contextpolicy-03` | 只凭正文识别卸载引用，工具返回伪造引用即可劫持别名或令最后一次请求失败 | 引用用带外 `llm.Kind` 标识 | `llm/client.go`、`builder/contextpolicy/offload.go` |
| `builder-r2-01` | 工具内用 `child.Start` 运行的子 Agent 继承父会话历史 | `Handle` 每轮都绑定自己的历史，首轮为空 | `builder/handle.go` |
| `builder-r2-03` | 嵌套 Agent 沿用父 Agent 自动生成的结果作用域，结果不释放或互相冲突 | 非持久执行的临时作用域不外传给嵌套 Agent；持久执行键照旧沿用，否则宿主按运行键释放时会漏掉子 Agent 的证据 | `builder/offload.go` |
| `multiagent-r2-01` | 交接成员沿用父会话 ID，共用会话日志、记忆、授权与缓存 | 每次委派绑定独立的默认会话 | 见第 3 节 |
| `management-01` | 分叉命令重试时在会话锁上无限等待，整个 worker 停住 | 源会话忙时直接返回；取锁限时 | `management/session.go` |

## 2. 关联逻辑

| 关联点 | 现状 | 对修法的约束 |
|---|---|---|
| `llm.Message.Kind` | 不发给模型，不计入请求摘要；会话日志与 PreStep 日志单独保存并还原 | 带外标识在恢复与续接后仍有效 |
| `historyKey` | 只有 `builder/tool_events.go` 读取；`runEvents` 载入会话日志时会覆盖它 | 首轮写空历史没有其他影响 |
| `ResultScope` | 宿主可用 `WithResultScope` 指定，也可由 Builder 生成 | 须区分两者：由宿主释放的（宿主指定的作用域、持久执行键）继续沿用 |
| 会话 ID | 审批授权、工具缓存、结果落盘、A2A `contextId`、`Observed`、`Checkpointed`、记忆、会话日志、观测事件共用 | 只改日志 ID 会让工具与日志不一致，须整体切换 |
| `execution.Scope.Bind` | ctx 会话与 Scope 不同即报错 | 成员自建 Scope 时，委派的默认会话不算冲突 |
| 记忆粘滞 | 会话读过共享记忆后，模型不得改写长期记忆 | 换会话 ID 会绕过它，须同时检查父会话 |
| `Checkpointed` | 宿主用父会话查询、回滚改动 | 成员的改动仍须归到根会话 |
| 管理面重试 | `ErrManagementBusy`、`ErrLockUnavailable` 都走重试，不会定案为失败 | 限时取锁不会误判分叉失败 |

## 3. 委派会话（`multiagent-r2-01`）

- `HandoffTools` 在 `IsolateMember` 之前绑定派生会话 ID。持久运行由执行键与成员名算出，恢复后不变；非持久运行每次新建。
- 派生 ID 只是默认值。优先级：成员的 `Identity.SessionID` 或成员 Scope 的会话 ID → `IsolateEnv` 中宿主绑定的 ID → 派生 ID。
- 成员开始执行时确定会话 ID，工具、日志与缓存都看到同一个值。
- ctx 同时保存父会话链：记忆粘滞检查链上所有会话；结果写入成员的轮次绑定（`TurnMemory.SharedParent`），供脱离 ctx 的后台抽取判定；`Checkpointed` 使用根会话。
- 图节点的 `IsolateMember` 不变。

## 4. 风险

| 失败模式 | 影响 | 缓解 |
|---|---|---|
| 经委派绕过“读过共享记忆不得写长期记忆” | 不可信内容写入长期记忆 | 检查父会话链；回归测试 |
| 宿主按父会话回滚时漏掉成员改动 | 回滚不完整 | `Checkpointed` 用根会话；回归测试 |
| 持久恢复时派生 ID 变化 | 成员历史丢失、审批授权失配 | 由稳定的执行键算出；回归测试 |
| 父会话的审批授权不再适用于成员 | 成员多一次审批 | 这是隔离目的；写入 CHANGELOG |
| 成员的 A2A 任务不能由父 Agent 续接 | 需要续接的宿主受影响 | 成员显式设会话 ID；写入 CHANGELOG |
| 会话库中每次委派多一个日志 | 存储增长 | 由宿主清理；文档说明 |
| 旧会话日志中的卸载引用没有标识 | 升级后不能再读回 | 按“不考虑旧数据”处理；写入 CHANGELOG |
| 依赖 cookie 保持登录的宿主 | 请求变为未登录 | 用 `WithHeader("Cookie", …)`；写入 CHANGELOG |

回滚：每条一个提交，可单独 `revert`。

## 5. 文档同步

`tools/policy/README(_CN).md`、`tools/http` 说明、`builder/contextpolicy/README(_CN).md`、`builder/README(_CN).md`、`harness/env/README.md`、`docs/guides/` 下的 `MULTI_AGENT_PATTERNS`、`COMPOSABLE_ORCHESTRATION`、`CONTEXT_POLICY`（均双语）、`CHANGELOG.md`。

另有 `memory/README.md` 与 `docs/guides/MEMORY_RUNTIME(_CN).md`（委派沿用共享记忆限制）。

## 6. 验证

分支 `fix/isolation`，每条一个提交（`builder-r2-01` 与 `builder-r2-03` 合为一个）。全量 `go test -race ./...` 82 个包通过，`golangci-lint` 0 问题，导入分层、格式、API 兼容检查通过。未用真实 A2A 服务验证 `contextId` 的变化。
