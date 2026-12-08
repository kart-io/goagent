package core_test

import (
	"context"
	stderrors "errors"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core"
	agentErrors "github.com/kart-io/goagent/errors"
)

const secret = "postgres://u:p@10.0.0.1/db token=abc"

// publicFault 是带公开文本的故障。
type publicFault struct{}

func (publicFault) Error() string               { return secret }
func (publicFault) ErrorKind() agentErrors.Kind { return agentErrors.KindUnavailable }
func (publicFault) PublicMessage() string       { return "服务繁忙" }
func (publicFault) IsFault() bool               { return true }

type classification struct {
	fault  bool
	kind   agentErrors.Kind
	retry  bool
	public string
}

func classify(err error) classification {
	return classification{agentErrors.IsFault(err), agentErrors.KindOf(err), agentErrors.IsRetryable(err), agentErrors.PublicMessage(err)}
}

func TestFailureArtifactRoundTrip(t *testing.T) {
	tests := []struct {
		name string
		err  error
		want classification
	}{
		{"未分类错误为不可重试故障", stderrors.New(secret), classification{true, agentErrors.KindInternal, false, "internal error"}},
		{"业务错误保留 Kind 与文本", agentErrors.New(agentErrors.KindNotFound, "会话不存在"), classification{false, agentErrors.KindNotFound, false, "会话不存在"}},
		{"拒绝为非故障", agentErrors.New(agentErrors.KindRejected, "复核未通过"), classification{false, agentErrors.KindRejected, false, "复核未通过"}},
		{"取消", fmt.Errorf("调用 %s: %w", secret, context.Canceled), classification{false, agentErrors.KindCanceled, false, "canceled"}},
		{"超时为可重试故障", fmt.Errorf("调用 %s: %w", secret, context.DeadlineExceeded), classification{true, agentErrors.KindTimeout, true, "internal error"}},
		{"可重试 Kind 故障", agentErrors.Wrap(stderrors.New(secret), agentErrors.KindUnavailable, secret), classification{true, agentErrors.KindUnavailable, true, "internal error"}},
		{"故障保留公开文本", publicFault{}, classification{true, agentErrors.KindUnavailable, true, "服务繁忙"}},
		{"Join 取消与业务错误", stderrors.Join(context.Canceled, agentErrors.New(agentErrors.KindNotFound, "未找到")), classification{false, agentErrors.KindNotFound, false, "未找到"}},
		{"Join 业务错误与未分类故障", stderrors.Join(agentErrors.New(agentErrors.KindNotFound, "未找到"), stderrors.New(secret)), classification{true, agentErrors.KindInternal, false, "internal error"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, classify(tt.err), "原错误")

			f := core.NewFailureArtifact("b", tt.err, 2)
			require.Equal(t, tt.want, classify(f.Err()), "Err()")
			require.True(t, agentErrors.IsKind(f.Err(), tt.want.kind))
			require.Equal(t, tt.want.public, f.Err().Error(), "恢复错误的 Error() 只是公开文本")

			data, err := json.Marshal(f)
			require.NoError(t, err)
			require.NotContains(t, string(data), "10.0.0.1")
			require.NotContains(t, string(data), "token=")

			var back core.FailureArtifact
			require.NoError(t, json.Unmarshal(data, &back))
			require.Equal(t, f, back)
			require.Equal(t, tt.want, classify(back.Err()), "JSON 往返后")

			// 再次由恢复错误构造工件结果不变。
			require.Equal(t, f, core.NewFailureArtifact("b", back.Err(), 2))
		})
	}
}

// TestFailureArtifactRoundTripInvariant 对更多构造只断言不变式：恢复错误与原错误分类一致。
func TestFailureArtifactRoundTripInvariant(t *testing.T) {
	yes, no := true, false
	tests := []struct {
		name string
		err  error
	}{
		{"panic 包装取消", agentErrors.NewPanicError("检查点解码", fmt.Errorf("%s: %w", secret, context.Canceled))},
		{"取消显式声明为故障", &agentErrors.Error{Kind: agentErrors.KindCanceled, Message: "停止", FaultFlag: &yes}},
		{"取消显式声明可重试", &agentErrors.Error{Kind: agentErrors.KindCanceled, Message: "停止", Retry: &yes}},
		{"非故障可重试", &agentErrors.Error{Kind: agentErrors.KindUnavailable, Message: "稍后再试", FaultFlag: &no, Retry: &yes, Err: stderrors.New(secret)}},
		{"空 Message", agentErrors.New(agentErrors.KindNotFound, "")},
		{"Message 与 Kind 同名", agentErrors.New(agentErrors.KindNotFound, "not_found")},
		{"ModelVisible 参数错误", agentErrors.New(agentErrors.KindInvalidInput, "缺少 id").MarkModelArgument()},
		{"fmt 包装上下文含原文", fmt.Errorf("查询 %s: %w", secret, agentErrors.New(agentErrors.KindNotFound, "未找到"))},
		{"typed-nil 与业务错误 Join", stderrors.Join((*agentErrors.Error)(nil), agentErrors.New(agentErrors.KindNotFound, "未找到"))},
		{"Join 两个非故障", stderrors.Join(agentErrors.New(agentErrors.KindRejected, "驳回"), agentErrors.New(agentErrors.KindNotFound, "未找到"))},
		{"Join 取消与可重试 Kind", stderrors.Join(context.Canceled, agentErrors.Wrap(stderrors.New(secret), agentErrors.KindRateLimited, "限流"))},
		{"Join 公开故障与未分类故障", stderrors.Join(stderrors.New(secret), publicFault{})},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := classify(tt.err)
			f := core.NewFailureArtifact("b", tt.err, 1)
			require.Equal(t, want, classify(f.Err()), "Err()")

			data, err := json.Marshal(f)
			require.NoError(t, err)
			require.NotContains(t, string(data), "10.0.0.1")
			var back core.FailureArtifact
			require.NoError(t, json.Unmarshal(data, &back))
			require.Equal(t, want, classify(back.Err()), "JSON 往返后")
			require.Equal(t, f, core.NewFailureArtifact("b", back.Err(), 1))
		})
	}
}

func TestFailureArtifactUntrustedMessage(t *testing.T) {
	tests := []struct {
		name string
		data string
		want classification
	}{
		{"升级前的故障工件不交出原文", `{"branch":"b","code":"unavailable","message":"` + secret + `","attempt":1}`, classification{true, agentErrors.KindUnavailable, false, "internal error"}},
		{"升级前缺少 code 按 internal 恢复", `{"branch":"b","message":"` + secret + `","attempt":1}`, classification{true, agentErrors.KindInternal, false, "internal error"}},
		{"未标记 Public 的非故障同样不信任 Message", `{"branch":"b","code":"not_found","message":"` + secret + `","attempt":1,"expected":true}`, classification{false, agentErrors.KindNotFound, false, "internal error"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var f core.FailureArtifact
			require.NoError(t, json.Unmarshal([]byte(tt.data), &f))
			require.Equal(t, tt.want, classify(f.Err()))
			require.Equal(t, "internal error", f.Message, "解码时即替换不可信原文")
			require.Equal(t, "internal error", f.Err().Error())
		})
	}
}

func TestFailureArtifactOmitsZeroClassification(t *testing.T) {
	data, err := json.Marshal(core.NewFailureArtifact("b", stderrors.New(secret), 1))
	require.NoError(t, err)
	require.JSONEq(t, `{"branch":"b","code":"internal","message":"internal error","attempt":1,"public":true}`, string(data))
}
