# 逐目录 Bug 审核（第二轮：独立盲审并与第一轮对比）

- 基线提交：`093f5ff1`（与第一轮相同；分支上只有文档改动）
- 方式：一个目录一个独立会话，逐文件通读；先盲审，再与第一轮对比
- 范围：只找 bug，不改产品代码；修复另行确认
- 第一轮结果：[合并报告](../BUG_HUNT_REPORT.md)、[分报告](../bug-hunt/README.md)

## 审核规程（每个会话必须遵守）

### 阶段一：盲审

1. **不得查看第一轮结果**：`docs/reviews/`（本文件除外）、`doc/项目纪要-*.md`、git 提交记录、claude-mem 等历史记忆，都要到阶段二才能看。全仓搜索时排除这些路径。不小心看到了，在报告里如实写明。
2. 只审自己的目录。目录内每个非测试 `.go` 文件都从头读到尾，不能只搜关键字；测试按需读，用来判断行为是否有意设计。为核实可以读其他目录，在那里发现的问题写进“移交”。
3. 判断标准是契约：godoc、目录 README、`docs/guides/EXECUTION_CONTRACT.md`、`docs/design/`。文档写明的取舍不算 bug。
4. 关注：错误结果、数据丢失、重复副作用、并发竞态、死锁与协程泄漏、ctx 取消与超时、错误被吞、nil/边界/溢出、资源未释放、授权与污点绕过、持久恢复与重放、与契约不符。风格、命名、重构建议和“可以更健壮”不报。
5. 证据分级：
   - **已复现**：有失败的复现测试和真实输出。
   - **已确认**：代码路径完整可追踪，写明从公开入口到出错点的每一步 `文件:行号`，并确认上游没有拦截。
   - **存疑**：写明缺哪项证据、最短验证步骤。不得写成结论，也不计入数量。
   P0/P1 必须尽量复现。每一条都要先主动证伪，证伪的列入“已排除”。
6. 严重度：P0 数据损坏、安全绕过或常规路径崩溃；P1 可达场景下结果错误、重复副作用或泄漏；P2 边界条件下出错；P3 影响很小。
7. 阶段一结束时，先把盲审结果完整写进报告，再开始阶段二。阶段二不得删改盲审发现；要更正就在对比表里注明。

### 阶段二：对比

8. 读第一轮的同名分报告，逐条对比，每条都要回到源码核实，不能因为第一轮写了就认同。第一轮的每个编号都必须出现在对比表中，归入以下一类：
   - **两轮一致**：两轮都发现，写出对应编号；严重度不同时写明应取哪个及理由。
   - **第一轮独有·成立**：本轮漏报，核实后认为成立。
   - **第一轮独有·不成立**：写出反证（代码位置或测试输出）。
   - **第一轮独有·未定**：写明缺什么证据。
9. 本轮独有的发现标为**第二轮新增**，并在 `docs/reviews/BUG_HUNT_REPORT.md`、`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md`（重点 §10）和 `doc/项目纪要-costa.md` 中查重。已记录为有意推迟或取舍的，改列“已排除”并注明出处。
10. 第一轮的“存疑”项逐条给出结论：成立、不成立或仍存疑。

### 工作区

11. 工作区由多个会话共用：只能写自己的报告文件，不得新建、修改、删除仓库内其他文件，不执行任何改变 git 状态的命令（包括 commit、push、stash、checkout），不联网，不再派子会话。
12. 复现测试放草稿目录，用 `go test -overlay=<json> -run '^TestXxx$' ./包/` 注入（`{"Replace":{"<仓库内绝对路径>_test.go":"<草稿文件绝对路径>"}}`）。只跑目标测试；`memory` 全包 `-race` 很慢，不要跑。

## 报告格式

写入 `docs/reviews/bug-hunt-r2/<报告名>.md`，简体中文：

