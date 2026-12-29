package session

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/llm"
)

// OpenAI 导出保留用户消息的图片；无法转成地址的图片报错，不静默丢弃。
func TestWriteOpenAIImages(t *testing.T) {
	msg := llm.UserMessage("这张发票是谁开的")
	msg.Images = []llm.ImagePart{{URL: "https://example.com/发票.png"}, {URL: "data:image/png;base64,AA=="}}
	traj := &Trajectory{Messages: []llm.Message{msg, {Role: constants.RoleAssistant, Content: "某某公司"}}}
	var out bytes.Buffer
	require.NoError(t, traj.WriteOpenAI(&out))
	require.JSONEq(t, `{"messages":[
		{"role":"user","content":[
			{"type":"text","text":"这张发票是谁开的"},
			{"type":"image_url","image_url":{"url":"https://example.com/发票.png"}},
			{"type":"image_url","image_url":{"url":"data:image/png;base64,AA=="}}]},
		{"role":"assistant","content":"某某公司"}]}`, out.String())

	msg.Images = []llm.ImagePart{{Ref: "发票原件"}}
	traj.Messages[0] = msg
	out.Reset()
	require.Error(t, traj.WriteOpenAI(&out))
	require.Empty(t, out.String())
}
