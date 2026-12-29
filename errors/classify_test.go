package errors_test

import (
	"context"
	stderrors "errors"
	"fmt"
	"io"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/errors"
)

type deadlineLike struct{}

func (deadlineLike) Error() string        { return "token=abc deadline" }
func (deadlineLike) Is(target error) bool { return target == context.DeadlineExceeded }

type publicKinded struct {
	kind   errors.Kind
	public string
}

func (p publicKinded) Error() string          { return "postgres://u:p@10.0.0.1/db" }
func (p publicKinded) ErrorKind() errors.Kind { return p.kind }
func (p publicKinded) PublicMessage() string  { return p.public }

// projectedDecl 经 As 投影出同一个 *Error，供 Kind、故障与可重试声明的投影探测。
type projectedDecl struct{ target *errors.Error }

func (p projectedDecl) Error() string { return "/etc/secret" }
func (p projectedDecl) As(target any) bool {
	switch t := target.(type) {
	case *errors.Kinded:
		*t = p.target
	case *errors.Fault:
		*t = p.target
	case *errors.Retryable:
		*t = p.target
	default:
		return false
	}
	return true
}

type baseErr = errors.Error

type embeddedErr struct{ *baseErr }

// canceledPublic 是带 Kind 与 Public 文本、唯一原因为取消的自定义错误。
type canceledPublic struct{}

func (canceledPublic) Error() string          { return "token=abc" }
func (canceledPublic) ErrorKind() errors.Kind { return errors.KindInternal }
func (canceledPublic) PublicMessage() string  { return "读 /etc/secret 失败" }
func (canceledPublic) Unwrap() error          { return context.Canceled }

// retryablePublic 只实现 Public 与 Retryable。
type retryablePublic struct{}

func (retryablePublic) Error() string         { return "10.0.0.1 限流" }
func (retryablePublic) PublicMessage() string { return "稍后重试" }
func (retryablePublic) Retryable() bool       { return true }

type nestedEmbedded struct{ embeddedErr }

// optionalReader 嵌入与错误语义无关的可选字段，nil 时不影响分类。
type optionalReader struct {
	io.Reader
	msg string
}

func (o optionalReader) Error() string          { return o.msg }
func (o optionalReader) ErrorKind() errors.Kind { return errors.KindNotFound }

type selfLoop struct{}

func (selfLoop) Error() string   { return "token=abc loop" }
func (s selfLoop) Unwrap() error { return s }

func boolPtr(v bool) *bool { return &v }

func deepWrap(err error, n int) error {
	for range n {
		err = fmt.Errorf("token=abc: %w", err)
	}
	return err
}

