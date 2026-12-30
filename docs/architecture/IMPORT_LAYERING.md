# GoAgent 导入层级与检查范围

## 检查器

`scripts/verify_imports.sh` 调用 `go run ./scripts/apicheck -mode imports -root .`：用 Go AST 读取仓库内 `.go` 文件（跳过隐藏目录、`vendor`、`node_modules`，包含 `examples/`），检查导入、错误定义和业务错误构造；任一违规即以非零码退出。分层与错误规则只检查非测试代码，测试文件只检查格式库导入。规则在 `scripts/apicheck/main.go` 中，回归测试在 `scripts/apicheck/main_test.go`。CI（`ci.yml`、`pr.yml`、`release.yml`）都会运行该脚本，任一违规即失败。

检查器禁止外层包通过纯 `const` 转发为中央 `constants` / `errors` 再建入口（包括带括号的值）；领域枚举、自定义 Provider 字面量和派生策略表达式保留。

检查器同时禁止已迁移的50项共享协议/默认策略按旧包符号重新声明，字面量和转发都不能回流，也不能改用包级 `var` 重建旧入口；并拒绝框架生产包重新声明未绑定领域类型的包级 `Default*` 默认常量。显式领域定义类型枚举、持久格式、算法参数及独立 `codec`/`harness/env` 边界保留。扫描按目录和包名分组，先读取全部非测试源码，再沿本文件及跨文件的透明类型别名解析；别名使用其声明文件的导入，不能借 `type Wait = time.Duration` 或 `type Count = int` 获得领域类型豁免。标准库 `time.Duration` 的别名导入及点导入仍视为带单位默认值，真正定义的同名领域类型不误判；循环别名不会获得豁免。检查只使用 AST，不依赖完整项目类型检查；测试声明不进入生产类型上下文，测试文件仍只检查格式库导入。旧符号清单与规则位于 `scripts/apicheck/constants_ownership.go`，不以禁止所有非中央 `const` 代替归属判断。

未显式写类型的领域枚举也可经本包类型转换、具名常量引用、括号及保留类型的运算识别；支持跨文件绑定和 const 块的隐式继承，显式声明类型优先，引用循环会终止。定义的泛型领域类型实例仍保留领域身份，透明泛型别名继续解析其目标。常量比较结果不继承领域类型，移位只继承左操作数类型。此规则不解析任意外部依赖的常量或透明别名、不验证泛型参数约束和表达式合法性；外部常量绑定不明确时应显式标注领域类型，由 Go 编译器另行检查合法性。

检查器还约束 `constants/` 内的错误常量归属：`Err*`、`ErrorField*`、`Code*` 及已知 LLM 失败提示须移入 `errors/`；HTTP 状态码、错误字段和错误事件等协议约定可保留。

## 错误模型与行为接口

框架业务错误通过 `github.com/kart-io/goagent/errors` 的行为接口（`Kinded`、`Fault`、`Public`、`Retryable`、`ModelVisible`）统一提取错误类别、是否为故障、对外消息、可重试性与模型可见消息，`*errors.Error` 是这些接口的通用实现。子包可自由使用标准库 `errors.New`、`fmt.Errorf` 与轻量领域错误类型，仅在需要统一分类或结构化元数据时实现行为接口或构造 `*errors.Error`。`errors` 包只依赖标准库（含 `log/slog`）与 `constants`，不耦合第三方日志库。

## 分层

非测试代码只能导入同层或更低层的 GoAgent 包。包按路径最长前缀归层（`core/usage` 优先于 `core`），未在表中声明所在层的包本身就是一条发现，新增顶层目录须先在 `scripts/apicheck/main.go` 的 `layers` 中声明。该表是分层的唯一来源，下表与其保持一致：

| 层 | 路径前缀 |
|---|---|
| 0 | `constants`、`errors`、`interfaces`、`codec`、`core/logging` |
| 1 | `internal`、`utils`、`cache`、`skills`、`core/usage`、`core/state`、`core/internal`、`tools/toolargs` |
| 2 | `llm`、`media`、`store`、`revision`、`harness`、`core/durable`、`core/middleware`、`core/session`、`core/budget`、`core/observe`、`core/taskspace` |
| 3 | `core`（其余子包） |
| 4 | `tools`、`workflow`、`memory`、`observability` |
| 5 | `builder`、`a2a`、`mcp`、`devtools` |
| 6 | `execution`、`multiagent`、`plugin`、`evaluation` |
| 7 | `management`、`testing`、`scripts`、`cmd`、`examples` |

## 专门规则

以下规则在分层之外进一步收紧个别包，按“源文件所在的顶层目录”与“被导入的 GoAgent 包”判断；循环依赖由 Go 编译器拒绝。

