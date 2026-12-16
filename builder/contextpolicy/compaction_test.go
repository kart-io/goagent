package contextpolicy

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

// summaryModel 记录收到的摘要请求，按 reply 返回摘要或错误；failures 大于 0 时只有前 failures 次返回 err。
type summaryModel struct {
	reply    string
	err      error
	failures int
	requests []*llm.CompletionRequest
}

func (m *summaryModel) Provider() constants.Provider { return constants.Provider("fake") }
func (m *summaryModel) CompleteStream(_ context.Context, req *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	m.requests = append(m.requests, req)
	if m.err != nil && (m.failures == 0 || len(m.requests) <= m.failures) {
		return nil, m.err
	}
	ch := make(chan *llm.StreamChunk, 2)
	ch <- &llm.StreamChunk{Delta: m.reply, Content: m.reply}
	ch <- &llm.StreamChunk{Done: true, Content: m.reply, FinishReason: "stop"}
	close(ch)
	return ch, nil
}

// 每条消息按内容长度计 token，便于精确控制阈值。
func lengthEstimate(m llm.Message) int { return len([]rune(m.Content)) + len(m.ToolCalls)*10 }

func longConversation() []llm.Message {
	return []llm.Message{
		llm.SystemMessage("系统"),
		llm.UserMessage("任务原文：整理订单"),
		{Role: "assistant", Content: strings.Repeat("甲", 40)},
		toolRound("c1", "lookup"),
		{Role: "tool", ToolCallID: "c1", Content: strings.Repeat("乙", 40)},
		{Role: "assistant", Content: strings.Repeat("丙", 40)},
		llm.UserMessage("最近的追问"),
	}
}

func TestCompactionReduce(t *testing.T) {
	cases := []struct {
		name     string
		model    *summaryModel
		max      int
		annotate func(context.Context, []llm.Message) string
		check    func(t *testing.T, in, out []llm.Message, model *summaryModel)
	}{
		{
			name: "未超过阈值不改写", model: &summaryModel{reply: "摘要"}, max: 1000,
			check: func(t *testing.T, in, out []llm.Message, model *summaryModel) {
				require.Equal(t, in, out)
				require.Empty(t, model.requests)
			},
		},
		{
			name: "超过阈值换成摘要并保留首条用户原话与本步输入", model: &summaryModel{reply: "已查询订单"}, max: 100,
			check: func(t *testing.T, in, out []llm.Message, model *summaryModel) {
				require.Equal(t, "system", out[0].Role)
				require.True(t, IsSummary(out[1]))
				require.Equal(t, "已查询订单", SummaryBody(out[1].Content))
				require.Equal(t, "任务原文：整理订单", out[2].Content)
				require.Equal(t, "最近的追问", out[len(out)-1].Content)
				require.Len(t, model.requests, 1)
				for i, m := range out {
					if m.Role == "tool" {
						require.NotEmpty(t, out[i-1].ToolCalls, "工具结果前必须是它的调用")
					}
				}
			},
		},
		{
			name: "摘要失败退化为省略说明且只写错误类别", model: &summaryModel{err: agentErrors.New(agentErrors.KindInvalidInput, "模型不可用 https://api.example/v1 req-123")}, max: 100,
			check: func(t *testing.T, _, out []llm.Message, model *summaryModel) {
				body := SummaryBody(out[1].Content)
				require.NotContains(t, body, "模型不可用")
				require.NotContains(t, body, "req-123")
				require.Contains(t, body, "摘要生成失败（"+string(agentErrors.KindInvalidInput)+"）")
				require.Contains(t, body, "lookup 1 次")
				require.Contains(t, body, constants.ToolRecallHistory)
				require.Len(t, model.requests, 1, "不可重试的错误不重试")
			},
		},
		{
			name: "可重试错误重试一次后成功", model: &summaryModel{reply: "已查询订单", err: agentErrors.New(agentErrors.KindUnavailable, "限流"), failures: 1}, max: 100,
			check: func(t *testing.T, _, out []llm.Message, model *summaryModel) {
				require.Equal(t, "已查询订单", SummaryBody(out[1].Content))
				require.Len(t, model.requests, 2)
			},
		},
		{
			name: "可重试错误只重试一次", model: &summaryModel{err: agentErrors.New(agentErrors.KindUnavailable, "限流")}, max: 100,
			check: func(t *testing.T, _, out []llm.Message, model *summaryModel) {
				require.Contains(t, SummaryBody(out[1].Content), "摘要生成失败（"+string(agentErrors.KindUnavailable)+"）")
				require.Len(t, model.requests, 2)
			},
		},
		{
			name: "附注附在摘要后且不进入正文", model: &summaryModel{reply: "摘要"}, max: 100,
			annotate: func(ctx context.Context, _ []llm.Message) string {
				return "待办：" + ctx.Value(annotateKey{}).(string)
			},
			check: func(t *testing.T, _, out []llm.Message, _ *summaryModel) {
				require.Contains(t, out[1].Content, "待办：发货", "附注应读到运行的 ctx")
				require.Equal(t, "摘要", SummaryBody(out[1].Content))
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			c, err := NewCompaction(CompactionConfig{MaxTokens: tc.max, KeepTokens: 20, Model: tc.model, Estimate: lengthEstimate, Annotate: tc.annotate})
			require.NoError(t, err)
			in := longConversation()
			out, err := c.Reduce(context.WithValue(context.Background(), annotateKey{}, "发货"), in, 1)
			require.NoError(t, err)
			tc.check(t, in, out, tc.model)
		})
	}
}

