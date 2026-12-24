# 污点随会话日志持久化（G-22）

状态：已确认，已在分支 `fix/g22-session-taint` 实现。

## 问题

污点记在 `state.UnifiedState` 上，只有开启 `Context.SessionState` 时才随 `turn/end` 写进会话日志。宿主只配 `SessionLog`、同一会话换一个新 Agent 实例（按请求新建或进程重启）时，历史里的不可信内容照常发给模型，污点却是空的，非只读工具不经审批就执行。`git archive` 副本里的测试已复现：第一轮调用返回不可信结果的工具，第二轮的新实例执行写工具 1 次，没有发起审批。

受影响的不只是工具结果。检索和记忆召回打的污点同样丢失，而模型据此写出的回答留在历史里。

## 目标

- 只要配置了 `SessionLog`，从日志还原历史时就带回产生这些消息时的污点，与 `SessionState` 是否开启无关。
- 上下文压缩改写消息后污点不丢。
- 回退或中止撤销掉的内容，其污点不再从日志还原（限制见“撤销的范围”）。

不在范围内：子 Agent 工具结果持久重放丢污点（G-15）、图编排步骤间丢污点（G-03）。它们不经过会话日志的历史还原。

## 方案选择

| 方案 | 代价 | 结果 |
|---|---|---|
| 污点写在每条消息事件上 | 日志多一个字段；`Recorder.Sync` 签名变化 | 采用：回退能按消息位置撤销污点 |
| 污点写在 `turn/end` 上，读取时包括已退回的轮次 | 只多一个字段；回退不能清除污点 | 未采用 |
| 配置 `SessionLog` 时强制开启 `SessionState` | 现有装配构建失败；退回到轮次中间时仍丢污点 | 未采用 |

## 设计

```mermaid
flowchart LR
    subgraph 写入
        T[工具结果 / 检索 / 记忆召回] --> S[UnifiedState 污点集合]
        S -->|Sync 时取快照| M[消息事件的 taint 字段]
    end
    subgraph 还原
        M --> A[未撤销的事件]
        A -->|取并集| S2[新实例的 UnifiedState]
        S2 --> G[Dispatcher 对非只读工具发起审批]
    end
```

### 日志格式

`session.MessageData` 增加字段：

```go
// Taint is the taint set of the run when the message was recorded.
Taint []string `json:"taint,omitzero"`
```

它出现在 `user/message`、`assistant/message`、`tool/result` 以及 `history/rewrite` 的各条消息上。`system/message` 由宿主生成，不带。`session.TurnStart` 增加同名字段，记本轮开始时的污点集合，即还原并取并集之后的值。记的是写入时刻的整个污点集合，不区分是哪条消息引入的：污点本来就只增不减，取并集即可还原。

`schemaVersion` 不变。旧日志没有该字段，照常读取。

### 写入

`Recorder.Sync` 增加参数：

```go
func (r *Recorder) Sync(ctx context.Context, messages []llm.Message, tools map[string]ToolMeta, taint []string) error
```

`Sync` 只给本次新写的事件带 `taint`。比较消息是否相同时不看污点，已写过的事件不因污点增加而重写。上下文压缩产生的 `history/rewrite` 带当时的污点；被它替换的原事件仍在日志里，两处都参与还原。

`builder` 在唯一的写入点 `sessionTurn.sync` 传入 `a.state.TaintedBy()`，在写 `turn/start` 时填它的 `taint`。仓内另一个调用方 `memory/memeval/system.go` 传 `nil`。

### 还原

`core/session` 增加：

```go
// Taint returns the union of the taint recorded on the turn/start and message
// events that have not been undone.
func Taint(events []Event) ([]string, error)
```

读取范围是 `Active(events)`，包含已被压缩改写替换的原消息。

`openSessionTurn` 的三条分支都在 `restoreSessionState` 之后调用它，把结果交给 `a.state.AddTaint`。顺序不能反过来：`restoreSessionState` 会用日志里的状态整体覆盖当前状态。

