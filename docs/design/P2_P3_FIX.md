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

各组完成后在此记录：编号、改法、需拍板或推迟的条目。
