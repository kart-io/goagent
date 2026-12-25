# costa · 项目纪要

- 项目目标：维护 `github.com/kart-io/goagent` Go Agent 执行内核
- 约束：遵循仓库 CLAUDE.md（导入分层、零兼容层、宿主拥有资源、双语文档）

## 当前状态
- ✅ 已完成：12-25-2026 完成「未推送 15 个提交 vs 审计文档」一致性核对（只读，未改产物）
- ▶️ 进行中：
- ⏸️ 待办：
- ❓ 待确认（已回写，12-25-2026）：审计文档 `docs/reviews/GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md` 是否回写「已修复」状态（现状：未推送提交修了约 50 项，文档仍按 v0.80.0 快照描述为未修复）

## 决策记录（实时维护）
- [12-25-2026 18:18:21] issue #72 修复｜背景：推送后 CI 覆盖率门禁失败（core/observe 90.9%<94%、mcp/remote 84.9%<85%），夜间构建基准失败（builder BenchmarkModelCacheVersion 缺 MaxIterations，自 12-24 起在远端旧提交上已失败）｜结论：补 trace/SetPolicy/Meta 单测、基准加 MaxIterations:3；教训：推送前须在本地跑覆盖率门禁（scripts/coveragecheck）与 `go test -bench` 冒烟，仅跑 race 测试不够｜来源：AI
- [12-25-2026 16:09:51] 一致性核对口径｜背景：审计文档是 v0.80.0 快照（无任何状态标记），未推送提交按其 ID 逐项修复｜结论：以 CHANGELOG 声明 + 代码符号抽查 + verify_imports/vet/gofmt/race 测试做核对；文档回写需用户确认后再做｜来源：AI

## 待解决问题
- `TestLockFileWaiterOnRemovedFileRetries` 竞态仅加了超时保护，未根治（需让测试确认 B 已打开旧锁文件）
- 审计文档 §10.1 风险矩阵保留 v0.80.0 快照等级，未随修复改写

## 工作文件集
