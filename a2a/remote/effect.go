package remote

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"

	"github.com/a2aproject/a2a-go/v2/a2a"

	"github.com/kart-io/goagent/core/durable"
)

// rejections 是对端明确拒绝请求的协议错误，收到它们说明请求没有被处理。
// ErrParseError 不在其中：SDK 也用它表示响应无法解析。
var rejections = []error{
	a2a.ErrInvalidRequest,
	a2a.ErrMethodNotFound,
	a2a.ErrInvalidParams,
	a2a.ErrTaskNotFound,
	a2a.ErrTaskNotCancelable,
	a2a.ErrPushNotificationNotSupported,
	a2a.ErrUnsupportedOperation,
	a2a.ErrUnsupportedContentType,
	a2a.ErrExtensionSupportRequired,
	a2a.ErrVersionNotSupported,
	a2a.ErrUnauthenticated,
	a2a.ErrUnauthorized,
}

// callFailure 给可能已生效的调用错误加上 durable.ErrEffectUnknown。对端明确拒绝、连接未建立时确定未执行，原样返回；
// ctx 已结束的错误也原样返回，由 durable.Do 记为中断，调用方仍能匹配 ctx 错误。
func callFailure(ctx context.Context, err error) error {
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return err
	}
	if slices.ContainsFunc(rejections, func(target error) bool { return errors.Is(err, target) }) {
		return err
	}
	if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "dial" {
		return err
	}
	return fmt.Errorf("%w: %w", err, durable.ErrEffectUnknown)
}

// innerFailure 让工具调用本身也记为结果未知：宿主只能核对工具调用，核对不到它内部的发送记录。
func innerFailure(err error) error {
	if op, ok := errors.AsType[*durable.OperationError](err); ok && op.Kind == "effect_unknown" {
		return fmt.Errorf("%w: %w", err, durable.ErrEffectUnknown)
	}
	return err
}
