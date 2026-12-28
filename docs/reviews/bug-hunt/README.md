# 逐目录 Bug 审核

- 基线提交：`093f5ff1`（master，v0.83.0 之后）
- 方式：一个目录一个独立会话，目录内逐文件通读；大目录按子目录再拆
- 范围：只找 bug，不改产品代码；修复另行确认

## 审核规程（每个会话必须遵守）

1. 只审自己的目录。每个非测试 `.go` 文件都要从头读到尾，不能只搜关键字；测试按需读，用于判断行为是否为有意设计。为核实可以读其他目录，在其他目录发现的问题写进报告“移交”一节。
2. 判断标准先看契约：godoc、目录 README、`docs/guides/EXECUTION_CONTRACT.md`、`docs/design/`。文档声明过的取舍不算 bug。
3. 查重：先按关键字搜 `docs/reviews/GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md`（重点 §10）与 `doc/项目纪要-costa.md`。已记录为有意推迟或取舍的不重复上报；标为已修但实际未修好的要上报。
4. 关注：错误结果、数据丢失、重复副作用、并发竞态、死锁与协程泄漏、ctx 取消与超时、错误被吞、nil/边界/溢出、资源未释放、授权与污点绕过、持久恢复与重放、与契约不符。风格、命名、重构建议和“可以更健壮”不报。
5. 证据分级：
   - **已复现**：有失败的复现测试和真实输出。
   - **已确认**：代码路径完整可追踪，写明从公开入口到出错点的每一步 `文件:行号`，并确认上游没有拦截。
   - **存疑**：缺哪项证据、最短验证步骤是什么。不得写成结论。
   P0/P1 必须尽量复现。报告前主动尝试证伪每一条，证伪的列入“已排除”。
6. 严重度：P0 数据损坏、安全绕过或常规路径崩溃；P1 可达场景下结果错误、重复副作用或泄漏；P2 边界条件下出错；P3 影响很小。
7. 工作区由多个会话共用：除自己的报告外不得新建、修改、删除仓库内任何文件，不执行任何改变 git 状态的命令，不联网。复现测试放在草稿目录，用 `go test -overlay=<json> -run '^TestXxx$' ./包/` 注入（`{"Replace":{"<仓库内绝对路径>_test.go":"<草稿文件绝对路径>"}}`）。只跑目标测试；`memory` 全包 `-race` 很慢，不要跑。

## 报告格式

写入 `docs/reviews/bug-hunt/<报告名>.md`，简体中文：

```
# <目录> Bug 审核
## 结论（各级数量，最重要的 1–3 条）
## 逐文件记录（表：文件 | 行数 | 是否通读 | 结果，发现写编号，没有写“无”）
## 发现（每条：编号 `<报告名>-NN`、标题、严重度、证据级别、位置、触发条件、实际与预期、证据或复现代码与输出、修复方向）
## 存疑
## 已排除（怀疑过但证伪的，写一句理由）
## 移交（其他目录的问题）
```

没有发现就如实写没有，不凑数。未读完的文件必须如实标注。

## 进度

状态：待审 / 审核中 / 已交报告 / 已复核（主会话核对过代码与证据）

