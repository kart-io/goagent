package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/llm"
)

func usageLossAgent(t *testing.T, model llm.Client, hook RequestErrorHook, resends int) *ConfigurableAgent {
	t.Helper()
	agent, err := Build(context.Background(), allowBare(Spec{
		Client: model, Identity: IdentityConfig{DurableScope: "用量"},
		Loop:  LoopConfig{Unbounded: true, MaxRequestRecoveries: 1, InterruptedModelResends: resends},
		Hooks: HooksConfig{RequestErrorHooks: []HookRule[RequestErrorHook]{{Spec: testSpec("recover", ""), Hook: hook}}},
	}))
	require.NoError(t, err)
	return agent
}

// builder-r2-06：失败尝试已产生输出时，它的消耗不在累计用量里，usage_complete 不能为 true；持久回放结果一致。
func TestUsageIncompleteAfterFailedAttemptWithOutput(t *testing.T) {
	resend := func(context.Context, *RequestFailure) (RequestErrorDecision, error) {
		return RequestErrorDecision{Action: RequestRetry}, nil
	}
	broken := unavailable(503, 0)
	for _, tc := range []struct {
		name     string
		first    []*llm.StreamChunk
		complete bool
	}{
		{"已流出文本", []*llm.StreamChunk{{Delta: "半句"}, {Error: broken}}, false},
		{"只报告了用量", []*llm.StreamChunk{{Usage: &llm.Usage{TotalTokens: 3}, Error: broken}}, false},
		{"没有任何输出", []*llm.StreamChunk{{Error: broken}}, true},
	} {
		for _, journaled := range []bool{false, true} {
			name := tc.name + "/内存"
			if journaled {
				name = tc.name + "/持久"
			}
			t.Run(name, func(t *testing.T) {
				ctx := context.Background()
				if journaled {
					store, err := durable.NewFileStore(t.TempDir())
					require.NoError(t, err)
					ctx = durable.WithJournal(durable.WithExecutionKey(ctx, "用量节点"), store)
				}
				model := nativeModel(tc.first, answerTurn("完成", 7))
				agent := usageLossAgent(t, model, resend, 0).AsRunnable()
				out, err := agent.Invoke(ctx, "问题")
				require.NoError(t, err)
				require.Equal(t, 1, out.Metadata["usage_reports"])
				require.Equal(t, tc.complete, out.Metadata["usage_complete"])
				if journaled {
					again, err := agent.Invoke(ctx, "问题")
					require.NoError(t, err)
					require.Len(t, model.requests, 2, "回放不再请求模型")
					require.Equal(t, tc.complete, again.Metadata["usage_complete"])
				}
			})
		}
	}
}

// 换客户端或消息后重新组装的请求，同样要算上此前已产生输出的失败尝试。
func TestUsageIncompleteAfterReplan(t *testing.T) {
	backup := nativeModel(answerTurn("完成", 7))
	model := nativeModel([]*llm.StreamChunk{{Delta: "半句"}, {Error: unavailable(503, 0)}})
	out, err := usageLossAgent(t, model, func(context.Context, *RequestFailure) (RequestErrorDecision, error) {
		return RequestErrorDecision{Action: RequestRetry, Client: backup}, nil
	}, 0).AsRunnable().Invoke(context.Background(), "问题")
	require.NoError(t, err)
	require.Equal(t, "完成", out.Result)
	require.Equal(t, false, out.Metadata["usage_complete"])
}

// 中断后重发：前一次请求的用量没有落盘，无从计入。
func TestUsageIncompleteAfterInterruptedResend(t *testing.T) {
	f := newResendFixture(t, 5)
	agent := usageLossAgent(t, nativeModel(answerTurn("丢失", 7), answerTurn("完成", 7)), RetryTransient(1, noWait), 2).AsRunnable()
	*f.crash = true
	_, err := agent.Invoke(f.ctx, "问题")
	require.ErrorContains(t, err, "crash")
	*f.crash = false
	for range 2 {
		out, err := agent.Invoke(f.ctx, "问题")
		require.NoError(t, err)
		require.Equal(t, "完成", out.Result)
		require.Equal(t, false, out.Metadata["usage_complete"])
	}
}

// builder-07：只放行措辞的迁移不能放过“未设置温度”到“显式 0”的变化。
func TestTurnFingerprintSeparatesUnsetAndZeroTemperature(t *testing.T) {
	hash := func(set bool) *turnFingerprint {
		fp, err := computeTurnFingerprint(TurnIntent{Request: &llm.CompletionRequest{Model: "m1", TemperatureSet: set, Messages: []llm.Message{llm.UserMessage("你好")}}}, nil, nil)
		require.NoError(t, err)
		return fp
	}
	unset, zero := hash(false), hash(true)
	require.NotEqual(t, unset.ThresholdHash, zero.ThresholdHash)
	require.Equal(t, unset.CoreHash, zero.CoreHash)
	require.Equal(t, unset.PromptHash, zero.PromptHash)
}