// 没有摘要模型时只省略并说明；再次压缩时旧摘要原样交给摘要模型（递归摘要），不被截断。
func TestCompactionWithoutModelAndRecursiveSummary(t *testing.T) {
	plain, err := NewCompaction(CompactionConfig{MaxTokens: 100, KeepTokens: 20, Estimate: lengthEstimate})
	require.NoError(t, err)
	out, err := plain.Reduce(context.Background(), longConversation(), 1)
	require.NoError(t, err)
	require.Contains(t, SummaryBody(out[1].Content), "较早的")

	old := strings.Repeat("旧", 4010)
	model := &summaryModel{reply: "新摘要"}
	c, err := NewCompaction(CompactionConfig{MaxTokens: 100, KeepTokens: 20, Model: model, Estimate: lengthEstimate, MaxRenderedRunes: 4000})
	require.NoError(t, err)
	in := append([]llm.Message{llm.SystemMessage("系统"), llm.UserMessage(SummaryPrefix + old + annotationMark + "过时的待办")}, longConversation()[2:]...)
	out, err = c.Reduce(context.Background(), in, 1)
	require.NoError(t, err)
	require.Equal(t, "新摘要", SummaryBody(out[1].Content))
	transcript := model.requests[0].Messages[1].Content
	require.Contains(t, transcript, old, "旧摘要不能被截断")
	require.NotContains(t, transcript, "过时的待办", "附注不交给摘要模型")
}

// 已超出上下文时只保留最近一次交互；没有可压缩的部分时报告未改变。
func TestCompactionRecover(t *testing.T) {
	c, err := NewCompaction(CompactionConfig{MaxTokens: 1000, KeepTokens: 500, Model: &summaryModel{reply: "摘要"}, Estimate: lengthEstimate})
	require.NoError(t, err)
	out, changed, err := c.Recover(context.Background(), longConversation())
	require.NoError(t, err)
	require.True(t, changed)
	require.Equal(t, "最近的追问", out[len(out)-1].Content)
	require.Less(t, len(out), len(longConversation()))

	_, changed, err = c.Recover(context.Background(), []llm.Message{llm.SystemMessage("系统"), llm.UserMessage("只有一条")})
	require.NoError(t, err)
	require.False(t, changed)
}

// 取消时不退化为省略说明，而是返回错误，避免把取消误当作摘要失败写入历史。
func TestCompactionPropagatesCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c, err := NewCompaction(CompactionConfig{MaxTokens: 100, KeepTokens: 20, Model: &summaryModel{err: context.Canceled}, Estimate: lengthEstimate})
	require.NoError(t, err)
	_, err = c.Reduce(ctx, longConversation(), 1)
	require.ErrorIs(t, err, context.Canceled)
}

func TestNewCompactionValidatesAndIdentifies(t *testing.T) {
	for _, cfg := range []CompactionConfig{{MaxTokens: -1}, {MaxTokens: 100, KeepTokens: 100}, {MaxTokens: 100, KeepTokens: -1}} {
		_, err := NewCompaction(cfg)
		require.Error(t, err)
	}
	a, err := NewCompaction(CompactionConfig{MaxTokens: 100})
	require.NoError(t, err)
	b, err := NewCompaction(CompactionConfig{MaxTokens: 200})
	require.NoError(t, err)
	c, err := NewCompaction(CompactionConfig{MaxTokens: 100, Version: "v2"})
	require.NoError(t, err)
	require.NotEqual(t, a.Identity(), b.Identity())
	require.NotEqual(t, a.Identity(), c.Identity())
}