| 批次 | 目录 | 报告名 | 状态 |
|---|---|---|---|
| 1 | `core/durable`（含子目录） | core-durable | 已复核：P0×1、P1×1、P2×1、P3×1，存疑 1 |
| 1 | `core/session`（含子目录）、`core/internal/txnlog` | core-session | 已复核：P1×1、P2×5、P3×4，存疑 1 |
| 1 | `core/budget` | core-budget | 已复核：P2×1、P3×4，存疑 1 |
| 1 | `tools`（仅根包） | tools | 已复核：P1×3、P2×5、P3×4，存疑 1 |
| 1 | `builder`（仅根包） | builder | 已复核：P2×2、P3×5 |
| 1 | `memory`（仅根包） | memory | 已复核：P1×2、P2×4，存疑 2 |
| 1 | `management`（仅根包） | management | 已复核：P1×1、P2×6、P3×1，存疑 2 |
| 1 | `workflow` | workflow | 已复核：P0×2、P1×1、P2×2、P3×2 |
| 2 | `builder/contextpolicy` | builder-contextpolicy | 已复核：P1×4、P2×3、P3×2 |
| 2 | `core` 根包及 `flow`、`logging`、`middleware`、`observe`、`state`、`usage` | core | 已复核：P2×1、P3×4 |
| 2 | `core/taskspace` | core-taskspace | 已复核：P3×3 |
| 2 | `tools` 的全部子目录 | tools-sub | 已复核：P1×3、P2×7、P3×7，存疑 2 |
| 2 | `management` 的全部子目录 | management-sub | 已复核：P1×1、P2×3、P3×4 |
| 2 | `memory/memeval`、`memory/memorytest` | memory-sub | 已复核：P2×4、P3×5，存疑 1 |
| 2 | `llm`（含子目录） | llm | 已复核：P1×1、P2×7、P3×3 |
| 2 | `multiagent` | multiagent | 已复核：P1×2、P2×1、P3×2 |
| 3 | `harness` | harness | 已复核：P1×1、P2×8、P3×6，存疑 2 |
| 3 | `execution` | execution | 已复核：P2×2 |
| 3 | `internal` | internal | 已复核：P0×1、P2×1，存疑 1 |
| 3 | `mcp` | mcp | 已复核：P1×3、P2×2、P3×1，存疑 3 |
| 3 | `a2a` | a2a | 已复核：P1×2、P2×1，存疑 1 |
| 3 | `plugin` | plugin | 已复核：P2×2、P3×3，存疑 1 |
| 3 | `skills` | skills | 已复核：P2×3、P3×2，存疑 1 |
| 3 | `store` | store | 已复核：P2×1、P3×2 |
| 4 | `cache` | cache | 已复核：P3×3，存疑 1 |
| 4 | `codec` | codec | 已复核：P2×4、P3×8 |
| 4 | `errors` | errors | 已复核：P2×3、P3×1，存疑 1 |
| 4 | `interfaces` | interfaces | 已复核：P3×2 |
| 4 | `observability` | observability | 已复核：P2×5、P3×6 |
| 4 | `revision` | revision | 已复核：P3×1 |
| 4 | `media` | media | 已复核：P1×2、P3×4，存疑 2 |
| 4 | `utils` | utils | 已复核：P2×3、P3×4 |
| 5 | `testing` | testing | 已复核：P2×7、P3×8 |
| 5 | `evaluation` | evaluation | 已复核：P2×2、P3×3 |
| 5 | `scripts` | scripts | 已复核：P2×3、P3×2 |
| 5 | `devtools` | devtools | 已复核：P3×2 |
| 5 | `constants` | constants | 已复核：P3×3 |
| 5 | `examples` | examples | 已复核：P2×2、P3×2 |

## 汇总（12-28-2026 22:48:20）

38 份报告全部已复核，共 247 条：P0×4、P1×28、P2×101、P3×114。产品代码未改，修哪些由用户决定。

### P0：不可信内容之后的写操作绕过审批

四条后果相同，都是污点在某条路径上丢失，建议合为一组修复。

| 编号 | 丢失污点的路径 |
|---|---|
| internal-01 | 工具内再运行子 Agent，`CurrentTaint` 只看最内层记录器 |
| core-durable-04 | `durable.Do` 直接回放已完成记录 |
| workflow-02 | 并行分支等待人工后恢复 |
| workflow-03 | 嵌套子图的后序节点失败或暂停 |

### P1 分组

| 主题 | 编号 |
|---|---|
| 授权、污点与隔离 | tools-03、tools-sub-01、tools-sub-17、builder-contextpolicy-03 |
| 重复副作用、结果不明被误报 | workflow-01、multiagent-01、multiagent-02、mcp-02、mcp-06、a2a-02、tools-01 |
| 无法恢复或任务卡死 | core-durable-01、tools-02、a2a-01、management-01、management-sub-01、memory-02 |
| 数据丢失或损坏 | harness-01、core-session-01、memory-01、builder-contextpolicy-01、builder-contextpolicy-02、builder-contextpolicy-04 |
| 大整数被改写 | mcp-01、tools-sub-02、llm-08 |
| 图像生成默认配置不可用 | media-01、media-06 |

### 需要先拍板

- tools-12：未登记工具自报中危时，是清除自报值（行为收紧），还是保留并改 godoc。
- core-durable-04：旧日志没有污点字段，回放时如何兼容。

### 过期或矛盾的文档（均未改）

- `docs/design/GRAPH_TAINT_G03.md:123,135` 与 `:17,142` 矛盾（workflow-03）
- `docs/design/TASK_WORKSPACE.md:195`：仍写“不另设提交超时”
- `docs/guides/CONSTANTS_MIGRATION.md:102` 与 `CONSTANTS_MIGRATION_CN.md:102`：`DefaultModelResendAttempts` 实际不参与校验
- `cache/README.md:39`、`docs/guides/CACHING_GUIDE.md:16`、`CACHING_GUIDE_CN.md:16`（cache-01）
- `store/README.md`（store-03）、`testing/README.md:413-424`（testing-15）、`constants` 的两份 README（constants-03）、observability README 的分布式示例（observability-11）
- `providers/README.md`：Gemini 超时范围与 MiniMax 推理配置
- `tools/dispatcher.go:136` 的 godoc（interfaces-01）
- `scripts/README.md:27` 与 `.github/workflows/README.md:340`：所述手动发版脚本不可用（scripts-01）

### 验证边界

- 各报告另有存疑项共 24 条，大多未逐一复核，不计入总数。
- `.github/workflows` 不在 38 份之内；scripts 报告移交的 2 条只读过代码。
- 未用真实密钥调用模型；media-01、media-06 对服务端行为的判断依据官方文档。
- 本次复核只跑了各条复现测试，没有由主会话运行全量测试或 `-race`。
