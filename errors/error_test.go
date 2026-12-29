package errors_test

import (
	"bytes"
	"context"
	stderrors "errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/errors"
)

func TestSentinelIdentityAndKind(t *testing.T) {
	errA := errors.New(errors.KindNotFound, "session not found")
	errB := errors.New(errors.KindNotFound, "tool not found")

	require.Equal(t, errors.KindNotFound, errors.KindOf(errA))
	require.True(t, errors.IsKind(errA, errors.KindNotFound))
	require.False(t, stderrors.Is(errA, errB), "同类 Kind 的不同哨兵必须保持独立身份")

	wrapped := fmt.Errorf("loading session 7: %w", errA)
	require.ErrorIs(t, wrapped, errA)
	require.Equal(t, errors.KindNotFound, errors.KindOf(wrapped))
	require.False(t, errors.IsFault(wrapped))
	require.Equal(t, "session not found", errors.PublicMessage(wrapped))
}

func TestFaultAndPublicMessageIsolation(t *testing.T) {
	dbErr := stderrors.New("dial tcp 10.0.0.9:5432: connection refused")
	fault := fmt.Errorf("tenant=acme: %w", errors.Wrap(dbErr, errors.KindUnavailable, "store down"))

	require.True(t, errors.IsFault(fault))
	require.True(t, errors.IsRetryable(fault))
	require.Equal(t, errors.KindUnavailable, errors.KindOf(fault))
	require.Equal(t, "internal error", errors.PublicMessage(fault))
	require.Equal(t, "*errors.Error", errors.ErrorType(fault))

	require.False(t, errors.IsFault(fmt.Errorf("caller left: %w", context.Canceled)))
	require.Equal(t, errors.KindCanceled, errors.KindOf(context.Canceled))
	require.Equal(t, errors.KindTimeout, errors.KindOf(context.DeadlineExceeded))
}

func TestStructuredLoggingExcludesAttrsFromErrorText(t *testing.T) {
	err := &errors.Error{
		Kind:    errors.KindInternal,
		Message: "execution failed",
		Attrs:   []slog.Attr{slog.String("secret", "hidden-value"), slog.Int("attempt", 2)},
	}
	require.Equal(t, "execution failed", err.Error())
	require.NotContains(t, err.Error(), "hidden-value")

	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Error("failed", "err", err)
	require.Contains(t, buf.String(), "hidden-value")
	require.Contains(t, buf.String(), `"kind":"internal"`)
}

func TestPanicErrorAndModelMessage(t *testing.T) {
	cause := stderrors.New("nil deref")
	pe := errors.NewPanicError("decoder", cause)
	require.True(t, errors.IsFault(pe))
	require.ErrorIs(t, pe, cause)
	require.Equal(t, "internal error", errors.PublicMessage(pe))

	argErr := errors.New(errors.KindInvalidInput, "id is required").MarkModelArgument()
	msg, ok := errors.ModelMessage(fmt.Errorf("validate: %w", argErr))
	require.True(t, ok)
	require.Equal(t, "id is required", msg)
	require.Equal(t, "id is required", errors.PublicMessage(argErr))
	require.True(t, strings.Contains(pe.Error(), "panic"))
}

func TestModelMessageChecksEveryBranch(t *testing.T) {
	hidden := errors.New(errors.KindConflict, "订单已锁定")
	visible := errors.New(errors.KindInvalidInput, "缺少收货地址").MarkModelArgument()
	msg, ok := errors.ModelMessage(fmt.Errorf("校验：%w", stderrors.Join(hidden, visible)))
	require.True(t, ok, "前一分支没有可见文本时须继续看后续分支")
	require.Equal(t, "缺少收货地址", msg)

	_, ok = errors.ModelMessage(errors.Wrap(visible, errors.KindInternal, "内部失败"))
	require.False(t, ok, "同一分支仍由最外层节点决定")
}