```
# <目录> Bug 审核（第二轮）
## 结论（盲审各级数量；对比后的数量；最重要的 1–3 条）
## 逐文件记录（表：文件 | 行数 | 是否通读 | 结果）
## 发现（每条：编号 `<报告名>-r2-NN`、标题、严重度、证据级别、位置、触发条件、实际与预期、复现代码与输出、修复方向）
## 存疑
## 已排除
## 移交
## 与第一轮对比（表：第一轮编号 | 第二轮编号 | 归类 | 核实依据；另附第一轮存疑项的结论）
```

没有发现就如实写没有，不凑数。未读完的文件必须如实标注。

## 进度

状态：待审 / 审核中 / 已交报告 / 已复核（主会话核对过代码与证据）

| 批次 | 目录 | 报告名 | 状态 |
|---|---|---|---|
| 1 | `core/durable`（含子目录） | core-durable | 已复核：成立 8 条（P0×1、P1×1、P2×2、P3×4）；两轮一致 2、第一轮独有成立 2、否定 0、新增 4（含第一轮存疑转成立 1） |
| 1 | `core/session`（含子目录）、`core/internal/txnlog` | core-session | 已复核：成立 12 条（P1×1、P2×7、P3×4）；两轮一致 6、第一轮独有成立 4、否定 0、新增 2 |
| 1 | `tools`（仅根包） | tools | 已复核：成立 16 条（P1×3、P2×8、P3×5）；两轮一致 8、第一轮独有成立 4、否定 0、新增 4（含第一轮存疑转成立 1） |
| 1 | `builder`（仅根包） | builder | 已复核：成立 16 条（P0×1、P1×3、P2×3、P3×9）；两轮一致 3、第一轮独有成立 4、否定 0、新增 9（含 `internal` 移交 1） |
| 1 | `memory`（仅根包） | memory | 审核中 |
| 1 | `management`（仅根包） | management | 审核中 |
| 1 | `workflow` | workflow | 已复核：成立 8 条（P0×2、P1×1、P2×2、P3×3）；两轮一致 7、第一轮独有成立 0、否定 0、新增 1 |
| 1 | `internal` | internal | 已复核：成立 3 条（P0×1、P2×1、P3×1）；两轮一致 2、第一轮独有成立 0、否定 0、新增 1 |
| 2 | `core/budget` | core-budget | 待审 |
| 2 | `builder/contextpolicy` | builder-contextpolicy | 待审 |
| 2 | `core` 根包及 `flow`、`logging`、`middleware`、`observe`、`state`、`usage` | core | 待审 |
| 2 | `tools` 的全部子目录 | tools-sub | 待审 |
| 2 | `management` 的全部子目录 | management-sub | 待审 |
| 2 | `llm`（含子目录） | llm | 待审 |
| 2 | `multiagent` | multiagent | 待审 |
| 2 | `mcp` | mcp | 待审 |
| 3 | `a2a` | a2a | 待审 |
| 3 | `harness` | harness | 待审 |
| 3 | `execution` | execution | 待审 |
| 3 | `plugin` | plugin | 待审 |
| 3 | `skills` | skills | 待审 |
| 3 | `store` | store | 待审 |
| 3 | `media` | media | 待审 |
| 3 | `core/taskspace` | core-taskspace | 待审 |
| 4 | `memory/memeval`、`memory/memorytest` | memory-sub | 待审 |
| 4 | `cache` | cache | 待审 |
| 4 | `codec` | codec | 待审 |
| 4 | `errors` | errors | 待审 |
| 4 | `interfaces` | interfaces | 待审 |
| 4 | `observability` | observability | 待审 |
| 4 | `revision` | revision | 待审 |
| 4 | `utils` | utils | 待审 |
| 5 | `testing` | testing | 待审 |
| 5 | `evaluation` | evaluation | 待审 |
| 5 | `scripts` | scripts | 待审 |
| 5 | `.github/workflows`、`Makefile`（第一轮未审） | ci | 待审 |
| 5 | `devtools` | devtools | 待审 |
| 5 | `constants` | constants | 待审 |
| 5 | `examples` | examples | 待审 |