func TestCompactionZeroLimitsAreUnlimited(t *testing.T) {
	_, err := NewCompaction(CompactionConfig{})
	require.Error(t, err, "不设阈值时必须给 KeepTokens")
	for _, cfg := range []CompactionConfig{{MaxTokens: -1}, {MaxTokens: 100, MaxRenderedRunes: -1}} {
		_, err = NewCompaction(cfg)
		require.Error(t, err)
	}
	c, err := NewCompaction(CompactionConfig{KeepTokens: 20, Estimate: lengthEstimate})
	require.NoError(t, err)
	in := longConversation()
	out, err := c.Reduce(context.Background(), in, 1)
	require.NoError(t, err)
	require.Equal(t, in, out, "MaxTokens 为 0 时不主动压缩")

	long := strings.Repeat("长", 5000)
	model := &summaryModel{reply: "摘要"}
	c, err = NewCompaction(CompactionConfig{MaxTokens: 100, KeepTokens: 20, Model: model, Estimate: lengthEstimate})
	require.NoError(t, err)
	in = append([]llm.Message{llm.SystemMessage("系统"), llm.UserMessage(long)}, longConversation()[2:]...)
	_, err = c.Reduce(context.Background(), in, 1)
	require.NoError(t, err)
	require.Contains(t, model.requests[0].Messages[1].Content, long, "MaxRenderedRunes 为 0 时不截断")
}

func imageConversation() []llm.Message {
	return []llm.Message{
		llm.SystemMessage("系统"),
		{Role: "user", Content: "看图", Images: []llm.ImagePart{{Ref: "image:1"}, {Ref: "image:2"}}},
		{Role: "assistant", Content: "好的"},
		llm.UserMessage("再问"),
	}
}

// triggers 报告在给定配置下 Reduce 是否改写了对话。
func triggers(t *testing.T, cfg CompactionConfig, in []llm.Message) bool {
	t.Helper()
	cfg.Estimate = lengthEstimate
	c, err := NewCompaction(cfg)
	require.NoError(t, err)
	out, err := c.Reduce(context.Background(), in, 1)
	require.NoError(t, err)
	return len(out) != len(in) || out[1].Content != in[1].Content
}

func TestEstimateCountsImages(t *testing.T) {
	in := imageConversation()
	text := 0
	for _, m := range in {
		text += lengthEstimate(m)
	}
	with := text + 2*constants.DefaultImageTokens
	require.False(t, triggers(t, CompactionConfig{MaxTokens: with, KeepTokens: 10}, in), "恰在阈值上不触发")
	require.True(t, triggers(t, CompactionConfig{MaxTokens: with - 1, KeepTokens: 10}, in), "文本加两张图超过阈值")
}

func TestCustomImageTokens(t *testing.T) {
	in := imageConversation()
	text := 0
	for _, m := range in {
		text += lengthEstimate(m)
	}
	require.False(t, triggers(t, CompactionConfig{MaxTokens: text + 20, KeepTokens: 10, ImageTokens: 10}, in))
	require.True(t, triggers(t, CompactionConfig{MaxTokens: text + 19, KeepTokens: 10, ImageTokens: 10}, in))
}

func TestNegativeImageTokensRejected(t *testing.T) {
	_, err := NewCompaction(CompactionConfig{MaxTokens: 100, ImageTokens: -1})
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
}

func TestImageTokensChangeIdentity(t *testing.T) {
	a, _ := NewCompaction(CompactionConfig{MaxTokens: 100})
	b, _ := NewCompaction(CompactionConfig{MaxTokens: 100, ImageTokens: 10})
	require.NotEqual(t, a.Identity(), b.Identity())
}

func TestTranscriptKeepsImagePlaceholder(t *testing.T) {
	model := &summaryModel{reply: "摘要"}
	c, err := NewCompaction(CompactionConfig{MaxTokens: 100, KeepTokens: 10, Model: model, Estimate: lengthEstimate})
	require.NoError(t, err)
	in := imageConversation()
	in[1].Images = append(in[1].Images, llm.ImagePart{})
	_, err = c.Reduce(context.Background(), in, 1)
	require.NoError(t, err)
	require.Len(t, model.requests, 1)
	text := model.requests[0].Messages[1].Content
	require.Contains(t, text, "[图片 image:1]")
	require.Contains(t, text, "[图片 image:2]")
	require.Contains(t, text, "\n[图片]\n")
}

func TestSummaryRequestHasNoImages(t *testing.T) {
	model := &summaryModel{reply: "摘要"}
	c, err := NewCompaction(CompactionConfig{MaxTokens: 100, KeepTokens: 10, Model: model, Estimate: lengthEstimate})
	require.NoError(t, err)
	_, err = c.Reduce(context.Background(), imageConversation(), 1)
	require.NoError(t, err)
	require.NotEmpty(t, model.requests)
	for _, req := range model.requests {
		for _, m := range req.Messages {
			require.Empty(t, m.Images)
		}
	}
}