func TestNewfAndWrapfFormatMessage(t *testing.T) {
	cause := stderrors.New("disk full")
	require.NoError(t, errors.Wrap(nil, errors.KindInvalidInput, "nil"))
	require.NoError(t, errors.Wrapf(nil, errors.KindInvalidInput, "%s", "nil"))
	tests := []struct {
		name    string
		err     error
		kind    errors.Kind
		message string
		cause   error
	}{
		{"Newf 格式化消息", errors.Newf(errors.KindNotFound, "tool %q (id=%d)", "search", 7), errors.KindNotFound, `tool "search" (id=7)`, nil},
		{"Wrapf 保留原因并格式化", errors.Wrapf(cause, errors.KindUnavailable, "写入 %s 失败", "ckpt"), errors.KindUnavailable, "写入 ckpt 失败", cause},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NotNil(t, tt.err)
			require.Equal(t, tt.kind, errors.KindOf(tt.err))
			var ae *errors.Error
			require.ErrorAs(t, tt.err, &ae)
			require.Equal(t, tt.message, ae.Message)
			if tt.cause == nil {
				require.Equal(t, tt.message, tt.err.Error())
				return
			}
			require.ErrorIs(t, tt.err, tt.cause)
			require.Equal(t, tt.message+": "+tt.cause.Error(), tt.err.Error())
		})
	}

	t.Run("Wrap 与 Wrapf 对 nil 返回 nil", func(t *testing.T) {
		require.Nil(t, errors.Wrap(nil, errors.KindInternal, "x"))
		require.Nil(t, errors.Wrapf(nil, errors.KindInternal, "x %d", 1))
	})
}

func TestErrorNilReceiverAndDefaults(t *testing.T) {
	var nilErr *errors.Error
	require.Equal(t, "<nil>", nilErr.Error())
	require.Nil(t, nilErr.Unwrap())
	require.Equal(t, errors.KindInternal, nilErr.ErrorKind())
	require.False(t, nilErr.IsFault())
	require.False(t, nilErr.Retryable())
	require.Nil(t, nilErr.MarkModelArgument())
	msg, ok := nilErr.ModelArgumentMessage()
	require.False(t, ok)
	require.Empty(t, msg)
	require.Equal(t, slog.StringValue("<nil>"), nilErr.LogValue())

	t.Run("空 Kind 视为内部故障", func(t *testing.T) {
		e := &errors.Error{}
		require.Equal(t, errors.KindInternal, e.ErrorKind())
		require.True(t, e.IsFault())
		require.Equal(t, "internal", e.Error(), "无消息时回落到 Kind 名")
	})

	t.Run("未标记模型可见时不暴露消息", func(t *testing.T) {
		msg, ok := errors.New(errors.KindInvalidInput, "bad").ModelArgumentMessage()
		require.False(t, ok)
		require.Empty(t, msg)
	})
}

func TestErrorFaultAndRetryOverrides(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		name      string
		err       *errors.Error
		wantFault bool
		wantRetry bool
	}{
		{"Kind 默认：不可重试的内部故障", errors.New(errors.KindInternal, "x"), true, false},
		{"Kind 默认：可重试的业务限流", errors.New(errors.KindRateLimited, "x"), false, true},
		{"显式标记故障覆盖 Kind 默认", &errors.Error{Kind: errors.KindNotFound, FaultFlag: &yes}, true, false},
		{"显式取消故障覆盖 Kind 默认", &errors.Error{Kind: errors.KindInternal, FaultFlag: &no}, false, false},
		{"显式可重试覆盖 Kind 默认", &errors.Error{Kind: errors.KindInvalidInput, Retry: &yes}, false, true},
		{"显式不可重试覆盖 Kind 默认", &errors.Error{Kind: errors.KindUnavailable, Retry: &no}, true, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.wantFault, tt.err.IsFault())
			require.Equal(t, tt.wantRetry, tt.err.Retryable())
			wrapped := fmt.Errorf("ctx: %w", tt.err)
			require.Equal(t, tt.wantFault, errors.IsFault(wrapped))
			require.Equal(t, tt.wantRetry, errors.IsRetryable(wrapped))
		})
	}
}

func TestKindDefaults(t *testing.T) {
	tests := []struct {
		kind      errors.Kind
		wantFault bool
		wantRetry bool
	}{
		{errors.KindInternal, true, false},
		{errors.KindInvalidConfig, true, false},
		{errors.KindTimeout, true, true},
		{errors.KindUnavailable, true, true},
		{errors.KindRateLimited, false, true},
		{errors.KindCanceled, false, false},
		{errors.KindConflict, false, false},
		{errors.Kind("unknown"), true, false},
	}
	for _, tt := range tests {
		t.Run(string(tt.kind), func(t *testing.T) {
			require.Equal(t, tt.wantFault, tt.kind.DefaultFault())
			require.Equal(t, tt.wantRetry, tt.kind.DefaultRetryable())
		})
	}
}

type kindedOnly struct{ kind errors.Kind }

func (k kindedOnly) Error() string          { return "kinded" }
func (k kindedOnly) ErrorKind() errors.Kind { return k.kind }

type behaviorErr struct {
	fault, retry bool
	public       string
}

