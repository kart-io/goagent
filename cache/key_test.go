package cache

import (
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

func TestGenerateKeySimpleSeparatesParts(t *testing.T) {
	gen := NewCacheKeyGenerator("")
	tests := []struct {
		name string
		a, b []string
	}{
		{"分隔符移位", []string{"a|b", "c"}, []string{"a", "b|c"}},
		{"尾部空段", []string{"a"}, []string{"a", ""}},
		{"合并相邻段", []string{"ab"}, []string{"a", "b"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NotEqual(t, gen.GenerateKeySimple(tt.a...), gen.GenerateKeySimple(tt.b...))
		})
	}
}

func TestGenerateKeySeparatesPromptAndParams(t *testing.T) {
	gen := NewCacheKeyGenerator("")
	a, err := gen.GenerateKey("p|{}", nil)
	require.NoError(t, err)
	b, err := gen.GenerateKey("p", map[string]interface{}{})
	require.NoError(t, err)
	require.NotEqual(t, a, b)
}

func TestGenerateKeyReportsUnencodableParams(t *testing.T) {
	gen := NewCacheKeyGenerator("llm")
	key, err := gen.GenerateKey("p", map[string]interface{}{"通道": make(chan int)})
	require.Empty(t, key)
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
}
