# 错误处理迁移

[English](ERROR_HANDLING_MIGRATION.md) | [中文](ERROR_HANDLING_MIGRATION_CN.md)

GoAgent 在 `github.com/kart-io/goagent/errors` 中提供 4 文件、零外部依赖（仅依赖标准库）的**错误内核（Error Kernel）**（`kind.go`、`error.go`、`panic.go`、`redact.go`）。旧的 `AgentError`、`Code*` 常量、`SentinelError` 以及集中转发的领域哨兵已直接删除，不保留兼容层；各领域哨兵与错误类型归属各自所属包。

## 正交错误分类与 `*errors.Error`

错误内核定义 12 个正交的 `errors.Kind`：

- `KindInternal`、`KindInvalidInput`、`KindInvalidConfig`
- `KindNotFound`、`KindAlreadyExists`、`KindConflict`
- `KindPermissionDenied`、`KindRejected`、`KindRateLimited`
- `KindTimeout`、`KindUnavailable`、`KindCanceled`

```go
import (
    "log/slog"

    agentErrors "github.com/kart-io/goagent/errors"
)

err := agentErrors.New(agentErrors.KindInvalidInput, "会话 ID 不能为空")
err.Attrs = []slog.Attr{slog.String("component", "session"), slog.String("op", "validate_id")}
return err
```

需要保留底层原因时，使用 `agentErrors.Wrap(err, kind, msg)`、`agentErrors.Wrapf(err, kind, format, args...)` 或标准 `fmt.Errorf("...: %w", err)`。结构化 `Attrs` 仅通过 `slog.LogValuer` 输出，不会拼接进 `Error()` 文本。调用方应使用 `errors.Is`、`errors.As` 以及内核分类函数（`KindOf`、`IsKind`、`IsFault`、`IsRetryable`、`PublicMessage`、`ModelMessage`），避免匹配错误文案。

## 领域哨兵与行为接口

领域哨兵归属各自所属包（`core/budget`、`core/durable`、`core/session`、`cache`、`tools`、`workflow`、`memory`、`builder`、`management`、`parsers`、`multiagent`、`evaluation`）。任意领域错误实现内核的可选行为接口即可参与统一分类：

- `ErrorKind() errors.Kind`（`errors.Kinded`）
- `IsFault() bool`（`errors.Fault`）
- `Retryable() bool`（`errors.Retryable`）
- `PublicMessage() string`（`errors.Public`）
- `ModelArgumentMessage() (string, bool)`（`errors.ModelVisible`）

```go
import (
    "errors"

    "github.com/kart-io/goagent/core/durable"
    agentErrors "github.com/kart-io/goagent/errors"
)

if errors.Is(err, durable.ErrLeaseLost) {
    // 当前持有者已失去写入权。
}
if agentErrors.IsKind(err, agentErrors.KindRateLimited) && agentErrors.IsRetryable(err) {
    // 可安全退避并重试。
}
if agentErrors.IsFault(err) {
    // 系统故障：上报运维，对外仅返回 agentErrors.PublicMessage(err)。
}
```

每个 `*errors.Error` 实例在 `errors.Is` 下具有唯一指针身份，既可作为领域哨兵，也可用于一次性边界错误。标准 `context.Canceled`、`context.DeadlineExceeded`、`fs` 与 `io` 错误保留原有身份，并由 `KindOf` 自动归类。

## 迁移映射

| 旧写法（已删除） | 当前 Error Kernel |
|---|---|
| `errors.AgentError`、`errors.SentinelError` | `*errors.Error` 或实现 `ErrorKind() errors.Kind` 的领域错误 |
| `errors.Code*` / `errors.GetCode(err)` | `errors.Kind*`（12 类）/ `errors.KindOf(err)` / `errors.IsKind(err, kind)` |
| `errors.Err*` 集中式领域哨兵 | 归属各自领域包（`durable.Err*`、`session.Err*`、`budget.Err*`、`builder.Err*`、`tools.Err*`、`workflow.Err*`、`cache.Err*`、`memory.Err*`、`management.Err*`、`parsers.Err*`、`multiagent.Err*`、`evaluation.Err*`） |
| `WithComponent(...)` / `WithOperation(...)` | 通过 `Error.Attrs` 挂载 `slog.Attr` 或在边界结构化记录 |
| `errors.IsRetryableError(err)` | `errors.IsRetryable(err)` |
| 临时拼接给模型的错误字符串 | `err.MarkModelArgument()` + `errors.ModelMessage(err)` |
| 对外直接暴露内部错误文本 | `errors.IsFault(err)` + `errors.PublicMessage(err)` |

## 验证

```sh
go test ./errors
go run ./scripts/apicheck -mode imports -root .
go test -race -count=1 -timeout 5m ./...
```