func TestClassifierConsistency(t *testing.T) {
	secret := stderrors.New("postgres://u:p@10.0.0.1/db /etc/secret token=abc")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	wide := make([]error, 2000)
	for i := range wide {
		wide[i] = fmt.Errorf("分支 %d: %w", i, context.Canceled)
	}

	tests := []struct {
		name   string
		err    error
		fault  bool
		kind   errors.Kind
		retry  bool
		public string
	}{
		{"Kind 节点的唯一原因是取消时降级为取消", errors.Wrap(ctx.Err(), errors.KindInternal, "读 /etc/secret 失败"), false, errors.KindCanceled, false, "canceled"},
		{"可重试 Kind 被取消降级后不可重试", errors.Wrap(context.Canceled, errors.KindUnavailable, "dial 10.0.0.1"), false, errors.KindCanceled, false, "canceled"},
		{"取消优先于 Retry 声明", &errors.Error{Kind: errors.KindUnavailable, Message: "dial 10.0.0.1", Retry: boolPtr(true), Err: context.Canceled}, false, errors.KindCanceled, false, "canceled"},
		{"显式 FaultFlag 不被取消推翻", &errors.Error{Kind: errors.KindInternal, Message: "db 10.0.0.1", FaultFlag: boolPtr(true), Err: context.Canceled}, true, errors.KindInternal, false, "internal error"},
		{"显式非故障声明取自身 Kind 与 Message", &errors.Error{Kind: errors.KindInternal, Message: "已放弃", FaultFlag: boolPtr(false), Err: context.Canceled}, false, errors.KindInternal, false, "已放弃"},
		{"panic 值为取消仍是故障", errors.NewPanicError("op", context.Canceled), true, errors.KindInternal, false, "internal error"},
		{"panic 值的 Kind 不透出", errors.NewPanicError("op", errors.New(errors.KindNotFound, "未找到")), true, errors.KindInternal, false, "internal error"},
		{"Join 中取消不掩盖内部故障", stderrors.Join(context.Canceled, errors.New(errors.KindInternal, "db 10.0.0.1")), true, errors.KindInternal, false, "internal error"},
		{"Join 业务错误与未分类错误为故障", stderrors.Join(errors.New(errors.KindNotFound, "未找到"), secret), true, errors.KindInternal, false, "internal error"},
		{"skill 加载：参数错误与 I/O 故障并存为故障", stderrors.Join(errors.New(errors.KindInvalidInput, "参数错"), secret), true, errors.KindInternal, false, "internal error"},
		{"Join 取消与业务错误取业务 Kind", stderrors.Join(context.Canceled, errors.New(errors.KindNotFound, "会话不存在")), false, errors.KindNotFound, false, "会话不存在"},
		{"Join 两个可重试故障取第一个故障 Kind", stderrors.Join(errors.New(errors.KindRateLimited, "a"), errors.New(errors.KindUnavailable, "b")), true, errors.KindUnavailable, true, "internal error"},
		{"Join 中取消分支使整体不可重试", stderrors.Join(context.Canceled, errors.New(errors.KindRateLimited, "限流")), false, errors.KindRateLimited, false, "限流"},
		{"子树含业务错误的 Kind 节点不降级", errors.Wrap(stderrors.Join(context.Canceled, errors.New(errors.KindNotFound, "x")), errors.KindInternal, "/etc/secret"), true, errors.KindInternal, false, "internal error"},
		{"无原因的 Kind 节点不降级", errors.New(errors.KindInternal, "db 10.0.0.1"), true, errors.KindInternal, false, "internal error"},
		{"包装的 DeadlineExceeded 为可重试超时", fmt.Errorf("调用 10.0.0.1: %w", context.DeadlineExceeded), true, errors.KindTimeout, true, "internal error"},
		{"自身 Is 超时的叶子为超时", deadlineLike{}, true, errors.KindTimeout, true, "internal error"},
		{"带 internal Kind 的 Public 节点为故障，文本取 Public", publicKinded{errors.KindInternal, "服务繁忙"}, true, errors.KindInternal, false, "服务繁忙"},
		{"Public 与 Fault(true) 同节点以 Fault 为准", behaviorErr{fault: true, public: "请稍后"}, true, errors.KindInternal, false, "请稍后"},
		{"故障不外露可见 ModelVisible 文本", errors.New(errors.KindInternal, "db 10.0.0.1").MarkModelArgument(), true, errors.KindInternal, false, "internal error"},
		{"只有 Public 的节点为非故障 internal", wrapPublic{secret}, false, errors.KindInternal, false, "请稍后"},
		{"投影的 FaultFlag=false 为显式非故障", projectedDecl{&errors.Error{Kind: errors.KindUnavailable, FaultFlag: boolPtr(false)}}, false, errors.KindUnavailable, true, "unavailable"},
		{"投影的 Retry 声明生效", projectedDecl{&errors.Error{Kind: errors.KindInternal, Retry: boolPtr(true)}}, true, errors.KindInternal, true, "internal error"},
		{"投影的 *Error 无 FaultFlag 时按 Kind 默认", projectedDecl{&errors.Error{Kind: errors.KindNotFound, Err: context.Canceled}}, false, errors.KindNotFound, false, "not_found"},
		{"嵌入 *Error 的自定义类型视为显式声明", embeddedErr{&errors.Error{Kind: errors.KindInternal, Message: "db 10.0.0.1", Err: context.Canceled}}, true, errors.KindInternal, false, "internal error"},
		{"typed-nil 节点为故障", fmt.Errorf("w: %w", (*errors.Error)(nil)), true, errors.KindInternal, false, "internal error"},
		{"降级节点不外露可见 ModelVisible 文本", errors.MarkModelArgument(errors.Wrap(context.Canceled, errors.KindInternal, "读 /etc/secret 失败")), false, errors.KindCanceled, false, "canceled"},
		{"降级节点不外露 Public 文本", canceledPublic{}, false, errors.KindCanceled, false, "canceled"},
		{"只有 Public 的节点可重试取其声明", retryablePublic{}, false, errors.KindInternal, true, "稍后重试"},
		{"嵌入 nil *Error 的值为故障", embeddedErr{}, true, errors.KindInternal, false, "internal error"},
		{"包装的嵌入 nil *Error 为故障", fmt.Errorf("w: %w", embeddedErr{}), true, errors.KindInternal, false, "internal error"},
		{"多层嵌入 nil *Error 为故障", nestedEmbedded{}, true, errors.KindInternal, false, "internal error"},
		{"无关的 nil 嵌入字段不影响分类", optionalReader{msg: "10.0.0.1"}, false, errors.KindNotFound, false, "not_found"},
		{"65 层包装超深度按故障", deepWrap(errors.New(errors.KindNotFound, "未找到"), 65), true, errors.KindInternal, false, "internal error"},
		{"63 层包装保留业务 Kind", deepWrap(errors.New(errors.KindNotFound, "未找到"), 63), false, errors.KindNotFound, false, "未找到"},
		{"宽 Join 全部取消不触发上限", stderrors.Join(wide...), false, errors.KindCanceled, false, "canceled"},
		{"自引用 Unwrap 超深度按故障", selfLoop{}, true, errors.KindInternal, false, "internal error"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.fault, errors.IsFault(tt.err), "IsFault")
			require.Equal(t, tt.kind, errors.KindOf(tt.err), "KindOf")
			require.True(t, errors.IsKind(tt.err, tt.kind), "IsKind")
			require.Equal(t, tt.retry, errors.IsRetryable(tt.err), "IsRetryable")
			got := errors.PublicMessage(tt.err)
			require.Equal(t, tt.public, got, "PublicMessage")
			for _, leak := range []string{"postgres://", "10.0.0.1", "/etc/secret", "token="} {
				require.NotContains(t, got, leak)
			}
		})
	}
}

