package tools

import (
	"context"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools/toolargs"
)

// mockValidatableTool 实现 ValidatableTool 接口的 mock 工具
type mockValidatableTool struct {
	*BaseTool
	validateFunc func(ctx context.Context, input *interfaces.ToolInput) error
}

func (m *mockValidatableTool) Validate(ctx context.Context, input *interfaces.ToolInput) error {
	if m.validateFunc != nil {
		return m.validateFunc(ctx, input)
	}
	return nil
}

// TestInputValidator_ValidateRequired 测试必需参数验证
func TestInputValidator_ValidateRequired(t *testing.T) {
	validator := NewInputValidator()

	tool := NewBaseTool(
		"test_tool",
		"Test tool",
		`{
			"type": "object",
			"properties": {
				"name": {"type": "string"},
				"age": {"type": "number"}
			},
			"required": ["name"]
		}`,
		nil,
	)

	tests := []struct {
		name    string
		args    map[string]interface{}
		wantErr bool
		errMsg  string
	}{
		{
			name:    "all required present",
			args:    map[string]interface{}{"name": "John", "age": 30},
			wantErr: false,
		},
		{
			name:    "only required present",
			args:    map[string]interface{}{"name": "John"},
			wantErr: false,
		},
		{
			name:    "required missing",
			args:    map[string]interface{}{"age": 30},
			wantErr: true,
			errMsg:  "required parameter is missing",
		},
		{
			name:    "empty args",
			args:    map[string]interface{}{},
			wantErr: true,
			errMsg:  "required parameter is missing",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := &interfaces.ToolInput{Args: tt.args}
			err := validator.Validate(context.Background(), tool, input)

			if tt.wantErr {
				assert.Error(t, err)
				if tt.errMsg != "" {
					assert.Contains(t, err.Error(), tt.errMsg)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestInputValidator_ValidateTypes 测试类型验证
func TestInputValidator_ValidateTypes(t *testing.T) {
	validator := NewInputValidator()

	tool := NewBaseTool(
		"test_tool",
		"Test tool",
		`{
			"type": "object",
			"properties": {
				"name": {"type": "string"},
				"age": {"type": "integer"},
				"score": {"type": "number"},
				"active": {"type": "boolean"},
				"tags": {"type": "array"},
				"metadata": {"type": "object"}
			}
		}`,
		nil,
	)

	tests := []struct {
		name    string
		args    map[string]interface{}
		wantErr bool
		errMsg  string
	}{
		{
			name: "all types correct",
			args: map[string]interface{}{
				"name":     "John",
				"age":      30,
				"score":    95.5,
				"active":   true,
				"tags":     []string{"tag1", "tag2"},
				"metadata": map[string]interface{}{"key": "value"},
			},
			wantErr: false,
		},
		{
			name:    "string type error",
			args:    map[string]interface{}{"name": 123},
			wantErr: true,
			errMsg:  "must be string",
		},
		{
			name:    "integer type error",
			args:    map[string]interface{}{"age": "30"},
			wantErr: true,
			errMsg:  "must be number",
		},
		{
			name:    "boolean type error",
			args:    map[string]interface{}{"active": "true"},
			wantErr: true,
			errMsg:  "must be boolean",
		},
		{
			name:    "array type error",
			args:    map[string]interface{}{"tags": "tag1,tag2"},
			wantErr: true,
			errMsg:  "must be array",
		},
		{
			name:    "object type error",
			args:    map[string]interface{}{"metadata": "data"},
			wantErr: true,
			errMsg:  "must be object",
		},
		{
			name:    "float as integer error",
			args:    map[string]interface{}{"age": 30.5},
			wantErr: true,
			errMsg:  "must be integer",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := &interfaces.ToolInput{Args: tt.args}
			err := validator.Validate(context.Background(), tool, input)

			if tt.wantErr {
				assert.Error(t, err)
				if tt.errMsg != "" {
					assert.Contains(t, err.Error(), tt.errMsg)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestInputValidator_StrictMode 测试严格模式
func TestInputValidator_StrictMode(t *testing.T) {
	tool := NewBaseTool(
		"test_tool",
		"Test tool",
		`{
			"type": "object",
			"properties": {
				"name": {"type": "string"}
			}
		}`,
		nil,
	)

	tests := []struct {
		name       string
		strictMode bool
		args       map[string]interface{}
		wantErr    bool
		errMsg     string
	}{
		{
			name:       "non-strict allows extra args",
			strictMode: false,
			args:       map[string]interface{}{"name": "John", "extra": "data"},
			wantErr:    false,
		},
		{
			name:       "strict rejects extra args",
			strictMode: true,
			args:       map[string]interface{}{"name": "John", "extra": "data"},
			wantErr:    true,
			errMsg:     "unexpected parameter not defined in schema",
		},
		{
			name:       "strict allows defined args",
			strictMode: true,
			args:       map[string]interface{}{"name": "John"},
			wantErr:    false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			validator := &InputValidator{
				StrictMode:       tt.strictMode,
				ValidateTypes:    true,
				ValidateRequired: true,
			}

			input := &interfaces.ToolInput{Args: tt.args}
			err := validator.Validate(context.Background(), tool, input)

			if tt.wantErr {
				assert.Error(t, err)
				if tt.errMsg != "" {
					assert.Contains(t, err.Error(), tt.errMsg)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestInputValidator_CustomValidation 测试自定义验证
func TestInputValidator_CustomValidation(t *testing.T) {
	validator := NewInputValidator()

	baseTool := NewBaseTool(
		"test_tool",
		"Test tool",
		`{"type": "object", "properties": {"amount": {"type": "number"}}}`,
		nil,
	)

	tests := []struct {
		name         string
		validateFunc func(ctx context.Context, input *interfaces.ToolInput) error
		args         map[string]interface{}
		wantErr      bool
		errMsg       string
	}{
		{
			name: "custom validation passes",
			validateFunc: func(ctx context.Context, input *interfaces.ToolInput) error {
				if amount, ok := input.Args["amount"].(float64); ok && amount < 0 {
					return fmt.Errorf("amount must be non-negative")
				}
				return nil
			},
			args:    map[string]interface{}{"amount": 100.0},
			wantErr: false,
		},
		{
			name: "custom validation fails",
			validateFunc: func(ctx context.Context, input *interfaces.ToolInput) error {
				if amount, ok := input.Args["amount"].(float64); ok && amount < 0 {
					return fmt.Errorf("amount must be non-negative")
				}
				return nil
			},
			args:    map[string]interface{}{"amount": -50.0},
			wantErr: true,
			errMsg:  "tool custom validation failed: 校验未通过",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := &mockValidatableTool{
				BaseTool:     baseTool,
				validateFunc: tt.validateFunc,
			}

			input := &interfaces.ToolInput{Args: tt.args}
			err := validator.Validate(context.Background(), tool, input)

			if tt.wantErr {
				assert.Error(t, err)
				if tt.errMsg != "" {
					assert.Contains(t, err.Error(), tt.errMsg)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestInputValidator_NumericConstraints 测试数值约束
func TestInputValidator_NumericConstraints(t *testing.T) {
	validator := NewInputValidator()

	tool := NewBaseTool(
		"test_tool",
		"Test tool",
		`{
			"type": "object",
			"properties": {
				"age": {
					"type": "integer",
					"minimum": 0,
					"maximum": 150
				},
				"score": {
					"type": "number",
					"minimum": 0.0,
					"maximum": 100.0
				}
			}
		}`,
		nil,
	)

	tests := []struct {
		name    string
		args    map[string]interface{}
		wantErr bool
		errMsg  string
	}{
		{
			name:    "values within range",
			args:    map[string]interface{}{"age": 30, "score": 95.5},
			wantErr: false,
		},
		{
			name:    "age below minimum",
			args:    map[string]interface{}{"age": -1},
			wantErr: true,
			errMsg:  "must be >= minimum",
		},
		{
			name:    "age above maximum",
			args:    map[string]interface{}{"age": 200},
			wantErr: true,
			errMsg:  "must be <= maximum",
		},
		{
			name:    "score below minimum",
			args:    map[string]interface{}{"score": -0.1},
			wantErr: true,
			errMsg:  "must be >= minimum",
		},
		{
			name:    "score above maximum",
			args:    map[string]interface{}{"score": 100.1},
			wantErr: true,
			errMsg:  "must be <= maximum",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := &interfaces.ToolInput{Args: tt.args}
			err := validator.Validate(context.Background(), tool, input)

			if tt.wantErr {
				assert.Error(t, err)
				if tt.errMsg != "" {
					assert.Contains(t, err.Error(), tt.errMsg)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestInputValidator_StringConstraints 测试字符串约束
func TestInputValidator_StringConstraints(t *testing.T) {
	validator := NewInputValidator()

	tool := NewBaseTool(
		"test_tool",
		"Test tool",
		`{
			"type": "object",
			"properties": {
				"username": {
					"type": "string",
					"minLength": 3,
					"maxLength": 20
				}
			}
		}`,
		nil,
	)

	tests := []struct {
		name    string
		args    map[string]interface{}
		wantErr bool
		errMsg  string
	}{
		{
			name:    "valid length",
			args:    map[string]interface{}{"username": "john_doe"},
			wantErr: false,
		},
		{
			name:    "too short",
			args:    map[string]interface{}{"username": "jo"},
			wantErr: true,
			errMsg:  "length must be at least minimum",
		},
		{
			name:    "too long",
			args:    map[string]interface{}{"username": "this_username_is_way_too_long"},
			wantErr: true,
			errMsg:  "length must be at most maximum",
		},
		{
			name:    "长度按字符计：20 个汉字不超上限",
			args:    map[string]interface{}{"username": strings.Repeat("名", 20)},
			wantErr: false,
		},
		{
			name:    "长度按字符计：21 个汉字超上限",
			args:    map[string]interface{}{"username": strings.Repeat("名", 21)},
			wantErr: true,
			errMsg:  "length must be at most maximum",
		},
		{
			name:    "长度按字符计：2 个汉字不足下限",
			args:    map[string]interface{}{"username": "名字"},
			wantErr: true,
			errMsg:  "length must be at least minimum",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := &interfaces.ToolInput{Args: tt.args}
			err := validator.Validate(context.Background(), tool, input)

			if tt.wantErr {
				assert.Error(t, err)
				if tt.errMsg != "" {
					assert.Contains(t, err.Error(), tt.errMsg)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestInputValidator_NilInputs 测试空输入处理
func TestInputValidator_NilInputs(t *testing.T) {
	validator := NewInputValidator()

	tool := NewBaseTool("test_tool", "Test tool", `{}`, nil)

	t.Run("nil tool", func(t *testing.T) {
		input := &interfaces.ToolInput{Args: map[string]interface{}{}}
		err := validator.Validate(context.Background(), nil, input)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "tool cannot be nil")
	})

	t.Run("nil input", func(t *testing.T) {
		err := validator.Validate(context.Background(), tool, nil)
		assert.Error(t, err)
		assert.Contains(t, err.Error(), "input cannot be nil")
	})

	t.Run("nil args map", func(t *testing.T) {
		input := &interfaces.ToolInput{Args: nil}
		err := validator.Validate(context.Background(), tool, input)
		// nil args map 应该被接受（相当于空 map）
		assert.NoError(t, err)
	})
}

// TestInputValidator_EmptySchema 测试空 schema
func TestInputValidator_EmptySchema(t *testing.T) {
	validator := NewInputValidator()

	tool := NewBaseTool("test_tool", "Test tool", "", nil)

	input := &interfaces.ToolInput{Args: map[string]interface{}{"any": "value"}}
	err := validator.Validate(context.Background(), tool, input)

	// 空 schema 应该接受任何输入
	assert.NoError(t, err)
}

// TestValidateAndInvoke 测试便捷方法
func TestValidateAndInvoke(t *testing.T) {
	invoked := false
	runFunc := func(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		invoked = true
		return &interfaces.ToolOutput{
			Result:  "success",
			Success: true,
		}, nil
	}

	tool := NewBaseTool(
		"test_tool",
		"Test tool",
		`{
			"type": "object",
			"properties": {"name": {"type": "string"}},
			"required": ["name"]
		}`,
		runFunc,
	)

	t.Run("valid input invokes tool", func(t *testing.T) {
		invoked = false
		input := &interfaces.ToolInput{Args: map[string]interface{}{"name": "test"}}
		output, err := ValidateAndInvoke(context.Background(), tool, input)

		assert.NoError(t, err)
		assert.True(t, output.Success)
		assert.True(t, invoked)
	})

	t.Run("invalid input does not invoke tool", func(t *testing.T) {
		invoked = false
		input := &interfaces.ToolInput{Args: map[string]interface{}{}} // missing required 'name'
		output, err := ValidateAndInvoke(context.Background(), tool, input)

		assert.Error(t, err)
		assert.False(t, output.Success)
		assert.False(t, invoked)
	})
}

// ===== P1-1 补充测试用例 =====

// TestInputValidator_NestedObjectValidation 测试深层嵌套对象验证
// 注意：当前验证器只验证顶层 required 字段，嵌套 required 不被验证
func TestInputValidator_NestedObjectValidation(t *testing.T) {
	validator := NewInputValidator()

	// 3 层嵌套对象的 JSON Schema
	schema := `{
		"type": "object",
		"properties": {
			"user": {
				"type": "object",
				"properties": {
					"profile": {
						"type": "object",
						"properties": {
							"name": {"type": "string"},
							"age": {"type": "integer"}
						},
						"required": ["name"]
					}
				},
				"required": ["profile"]
			}
		},
		"required": ["user"]
	}`

	tool := NewBaseTool("test", "Test nested validation", schema, nil)

	tests := []struct {
		name    string
		args    map[string]interface{}
		wantErr bool
	}{
		{
			name: "valid nested structure",
			args: map[string]interface{}{
				"user": map[string]interface{}{
					"profile": map[string]interface{}{
						"name": "John",
						"age":  30,
					},
				},
			},
			wantErr: false,
		},
		{
			name: "nested object with correct types",
			args: map[string]interface{}{
				"user": map[string]interface{}{
					"profile": map[string]interface{}{
						"age": 30,
					},
				},
			},
			// 注意：当前验证器不递归验证嵌套 required，只验证顶层
			wantErr: false,
		},
		{
			name: "nested object empty middle level",
			args: map[string]interface{}{
				"user": map[string]interface{}{},
			},
			// 注意：当前验证器不递归验证嵌套 required
			wantErr: false,
		},
		{
			name:    "missing top level required",
			args:    map[string]interface{}{},
			wantErr: true, // user is required - 顶层验证生效
		},
		{
			name: "wrong type for nested object",
			args: map[string]interface{}{
				"user": "not an object",
			},
			wantErr: true, // 类型验证生效
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := &interfaces.ToolInput{Args: tt.args}
			err := validator.Validate(context.Background(), tool, input)

			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestInputValidator_LargeArrayPerformance 测试大型数组验证性能
func TestInputValidator_LargeArrayPerformance(t *testing.T) {
	validator := NewInputValidator()

	schema := `{
		"type": "object",
		"properties": {
			"items": {
				"type": "array",
				"items": {"type": "string"}
			}
		},
		"required": ["items"]
	}`

	tool := NewBaseTool("test", "Test array performance", schema, nil)

	// 生成 10,000 元素的数组
	largeArray := make([]interface{}, 10000)
	for i := 0; i < 10000; i++ {
		largeArray[i] = fmt.Sprintf("item_%d", i)
	}

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{
			"items": largeArray,
		},
	}

	start := time.Now()
	err := validator.Validate(context.Background(), tool, input)
	duration := time.Since(start)

	assert.NoError(t, err)
	// 验证性能不差于 100ms
	assert.Less(t, duration, 100*time.Millisecond,
		"large array validation should complete within 100ms, took: %v", duration)

	t.Logf("Large array validation (10,000 items) took: %v", duration)
}

// TestInputValidator_Concurrent 测试并发验证的线程安全性
func TestInputValidator_Concurrent(t *testing.T) {
	validator := NewInputValidator()

	schema := `{
		"type": "object",
		"properties": {
			"value": {"type": "string"}
		},
		"required": ["value"]
	}`

	tool := NewBaseTool("test", "Test concurrent validation", schema, nil)

	numGoroutines := 100
	var wg sync.WaitGroup
	errors := make([]error, numGoroutines)

	for i := 0; i < numGoroutines; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()

			input := &interfaces.ToolInput{
				Args: map[string]interface{}{
					"value": fmt.Sprintf("value_%d", idx),
				},
			}

			errors[idx] = validator.Validate(context.Background(), tool, input)
		}(i)
	}

	wg.Wait()

	// 所有验证应该成功
	for i, err := range errors {
		assert.NoError(t, err, "validation failed for goroutine %d", i)
	}
}

// TestInputValidator_ErrorRecovery 测试验证器错误恢复能力
func TestInputValidator_ErrorRecovery(t *testing.T) {
	validator := NewInputValidator()

	schema := `{
		"type": "object",
		"properties": {
			"value": {"type": "integer"}
		}
	}`

	tool := NewBaseTool("test", "Test error recovery", schema, nil)

	tests := []struct {
		name    string
		args    map[string]interface{}
		wantErr bool
	}{
		{
			name:    "first validation succeeds",
			args:    map[string]interface{}{"value": 10},
			wantErr: false,
		},
		{
			name:    "second validation fails",
			args:    map[string]interface{}{"value": "invalid"},
			wantErr: true,
		},
		{
			name:    "third validation succeeds after failure",
			args:    map[string]interface{}{"value": 20},
			wantErr: false,
		},
		{
			name:    "fourth validation fails again",
			args:    map[string]interface{}{"value": 3.14},
			wantErr: true, // float is not integer
		},
		{
			name:    "fifth validation succeeds",
			args:    map[string]interface{}{"value": 100},
			wantErr: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := &interfaces.ToolInput{Args: tt.args}
			err := validator.Validate(context.Background(), tool, input)

			if tt.wantErr {
				assert.Error(t, err)
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// ===== Schema 结构验证测试 =====

// TestInputValidator_ParseSchemaValidation 测试 parseSchema 中的 schema 结构验证
func TestInputValidator_ParseSchemaValidation(t *testing.T) {
	validator := NewInputValidator()

	tests := []struct {
		name    string
		schema  string
		args    map[string]interface{} // 提供足够的参数避免 required 验证失败
		wantErr bool
		errMsg  string
	}{
		{
			name: "valid schema with object type",
			schema: `{
				"type": "object",
				"properties": {
					"name": {"type": "string"},
					"age": {"type": "integer"}
				},
				"required": ["name"]
			}`,
			args:    map[string]interface{}{"name": "test"},
			wantErr: false,
		},
		{
			name: "valid schema with empty type",
			schema: `{
				"properties": {
					"name": {"type": "string"}
				}
			}`,
			args:    map[string]interface{}{},
			wantErr: false,
		},
		{
			name: "valid schema with all supported types",
			schema: `{
				"type": "object",
				"properties": {
					"str": {"type": "string"},
					"num": {"type": "number"},
					"int": {"type": "integer"},
					"bool": {"type": "boolean"},
					"obj": {"type": "object"},
					"arr": {"type": "array"},
					"optional": {"type": ""}
				}
			}`,
			args:    map[string]interface{}{},
			wantErr: false,
		},
		{
			name: "invalid schema type",
			schema: `{
				"type": "string",
				"properties": {}
			}`,
			args:    map[string]interface{}{},
			wantErr: true,
			errMsg:  "tool schema type must be 'object'",
		},
		{
			name: "invalid property type",
			schema: `{
				"type": "object",
				"properties": {
					"field": {"type": "invalid_type"}
				}
			}`,
			args:    map[string]interface{}{},
			wantErr: true,
			errMsg:  "invalid property type",
		},
		{
			name: "required field not in properties",
			schema: `{
				"type": "object",
				"properties": {
					"name": {"type": "string"}
				},
				"required": ["name", "age"]
			}`,
			args:    map[string]interface{}{"name": "王芳"},
			wantErr: true,
			errMsg:  "required parameter is missing: age",
		},
		{
			name: "multiple invalid property types",
			schema: `{
				"properties": {
					"field1": {"type": "invalid1"},
					"field2": {"type": "string"}
				}
			}`,
			args:    map[string]interface{}{},
			wantErr: true,
			errMsg:  "invalid property type",
		},
		{
			name: "empty properties with non-empty required",
			schema: `{
				"type": "object",
				"properties": {},
				"required": ["missing_field"]
			}`,
			args:    map[string]interface{}{},
			wantErr: true,
			errMsg:  "required parameter is missing: missing_field",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := NewBaseTool("test_tool", "Test schema validation", tt.schema, nil)
			input := &interfaces.ToolInput{Args: tt.args}

			err := validator.Validate(context.Background(), tool, input)

			if tt.wantErr {
				assert.Error(t, err)
				if tt.errMsg != "" {
					assert.Contains(t, err.Error(), tt.errMsg)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestInputValidator_SchemaValidationEdgeCases 测试 schema 验证的边界情况
func TestInputValidator_SchemaValidationEdgeCases(t *testing.T) {
	validator := NewInputValidator()

	tests := []struct {
		name    string
		schema  string
		args    map[string]interface{}
		wantErr bool
		errMsg  string
	}{
		{
			name:    "empty schema",
			schema:  "",
			args:    map[string]interface{}{},
			wantErr: false,
		},
		{
			name:    "schema with only type",
			schema:  `{"type": "object"}`,
			args:    map[string]interface{}{},
			wantErr: false,
		},
		{
			name: "schema with empty required array",
			schema: `{
				"type": "object",
				"properties": {"name": {"type": "string"}},
				"required": []
			}`,
			args:    map[string]interface{}{},
			wantErr: false,
		},
		{
			name: "schema with duplicate required fields",
			schema: `{
				"properties": {"name": {"type": "string"}},
				"required": ["name", "name"]
			}`,
			args:    map[string]interface{}{"name": "test"},
			wantErr: false, // 重复的 required 字段不是错误，只是冗余
		},
		{
			name: "schema with numeric type name (edge case)",
			schema: `{
				"properties": {
					"field": {"type": "int"}
				}
			}`,
			args:    map[string]interface{}{},
			wantErr: true,
			errMsg:  "invalid property type",
		},
		{
			name: "schema with case-sensitive type mismatch",
			schema: `{
				"properties": {
					"field": {"type": "String"}
				}
			}`,
			args:    map[string]interface{}{},
			wantErr: true,
			errMsg:  "invalid property type",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := NewBaseTool("test_tool", "Test edge cases", tt.schema, nil)
			input := &interfaces.ToolInput{Args: tt.args}

			err := validator.Validate(context.Background(), tool, input)

			if tt.wantErr {
				assert.Error(t, err)
				if tt.errMsg != "" {
					assert.Contains(t, err.Error(), tt.errMsg)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// TestValidateFormat_Email 测试 email 格式验证
func TestValidateFormat_Email(t *testing.T) {
	validator := NewInputValidator()

	// 构造 schema 使用 format: "email"
	schema := `{
		"type": "object",
		"properties": {
			"email": {
				"type": "string",
				"format": "email"
			}
		},
		"required": ["email"]
	}`

	tool := NewBaseTool("test_email", "Test email validation", schema, nil)

	tests := []struct {
		name    string
		email   string
		wantErr bool
		errMsg  string
	}{
		// 有效 email 格式
		{
			name:    "standard email",
			email:   "user@example.com",
			wantErr: false,
		},
		{
			name:    "email with subdomain",
			email:   "user@mail.example.com",
			wantErr: false,
		},
		{
			name:    "email with display name",
			email:   "John Doe <john@example.com>",
			wantErr: false,
		},
		{
			name:    "email with plus sign",
			email:   "user+tag@example.com",
			wantErr: false,
		},
		{
			name:    "email with dots",
			email:   "first.last@example.org",
			wantErr: false,
		},
		{
			name:    "email with hyphen",
			email:   "user-name@example-domain.com",
			wantErr: false,
		},

		// 无效 email 格式
		{
			name:    "missing @",
			email:   "invalid",
			wantErr: true,
			errMsg:  "invalid email format",
		},
		{
			name:    "missing local part",
			email:   "@example.com",
			wantErr: true,
			errMsg:  "invalid email format",
		},
		{
			name:    "missing domain",
			email:   "user@",
			wantErr: true,
			errMsg:  "invalid email format",
		},
		{
			name:    "empty string",
			email:   "",
			wantErr: true,
			errMsg:  "invalid email format",
		},
		{
			name:    "only @",
			email:   "@",
			wantErr: true,
			errMsg:  "invalid email format",
		},
		{
			name:    "multiple @ symbols",
			email:   "user@@example.com",
			wantErr: true,
			errMsg:  "invalid email format",
		},
		{
			name:    "spaces in email",
			email:   "user @example.com",
			wantErr: true,
			errMsg:  "invalid email format",
		},
		{
			name:    "incomplete domain",
			email:   "user@domain",
			wantErr: false, // net/mail 允许这种格式（本地邮箱）
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			input := &interfaces.ToolInput{
				Args: map[string]interface{}{
					"email": tt.email,
				},
			}

			err := validator.Validate(context.Background(), tool, input)

			if tt.wantErr {
				assert.Error(t, err)
				if tt.errMsg != "" {
					assert.Contains(t, err.Error(), tt.errMsg)
				}
			} else {
				assert.NoError(t, err)
			}
		})
	}
}

// Error() 会交还模型：应带校验原因与参数名，不带参数值。
func TestInputValidator_ErrorHasReasonWithoutValue(t *testing.T) {
	validator := NewInputValidator()
	tool := NewBaseTool(
		"test_tool",
		"Test tool",
		`{
			"type": "object",
			"properties": {
				"mode": {"type": "string", "enum": ["fast", "slow"]},
				"email": {"type": "string", "format": "email"},
				"query": {"type": "string"}
			},
			"required": ["query"]
		}`,
		nil,
	)

	tests := []struct {
		name string
		args map[string]interface{}
		want string
	}{
		{"缺少必填参数", map[string]interface{}{}, "required parameter validation failed: required parameter is missing: query"},
		{"枚举不匹配", map[string]interface{}{"query": "q", "mode": "secret-mode-value"}, "parameter type validation failed: parameter must be one of enum values: mode"},
		{"格式不合法", map[string]interface{}{"query": "q", "email": "secret-email-value"}, "parameter type validation failed: invalid email format: email"},
		{"类型不符", map[string]interface{}{"query": 42}, "parameter type validation failed: parameter must be string: query"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validator.Validate(context.Background(), tool, &interfaces.ToolInput{Args: tt.args})
			assert.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.NotContains(t, err.Error(), "secret-")
		})
	}
}

// 自定义校验的非 *errors.Error 原文可能含参数值，Error() 只给固定文本，原文留在 Context。
func TestInputValidator_CustomValidationErrorHidesValue(t *testing.T) {
	validator := NewInputValidator()
	baseTool := NewBaseTool("test_tool", "Test tool", `{"type": "object", "properties": {"password": {"type": "string"}}}`, nil)

	tests := []struct {
		name    string
		err     error
		want    string
		wantCtx string
	}{
		{"普通错误", fmt.Errorf("invalid password hunter2"), "tool custom validation failed: 校验未通过", "invalid password hunter2"},
		{
			"*errors.Error 取 Message 与参数名",
			&agentErrors.Error{Kind: agentErrors.KindInvalidInput, Message: "password too weak", Attrs: []slog.Attr{slog.String("parameter", "password")}},
			"tool custom validation failed: password too weak: password",
			"",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			tool := &mockValidatableTool{
				BaseTool: baseTool,
				validateFunc: func(ctx context.Context, input *interfaces.ToolInput) error {
					return tt.err
				},
			}
			err := validator.Validate(context.Background(), tool, &interfaces.ToolInput{Args: map[string]interface{}{"password": "hunter2"}})
			assert.Error(t, err)
			assert.Contains(t, err.Error(), tt.want)
			assert.NotContains(t, err.Error(), "hunter2")
			_ = tt.wantCtx
		})
	}
}

// json.Number 按原文校验类型与界限，舍入后才满足约束的值须被拒绝。
func TestInputValidator_JSONNumberUsesExactValue(t *testing.T) {
	tool := NewBaseTool("test_tool", "Test tool", `{"type":"object","properties":{"id":{"type":"integer"},"v":{"type":"number","maximum":1}}}`, nil)
	for raw, wantErr := range map[string]bool{
		`{"id":9007199254740993}`:   false,
		`{"id":1.0000000000000001}`: true,
		`{"v":1}`:                   false,
		`{"v":1.0000000000000001}`:  true,
	} {
		args, ok := toolargs.Parse(raw)
		require.True(t, ok)
		err := NewInputValidator().Validate(context.Background(), tool, &interfaces.ToolInput{Args: args})
		if wantErr {
			require.Error(t, err, raw)
		} else {
			require.NoError(t, err, raw)
		}
	}
}

// InputValidator 与 Dispatcher 使用的 JSON Schema 校验一致：合法的 Schema 写法与取值不得误拒。
func TestInputValidatorAcceptsWhatSchemaAllows(t *testing.T) {
	property := func(s string) string { return `{"type":"object","properties":{"x":` + s + `}}` }
	for _, tt := range []struct {
		name, schema string
		value        any
		wantErr      string
	}{
		{"联合类型", property(`{"type":["string","null"]}`), "上海", ""},
		{"联合类型的空值", property(`{"type":["string","null"]}`), nil, ""},
		{"联合类型之一", property(`{"type":["string","integer"]}`), 3, ""},
		{"不在联合类型内", property(`{"type":["string","integer"]}`), true, "none of its declared types"},
		{"可空类型仍查长度", property(`{"type":["string","null"],"minLength":3}`), "上海", "at least minimum"},
		{"联合类型含未知类型", property(`{"type":["string","文本"]}`), "上海", "invalid property type"},
		{"只允许空值", property(`{"type":"null"}`), "上海", "must be null"},
		{"必填参数未声明属性", `{"type":"object","properties":{},"required":["x"]}`, "上海", ""},
		{"大写 UUID", property(`{"type":"string","format":"uuid"}`), "550E8400-E29B-41D4-A716-446655440000", ""},
		{"非 HTTP 的 URI", property(`{"type":"string","format":"uri"}`), "ftp://files.example.cn/合同.docx", ""},
		{"缺少协议的 URI", property(`{"type":"string","format":"uri"}`), "files.example.cn/a", "invalid URL"},
		{"超出 int64 的整数", property(`{"type":"integer"}`), 1e20, ""},
		{"无穷大不是整数", property(`{"type":"integer"}`), math.Inf(1), "must be integer"},
		{"小数不是整数", property(`{"type":"integer"}`), 1.5, "must be integer"},
		{"无符号整数", property(`{"type":"integer","maximum":5,"enum":[3]}`), uint(3), ""},
		{"无符号整数超上限", property(`{"type":"integer","maximum":5}`), uint8(6), "<= maximum"},
		{"对象数组", property(`{"type":"array"}`), []map[string]any{{"城市": "上海"}}, ""},
		{"字符串不是数组", property(`{"type":"array"}`), "上海", "must be array"},
		{"字符串映射", property(`{"type":"object"}`), map[string]string{"城市": "上海"}, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, v := range []*InputValidator{NewInputValidator(), NewStrictInputValidator()} {
				err := v.Validate(context.Background(), NewBaseTool("查询", "查询", tt.schema, nil), &interfaces.ToolInput{Args: map[string]any{"x": tt.value}})
				if tt.wantErr == "" {
					require.NoError(t, err)
				} else {
					require.ErrorContains(t, err, tt.wantErr)
				}
			}
		})
	}
}