func (b behaviorErr) Error() string         { return "raw detail" }
func (b behaviorErr) IsFault() bool         { return b.fault }
func (b behaviorErr) Retryable() bool       { return b.retry }
func (b behaviorErr) PublicMessage() string { return b.public }

type wrapKinded struct {
	kindedOnly
	next error
}

func (j wrapKinded) Unwrap() error { return j.next }

type projectedErr struct{}

func (p projectedErr) Error() string { return "projected" }
func (p projectedErr) As(target any) bool {
	if k, ok := target.(*errors.Kinded); ok {
		*k = kindedOnly{kind: errors.KindConflict}
		return true
	}
	return false
}

func TestKindOfTraversal(t *testing.T) {
	first := errors.New(errors.KindNotFound, "a")
	second := errors.New(errors.KindConflict, "b")
	tests := []struct {
		name string
		err  error
		want errors.Kind
	}{
		{"nil 返回空 Kind", nil, ""},
		{"未分类错误为 Internal", stderrors.New("plain"), errors.KindInternal},
		{"自定义 Kinded 实现", fmt.Errorf("w: %w", kindedOnly{errors.KindRateLimited}), errors.KindRateLimited},
		{"空 Kind 的 Kinded 继续向下找", fmt.Errorf("w: %w", wrapKinded{kindedOnly{""}, first}), errors.KindNotFound},
		{"Join 含未分类故障时取故障分支 Kind", stderrors.Join(stderrors.New("x"), first, second), errors.KindInternal},
		{"Join 全部非故障时取第一个分支 Kind", stderrors.Join(first, second), errors.KindNotFound},
		{"Join 全部未分类回落 Internal", stderrors.Join(stderrors.New("x"), stderrors.New("y")), errors.KindInternal},
		{"Join 取消不掩盖未分类故障", stderrors.Join(stderrors.New("x"), context.Canceled), errors.KindInternal},
		{"Join 全部取消为 Canceled", stderrors.Join(context.Canceled, fmt.Errorf("w: %w", context.Canceled)), errors.KindCanceled},
		{"As 投影提供 Kind", projectedErr{}, errors.KindConflict},
		{"多层 fmt 包装", fmt.Errorf("a: %w", fmt.Errorf("b: %w", second)), errors.KindConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, errors.KindOf(tt.err))
		})
	}
	require.False(t, errors.IsKind(nil, errors.KindInternal))
}

func TestBehaviorInterfacesViaChain(t *testing.T) {
	t.Run("Fault 与 Retryable 自定义实现优先于 Kind", func(t *testing.T) {
		err := fmt.Errorf("w: %w", behaviorErr{fault: false, retry: true, public: "请稍后"})
		require.False(t, errors.IsFault(err))
		require.True(t, errors.IsRetryable(err))
		require.Equal(t, "请稍后", errors.PublicMessage(err))
	})
	t.Run("nil 与未知错误", func(t *testing.T) {
		require.False(t, errors.IsFault(nil))
		require.False(t, errors.IsRetryable(nil))
		require.Empty(t, errors.PublicMessage(nil))
		require.True(t, errors.IsFault(stderrors.New("plain")))
		require.False(t, errors.IsRetryable(stderrors.New("plain")))
		require.True(t, errors.IsRetryable(fmt.Errorf("w: %w", context.DeadlineExceeded)))
	})
	t.Run("ModelMessage 未标记时无结果", func(t *testing.T) {
		msg, ok := errors.ModelMessage(errors.New(errors.KindInvalidInput, "x"))
		require.False(t, ok)
		require.Empty(t, msg)
		_, ok = errors.ModelMessage(nil)
		require.False(t, ok)
	})
}

type multiUnwrap []error

func (m multiUnwrap) Error() string   { return "multi: password=hunter2" }
func (m multiUnwrap) Unwrap() []error { return m }

type nilUnwrap struct{}

func (nilUnwrap) Error() string { return "token=abc" }
func (nilUnwrap) Unwrap() error { return nil }

type canceledLike struct{}

func (canceledLike) Error() string        { return "token=abc canceled" }
func (canceledLike) Is(target error) bool { return target == context.Canceled }

type wrapPublic struct{ cause error }

func (w wrapPublic) Error() string         { return "public: " + w.cause.Error() }
func (w wrapPublic) PublicMessage() string { return "请稍后" }
func (w wrapPublic) Unwrap() error         { return w.cause }

