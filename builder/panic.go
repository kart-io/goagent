package builder

import (
	"context"

	"github.com/kart-io/goagent/internal/execscope"
)

// recoverPanic 把 panic 转为 *agentErrors.PanicError 写入 *err，并通知 ctx 上挂接的 PanicHook。
// 必须直接 defer recoverPanic(...)，recover 才能生效、调用栈才指向 panic 发生处。
func recoverPanic(ctx context.Context, op string, err *error) {
	if v := recover(); v != nil {
		*err = execscope.RecoverPanicError(ctx, "builder", op, v)
	}
}
