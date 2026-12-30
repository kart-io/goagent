package providers

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	agentllm "github.com/kart-io/goagent/llm"
)

// Anthropic 拒绝空的或只含空白的 text 块；无输出的工具结果按官方示例省略 content。
// https://platform.claude.com/docs/en/agents-and-tools/tool-use/handle-tool-calls
func TestAnthropicEmptyToolResultOmitsContent(t *testing.T) {
	call := agentllm.ToolCall{ID: "c1", Type: "function"}
	call.Function.Name, call.Function.Arguments = "删除文件", `{}`
	for content, want := range map[string]string{
		"":      `{"type":"tool_result","tool_use_id":"c1","is_error":false}`,
		" \n":   `{"type":"tool_result","tool_use_id":"c1","is_error":false}`,
		"已删除\n": `{"type":"tool_result","tool_use_id":"c1","is_error":false,"content":[{"type":"text","text":"已删除\n"}]}`,
	} {
		msgs, _, err := anthropicMessages([]agentllm.Message{
			agentllm.UserMessage("删除文件"),
			{Role: "assistant", ToolCalls: []agentllm.ToolCall{call}},
			{Role: "tool", ToolCallID: "c1", Content: content},
		}, "")
		require.NoError(t, err)
		got, err := json.Marshal(msgs[len(msgs)-1].OfUser.Content[0])
		require.NoError(t, err)
		require.JSONEq(t, want, string(got))
	}
}
