package contextpolicy

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

func runeEstimate(m llm.Message) int { return len([]rune(m.Content)) }

// K-16：验证请求级上下文预算的校验、分段上限、总预算优先级裁剪、锚点保留与工具对原子性。
func TestRequestBudgetApplyAndManifest(t *testing.T) {
	t.Run("非法配置被拒绝", func(t *testing.T) {
		_, err := NewRequestBudget(RequestBudgetConfig{MaxTokens: 0})
		require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig))

		_, err = NewRequestBudget(RequestBudgetConfig{MaxTokens: 100, SectionCaps: map[ContextSegment]int{SegmentSystem: 10}})
		require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig))

		_, err = NewRequestBudget(RequestBudgetConfig{MaxTokens: 100, SectionCaps: map[ContextSegment]int{SegmentMemory: -1}})
		require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig))
	})

	t.Run("按优先级裁剪并保留 system、anchor 与最新输入，不拆散工具调用对", func(t *testing.T) {
		b, err := NewRequestBudget(RequestBudgetConfig{
			MaxTokens: 80,
			Estimate:  runeEstimate,
		})
		require.NoError(t, err)

		anchor, err := AnchorMessage(state.GoalAnchor{GoalID: "g1", Objective: "完成任务"})
		require.NoError(t, err)
		sys := llm.SystemMessage("系统提示")
		oldAssistant := llm.Message{
			Role:    constants.RoleAssistant,
			Content: "调用旧工具1234567890",
			ToolCalls: []llm.ToolCall{{
				ID: "tc-old",
				Function: struct {
					Name      string `json:"name"`
					Arguments string `json:"arguments"`
				}{Name: "lookup", Arguments: `{}`},
			}},
		}
		oldTool := llm.Message{Role: constants.RoleTool, ToolCallID: "tc-old", Content: "旧工具结果1234567890"}
		latestUser := llm.UserMessage("最新用户问题")
		mem := llm.UserMessage("长期记忆召回12345678901234567890")
		ret := llm.UserMessage("检索证据123456789012345678901234567890")
		pctx := llm.UserMessage("动态步骤上下文12345678901234567890")

		out := b.Apply(RequestBudgetInput{
			Messages:      []llm.Message{sys, anchor, oldAssistant, oldTool, latestUser},
			Memory:        &mem,
			Retrieval:     []llm.Message{ret},
			PromptContext: &pctx,
		})

		require.LessOrEqual(t, out.Manifest.TotalAfter, 80)
		require.Greater(t, out.Manifest.TotalBefore, 80)
		require.Contains(t, out.Manifest.Trimmed, SegmentPromptContext)
		require.Contains(t, out.Manifest.Trimmed, SegmentRetrieval)
		// system、anchor 与最新输入必须全部保留。
		require.Equal(t, constants.RoleSystem, out.Messages[0].Role)
		require.True(t, IsAnchor(out.Messages[1]))
		var foundLatest bool
		for _, m := range out.Messages {
			if m.Content == latestUser.Content {
				foundLatest = true
			}
			// 工具调用对要么同时在，要么同时被裁掉，不能只剩孤立 tool 消息。
			if m.Role == constants.RoleTool {
				require.Equal(t, "tc-old", m.ToolCallID)
			}
		}
		require.True(t, foundLatest)
	})

	t.Run("分段上限 SectionCaps 独立生效", func(t *testing.T) {
		b, err := NewRequestBudget(RequestBudgetConfig{
			MaxTokens: 1000,
			Estimate:  runeEstimate,
			SectionCaps: map[ContextSegment]int{
				SegmentMemory: 5,
			},
		})
		require.NoError(t, err)
		mem := llm.UserMessage("超过五个字的记忆内容")
		out := b.Apply(RequestBudgetInput{
			Messages: []llm.Message{llm.UserMessage("你好")},
			Memory:   &mem,
		})
		require.Equal(t, -1, out.MemoryIndex)
		require.Empty(t, out.MemoryText)
		require.Equal(t, []ContextSegment{SegmentMemory}, out.Manifest.Trimmed)
	})

	t.Run("裁剪普通多轮历史不会留下孤立 assistant 消息", func(t *testing.T) {
		b, err := NewRequestBudget(RequestBudgetConfig{
			MaxTokens: 35,
			Estimate:  runeEstimate,
		})
		require.NoError(t, err)
		out := b.Apply(RequestBudgetInput{
			Messages: []llm.Message{
				llm.SystemMessage("系统提示"),
				llm.UserMessage("第一轮很长的用户问题1234567890"),
				llm.AssistantMessage("第一轮很长的模型回答1234567890"),
				llm.UserMessage("第二轮用户问题"),
				llm.AssistantMessage("第二轮回答"),
				llm.UserMessage("最新问题"),
			},
		})
		require.Contains(t, out.Manifest.Trimmed, SegmentHistory)
		require.Equal(t, constants.RoleSystem, out.Messages[0].Role)
		require.Equal(t, constants.RoleUser, out.Messages[1].Role, "系统提示后首条消息必须是 user，不能留下孤立 assistant")
		for _, m := range out.Messages {
			require.NotContains(t, m.Content, "第一轮", "第一轮 user 与 assistant 应作为一个原子轮次同时被裁掉")
		}
	})

	t.Run("尾部为工具调用交互时最新轮次保留发起 user 消息", func(t *testing.T) {
		b, err := NewRequestBudget(RequestBudgetConfig{
			MaxTokens: 35,
			Estimate:  runeEstimate,
		})
		require.NoError(t, err)
		out := b.Apply(RequestBudgetInput{
			Messages: []llm.Message{
				llm.SystemMessage("系统"),
				llm.UserMessage("旧轮用户问题12345678901234567890"),
				llm.AssistantMessage("旧轮模型回答12345678901234567890"),
				llm.UserMessage("本轮问题"),
				{
					Role:    constants.RoleAssistant,
					Content: "调用工具",
					ToolCalls: []llm.ToolCall{{
						ID: "tc-1",
						Function: struct {
							Name      string `json:"name"`
							Arguments string `json:"arguments"`
						}{Name: "lookup", Arguments: `{}`},
					}},
				},
				{Role: constants.RoleTool, ToolCallID: "tc-1", Content: "结果"},
			},
		})
		require.Contains(t, out.Manifest.Trimmed, SegmentHistory)
		require.Len(t, out.Messages, 4)
		require.Equal(t, constants.RoleSystem, out.Messages[0].Role)
		require.Equal(t, constants.RoleUser, out.Messages[1].Role)
		require.Equal(t, "本轮问题", out.Messages[1].Content)
		require.Equal(t, constants.RoleAssistant, out.Messages[2].Role)
		require.Equal(t, constants.RoleTool, out.Messages[3].Role)
	})
}