func TestPublicMessageSelection(t *testing.T) {
	secret := stderrors.New("pq: password=hunter2 host=10.0.0.1")
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"业务错误暴露 Message 而非包装上下文", fmt.Errorf("tenant=acme: %w", errors.New(errors.KindRejected, "额度不足")), "额度不足"},
		{"业务错误带原因时只暴露 Message", errors.Wrap(stderrors.New("sql: secret"), errors.KindConflict, "版本冲突"), "版本冲突"},
		{"业务错误无 Message 时回落 Kind 名", errors.New(errors.KindNotFound, ""), "not_found"},
		{"非 *Error 的非故障错误只返回 Kind 名", kindedOnly{errors.KindNotFound}, "not_found"},
		{"普通包装的取消只返回 Kind 名", fmt.Errorf("调用 10.0.0.1 失败: %w", context.Canceled), "canceled"},
		{"多层包装的非故障错误只返回 Kind 名", fmt.Errorf("a: %w", fmt.Errorf("tenant=acme: %w", kindedOnly{errors.KindNotFound})), "not_found"},
		{"包装后的自有错误空 Message 只返回 Kind 名", fmt.Errorf("tenant=acme: %w", errors.New(errors.KindNotFound, "")), "not_found"},
		{"自有错误空 Message 不暴露原因", errors.Wrap(stderrors.New("sql: secret"), errors.KindNotFound, ""), "not_found"},
		{"系统故障隐藏细节", errors.New(errors.KindTimeout, "dial 10.0.0.1"), "internal error"},
		{"取消不是故障，返回 Kind 名", context.Canceled, "canceled"},
		{"自定义非故障包装不暴露敏感原因", wrapKinded{kindedOnly{errors.KindNotFound}, secret}, "not_found"},
		{"Unwrap 返回 nil 的 Kinded 只返回 Kind 名", wrapKinded{kindedOnly{errors.KindNotFound}, nil}, "not_found"},
		{"Unwrap 返回 nil 的未分类错误视为故障", nilUnwrap{}, "internal error"},
		{"空 Kind 的自有错误视为内部故障", &errors.Error{Err: secret}, "internal error"},
		{"包装的 DeadlineExceeded 视为故障", fmt.Errorf("调用 10.0.0.1: %w", context.DeadlineExceeded), "internal error"},
		{"未分类错误视为故障", secret, "internal error"},
		{"Join 取消与敏感错误时整体为故障", stderrors.Join(context.Canceled, secret), "internal error"},
		{"多个 %w 含敏感错误时整体为故障", fmt.Errorf("host 10.0.0.1: %w / %w", context.Canceled, secret), "internal error"},
		{"自定义 Unwrap []error 含敏感错误时整体为故障", multiUnwrap{context.Canceled, secret}, "internal error"},
		{"Join 业务错误与系统故障时故障优先", stderrors.Join(errors.New(errors.KindRejected, "a"), errors.New(errors.KindInternal, "db down 10.0.0.1")), "internal error"},
		{"Join 公开错误与系统故障时故障优先", stderrors.Join(behaviorErr{public: "请稍后"}, secret), "internal error"},
		{"Join 模型可见错误与系统故障时故障优先", stderrors.Join(errors.New(errors.KindInvalidInput, "id 必填").MarkModelArgument(), secret), "internal error"},
		{"Join 全部非故障时取第一个 Kind", stderrors.Join(context.Canceled, kindedOnly{errors.KindNotFound}), "not_found"},
		{"多个 %w 全部非故障时返回 Message", fmt.Errorf("tenant=acme: %w / %w", context.Canceled, errors.New(errors.KindRejected, "额度不足")), "额度不足"},
		{"自定义 Unwrap []error 全部为取消", multiUnwrap{context.Canceled, nil, fmt.Errorf("x: %w", context.Canceled)}, "canceled"},
		{"自定义 Unwrap []error 无子错误视为故障", multiUnwrap{nil}, "internal error"},
		{"单链上公开错误优先于其下的故障原因", fmt.Errorf("w: %w", wrapPublic{secret}), "请稍后"},
		{"As 投影提供非故障 Kind", fmt.Errorf("w: %w", projectedErr{}), "conflict"},
		{"Public 节点即使声明故障也返回其公开文本", behaviorErr{fault: true, public: "请稍后"}, "请稍后"},
		{"非故障包装不取其下故障 *Error 的 Message", wrapKinded{kindedOnly{errors.KindNotFound}, errors.New(errors.KindInternal, "db 10.0.0.1 password=hunter2")}, "not_found"},
		{"Join 取消与非故障包装时不取其下故障 Message", stderrors.Join(context.Canceled, wrapKinded{kindedOnly{errors.KindNotFound}, errors.New(errors.KindInternal, "db 10.0.0.1")}), "not_found"},
		{"非故障 *Error 不取其下公开文本", errors.Wrap(wrapPublic{secret}, errors.KindNotFound, ""), "not_found"},
		{"外层故障优先于其下的公开文本", errors.Wrap(wrapPublic{secret}, errors.KindInternal, "db 10.0.0.1"), "internal error"},
		{"带类型的 nil *Error 视为故障且不 panic", error((*errors.Error)(nil)), "internal error"},
		{"包装的带类型 nil *Error 视为故障且不 panic", fmt.Errorf("tenant=acme: %w", (*errors.Error)(nil)), "internal error"},
		{"Join 中带类型 nil *Error 视为故障且不 panic", stderrors.Join((*errors.Error)(nil), context.Canceled), "internal error"},
		{"仅以 Is 匹配取消的叶子视为取消", fmt.Errorf("tenant=acme: %w", canceledLike{}), "canceled"},
		{"Join 中仅以 Is 匹配取消的叶子不掩盖故障", stderrors.Join(canceledLike{}, secret), "internal error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := errors.PublicMessage(tt.err)
			require.Equal(t, tt.want, got)
			for _, leak := range []string{"hunter2", "10.0.0.1", "tenant", "token"} {
				require.NotContains(t, got, leak)
			}
		})
	}
}