| 分支 | 传入的事件 |
|---|---|
| 开始新轮次 | `rec.Events()` |
| 恢复中断的持久轮次 | 本轮之前的事件，加本轮的 `turn/start` |
| 重放已完成轮次 | 本轮之前的事件，加本轮的 `turn/start` |

后两条分支需要本轮的 `turn/start`：上一轮被中止时，它的事件已撤销，但原执行的内存里仍带着它的污点，本轮的审批由此而来。只读本轮之前的事件，新实例恢复时会跳过审批直接执行工具。

本轮内产生的污点不从消息事件读取，仍在回放时重新打上：工具结果靠操作日志里的标签，检索、记忆和工具上下文靠各自的记录。原执行中发生在污点之前的调用，重放时不会提前看到它。

### 撤销的范围

回退或中止之后，读日志的新实例不会还原被撤销内容的污点。未开 `SessionState` 时，做过这些内容的旧实例内存里仍有污点，它继续执行就会把污点写进后续事件。因此撤销只在此后由新实例（或新状态）接着执行时成立。开启 `SessionState` 时状态按日志回退，没有这个限制。

本次不另外区分日志来源与宿主来源的污点：逐轮重算一旦算错就会漏污点。

## 行为变化

- 同一会话换新实例后，非只读工具可能开始要求审批；没有配置 `Approver` 时调用被拒绝并退回模型。
- 清除污点不能再靠换一份新状态：污点会从日志还原。要清除只能开新会话，或回退到污点出现之前并换用新实例。
- 多个会话共用一个 Agent 时污点本来就互相传染（指南已要求每会话一个 Agent）。改动后，传染到的污点还会写进各自的日志。
- 改动前写下的会话仍不带污点；滚动升级期间旧版本进程写入的消息也不带。
- 从日志还原的污点不受当前 `TrustedSources` 影响：宿主后来信任某个来源，旧会话仍按污点处理。
- `Recorder.Sync` 是稳定包的公开方法，签名变化是破坏性变更。仓内调用方（`builder`、`memory/memeval`、测试）同步修改，三个下游仓库没有调用它。

## 测试

每项先写失败用例。

| 场景 | 期望 |
|---|---|
| 新实例，只配 `SessionLog`，上一轮有不可信工具结果 | 写工具发起审批 |
| 同上，污点来自检索、记忆召回 | 污点还原 |
| 上一轮之后发生上下文压缩，再换新实例 | 污点还原 |
| 回退到污点出现之前，再换新实例 | 污点为空 |
| 同一实例中止或回退后再跑一轮，再换新实例 | 污点保留 |
| 上一轮带污点且被中止，本轮等待审批，新实例恢复 | 批准前工具执行 0 次，拒绝后仍为 0 次 |
| 压缩后回退到改写点之前、之后，分别换新实例 | 污点与保留下来的消息一致 |
| `Fork` 或 management 复制出的会话，用新实例读取 | 污点还原 |
| `FileStore` 写入后读出 | `taint` 字段保留 |
| 子 Agent 继承外层污点写入自己的日志，再单独读取 | 污点还原 |
| 检索或记忆打上污点后模型调用失败，下一轮换新实例 | 中止轮次的内容不进历史，污点为空 |
| 退回到带污点轮次的中间位置 | 保留下来的消息带污点则还原 |
| 持久执行重放已完成轮次 | 审批次数与原执行一致 |
| 同时开启 `SessionState` | 结果不变 |
| 旧日志（无 `taint` 字段） | 正常读取，污点为空 |
| 纯对话路径与原生工具循环 | 两条路径都写入 `taint` |

## 同步修改

- `docs/guides/EXECUTION_GOVERNANCE.md` 与 `_CN`：第 79 行关于 `recall_history` 的理由、第 84 行关于污点生命周期和清除方式。
- `core/session/README.md` 与 `README_CN.md`：事件字段。
- `CHANGELOG.md`：破坏性变更、行为变化、旧会话不补污点。
- `bash scripts/check_api_compat.sh` 用 `ALLOW_BREAKING=1`。
- 审计报告中的 G-22 在实现合入后更新状态。
