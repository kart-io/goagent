package providers

import (
	"testing"

	"github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/stretchr/testify/require"
	"google.golang.org/genai"

	agentErrors "github.com/kart-io/goagent/errors"
)

// 模型按内容策略拒答是业务拒绝：同样的输入重试无益，也不是系统故障；输出不完整或格式缺陷仍属内部错误。
func TestModelRefusalKind(t *testing.T) {
	anthropicStop := func(reason anthropic.StopReason, category anthropic.RefusalStopDetailsCategory) func() error {
		return func() error {
			_, err := anthropicResult(&anthropic.Message{StopReason: reason, StopDetails: anthropic.RefusalStopDetails{Category: category}})
			return err
		}
	}
	geminiFinish := func(reason genai.FinishReason) func() error {
		return func() error {
			_, err := decodeGeminiResponse(&genai.GenerateContentResponse{Candidates: []*genai.Candidate{{FinishReason: reason}}})
			return err
		}
	}
	geminiPromptBlock := func(reason genai.BlockedReason) func() error {
		return func() error {
			_, err := decodeGeminiResponse(&genai.GenerateContentResponse{PromptFeedback: &genai.GenerateContentResponsePromptFeedback{BlockReason: reason}})
			return err
		}
	}
	tests := []struct {
		name    string
		decode  func() error
		kind    agentErrors.Kind
		message string
	}{
		{"anthropic refusal", anthropicStop(anthropic.StopReasonRefusal, "cyber"), agentErrors.KindRejected, `anthropic: request refused (category="cyber")`},
		{"anthropic refusal without category", anthropicStop(anthropic.StopReasonRefusal, ""), agentErrors.KindRejected, `anthropic: request refused (category="")`},
		{"anthropic max tokens", anthropicStop(anthropic.StopReasonMaxTokens, ""), agentErrors.KindInternal, `anthropic: incomplete response (stop_reason="max_tokens")`},
		{"gemini prompt safety", geminiPromptBlock(genai.BlockedReasonSafety), agentErrors.KindRejected, "gemini: prompt blocked (SAFETY)"},
		{"gemini prompt jailbreak", geminiPromptBlock(genai.BlockedReasonJailbreak), agentErrors.KindRejected, "gemini: prompt blocked (JAILBREAK)"},
		{"gemini prompt other", geminiPromptBlock(genai.BlockedReasonOther), agentErrors.KindRejected, "gemini: prompt blocked (OTHER)"},
		{"gemini prompt unspecified", geminiPromptBlock(genai.BlockedReasonUnspecified), agentErrors.KindRejected, "gemini: prompt blocked (BLOCKED_REASON_UNSPECIFIED)"},
		{"gemini finish safety", geminiFinish(genai.FinishReasonSafety), agentErrors.KindRejected, `gemini: response blocked (finish="SAFETY")`},
		{"gemini finish recitation", geminiFinish(genai.FinishReasonRecitation), agentErrors.KindRejected, `gemini: response blocked (finish="RECITATION")`},
		{"gemini finish blocklist", geminiFinish(genai.FinishReasonBlocklist), agentErrors.KindRejected, `gemini: response blocked (finish="BLOCKLIST")`},
		{"gemini finish prohibited", geminiFinish(genai.FinishReasonProhibitedContent), agentErrors.KindRejected, `gemini: response blocked (finish="PROHIBITED_CONTENT")`},
		{"gemini finish spii", geminiFinish(genai.FinishReasonSPII), agentErrors.KindRejected, `gemini: response blocked (finish="SPII")`},
		{"gemini finish image safety", geminiFinish(genai.FinishReasonImageSafety), agentErrors.KindRejected, `gemini: response blocked (finish="IMAGE_SAFETY")`},
		{"gemini finish image prohibited", geminiFinish(genai.FinishReasonImageProhibitedContent), agentErrors.KindRejected, `gemini: response blocked (finish="IMAGE_PROHIBITED_CONTENT")`},
		{"gemini finish image recitation", geminiFinish(genai.FinishReasonImageRecitation), agentErrors.KindRejected, `gemini: response blocked (finish="IMAGE_RECITATION")`},
		{"gemini finish escalation", geminiFinish(genai.FinishReasonEscalation), agentErrors.KindRejected, `gemini: response blocked (finish="ESCALATION")`},
		{"gemini finish model armor", geminiFinish(genai.FinishReasonModelArmor), agentErrors.KindRejected, `gemini: response blocked (finish="MODEL_ARMOR")`},
		{"gemini finish language", geminiFinish(genai.FinishReasonLanguage), agentErrors.KindRejected, `gemini: response blocked (finish="LANGUAGE")`},
		{"gemini finish image other", geminiFinish(genai.FinishReasonImageOther), agentErrors.KindInternal, `gemini: incomplete response (finish="IMAGE_OTHER")`},
		{"gemini finish max tokens", geminiFinish(genai.FinishReasonMaxTokens), agentErrors.KindInternal, `gemini: incomplete response (finish="MAX_TOKENS")`},
		{"gemini finish malformed call", geminiFinish(genai.FinishReasonMalformedFunctionCall), agentErrors.KindInternal, `gemini: incomplete response (finish="MALFORMED_FUNCTION_CALL")`},
		{"gemini finish other", geminiFinish(genai.FinishReasonOther), agentErrors.KindInternal, `gemini: incomplete response (finish="OTHER")`},
		{"gemini finish account limited", geminiFinish(genai.FinishReasonPupLimitedDisabled), agentErrors.KindInternal, `gemini: incomplete response (finish="PUP_LIMITED_DISABLED")`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.decode()
			require.Equal(t, tt.kind, agentErrors.KindOf(err))
			require.False(t, agentErrors.IsRetryable(err))
			require.Equal(t, tt.kind.DefaultFault(), agentErrors.IsFault(err))
			require.EqualError(t, err, tt.message)
			public := tt.message
			if tt.kind.DefaultFault() {
				public = "internal error"
			}
			require.Equal(t, public, agentErrors.PublicMessage(err))
		})
	}
}

// 正常结束与不带拦截原因的 PromptFeedback 不应被误判为拒答。
func TestGeminiNormalFinishIsNotRefusal(t *testing.T) {
	tests := []struct {
		name string
		resp *genai.GenerateContentResponse
	}{
		{"stop", &genai.GenerateContentResponse{Candidates: []*genai.Candidate{{FinishReason: genai.FinishReasonStop}}}},
		{"unfinished frame", &genai.GenerateContentResponse{Candidates: []*genai.Candidate{{Content: &genai.Content{Parts: []*genai.Part{{Text: "部分"}}}}}}},
		{"feedback without block", &genai.GenerateContentResponse{PromptFeedback: &genai.GenerateContentResponsePromptFeedback{}, Candidates: []*genai.Candidate{{FinishReason: genai.FinishReasonStop}}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := decodeGeminiResponse(tt.resp)
			require.NoError(t, err)
		})
	}
}
