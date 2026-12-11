# errors：公共错误内核

[English](README.md) | [中文](README_CN.md)

`github.com/kart-io/goagent/errors` 是零第三方依赖、纯 Go 标准库实现的公共错误内核，为全仓提供正交错误分类、行为接口、Panic 载体与 URL 脱敏工具。

## 包职责边界

本包仅包含 4 个生产文件，只依赖 Go 标准库：

| 文件 | 职责 | 核心导出 |
| :--- | :--- | :--- |
| `kind.go` | 12 个正交通用 `Kind` 及其默认故障/可重试语义 | `Kind`、`KindInternal`、`KindInvalidInput`、`KindInvalidConfig`、`KindNotFound`、`KindAlreadyExists`、`KindConflict`、`KindPermissionDenied`、`KindRejected`、`KindRateLimited`、`KindTimeout`、`KindUnavailable`、`KindCanceled` |
| `error.go` | 5 个行为接口、极薄 `*Error`、构造与边界查询函数 | `Kinded`、`Fault`、`Public`、`Retryable`、`ModelVisible`、`Error`、`New`、`Newf`、`Wrap`、`Wrapf`、`MarkModelArgument`、`KindOf`、`IsKind`、`IsFault`、`IsRetryable`、`PublicMessage`、`ModelMessage`、`ErrorType`、`ErrorChain`、`RootCause` |
| `panic.go` | Panic 错误载体（唯一捕获完整调用栈的错误类型） | `PanicError`、`NewPanicError` |
| `redact.go` | URL / DSN 凭据脱敏纯工具 | `RedactURL`、`RedactURLError` |

各领域哨兵错误均下沉到定义该行为的所属包中（如 `core/budget`、`core/durable`、`core/session`、`cache`、`tools`、`workflow`、`memory`、`builder`、`management` 等），不再集中堆放于 `errors/`。

## 设计原则

1. **行为接口驱动**：边界层通过 `KindOf`、`IsKind`、`IsFault`、`IsRetryable`、`PublicMessage`、`ModelMessage` 提取错误语义，任何实现对应行为接口（`Kinded`、`Fault`、`Public`、`Retryable`、`ModelVisible`）的领域错误或标准库错误（如 `context.Canceled`、`context.DeadlineExceeded`）均可无缝协作。
2. **故障（Fault）与预期结果分离**：`IsFault(err)` 将需要告警上报的意外系统故障与预期业务/控制流结果（如 `KindInvalidInput`、`KindNotFound`、`KindRejected`、`KindCanceled`）清晰区分，供 `execution.Report` 自动过滤。
3. **唯一分类器**：`IsFault`、`KindOf`、`IsKind`、`IsRetryable`、`PublicMessage` 共用同一套错误树分类。每条分支（`errors.Join`、多个 `%w`、自定义 `Unwrap() []error`）由最外层已分类错误决定，任一分支为故障即为故障，取消不会掩盖其他分支的故障。Kind 节点之下的原因只有取消时降级为 `canceled`、非故障，因此 `Wrap(ctx.Err(), KindInternal, ...)` 不会被上报。显式声明（`PanicError`、`Fault` 实现、带 `FaultFlag` 的 `*Error`）不被取消推翻。`KindOf` 取第一个故障分支的 Kind，没有故障时取第一个非取消分支。`IsRetryable` 要求所有分支都可重试。`PanicError` 的 Kind 恒为 `KindInternal`。详见 [ERROR_SEMANTICS](../docs/design/ERROR_SEMANTICS.md)。
4. **结构化安全隔离**：`Error.Attrs` 仅通过 `slog.LogValuer` 输出到结构化日志，不拼入 `Error()` 文本；`PublicMessage(err)` 从不返回 `err` 及其包装链中任何错误的 `Error()` 文本：故障时返回故障分支的 `Public` 文案，没有则返回 `"internal error"`；非故障时依次返回 `Public` 或可见 `ModelVisible` 文案、自身声明非故障的 `*Error` 的 `Message`、Kind 名（如 `not_found`、`canceled`）。因取消降级的 Kind 节点不外露其任何文本（`Public`、`ModelVisible`、`Message`）。
5. **哨兵指针身份匹配**：`*Error` 在 `errors.Is` 下采用指针身份匹配，确保共享同一 `Kind` 的不同领域哨兵互不混淆。精确哨兵识别用 `errors.Is(err, pkg.ErrX)`，分类判断用 `agentErrors.IsKind(err, agentErrors.KindX)`。
6. **零冗余全栈抓取**：普通业务错误不抓取 32 帧调用栈，仅 `PanicError` 保留 `debug.Stack()`，常规上报边界只记录单个调用点位置。

## 使用示例

```go
// 在领域所属包内声明哨兵：
var ErrCacheMiss = &agentErrors.Error{
    Kind:    agentErrors.KindNotFound,
    Message: "cache miss",
}

// 包装底层错误并赋予分类：
if err != nil {
    return agentErrors.Wrapf(err, agentErrors.KindUnavailable, "连接上游 %s 失败", host)
}

// 在边界层按行为接口查询：
if agentErrors.IsKind(err, agentErrors.KindRateLimited) || agentErrors.IsRetryable(err) {
    // 退避重试
}
if agentErrors.IsFault(err) {
    // 上报意外故障
}
```