// TurnMessages 只会把保留范围向前扩展，越界时止于 system 之后。
func TestRequestBudgetTurnMessages(t *testing.T) {
	b, err := NewRequestBudget(RequestBudgetConfig{MaxTokens: 1, Estimate: runeEstimate})
	require.NoError(t, err)
	msgs := []llm.Message{
		llm.SystemMessage("系统提示"), llm.UserMessage("上一轮的问题"), llm.AssistantMessage("上一轮的回答"),
		llm.UserMessage("本轮的问题"), llm.AssistantMessage("先看一下"), llm.UserMessage("顺便查运费"),
	}
	for turn, want := range map[int][]llm.Message{
		0:  {msgs[0], msgs[5]},
		-1: {msgs[0], msgs[5]},
		3:  {msgs[0], msgs[3], msgs[4], msgs[5]},
		99: msgs,
	} {
		require.Equal(t, want, b.Apply(RequestBudgetInput{Messages: msgs, TurnMessages: turn}).Messages, "TurnMessages=%d", turn)
	}
}

// 图片占用的 token 远多于文字，预算须计入图片，超限时裁掉较早的带图消息，本轮的图片保留并如实计入清单。
func TestRequestBudgetCountsImages(t *testing.T) {
	b, err := NewRequestBudget(RequestBudgetConfig{MaxTokens: 2 * constants.DefaultImageTokens})
	require.NoError(t, err)
	old := llm.UserMessage("核对这几张发票")
	old.Images = make([]llm.ImagePart, 10)
	now := llm.UserMessage("再看这一张")
	now.Images = make([]llm.ImagePart, 1)
	out := b.Apply(RequestBudgetInput{Messages: []llm.Message{old, llm.AssistantMessage("已核对"), now}})
	require.Equal(t, []llm.Message{now}, out.Messages)
	require.Equal(t, []ContextSegment{SegmentHistory}, out.Manifest.Trimmed)
	require.Equal(t, b.EstimateMessage(now), out.Manifest.TotalAfter)
	require.Equal(t, EstimateTokens(now)+constants.DefaultImageTokens, b.EstimateMessage(now))
}
