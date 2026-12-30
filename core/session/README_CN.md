# core/session — 会话事件日志

[English](README.md) | [中文](README_CN.md)

追加写的会话日志：模型看到的对话、轮次边界与持久操作的快照都记在同一份日志中。设计与取舍见 [设计文档第 6、16 节](../../docs/design/HARNESS_CORE_DESIGN.md)。

```go
store, _ := session.NewFileStore(dir) // 或 session.NewMemoryStore()

agent, _ := builder.Build(ctx, builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: client,
    Tools:  tools,
    Identity: builder.IdentityConfig{
        SessionID: sessionID,
    },
    Context: builder.ContextConfig{
        SessionLog: store, // 历史从日志推导，不再读取记忆
    },
})

// 持久运行：durable 的操作快照写入同一份日志
ctx = durable.WithJournal(durable.WithExecutionKey(ctx, runKey), session.DurableStore(store, sessionID))
```

日志只追加、不压缩，每次写快照都保留旧快照。上面的写法适合 Agent 会话；宿主直接运行的持久图每步都保存整个状态，状态随轮次增大时日志按轮数的平方增长，应改用独立的 `durable.Store`（单机用 `durable.FileStore`，多实例用 contrib 的 `durable/pgstore`），它只保留每个 ID 的最新快照。分开存放后，`store.Fork` 不再带上图的进度。management 任务中的图仍使用会话日志，分叉与核对依赖它。

## 事件

事件标识统一使用 `github.com/kart-io/goagent/constants` 中的 `SessionEvent*`，例如 `constants.SessionEventUserMessage`、`constants.SessionEventBoundarySnapshot`；原 `session.Type*` 入口已删除。`session.Event`、`MessageData` 等事件结构及日志行为保持在本包。

| 类型 | 内容 |
|---|---|
| `turn/start`、`turn/end` | 一轮的输入、答复与用量，开启 Builder 的 `Context.SessionState` 时 `turn/end` 另带状态（`session.LastState` 取未撤销的最后一条）；中断的轮次在下一轮开始时记为 `aborted` |
| `system/message`、`tool/definitions` | 与上次不同的 system 提示词与工具定义，不进入对话，供导出 |
| `user/message`、`assistant/message`、`tool/result` | 一条对话消息；`tool/result` 带工具名与是否成功 |
| `history/rewrite` | 对已有历史的改写（压缩、钩子补充的上下文等），`Surface` 指出被替换的区间 |
| `session/rewind` | 退回：撤销区间内的全部事件 |
| `session/schema` | 会话日志的格式版本，`{"version":1}`；与会话首个 `turn/start` 在同一次 `Append` 写入；`management` 的历史查询不返回它 |
| `boundary/snapshot` | `core/durable` 的一次快照写入，按执行键寻址 |

`DeriveMessages(events)` 是模型历史的唯一来源：按顺序取消息，`session/rewind` 与中止的轮次撤销其区间内的事件，`history/rewrite` 在其余事件上替换消息。

`turn/start` 与消息事件带 `taint`，即写入时运行已有的不可信内容来源。`Recorder.Sync` 以参数接收它，`session.Taint(events)` 返回未撤销事件上的并集。

## 记录方式

Builder 在每次模型请求前把实际发送的对话（不含 system 与运行上下文）与日志推导的结果比较：新增的消息逐条记录，被 PreStep、压缩等改写的历史记为一条 `history/rewrite`。因此每次请求都能由 `system + DeriveMessages + 运行上下文` 重建，记录与具体的改写方式无关。

- 上一轮未结束时：持久运行以同一执行键恢复则续写该轮（回放的消息与已记录的一致，不会重复），否则该轮记为中止，其消息不进入历史。
- 同一会话同时只应有一个 Agent 写入消息；其他写入者追加的对话使写入返回 `session.ErrSessionConflict`。持久操作的快照可与之交错写入。
- 支持普通流式聊天（`llm.Client`）与原生工具循环；无工具聊天同样支持历史、持久回放与 Fork。

持久运行以相同执行键、原始输入重放最后一个已完成轮次时，Builder 使用该轮之前的历史，不追加新轮次或重复消息，并重新执行最终输出验收。完成重放启用 `durable.WithReplayOnly`：`Do` 只接受已完成且意图、策略匹配的记录，不创建新操作，也不执行 `run` 或 `Reconcile`；更换 Agent scope、丢失记录或遇到未完成记录时拒绝重放。授权及其他宿主回调仍须自行保证只读和幂等。

新输入、后续轮次、已中止或退回后的会话使用新的执行键。旧执行键不能重新激活被退回的效果。

## 存储

`Store` 提供 `Append`（按期望序号做比较并交换）、`Read`、`List`、`Fork`、`Lock(ctx, id, name) (lockCtx, unlock, err)`：

