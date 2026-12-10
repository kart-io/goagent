package tools

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/interfaces"
)

// 枚举比较：数值跨类型按值比较，数组/对象按内容比较且不能 panic。
func TestInputValidator_EnumMatching(t *testing.T) {
	validator := NewInputValidator()
	tool := NewBaseTool(
		"test_tool",
		"Test tool",
		`{
			"type": "object",
			"properties": {
				"level": {"type": "integer", "enum": [1, 2]},
				"ratio": {"type": "number", "enum": [0.1, 2.5]},
				"tags": {"type": "array", "enum": [["a", "b"]]},
				"opt": {"type": "object", "enum": [{"k": "v"}]},
				"mode": {"type": "string", "enum": ["fast"]},
				"big": {"type": "integer", "enum": [9007199254740992]},
				"any": {"enum": [0, "x"]},
				"flag": {"type": "boolean", "enum": [false]},
				"nums": {"type": "array", "enum": [[1, 2]]},
				"opt2": {"enum": [{"n": 1}]}
			}
		}`,
		nil,
	)

	tests := []struct {
		name    string
		args    map[string]interface{}
		wantErr bool
	}{
		{"int 命中 float64 枚举", map[string]interface{}{"level": 1}, false},
		{"int64 命中", map[string]interface{}{"level": int64(2)}, false},
		{"float64 命中", map[string]interface{}{"level": float64(2)}, false},
		{"json.Number 命中", map[string]interface{}{"level": json.Number("2")}, false},
		{"json.Number 小数按原文命中", map[string]interface{}{"ratio": json.Number("0.1")}, false},
		{"float32 命中", map[string]interface{}{"ratio": float32(2.5)}, false},
		{"int 未命中", map[string]interface{}{"level": 3}, true},
		{"json.Number 未命中", map[string]interface{}{"ratio": json.Number("0.10000000000000001")}, true},
		{"数组命中", map[string]interface{}{"tags": []interface{}{"a", "b"}}, false},
		{"数组未命中", map[string]interface{}{"tags": []interface{}{"b", "a"}}, true},
		{"对象命中", map[string]interface{}{"opt": map[string]interface{}{"k": "v"}}, false},
		{"对象未命中", map[string]interface{}{"opt": map[string]interface{}{"k": "w"}}, true},
		{"json.Number NaN 不命中", map[string]interface{}{"ratio": json.Number("NaN")}, true},
		{"json.Number Inf 不命中", map[string]interface{}{"ratio": json.Number("Inf")}, true},
		{"json.Number 超出 float64 精度按原文拒绝", map[string]interface{}{"big": json.Number("9007199254740993")}, true},
		{"json.Number 超出 float64 精度按原文命中", map[string]interface{}{"big": json.Number("9007199254740992")}, false},
		{"bool 不命中数值枚举", map[string]interface{}{"any": true}, true},
		{"数值不命中 bool 枚举", map[string]interface{}{"flag": 1}, true},
		{"bool 命中", map[string]interface{}{"flag": false}, false},
		{"-0 命中 0", map[string]interface{}{"any": math.Copysign(0, -1)}, false},
		{"null 跳过枚举检查", map[string]interface{}{"level": nil}, false},
		{"[]string 按内容命中", map[string]interface{}{"tags": []string{"a", "b"}}, false},
		{"数组内 int 元素命中", map[string]interface{}{"nums": []int{1, 2}}, false},
		{"对象内 int 值命中", map[string]interface{}{"opt2": map[string]int{"n": 1}}, false},
		{"字符串命中", map[string]interface{}{"mode": "fast"}, false},
		{"字符串未命中", map[string]interface{}{"mode": "slow"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var err error
			assert.NotPanics(t, func() {
				err = validator.Validate(context.Background(), tool, &interfaces.ToolInput{Args: tt.args})
			})
			if tt.wantErr {
				assert.Error(t, err)
				return
			}
			assert.NoError(t, err)
		})
	}
}
