# 第五批 P1 修复方案（17 条）

- 分支：`fix/p1-rest`，基于 `fix/isolation`（后者基于 PR #85 的 `fix/duplicate-effect`）
- 来源：`docs/reviews/BUG_HUNT_R2_REPORT.md` 第 5 节
- 原则：不考虑旧数据；先查关联逻辑再改；每条先写失败测试，单独提交，可单独回滚

## 1. 关联逻辑与改法

| 编号 | 位置 | 关联逻辑 | 改法 |
|---|---|---|---|
| `management-sub-01` | `management/adapters/graph.go` `Build` | worker 按 `Binding.Runtime != nil` 决定失败后能否重试 | 出错时只返回 `Cleanup`，与 `native.go` 一致 |
| `core-durable-01` | `core/durable/runner.go`、`operation.go` | 首次返回内存原值，重放返回落盘值，两者字节不同会让下游输入哈希不符 | 首次返回前按 JSON 落盘形态归一化；不改 `inputHash`，不影响无 store 路径 |
| `tools-02` | `tools/dispatcher_durable.go` | `Do` 先比 `MaxAttempts`，再判断是否已完成 | 已完成的记录回放时沿用记录中的 `MaxAttempts` |
| `a2a-01` | `a2a/remote/client.go` | 归属检查在日志之外，重放时仍访问远端，任务已被清理就失败 | 发送前用 `InspectOperation` 查看，已有记录则跳过归属查询（不放进 `Do`，避免查询失败被记成发送失败）；非持久路径不变 |
| `memory-02` | `memory/job.go`、`worker.go` | 失败任务立即可再取，故障期间几秒内用完次数 | `Job.RetryAt` 退避：1s 起翻倍，上限 5 分钟；未到期不取 |
| `builder-r2-02` | `builder/session_log.go`、`handle.go` | 同一 Handle 的 `followup/N` 被当成别的轮次 | 按根键和轮号校验后续轮次是否连续；其他键仍算冲突 |
| `core-session-01` | `core/session/recorder.go` `Sync` | 新消息只写进 `history/rewrite`，下次重写后归档找不到 | 重写只含旧前缀，新增尾部逐条写成消息事件，同批追加 |
| `memory-01` | `memory/memory.go` `Rewound` | 只看一层 `SupersededBy` | 沿链跳过同样被回滚的中间记录；终点有效或被遗忘则不恢复 |
| `memory-r2-02` | `memory/state_head.go`、`worker.go` | 命名空间闲置后不再有写入触发压缩 | 遗忘时登记 `compact`（不带到期时间，以 head 状态为准），`Maintain` 到期执行并确认清除后注销 |
| `builder-contextpolicy-01` | `builder` 工具循环、`contextpolicy/offload.go` | 会话日志与记忆只存了临时证据的引用 | 轮次结束时把引用换回本轮留在内存中的原文，不读存储，持久重放结果确定；先被其他 PreStep 改过正文的保留引用；读到已释放的证据时降级为说明，不中断 |
| `builder-contextpolicy-02` | `builder/tool_events.go`、`contextpolicy/compaction.go` | 压缩前工具结果未入日志；边界可能把模型没看过的结果压掉 | PreStep 前先同步日志；压缩边界退到该组工具调用之前 |
| `builder-contextpolicy-04` | `contextpolicy/request_budget.go` | 用最后一条用户消息定位本轮输入，插话后会丢掉原问题 | 增加 `TurnMessages`，由 Builder 给出本轮起点；零值保持现行为 |
| `mcp-01` | `mcp/remote/client.go` | 持久回放与反问应答经 `float64` 解码 | 用 `UseNumber` 从原始 JSON 重建；SDK 内已丢失的部分写明限制 |
| `tools-sub-02` | `tools/http/api_tool.go` | 响应体按 `float64` 解码 | 只在会丢精度时保留 `json.Number` |
| `llm-08` | `llm/providers/deepseek_dsml.go` | 同上，发生在工具参数 | 解码启用 `UseNumber` |
| `media-01` | `media/image/openai.go` | `gpt-image` 系列不接受 `response_format` | 该系列不发送此字段，其他模型不变 |
| `media-06` | `media/image/google.go`、`constants` | Imagen 与 `:predict` 已关停 | 改用 `generateContent`，默认模型换成现行图像模型 |

## 2. 风险与缓解

1. **退避让直接循环 `ProcessPending` 的调用者空转或提前退出**。缓解：逐一核对调用者，评测工具等到 `RetryAt`；`Run` 在无可取任务时按原间隔等待。
2. **日志前移改变事件顺序，恢复比对不匹配**。缓解：派生结果保持不变，跑全部会话日志、持久恢复与 fork 测试。
3. **放宽 followup 校验后掩盖真正的并发写入**。缓解：只接受同一根键且轮号连续的键，补“其他键仍报冲突”的测试。
4. **归一化改变首次返回值的空白或转义**。缓解：键序与数字写法不变，只在有 store 时执行；测试比较首次与重放逐字节相同。
5. **PreStep 前的原文先进入日志**。这是有意取舍：防丢失优先，指南中写明脱敏不能依赖 PreStep。
6. **Google 图片接口未用真实密钥验证**。按官方文档实现，并在汇报中标明。

## 3. 行为与接口变化（记入 CHANGELOG）

- 新增 `memory.Job.RetryAt`、`RequestBudgetInput.TurnMessages`。
- `GoogleProvider` 改用 `generateContent`，默认模型常量改名（破坏性）。
- 持久步骤首次返回的 JSON 可能比原值紧凑。

## 4. 文档同步

`memory/README.md`、上下文策略指南（中英文）、`docs/design/MEMORY_GOVERNANCE.md`、`docs/design/MEMORY_G1_INCREMENTAL.md`、MCP 与媒体说明、`CHANGELOG.md`。

## 5. 验收

每条的复现测试先红后绿；全量 `go test -race ./...`、`golangci-lint`、`make fmt-check`、导入分层、API 兼容与 CHANGELOG 检查全部通过。