- `FileStore`：每个会话一个 JSONL 文件，每行是一次 `Append` 的全部事件，写入中崩溃留下的不完整行在读取时忽略、下次追加前截掉；追加在会话级 flock 内完成并 fsync。`AppendAll` 或 `Fork` 已生效但后续步骤失败时，错误匹配 `durable.ErrCommitIncomplete`：应重新读取，照原样重试会得到 `ErrSessionConflict` 或 `ErrSessionExists`。
- `MemoryStore`：进程内实现，用于测试。
- PostgreSQL / 租约后端：[goagent-contrib 的 `durable/pgstore`](https://github.com/kart-io/goagent-contrib/tree/master/durable/pgstore) 与 `leasestore.SessionStore` 以租约实现 `Lock`，租约丢失时以 `durable.ErrLeaseLost` 取消返回的 `lockCtx`，并在 `Append`/`AppendAll` 中统一校验所持租约令牌（同时覆盖对话事件与持久快照的 fencing）。

自行实现 `Store` 时用 `sessiontest.Run` 验证契约，传入同一后端上的两个实例模拟两个进程；以租约实现 `Lock` 的后端经 `Options.Leases` 另跑接管、租约丢失取消与对话/快照 fencing 用例。

事件使用独立所有权：`Append/AppendAll` 返回后调用方可以复用输入的 `Data` 与 `Surface`；修改 `Read` 的返回值不会改变日志或 `Fork` 的源与分支。`Recorder.Append`、`OpenRecorder` 和 `Recorder.Events` 返回的事件也与记录器内部状态隔离；修改已有返回值不会形成一次日志更新。自定义 Store 应保持相同约定，不能让内存与文件后端产生不同恢复结果。

首次追加写完之前失败或退出，会留下空文件、半截文件头，或文件头加半截批次；这样的会话视为不存在：`Read` 返回 `session.ErrSessionNotFound`，`List` 不列出，该 ID 可以作为 `Fork` 的目标。下次非空追加会重建完整文件头、同步文件及目录，再返回成功。完整但非法的文件头仍拒绝读取与追加，不会把损坏数据当空会话覆盖。

`Rewind(ctx, store, id, to, expected)` 以调用方看到的最后序号做比较并交换，其间有新写入时返回 `session.ErrSessionConflict`。被撤销的事件仍保留在日志中；持久操作的快照不受影响。`Fork` 把会话的前缀复制为新会话。

`CheckSchema(events)` 按当前 schema 版本检查一份会话的原始事件（`OpenRecorder` 返回的，不是 `Active` 或 `Derive` 的结果）：`session/schema` 事件的版本不同，或日志含 `turn/start` 却没有 `session/schema` 事件（schema 版本出现之前的日志）时，返回 `session.ErrSessionSchema`。没有 `turn/start` 的日志通过，事件位置不限。Builder 打开会话的每条路径都会调用它，memory worker 读日志前也会调用；不迁移、不补写，调用方须换新会话 ID 或清理旧日志。自己追加 `turn/start` 的代码须在同一次 `Append` 里写入 `session.NewSchemaEvent()`。

`Deleter` 是可选能力：`Delete(ctx, id)` 删除会话及其全部事件，会话不存在时同样成功，由它分叉出的会话是独立副本、不受影响。`MemoryStore` 与 `FileStore` 都实现了它（`FileStore` 一并删除该会话的锁文件，Windows 上保留）；调用方须确保没有写入方仍在追加。实现了 `Deleter` 的自定义 Store 由 `sessiontest.Run` 一并验证。

`Validate(events)` 校验一份完整日志（即 `Read(ctx, id, 0)` 的结果），返回包装 `session.ErrSessionInvalidLog` 的第一处违例：序号从 1 起连续；已知事件类型能解码，消息角色与事件类型相符；`turn/start` 与 `turn/end` 交替，中止的 `turn/end` 恰好撤销本轮；`Surface` 只出现在 `history/rewrite`、`session/rewind` 与中止的 `turn/end` 上，且只覆盖之前的事件；中止的 `turn/end` 须覆盖本轮其后的全部消息，退回区间止于本事件之前。`session/schema` 的版本须为正整数，且不能带 `Surface`。未知事件类型放行但不能带 `Surface`；止于轮次中途的前缀合法。Builder 不在每轮调用它：Builder 自己写出的日志由测试保证，而对存量日志校验失败会让会话无法使用且无修复手段。手写或导入事件的宿主应在该入口调用，如 `management.ForkSession` 在复制前缀前所做；`sessiontest.Run` 对自定义 Store 读回的每份完整日志执行校验。

从持久运行的某一点分叉并继续：`store.Fork(ctx, src, dst, seq)` 之后，对 `dst` 以同一执行键恢复（`Identity.SessionID: dst`、`session.DurableStore(store, dst)`）。分叉点之前完成的操作回放，之后的实跑，原会话不变。分叉点应选在消息事件上（如某条 `tool/result` 的序号）；落在某个操作的开始与完成之间时，恢复该操作返回需宿主处理的错误，与进程在该处崩溃相同。

## 轨迹导出

```go
traj, _ := session.BuildTrajectory(events)
traj.WriteOpenAI(w)   // {"messages": [...], "tools": [...]}，OpenAI 微调格式
traj.WriteShareGPT(w) // {"conversations": [...], "system": "...", "tools": "..."}，LLaMA-Factory 的 sharegpt 格式
traj.Stats            // 每个工具的调用次数与失败次数
```

导出的是模型最终看到的对话（压缩与退回之后）。ShareGPT 要求用户侧与模型侧交替：同一回合的多个工具调用或结果合并为 JSON 数组，工具结果之后紧接的用户消息（运行中追加的输入）附在 observation 之后；助手在工具调用旁写的正文与消息中的图片不导出，需要保留时用 `WriteOpenAI`。`WriteOpenAI` 把图片写成 `image_url` 内容块，只有 `Ref`、没有 `URL` 的图片返回错误，须先把引用解析到 `traj.Messages`。

## 测试

```bash
go test ./core/session/... ./builder/ -run 'Session|Store|Derive|Export|Recorder|Conformance'
```
