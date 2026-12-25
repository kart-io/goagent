package durable

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

// endableContext 由测试决定何时结束、以哪个 ctx 错误结束，不依赖计时器。
type endableContext struct {
	context.Context
	once sync.Once
	done chan struct{}
	err  error
}

func newEndableContext(parent context.Context) *endableContext {
	return &endableContext{Context: parent, done: make(chan struct{})}
}

func (c *endableContext) Done() <-chan struct{} { return c.done }

func (c *endableContext) Err() error {
	select {
	case <-c.done:
		return c.err
	default:
		return nil
	}
}

func (c *endableContext) end(err error) {
	c.once.Do(func() {
		c.err = err
		close(c.done)
	})
}

// ctx 结束后 run 返回什么错误都不改变结论：取消与超时都是结果未知的中断，
// RetryFailed 不得据此重跑可能已生效的副作用，只有 Reconcile 确认未生效或声明 RetryInterrupted 才重跑。
func TestOperationContextEndIsInterruptedWhateverRunReturned(t *testing.T) {
	connectionClosed := func(context.Context) error { return errors.New("connection closed") }
	wrapContextErr := func(ctx context.Context) error { return fmt.Errorf("调用供应方: %w", ctx.Err()) }
	runs := []struct {
		name string
		end  error // nil 表示 run 返回时 ctx 仍未结束
		ret  func(context.Context) error
		kind string
	}{
		{"取消且返回 ctx 错误", context.Canceled, wrapContextErr, "canceled"},
		{"取消后供应方吞掉 ctx 错误", context.Canceled, connectionClosed, "canceled"},
		{"超时且返回 ctx 错误", context.DeadlineExceeded, wrapContextErr, "deadline"},
		{"超时后供应方吞掉 ctx 错误", context.DeadlineExceeded, connectionClosed, "deadline"},
		{"run 内部自设的超时", nil, func(context.Context) error { return fmt.Errorf("查询: %w", context.DeadlineExceeded) }, "deadline"},
		{"ctx 未结束的普通失败", nil, connectionClosed, "execution"},
	}
	reconcile := func(found bool) func(context.Context) (json.RawMessage, bool, error) {
		return func(context.Context) (json.RawMessage, bool, error) { return json.RawMessage(`"对账"`), found, nil }
	}
	const (
		attention  = "停下等宿主处理"
		rerun      = "重跑"
		reconciled = "按对账结果补记"
	)
	policies := []struct {
		name          string
		policy        OperationPolicy
		onInterrupted string
	}{
		{"只声明 RetryFailed", OperationPolicy{MaxAttempts: 3, RetryFailed: true}, attention},
		{"RetryFailed 且对账确认未生效", OperationPolicy{MaxAttempts: 3, RetryFailed: true, Reconcile: reconcile(false)}, rerun},
		{"RetryFailed 且对账确认已生效", OperationPolicy{MaxAttempts: 3, RetryFailed: true, Reconcile: reconcile(true)}, reconciled},
		{"RetryFailed 且声明 RetryInterrupted", OperationPolicy{MaxAttempts: 3, RetryFailed: true, RetryInterrupted: true}, rerun},
	}
	for _, r := range runs {
		for _, p := range policies {
			t.Run(r.name+"/"+p.name, func(t *testing.T) {
				base := operationContext(t)
				ctx := newEndableContext(base)
				calls := 0
				record, err := Do(ctx, "charge", json.RawMessage(`{}`), p.policy, func(runCtx context.Context) (json.RawMessage, error) {
					calls++
					if r.end != nil {
						ctx.end(r.end)
					}
					return nil, r.ret(runCtx)
				})
				require.Error(t, err)
				require.Equal(t, "failed", record.Status)
				require.Equal(t, r.kind, record.FailureKind)

				want := rerun
				if r.kind != "execution" {
					want = p.onInterrupted
				} else if p.onInterrupted == reconciled {
					// D-04: 普通失败若配置了 Reconcile 且对账确认已生效，直接补记完成，不再重跑。
					want = reconciled
				}
				record, err = Do(base, "charge", json.RawMessage(`{}`), p.policy, func(context.Context) (json.RawMessage, error) {
					calls++
					return json.RawMessage(`"执行"`), nil
				})
				switch want {
				case attention:
					require.ErrorIs(t, err, ErrOperationAttention)
					var opErr *OperationError
					require.ErrorAs(t, err, &opErr)
					require.Equal(t, r.kind, opErr.Kind)
					require.Equal(t, 1, calls, "中断的副作用不得被重跑")
				case rerun:
					require.NoError(t, err)
					require.JSONEq(t, `"执行"`, string(record.Value))
					require.Equal(t, 2, calls)
				case reconciled:
					require.NoError(t, err)
					require.True(t, record.Reconciled)
					require.JSONEq(t, `"对账"`, string(record.Value))
					require.Equal(t, 1, calls)
				}
			})
		}
	}
}

// ctx 已结束时，结果未知、等待与内层待处理这些更具体的结论仍然优先于取消或超时。
func TestOperationContextEndKeepsSpecificOutcomes(t *testing.T) {
	tests := []struct {
		name         string
		ret          error
		status, kind string
	}{
		{"结果未知", fmt.Errorf("连接在响应前断开：%w", ErrEffectUnknown), "failed", "effect_unknown"},
		{"等待宿主输入", &WaitError{Continuation: json.RawMessage(`"gate"`)}, "waiting", ""},
		{"内层操作待处理", &OperationError{ID: "inner", Kind: "deadline"}, "pending", nestedAttentionKind},
	}
	for _, end := range []error{context.Canceled, context.DeadlineExceeded} {
		for _, tt := range tests {
			t.Run(end.Error()+"/"+tt.name, func(t *testing.T) {
				ctx := newEndableContext(operationContext(t))
				record, err := Do(ctx, "charge", json.RawMessage(`{}`), OperationPolicy{MaxAttempts: 3, RetryFailed: true, Resumable: true}, func(context.Context) (json.RawMessage, error) {
					ctx.end(end)
					return nil, tt.ret
				})
				require.Error(t, err)
				require.Equal(t, tt.status, record.Status)
				require.Equal(t, tt.kind, record.FailureKind)
			})
		}
	}
}
