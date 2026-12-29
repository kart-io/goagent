# P2/P3 修复方案（330 条）

- 分支：`fix/p2-p3`，基于 `fix/p1-rest`；全部完成后与前几批一起开 PR
- 来源：`docs/reviews/BUG_HUNT_R2_REPORT.md` 第 6 节第 6、7 批；每条的证据与修复方向见 `docs/reviews/bug-hunt-r2/` 各分报告（第一轮独有的条目见 `docs/reviews/bug-hunt/`）
- 原则：不考虑旧数据；先查关联逻辑再改；先有失败的复现测试再改代码；最小变更

## 1. 分组与文件归属

每组在独立工作树和分支 `p2/<组>` 上修改，只改本组目录及其文档，复核后合入 `fix/p2-p3`。

| 组 | 目录 |
|---|---|
| core | `core` 全部子目录 |
| builder | `builder`、`builder/contextpolicy` |
| memory | `memory`（含子目录）、`store`、`cache` |
| management | `management`（含子目录） |
| tools | `tools`（含子目录） |
| llm | `llm`、`media`、`codec`、`constants` |
| harness | `harness`、`execution`、`plugin`、`skills`、`evaluation` |
| agents | `multiagent`、`mcp`、`a2a`、`workflow`、`internal`、`interfaces`、`errors`、`revision` |
| support | `observability`、`utils`、`testing`、`devtools`、`examples` |
| ci | `scripts`、`.github/workflows`、`Makefile` |

## 2. 每条的处理规则

1. 先确认问题在当前代码上仍存在；前几批已顺带修掉的，注明由哪处修掉，不重复改。
2. 查清被改符号的全部调用方、godoc 与文档契约、现有测试断言，再决定改法。
3. 报告给出“改代码或改文档”两种改法时，取与现有公开契约一致、影响面小的一种。
4. 同根因的条目合并为一个提交，否则一条一个提交，可单独回滚。
5. 以下情况停手，不改代码，列入“需拍板或推迟”：
   - 要移除或改名公开符号、改持久格式或哈希输入、改变安全默认值；
   - 报告第 7 节的待定项：`tools-12`、`interfaces-r2-02`、`llm-r2-06`、`llm-01`；
   - 需要改到别组目录才能修完。

## 3. 风险与缓解

| 失败模式 | 缓解 |
|---|---|
| 修一处破坏另一处的既有行为 | 改前列调用方；跑本组与直接依赖包的测试；合入后跑全量 `-race` |
| 并行分支改到相同文件，合并时丢改动 | 按目录划定归属；`CHANGELOG.md` 只在合入时由一处统一写 |
| 为让测试通过而放宽既有断言 | 复核时逐个查看被修改的既有测试，须说明原断言为何是错的 |
| 测试只证明了新实现，没有证明原问题 | 每条记录修复前的失败输出 |
| 边界行为变化影响宿主 | 可观察的行为变化一律写入 `CHANGELOG.md` |

## 4. 结果

逐条的编号、改法、提交与修复前的失败证据见 `docs/reviews/p2-p3-fix/<组>.md`。

| 组 | 条数 | 已修 | 改文档 | 已被前批修掉 | 部分修复 | 推迟 |
|---|---|---|---|---|---|---|
| [ci](../reviews/p2-p3-fix/ci.md) | 21 | 19 | 1 | 1 | 0 | 0 |
| [core](../reviews/p2-p3-fix/core.md) | 35 | 33 | 2 | 0 | 0 | 0 |
| [tools](../reviews/p2-p3-fix/tools.md) | 36 | 32 | 3 | 0 | 0 | 1 |
| [llm](../reviews/p2-p3-fix/llm.md) | 35 | 28 | 5 | 0 | 0 | 2 |
| [harness](../reviews/p2-p3-fix/harness.md) | 41 | 39 | 2 | 0 | 0 | 0 |
| [agents](../reviews/p2-p3-fix/agents.md) | 38 | 31 | 2 | 1 | 1 | 3 |
| [builder](../reviews/p2-p3-fix/builder.md) | 23 | 19 | 2 | 0 | 0 | 2 |
| [memory](../reviews/p2-p3-fix/memory.md) | 27 | 25 | 2 | 0 | 0 | 0 |
| [management](../reviews/p2-p3-fix/management.md) | 26 | 25 | 1 | 0 | 0 | 0 |
| [support](../reviews/p2-p3-fix/support.md) | 51 | 47 | 3 | 0 | 0 | 1 |
| 合计 | 333 | 298 | 23 | 2 | 1 | 9 |

合计比标题的 330 条多 3 条：标题按 `BUG_HUNT_R2_REPORT.md` 的汇总数，本表按各组合并两轮分报告后的实际条目计，差异未逐条追溯。

推迟与部分修复的条目（上表为首轮结果；“后续”列是分支 `fix/deferred` 的处理）：

| 编号 | 首轮未改的原因 | 建议 | 后续 |
|---|---|---|---|
| `llm-r2-02` | 改持久缓存键 | 仅在配置了非零默认值时把摘要追加进 `CacheIdentity` | 已修：按建议；自定义头不计入，缓存指南已写明 |
| `llm-r2-06` | 改安全默认值 | 用 `option.WithoutEnvironmentDefaults()`，先确认影响范围 | 已修：按建议 |
| `tools-12`、`interfaces-01`（`interfaces-r2-02`） | 改安全默认值；两条是同一个决定 | 未登记工具自报中危时不采信，按高危处理（agents 组建议保留实现、只改 godoc，需统一） | 已修：自报低危、中危都不采信 |
| `mcp-03` | 换键会使在途运行重发远端调用 | 先保持文档限制 | 暂不改 |
| `mcp-r2-01` | 须改等待的失效规则 | 身份不符时不作废等待 | 已修：在 `durable.Do` 中，`Resumable` 操作遇到内层因意图不同拒绝回放时保持待处理；`a2a/remote` 同样受益 |
| `multiagent-r2-03`（部分修复） | 改默认会话会影响共享空间写入判断 | 保持由宿主声明 | 暂不改 |
| `builder-07`、`builder-r2-06` | 改哈希输入或持久记录 | 与下次持久格式变更一起做 | 暂不改 |
| `observability-r2-02` | 删除监控标签 | 删除 `llm.tokens`、`memory.size`、`chain.steps`，另加 token 计数器 | 已修：按建议，计数器为 `agent.llm.tokens.total` |
| `execution-r2-02`（已改文档） | 根因须改 `interfaces`、`memory` 公开接口 | 回退通知带上界 | 已修：`Rewound` 增加回退事件序号 `seq`，之后开始的轮次不受影响 |

另修：中间的取代者先随别的轮次退回而删除时，更早的关系此后无法恢复（`memory/memory.go` 的 `nextReplacement`）。
