package remote

import (
	"context"
	"errors"
	"fmt"
	"net"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/kart-io/goagent/core/durable"
)

// callFailure 给可能已生效的调用错误加上 durable.ErrEffectUnknown。远端以协议错误码拒绝、连接未建立时确定未执行，原样返回；
// ctx 已结束的错误也原样返回，由 durable.Do 记为中断，调用方仍能匹配 ctx 错误。
// SDK 把几乎所有传输错误都标为 “rejected by transport”，不能据此认定未送达。
func callFailure(ctx context.Context, err error) error {
	if interrupted(ctx, err) {
		return err
	}
	if rpc, ok := errors.AsType[*jsonrpc.Error](err); ok {
		switch rpc.Code {
		case jsonrpc.CodeParseError, jsonrpc.CodeInvalidRequest, jsonrpc.CodeMethodNotFound, jsonrpc.CodeInvalidParams:
			return err
		}
	}
	if op, ok := errors.AsType[*net.OpError](err); ok && op.Op == "dial" {
		return err
	}
	return fmt.Errorf("%w: %w", err, durable.ErrEffectUnknown)
}

func interrupted(ctx context.Context, err error) bool {
	return ctx.Err() != nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)
}

// innerFailure 让工具调用本身也记为结果未知：宿主只能核对工具调用，核对不到它内部的发送记录。
func innerFailure(err error) error {
	if op, ok := errors.AsType[*durable.OperationError](err); ok && op.Kind == "effect_unknown" {
		return fmt.Errorf("%w: %w", err, durable.ErrEffectUnknown)
	}
	return err
}