func TestErrorTypeUnwrapsFmtWrappers(t *testing.T) {
	inner := errors.New(errors.KindInternal, "x")
	multi := fmt.Errorf("a: %w, %w", inner, inner)
	joined := stderrors.Join(inner)
	tests := []struct {
		name string
		err  error
		want string
	}{
		{"nil", nil, ""},
		{"fmt 单层包装", fmt.Errorf("w: %w", inner), "*errors.Error"},
		{"fmt 多层包装", fmt.Errorf("a: %w", fmt.Errorf("b: %w", inner)), "*errors.Error"},
		{"多 %w 包装无单一链时取自身类型", multi, fmt.Sprintf("%T", multi)},
		{"errors.Join 取自身类型", joined, fmt.Sprintf("%T", joined)},
		{"PanicError", errors.NewPanicError("op", "boom"), "*errors.PanicError"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, errors.ErrorType(tt.err))
		})
	}
}

func TestErrorChainAndRootCause(t *testing.T) {
	root := stderrors.New("root")
	mid := errors.Wrap(root, errors.KindUnavailable, "mid")
	top := fmt.Errorf("top: %w", mid)

	require.Equal(t, []error{top, mid, root}, errors.ErrorChain(top))
	require.Equal(t, root, errors.RootCause(top))

	t.Run("nil 为空链", func(t *testing.T) {
		require.Empty(t, errors.ErrorChain(nil))
		require.Nil(t, errors.RootCause(nil))
	})
	t.Run("单个错误的根因是自身", func(t *testing.T) {
		require.Equal(t, root, errors.RootCause(root))
		require.Equal(t, []error{root}, errors.ErrorChain(root))
	})
	t.Run("Join 不属于主 Unwrap 链", func(t *testing.T) {
		joined := stderrors.Join(root, mid)
		require.Equal(t, []error{joined}, errors.ErrorChain(joined))
		require.Equal(t, joined, errors.RootCause(joined))
	})
}

func TestPanicErrorBehavior(t *testing.T) {
	cause := stderrors.New("nil deref")
	t.Run("非 error 的 panic 值没有 Unwrap 原因", func(t *testing.T) {
		pe := errors.NewPanicError("decode", "boom")
		require.Nil(t, pe.Unwrap())
		require.NotEmpty(t, pe.Stack)
		require.Equal(t, "boom", pe.Value)
		require.NotContains(t, pe.Error(), "boom", "错误文本不泄漏 panic 值")
		require.Contains(t, pe.Error(), "decode")
	})
	t.Run("error 类 panic 值可被 errors.Is 命中", func(t *testing.T) {
		require.ErrorIs(t, fmt.Errorf("w: %w", errors.NewPanicError("decode", cause)), cause)
	})
	t.Run("重复包装保留首次现场", func(t *testing.T) {
		first := errors.NewPanicError("inner", cause)
		require.Same(t, first, errors.NewPanicError("outer", first))
	})
	t.Run("nil 接收者 Unwrap 安全", func(t *testing.T) {
		var pe *errors.PanicError
		require.Nil(t, pe.Unwrap())
	})
	t.Run("经 fmt 包装仍可 errors.As 取回", func(t *testing.T) {
		var got *errors.PanicError
		require.True(t, stderrors.As(fmt.Errorf("w: %w", errors.NewPanicError("op", 42)), &got))
		require.Equal(t, 42, got.Value)
		require.True(t, errors.IsFault(got))
	})
}
