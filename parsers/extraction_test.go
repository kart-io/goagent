package parsers

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// 字段名只在行首匹配：`id` 不得命中 `paid:`。
func TestStructuredOutputParser_FieldNameAnchoredAtLineStart(t *testing.T) {
	type order struct {
		ID   string `json:"id"`
		Paid string `json:"paid"`
	}
	p := NewStructuredOutputParser[order](map[string]FieldSchema{
		"id":   {Type: "string", Required: true},
		"paid": {Type: "string"},
	})
	tests := []struct {
		name string
		text string
		want order
	}{
		{"后出现的字段不被前面的子串截走", "paid: yes\nid: 42", order{ID: "42", Paid: "yes"}},
		{"加粗与缩进", "  **paid**: no\n**id**:7", order{ID: "7", Paid: "no"}},
		{"列表与引用前缀", "- paid: yes\n> id: 9", order{ID: "9", Paid: "yes"}},
		{"编号列表与冒号在加粗内", "1. **paid:** no\n2) id: 10", order{ID: "10", Paid: "no"}},
		{"CRLF 换行", "paid: yes\r\nid: 11\r\n", order{ID: "11", Paid: "yes"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := p.Parse(context.Background(), tt.text)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	_, err := p.Parse(context.Background(), "paid: yes")
	assert.ErrorIs(t, err, ErrMissingField, "只有 paid: 时 id 视为缺失")
}

// Action Input 跨多行的 JSON 要整段取出，不能只取第一行后降级成字符串。
func TestReActOutputParser_MultilineActionInput(t *testing.T) {
	p := NewReActOutputParser()
	tests := []struct {
		name string
		text string
		want map[string]any
	}{
		{
			"多行对象",
			"Thought: 查天气\nAction: weather\nAction Input: {\n  \"city\": \"北京\",\n  \"note\": \"含 } 括号\"\n}\nObservation 之后的内容",
			map[string]any{"city": "北京", "note": "含 } 括号"},
		},
		{
			"对象从下一行开始",
			"Action: weather\nAction Input:\n{\"city\": \"上海\"}",
			map[string]any{"city": "上海"},
		},
		{"CRLF 换行", "Action: weather\r\nAction Input: {\r\n  \"city\": \"深圳\"\r\n}\r\n", map[string]any{"city": "深圳"}},
		{"单行对象", "Action: weather\nAction Input: {\"city\": \"广州\"}", map[string]any{"city": "广州"}},
		{"非 JSON 文本仍作为 input", "Action: search\nAction Input: golang generics", map[string]any{"input": "golang generics"}},
		{"花括号开头但不是 JSON 时保留整行", "Action: search\nAction Input: {city} 天气\n下一行", map[string]any{"input": "{city} 天气"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := p.Parse(context.Background(), tt.text)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got.ActionInput)
		})
	}
}

// 前置文本里出现的括号不是 JSON 时，要继续尝试后面的候选位置。
func TestJSONOutputParser_SkipsNonJSONBrackets(t *testing.T) {
	type answer struct {
		Score int `json:"score"`
	}
	tests := []struct {
		name   string
		strict bool
		text   string
		want   answer
	}{
		{"引用标记", false, `见 [1]，结果：{"score": 3}`, answer{Score: 3}},
		{"花括号占位", true, `模板 {name} 已填写：{"score": 5}`, answer{Score: 5}},
		{"未闭合的前置括号", true, `说明 [见附录 结果 {"score": 8}`, answer{Score: 8}},
		{"不合法的外层括号内含 JSON", true, `[见附录 {"score": 4}]`, answer{Score: 4}},
		{"不合法的外层花括号内含 JSON", false, `结果 {note: {"score": 2}}`, answer{Score: 2}},
		{"大量引用标记", true, strings.Repeat("[1] ", 40) + `{"score": 6}`, answer{Score: 6}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := NewJSONOutputParser[answer](tt.strict).Parse(context.Background(), tt.text)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}

	_, err := NewJSONOutputParser[answer](true).Parse(context.Background(), "只有 [1] 和 {x}")
	assert.Error(t, err, "没有合法 JSON 时仍报错")
}

// 括号密集又不配平的文本不得退化成平方复杂度。
func TestJSONOutputParser_BracketHeavyTextStaysLinear(t *testing.T) {
	text := strings.Repeat("[", 200_000) + `{"score": 1}`
	begin := time.Now()
	_, err := NewJSONOutputParser[map[string]any](true).Parse(context.Background(), text)
	require.Error(t, err)
	assert.Less(t, time.Since(begin), 2*time.Second)
}

// 外层对象解码失败时不得退而解码其中的子对象：子对象会解码成零值，把错误吞掉。
func TestJSONOutputParser_DoesNotFallBackToNestedObject(t *testing.T) {
	type result struct {
		Score int `json:"score"`
		Meta  struct {
			X int `json:"x"`
		} `json:"meta"`
	}
	for _, text := range []string{
		`{"meta":{"x":1},"score":"bad"}`,
		`{"a":{},"score":"bad"}`,
		"```json\n{\"meta\":{},\"score\":\"bad\"}\n```",
	} {
		_, err := NewJSONOutputParser[result](false).Parse(context.Background(), text)
		assert.Error(t, err, text)
	}
}
