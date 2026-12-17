# GoAgent 开发准则

`github.com/kart-io/goagent` 是 Go 的 Agent 执行内核：声明式装配、统一工具治理（`tools.Dispatcher`）、显式持久执行（`core/durable`）、追加写会话日志（`core/session`）、根预算（`core/budget`）、只读观察（`core/observe`）与类型化图编排（`workflow`）。

## 架构与专题文档（按需查阅）

- 架构与依赖边界：[docs/architecture/ARCHITECTURE.md](docs/architecture/ARCHITECTURE.md)、[docs/architecture/IMPORT_LAYERING.md](docs/architecture/IMPORT_LAYERING.md)
- 设计取舍与契约：[docs/design/DESIGN_OVERVIEW.md](docs/design/DESIGN_OVERVIEW.md)、[docs/guides/EXECUTION_CONTRACT.md](docs/guides/EXECUTION_CONTRACT.md)
- 开发与测试规范：[docs/development/DEVELOPMENT_GUIDE.md](docs/development/DEVELOPMENT_GUIDE.md)、[docs/development/TESTING_BEST_PRACTICES.md](docs/development/TESTING_BEST_PRACTICES.md)
- API 稳定性与变更：[docs/API_STABILITY.md](docs/API_STABILITY.md)

## 语言与注释规范

- **简体中文**：AI 对话回复、内部设计文档（`docs/design`、`docs/evaluation`）、函数内部实现注释、Git 提交信息、错误提示与测试用例描述统一使用简体中文。
- **英文 godoc**：包注释与导出类型、函数、方法、常量、变量的文档注释使用英文，按 Go 惯例以标识符名开头。
- **双语用户文档**：`README.md`、`docs/guides/` 与稳定包 README 以英文为主文件，中文版使用 `_CN` 后缀并保持同步。
- **克制注释**：仅解释非显而易见的意图、约束与设计理由，不写“修改说明”式注释，不复述代码逻辑。

## 核心工程原则

- **零兼容层（Clean Break）**：重构时直接替换旧接口并同步更新全仓调用方与测试，不保留过渡 wrapper、shim、兼容别名或双轨开关。破坏性变更同步记录到 `CHANGELOG.md`。
- **宿主拥有资源**：`Store`、`Budget`、`Scope` 等外部与长生命周期资源由宿主创建并管理，框架不隐式创建默认持久化存储，也不关闭宿主资源。
- **严守导入分层**：所有非测试代码必须满足 `scripts/apicheck` 的 8 层单向导入边界；除 `codec/` 外禁止直接导入 JSON/YAML/TOML/XML 序列化库，统一使用 `codec/json` 与 `codec/yaml`。
- **标准化与生态复用**：优先使用 Go 标准库（如 `log/slog`、`errors.Join`、`encoding/json/v2` via `codec/json`）与成熟官方 SDK，避免自研重复轮子。
- **拒绝占位交付**：禁止提交 MVP/占位实现；每次改动必须覆盖正常路径、边界条件与错误恢复测试。

## 本地验证命令

提交前必须在本地完成验证：

```bash
bash scripts/verify_imports.sh          # 导入分层与边界检查（须 0 findings）
go vet ./...                            # 静态分析
go test -race ./...                     # 并发与回归测试
make fmt                                # gofmt -w .（与 CI 的 gofmt -l 同一标准；只读检查用 make fmt-check，提交前总检用 make check）
bash scripts/check_api_compat.sh        # 稳定包 API 兼容检查（破坏性重构使用 ALLOW_BREAKING=1）
```
