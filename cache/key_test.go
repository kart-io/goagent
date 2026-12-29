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

// 默认编码把每个非法字节都替换成 U+FFFD，不同参数会得到同一个键，因此报错；合法的 U+FFFD 照常生成键。
func TestGenerateKeyRejectsInvalidUTF8(t *testing.T) {
	gen := NewCacheKeyGenerator("llm")
	for _, params := range []map[string]interface{}{
		{"问题": "\xff"},
		{"问题": []string{"北京天气", "\xfe"}},
		{"\xfe": "上海"},
	} {
		key, err := gen.GenerateKey("p", params)
		require.Empty(t, key)
		require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), "%q", params)
	}
	a, err := gen.GenerateKey("p", map[string]interface{}{"问题": "\uFFFD"})
	require.NoError(t, err)
	b, err := gen.GenerateKey("p", map[string]interface{}{"问题": `\ufffd`})
	require.NoError(t, err)
	require.NotEqual(t, a, b)
}

// 键进入外部缓存，合法参数的键不能随实现改变。
func TestGenerateKeyIsStable(t *testing.T) {
	key, err := NewCacheKeyGenerator("llm").GenerateKey("北京天气", map[string]interface{}{"温度": 0.7, "模型": "<a&b>", "符号": "\uFFFD"})
	require.NoError(t, err)
	require.Equal(t, "llm:3c225e78c71b29944796b8789f0954ba6234cecffc336b827ff6c55378a85838", key)
}