// 目标锚点不进入压缩区间：即使超出保留预算也原样留在压缩后的对话里，且不交给摘要模型。
func TestCompactionKeepsGoalAnchor(t *testing.T) {
	anchor, err := AnchorMessage(state.GoalAnchor{
		GoalID:          "g1",
		Objective:       strings.Repeat("迁移订单库", 20),
		HardConstraints: []string{"不得停机"},
	})
	require.NoError(t, err)
	require.True(t, IsAnchor(anchor))
	_, err = AnchorMessage(state.GoalAnchor{GoalID: "g1"})
	require.Error(t, err)

	conv := longConversation()
	in := append(append([]llm.Message{}, conv[:2]...), anchor)
	in = append(in, conv[2:]...)
	for _, tc := range []struct {
		name  string
		model *summaryModel
	}{{"摘要模型", &summaryModel{reply: "摘要"}}, {"无模型", nil}} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := CompactionConfig{MaxTokens: 100, KeepTokens: 20, Estimate: lengthEstimate}
			if tc.model != nil {
				cfg.Model = tc.model
			}
			c, err := NewCompaction(cfg)
			require.NoError(t, err)
			out, err := c.Reduce(context.Background(), in, 1)
			require.NoError(t, err)
			require.True(t, IsSummary(out[1]))
			require.Contains(t, out, anchor)
			if tc.model != nil {
				require.NotContains(t, tc.model.requests[0].Messages[1].Content, "迁移订单库")
			}
			out, changed, err := c.Recover(context.Background(), in)
			require.NoError(t, err)
			require.True(t, changed)
			require.Contains(t, out, anchor)
		})
	}
}

// 无摘要模型时，省略说明保留工具错误的错误码、调用参数键与错误信息（路径、行号、数值），相同错误合并计数。
func TestOmittedKeepsErrorSignatures(t *testing.T) {
	call := func(id string) llm.Message {
		m := toolRound(id, "deploy")
		m.ToolCalls[0].Function.Arguments = `{"replicas":3,"path":"/srv/app.yaml"}`
		return m
	}
	bad := `{"error":"invalid_arguments","message":"config.go:42: replicas 3 超过上限 2"}`
	span := []llm.Message{
		llm.UserMessage("部署"),
		call("c1"),
		{Role: "tool", ToolCallID: "c1", Content: bad},
		call("c2"),
		{Role: "tool", ToolCallID: "c2", Content: bad},
		toolRound("c3", "refund"),
		{Role: "tool", ToolCallID: "c3", Content: `{"error":"rejected","message":"金额 900 超过审批额度"}`},
		toolRound("c4", "lookup"),
		{Role: "tool", ToolCallID: "c4", Content: `{"ok":true}`},
	}
	text := omitted(span, nil)
	for _, want := range []string{"deploy", "invalid_arguments", "path、replicas", "config.go:42: replicas 3 超过上限 2", "2 次", "refund", "rejected", "金额 900 超过审批额度"} {
		require.Contains(t, text, want)
	}
	require.Equal(t, 1, strings.Count(text, "config.go:42"), "相同错误只列一次")
	require.Equal(t, text, omitted(span, nil))
}

func TestCompactionCustomPrompts(t *testing.T) {
	defaultCompaction, err := NewCompaction(CompactionConfig{MaxTokens: 100, KeepTokens: 20, Estimate: lengthEstimate})
	require.NoError(t, err)

	model := &summaryModel{reply: "Order checked"}
	custom, err := NewCompaction(CompactionConfig{
		MaxTokens:  100,
		KeepTokens: 20,
		Model:      model,
		Estimate:   lengthEstimate,
		Annotate:   func(context.Context, []llm.Message) string { return "TODO: ship" },
		Prompts: &CompactionPrompts{
			SystemPrompt:    "Summarize conversation.",
			TranscriptOpen:  "<transcript>\n",
			TranscriptClose: "</transcript>\n",
			SummaryPrefix:   "[Summary]\n",
			AnnotationMark:  "\n\n[Notes]\n",
		},
	})
	require.NoError(t, err)
	require.NotEqual(t, defaultCompaction.Identity(), custom.Identity(), "自定义提示词配置应改变指纹")

	out, err := custom.Reduce(context.Background(), longConversation(), 1)
	require.NoError(t, err)
	require.True(t, strings.HasPrefix(out[1].Content, "[Summary]\nOrder checked\n\n[Notes]\nTODO: ship"))
	require.Len(t, model.requests, 1)
	require.Equal(t, "Summarize conversation.", model.requests[0].Messages[0].Content)
	require.Contains(t, model.requests[0].Messages[1].Content, "<transcript>\n")
	require.Contains(t, model.requests[0].Messages[1].Content, "</transcript>\n")
}

type annotateKey struct{}