func TestClassifierBoundsDiamondJoin(t *testing.T) {
	diamond := error(context.Canceled)
	for range 40 {
		diamond = stderrors.Join(diamond, diamond)
	}
	done := make(chan bool, 1)
	go func() { done <- errors.IsFault(diamond) }()
	select {
	case fault := <-done:
		require.True(t, fault, "超出节点上限按故障处理")
	case <-time.After(5 * time.Second):
		t.Fatal("钻石形 Join 未在上限内结束遍历")
	}
	require.Equal(t, "internal error", errors.PublicMessage(diamond))
}

type (
	baseError       = errors.Error
	pointerEmbed    struct{ *baseError }
	NestedEmbed     struct{ *baseError }
	nestedPointer   struct{ *NestedEmbed }
	interfaceEmbed  struct{ errors.Fault }
	errorFieldEmbed struct{ error }
)

func (e *interfaceEmbed) Error() string { return "缺少故障声明" }

func TestClassifyPointerToNilEmbed(t *testing.T) {
	for name, err := range map[string]error{
		"指针指向嵌入 nil *Error 的结构体": &pointerEmbed{},
		"嵌入指针再嵌入 nil *Error":     nestedPointer{&NestedEmbed{}},
		"两层都是指针":                 &nestedPointer{&NestedEmbed{}},
		"指针指向嵌入 nil 接口的结构体":      &interfaceEmbed{},
		"嵌入接口装着 typed-nil":       &errorFieldEmbed{(*errors.Error)(nil)},
	} {
		t.Run(name, func(t *testing.T) {
			if !errors.IsFault(err) || errors.KindOf(err) != errors.KindInternal || errors.PublicMessage(err) != "internal error" {
				t.Errorf("kind=%s fault=%v public=%q，应为 internal 故障", errors.KindOf(err), errors.IsFault(err), errors.PublicMessage(err))
			}
		})
	}
	valid := &nestedPointer{&NestedEmbed{errors.New(errors.KindNotFound, "订单不存在")}}
	if errors.IsFault(valid) || errors.KindOf(valid) != errors.KindNotFound {
		t.Errorf("嵌入值非 nil 时应保持原分类，得到 %s", errors.KindOf(valid))
	}
}