| 源目录 | 禁止导入 |
|--------|----------|
| 任意（含 `examples/`） | `github.com/kart-io/goagent-harness`、`github.com/kart-io/goagent-contrib`、`github.com/jackc/pgx` 及其子包 |
| 除 `management/`、`examples/`、`cmd/`、`testing/`、`evaluation/`、`scripts/` 外 | 顶层 `management` |
| `skills/`（非测试） | 第三方包，以及除 `skills/...`、`codec/...`、`errors` 与 `constants` 以外的内部包 |
| `constants/` | 任何 GoAgent 内部包及第三方包（只依赖标准库） |
| `interfaces/`、`errors/` | 除 `constants` 以外的 GoAgent 内部包 |
| `utils/` | 除 `utils/...`、`errors`、`codec/...` 与 `constants` 以外的内部包 |
| `cache/` | 除 `cache/...`、`codec/...`、`constants`、`interfaces` 与根 `errors` 以外的内部包；不允许 `errors/...` 子包 |
| `codec/` | 除 `codec/...` 以外的 GoAgent 内部包（统一格式转换入口，只依赖标准库、YAML 库、mapstructure 与彼此） |
| 除 `codec/` 外的全部代码（含测试与 `examples/`） | `encoding/json`、`encoding/json/v2`、`encoding/json/jsontext`、`encoding/xml`、YAML 库（`go.yaml.in/yaml/...`、`gopkg.in/yaml.*`、`sigs.k8s.io/yaml`、`goccy/go-yaml`）、mapstructure，以及 sonic、json-iterator、go-json、easyjson、gjson、sjson、jsonparser、go-toml、BurntSushi/toml。数据格式转换统一用 `codec/json`、`codec/yaml` 的 `Marshal`/`Unmarshal`，`json.RawMessage`、`json.Number` 等类型与 `json.Strict`、`json.Indent` 等选项，格式运行时才确定时用 `codec`；测试文件只检查此条，其余分层规则只约束非测试代码 |
| `core/` | `tools`、`builder`、`skills`、`revision`（顶层目录） |
| `revision/` | 除 `revision/...`、`skills/...`、`codec/...`、`errors`、`constants` 与 `internal/dirsync` 以外的内部包 |
| `interfaces`、`errors`、`utils`、`cache`、`core`、`builder`、`tools`、`llm`、`workflow`、`memory`、`store`、`observability`、`devtools`、`harness`、`multiagent` | 顶层 `execution` |
| `interfaces`、`errors`、`utils`、`cache`、`core`、`builder`、`tools`、`llm`、`workflow`、`memory`、`store`、`observability`、`multiagent` | 顶层 `plugin`（能力装配层） |
| `interfaces`、`errors`、`utils`、`cache`、`core`、`builder`、`tools`、`llm`、`workflow`、`memory`、`store`、`observability`、`devtools`、`harness` | 顶层 `multiagent`（多 Agent 预置模式） |
| 非 `examples/` | `examples/...` |

说明：

- 顶层 `execution/` 是宿主装配薄层（依赖 `builder`、`core/budget`、`core/durable`、`core/logging`、`core/observe`、`core/session`、`llm`、`tools`，不导入根 `core`），只有第 6 层及以上的包（如 `evaluation`、`management`、`testing`、`examples`）可以导入。
- Harness 已迁到独立仓库 `github.com/kart-io/goagent-harness`，它依赖 GoAgent，反向导入被禁止。本仓库的 `harness/env` 是通用环境接口与本地实现，仅依赖 `errors`、`internal/dirsync` 与 `internal/processgroup`。迁移见 [Harness 迁移指南](../guides/HARNESS_MIGRATION_CN.md)。

## 当前依赖图

`go list` 得到的实际内部依赖（不含 `examples/`、测试与 `cmd/`）见 [架构概述](ARCHITECTURE.md#包依赖)。基础常量叶子层为 `constants`，它是共享协议值、默认参数和 Provider 类型的唯一入口；原包转发声明及 `llm/constants` 包已删除，不保留兼容别名。其他领域内部类型仍在所属包。迁移方式见[常量迁移指南](../guides/CONSTANTS_MIGRATION_CN.md)。错误码、分类、提示、上下文字段及框架哨兵由 `errors` 统一维护，调用方直接导入该包；`constants` 不导入 `errors`。`cache` 可依赖根 `errors`，`errors` 不反向依赖 `cache` 或其他框架实现；`harness/env` 只依赖 `errors`、`internal/dirsync` 与 `internal/processgroup`，不依赖其他框架包。

## 运行

```bash
bash scripts/verify_imports.sh      # 期望输出：imports: 0 findings
go test ./scripts/apicheck/         # 规则回归测试
```

新增或调整边界时，同时修改 `forbidden` 与 `main_test.go` 的用例，再更新本表。

## 退役接口与配置

`apicheck` 同时拒绝重建已退役的旧流、工具调用别名、缓存实现、中间件旧钩子、Runtime 空配置/指标及 Runnable 空重试配置。`tools` 根包不得重建 `WithMiddleware`/`MiddlewareTool`，也不得导入 `tools/middleware`，工具包装统一用 `tools/middleware.Wrap`；`NewRuntimeManager` 不接收已删除的配置，且不能改成变量或类型来接回旧调用形状。

无效配置字段的检查沿本包结构体别名、底层定义和匿名嵌入追踪；旧方法接收者只沿透明别名追踪，真正的新定义类型保留自己的方法身份。类型上下文按目录和包名隔离，不让测试声明污染生产检查。在线 durable 包不允许 operation-v1 分派；历史版本只允许在独立离线迁移组件中处理。正常协议 facade、当前业务类型及崩溃恢复不属于退役入口。

此规则检查明确退役清单和本包 AST，不代替编译器完整解析外部类型语义。接口与调用迁移见[兼容入口迁移指南](../guides/COMPATIBILITY_CLEANUP_CN.md)。

## 导入顺序

`make fmt` 只运行 `gofmt -w .`，与 CI 的 `gofmt -l .` 同一标准，不再引入 gofumpt 或 gci。导入分组按“标准库 → 第三方 → `github.com/kart-io/goagent`”书写，由评审把关，分层合法性以 `scripts/verify_imports.sh` 为准。

## 相关文档

- [架构概述](ARCHITECTURE.md)
- [测试最佳实践](../development/TESTING_BEST_PRACTICES.md)
