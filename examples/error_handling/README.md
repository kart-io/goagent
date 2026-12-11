# 错误处理示例

本示例演示 GoAgent 零依赖错误内核（`github.com/kart-io/goagent/errors`）的惯用错误处理模式：基于行为接口的领域错误、错误分类与系统故障判定。

## 运行示例

```bash
go run ./examples/error_handling
```

## 示例内容

1. **预期业务拒绝（非系统故障）**：自定义 `DomainError` 实现 `ErrorKind() errors.Kind`（返回 `errors.KindRejected`）、`IsFault() bool`（返回 `false`）与 `PublicMessage() string`，外层用标准库 `fmt.Errorf("...: %w", err)` 附带调试上下文；`errors.IsFault` 返回 `false`，`errors.PublicMessage` 仅暴露对外安全文案，剥离内部上下文。
2. **系统故障（Fault）**：普通底层错误（如数据库连接失败）经 `fmt.Errorf("%w", ...)` 包装后，`errors.IsFault` 自动判定为 `true`，`errors.KindOf` 返回 `errors.KindInternal`，`errors.ErrorType` 提取具体错误类型，`errors.PublicMessage` 屏蔽内部连接细节。

## 关键要点

1. **行为接口优先**：领域错误无需依赖 `*errors.Error`，直接实现 `ErrorKind()`、`IsFault()`、`IsRetryable()`、`PublicMessage()` 即可融入统一分类体系。
2. **类型与分类检查**：使用 `errors.KindOf(err)` / `errors.IsKind(err, errors.Kind*)` 检查分类，使用标准库 `errors.Is` / `errors.As` 匹配领域哨兵错误或具体类型。
3. **保持错误链**：使用标准库 `fmt.Errorf("...: %w", err)` 或 `errors.Wrap(err, kind, msg)` 保留完整错误链。
4. **故障与重试判定**：使用 `errors.IsFault(err)` 区分系统故障与预期业务结果，使用 `errors.IsRetryable(err)` 决定是否重试。
