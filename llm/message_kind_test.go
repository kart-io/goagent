package llm

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

// 守卫 Message.Kind 的 json:"-"：durable intent 哈希经 JSON 编码，Kind 不得进入。
func TestMessageKindIsNotSerialized(t *testing.T) {
	tests := []struct {
		name string
		kind Kind
	}{
		{"锚点", KindAnchor},
		{"摘要", KindSummary},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			build := func(k Kind) []byte {
				m := UserMessage("同一内容")
				m.Kind = k
				b, err := json.Marshal(struct {
					Provider string
					Request  *CompletionRequest
				}{"p", &CompletionRequest{Messages: []Message{m}}})
				require.NoError(t, err)
				return b
			}
			require.Equal(t, build(KindNone), build(tt.kind))
		})
	}
}
