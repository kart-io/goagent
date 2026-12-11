package llmtest_test

import (
	"testing"

	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/llmtest"
	"github.com/kart-io/goagent/testing/mocks"
)

func TestScriptedClientSatisfiesToolStreamContract(t *testing.T) {
	llmtest.RunToolStreamClientContract(t, llmtest.ToolStreamFixtures{
		TextClient: func(_ *testing.T) llm.ToolStreamClient {
			return mocks.NewScriptedClient(mocks.TextReply("ok", "hello world"))
		},
		ToolCallClient: func(_ *testing.T) llm.ToolStreamClient {
			return mocks.NewScriptedClient(
				mocks.ToolCallReply("call", mocks.ToolCall("call-1", "lookup", `{"id":"1"}`)),
			)
		},
	})
}
