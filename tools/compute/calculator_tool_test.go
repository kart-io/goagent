package compute

import (
	"context"
	"math"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools/toolargs"
)

// TestNewCalculatorTool tests calculator tool creation
func TestNewCalculatorTool(t *testing.T) {
	calc := NewCalculatorTool()

	assert.NotNil(t, calc)
	assert.NotNil(t, calc.BaseTool)
	assert.Equal(t, "calculator", calc.Name())
	assert.Contains(t, calc.Description(), "数学运算")
	assert.NotNil(t, calc.ArgsSchema())
}

// TestCalculatorTool_BasicArithmetic tests basic arithmetic operations
func TestCalculatorTool_BasicArithmetic(t *testing.T) {
	calc := NewCalculatorTool()
	ctx := context.Background()

	tests := []struct {
		name       string
		expression string
		expected   float64
	}{
		{"Addition", "2 + 3", 5.0},
		{"Subtraction", "10 - 4", 6.0},
		{"Multiplication", "3 * 4", 12.0},
		{"Division", "20 / 5", 4.0},
		{"Complex", "2 + 3 * 4", 14.0},
		{"Order of operations", "10 - 2 * 3", 4.0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output, err := calc.Invoke(ctx, &interfaces.ToolInput{
				Args: map[string]interface{}{
					"expression": tt.expression,
				},
			})

			require.NoError(t, err)
			assert.True(t, output.Success)
			assert.InDelta(t, tt.expected, output.Result.(float64), 0.0001)
		})
	}
}

// TestCalculatorTool_Parentheses tests parentheses handling
func TestCalculatorTool_Parentheses(t *testing.T) {
	calc := NewCalculatorTool()
	ctx := context.Background()

	tests := []struct {
		name       string
		expression string
		expected   float64
	}{
		{"Simple parentheses", "(2 + 3) * 4", 20.0},
		{"Nested parentheses", "((2 + 3) * 4) - 10", 10.0},
		{"Multiple groups", "(10 - 5) / (2 + 3)", 1.0},
		{"Complex", "2 * (3 + 4) - (5 - 1)", 10.0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output, err := calc.Invoke(ctx, &interfaces.ToolInput{
				Args: map[string]interface{}{
					"expression": tt.expression,
				},
			})

			require.NoError(t, err)
			assert.True(t, output.Success)
			assert.InDelta(t, tt.expected, output.Result.(float64), 0.0001)
		})
	}
}

// TestCalculatorTool_PowerOperations tests power operations
func TestCalculatorTool_PowerOperations(t *testing.T) {
	calc := NewCalculatorTool()
	ctx := context.Background()

	tests := []struct {
		name       string
		expression string
		expected   float64
	}{
		{"Simple power", "2^3", 8.0},
		{"Power with addition", "2 + 2^3", 10.0},
		{"Power with multiplication", "2 * 2^3", 16.0},
		{"Nested power", "2^2^2", 16.0}, // Right associative: 2^(2^2)
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output, err := calc.Invoke(ctx, &interfaces.ToolInput{
				Args: map[string]interface{}{
					"expression": tt.expression,
				},
			})

			require.NoError(t, err)
			assert.True(t, output.Success)
			assert.InDelta(t, tt.expected, output.Result.(float64), 0.0001)
		})
	}
}

// TestCalculatorTool_ErrorCases tests error handling
func TestCalculatorTool_ErrorCases(t *testing.T) {
	calc := NewCalculatorTool()
	ctx := context.Background()

	tests := []struct {
		name           string
		args           map[string]interface{}
		expectedErrMsg string
	}{
		{
			name:           "Missing expression",
			args:           map[string]interface{}{},
			expectedErrMsg: "expression is required",
		},
		{
			name: "Invalid expression type",
			args: map[string]interface{}{
				"expression": 123,
			},
			expectedErrMsg: "expression is required",
		},
		{
			name: "Division by zero",
			args: map[string]interface{}{
				"expression": "10 / 0",
			},
			expectedErrMsg: "division by zero",
		},
		{
			name: "Mismatched parentheses",
			args: map[string]interface{}{
				"expression": "(2 + 3",
			},
			expectedErrMsg: "mismatched parentheses",
		},
		{
			name: "Invalid number",
			args: map[string]interface{}{
				"expression": "abc",
			},
			expectedErrMsg: "invalid number",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output, err := calc.Invoke(ctx, &interfaces.ToolInput{
				Args: tt.args,
			})

			require.Error(t, err)
			assert.False(t, output.Success)
			assert.Contains(t, output.Error, tt.expectedErrMsg)
		})
	}
}

// TestCalculatorTool_WhitespaceHandling tests whitespace handling
func TestCalculatorTool_WhitespaceHandling(t *testing.T) {
	calc := NewCalculatorTool()
	ctx := context.Background()

	tests := []struct {
		expression string
		expected   float64
	}{
		{"  2+3  ", 5.0},
		{"2  +  3", 5.0},
		{" (  2 + 3  ) * 4 ", 20.0},
	}

	for _, tt := range tests {
		t.Run(tt.expression, func(t *testing.T) {
			output, err := calc.Invoke(ctx, &interfaces.ToolInput{
				Args: map[string]interface{}{
					"expression": tt.expression,
				},
			})

			require.NoError(t, err)
			assert.True(t, output.Success)
			assert.InDelta(t, tt.expected, output.Result.(float64), 0.0001)
		})
	}
}

// TestAdvancedCalculatorTool tests advanced calculator tool
func TestAdvancedCalculatorTool_Creation(t *testing.T) {
	ops := CalculatorOperations{
		Add:      true,
		Subtract: true,
		Multiply: true,
		Divide:   true,
		Power:    true,
		Sqrt:     true,
		Abs:      true,
	}

	calc := NewAdvancedCalculatorTool(ops)

	assert.NotNil(t, calc)
	assert.NotNil(t, calc.BaseTool)
	assert.Equal(t, "advanced_calculator", calc.Name())
	assert.Contains(t, calc.Description(), "advanced mathematical")
}

// TestAdvancedCalculatorTool_BasicOperations tests basic operations
func TestAdvancedCalculatorTool_BasicOperations(t *testing.T) {
	ops := CalculatorOperations{Add: true, Subtract: true, Multiply: true, Divide: true, Power: true}
	calc := NewAdvancedCalculatorTool(ops)
	ctx := context.Background()

	tests := []struct {
		name      string
		operation string
		operands  []interface{}
		expected  float64
	}{
		{"Add two numbers", "add", []interface{}{2.0, 3.0}, 5.0},
		{"Add multiple numbers", "add", []interface{}{1.0, 2.0, 3.0, 4.0}, 10.0},
		{"Subtract", "subtract", []interface{}{10.0, 3.0}, 7.0},
		{"Multiply", "multiply", []interface{}{2.0, 3.0, 4.0}, 24.0},
		{"Divide", "divide", []interface{}{20.0, 2.0, 2.0}, 5.0},
		{"Power", "power", []interface{}{2.0, 8.0}, 256.0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output, err := calc.Invoke(ctx, &interfaces.ToolInput{
				Args: map[string]interface{}{
					"operation": tt.operation,
					"operands":  tt.operands,
				},
			})

			require.NoError(t, err)
			assert.True(t, output.Success)
			assert.InDelta(t, tt.expected, output.Result.(float64), 0.0001)
		})
	}
}

// TestAdvancedCalculatorTool_MathFunctions tests mathematical functions
func TestAdvancedCalculatorTool_MathFunctions(t *testing.T) {
	ops := CalculatorOperations{Sqrt: true, Abs: true}
	calc := NewAdvancedCalculatorTool(ops)
	ctx := context.Background()

	tests := []struct {
		name      string
		operation string
		operands  []interface{}
		expected  float64
	}{
		{"Square root", "sqrt", []interface{}{16.0}, 4.0},
		{"Absolute value positive", "abs", []interface{}{5.0}, 5.0},
		{"Absolute value negative", "abs", []interface{}{-5.0}, 5.0},
		{"Sin", "sin", []interface{}{0.0}, 0.0},
		{"Cos", "cos", []interface{}{0.0}, 1.0},
		{"Log10", "log", []interface{}{100.0}, 2.0},
		{"Natural log", "ln", []interface{}{math.E}, 1.0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output, err := calc.Invoke(ctx, &interfaces.ToolInput{
				Args: map[string]interface{}{
					"operation": tt.operation,
					"operands":  tt.operands,
				},
			})

			require.NoError(t, err)
			assert.True(t, output.Success)
			assert.InDelta(t, tt.expected, output.Result.(float64), 0.0001)
		})
	}
}

// TestAdvancedCalculatorTool_OperandConversion tests operand type conversion
func TestAdvancedCalculatorTool_OperandConversion(t *testing.T) {
	ops := CalculatorOperations{Add: true}
	calc := NewAdvancedCalculatorTool(ops)
	ctx := context.Background()

	tests := []struct {
		name     string
		operands []interface{}
		expected float64
	}{
		{"Float64 operands", []interface{}{2.5, 3.5}, 6.0},
		{"Int operands", []interface{}{2, 3}, 5.0},
		{"String operands", []interface{}{"2.5", "3.5"}, 6.0},
		{"Mixed operands", []interface{}{2, 3.5, "1.5"}, 7.0},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output, err := calc.Invoke(ctx, &interfaces.ToolInput{
				Args: map[string]interface{}{
					"operation": "add",
					"operands":  tt.operands,
				},
			})

			require.NoError(t, err)
			assert.True(t, output.Success)
			assert.InDelta(t, tt.expected, output.Result.(float64), 0.0001)
		})
	}
}

// TestAdvancedCalculatorTool_ErrorCases tests error handling
func TestAdvancedCalculatorTool_ErrorCases(t *testing.T) {
	ops := CalculatorOperations{Add: true, Divide: true, Power: true, Sqrt: true}
	calc := NewAdvancedCalculatorTool(ops)
	ctx := context.Background()

	tests := []struct {
		name           string
		args           map[string]interface{}
		expectedErrMsg string
	}{
		{
			name:           "Missing operation",
			args:           map[string]interface{}{"operands": []interface{}{1.0, 2.0}},
			expectedErrMsg: "operation is required",
		},
		{
			name:           "Missing operands",
			args:           map[string]interface{}{"operation": "add"},
			expectedErrMsg: "operands must be an array",
		},
		{
			name: "Unknown operation",
			args: map[string]interface{}{
				"operation": "unknown",
				"operands":  []interface{}{1.0},
			},
			expectedErrMsg: "unknown operation",
		},
		{
			name: "Division by zero",
			args: map[string]interface{}{
				"operation": "divide",
				"operands":  []interface{}{10.0, 0.0},
			},
			expectedErrMsg: "division by zero",
		},
		{
			name: "Wrong operand count for sqrt",
			args: map[string]interface{}{
				"operation": "sqrt",
				"operands":  []interface{}{1.0, 2.0},
			},
			expectedErrMsg: "sqrt requires exactly 1 operand",
		},
		{
			name: "Wrong operand count for power",
			args: map[string]interface{}{
				"operation": "power",
				"operands":  []interface{}{2.0},
			},
			expectedErrMsg: "power requires exactly 2 operands",
		},
		{
			name: "Invalid operand type",
			args: map[string]interface{}{
				"operation": "add",
				"operands":  []interface{}{true},
			},
			expectedErrMsg: "invalid operand type",
		},
		{
			name: "Invalid string operand",
			args: map[string]interface{}{
				"operation": "add",
				"operands":  []interface{}{"abc"},
			},
			expectedErrMsg: "invalid operand",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			output, err := calc.Invoke(ctx, &interfaces.ToolInput{
				Args: tt.args,
			})

			if err == nil {
				// Some errors are returned in output, not as error
				assert.False(t, output.Success)
				assert.Contains(t, output.Error, tt.expectedErrMsg)
			} else {
				require.Error(t, err)
				assert.Contains(t, err.Error(), tt.expectedErrMsg)
			}
		})
	}
}

// TestAdvancedCalculatorTool_Metadata tests metadata in output
func TestAdvancedCalculatorTool_Metadata(t *testing.T) {
	ops := CalculatorOperations{Add: true}
	calc := NewAdvancedCalculatorTool(ops)
	ctx := context.Background()

	output, err := calc.Invoke(ctx, &interfaces.ToolInput{
		Args: map[string]interface{}{
			"operation": "add",
			"operands":  []interface{}{2.0, 3.0},
		},
	})

	require.NoError(t, err)
	assert.True(t, output.Success)

	// Check metadata
	assert.NotNil(t, output.Metadata)
	assert.Equal(t, "add", output.Metadata["operation"])
	assert.NotNil(t, output.Metadata["operands"])
	assert.Equal(t, 5.0, output.Metadata["result"])
}

// BenchmarkCalculatorTool benchmarks calculator performance
func BenchmarkCalculatorTool(b *testing.B) {
	calc := NewCalculatorTool()
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = calc.Invoke(ctx, &interfaces.ToolInput{
			Args: map[string]interface{}{
				"expression": "(2 + 3) * 4 - 5 / 2",
			},
		})
	}
}

// BenchmarkAdvancedCalculatorTool benchmarks advanced calculator
func BenchmarkAdvancedCalculatorTool(b *testing.B) {
	ops := CalculatorOperations{Add: true, Multiply: true}
	calc := NewAdvancedCalculatorTool(ops)
	ctx := context.Background()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		_, _ = calc.Invoke(ctx, &interfaces.ToolInput{
			Args: map[string]interface{}{
				"operation": "add",
				"operands":  []interface{}{1.0, 2.0, 3.0, 4.0, 5.0},
			},
		})
	}
}

// 高精度操作数以 json.Number 传入时照常计算。
func TestAdvancedCalculatorTool_AcceptsJSONNumberOperands(t *testing.T) {
	calc := NewAdvancedCalculatorTool(CalculatorOperations{Add: true})
	args, ok := toolargs.Parse(`{"operation":"add","operands":[3.141592653589793238,1]}`)
	require.True(t, ok)
	output, err := calc.Invoke(context.Background(), &interfaces.ToolInput{Args: args})
	require.NoError(t, err)
	require.True(t, output.Success, output.Error)
	assert.InDelta(t, 4.141592653589793, output.Result.(float64), 1e-12)
}

// 中间结果不再以文本回填，科学计数法、一元负号与超长输入都按语法解析。
func TestEvaluateExpressionEdgeCases(t *testing.T) {
	long := strings.Repeat("1+", 100000) + "1"
	tests := []struct {
		expr string
		want float64
		err  string
	}{
		{expr: "(1000000)*2", want: 2e6},
		{expr: "(1e21)+1", want: 1e21 + 1},
		{expr: "1e3+1", want: 1001},
		{expr: "2.5e-1*4", want: 1},
		{expr: "2*-3", want: -6},
		{expr: "-(2+3)", want: -5},
		{expr: "-2^2", want: -4},
		{expr: "2^-1", want: 0.5},
		{expr: "2^3^2", want: 512},
		{expr: long, want: 100001},
		{expr: "(2+3))", err: "mismatched parentheses"},
		{expr: "2+", err: "invalid number"},
		{expr: "2(3)", err: "invalid number"},
		{expr: "2 3 + 1", err: "invalid number"},
		{expr: "1 . 5", err: "invalid number"},
		{expr: "2 ^ - 1 + ( 1 ) ", want: 1.5},
		{expr: strings.Repeat("(", 100) + "1" + strings.Repeat(")", 100), err: "nesting too deep"},
	}
	for _, tt := range tests {
		name := tt.expr
		if len(name) > 32 {
			name = name[:32]
		}
		t.Run(name, func(t *testing.T) {
			got, err := evaluateExpression(tt.expr)
			if tt.err != "" {
				require.ErrorContains(t, err, tt.err)
				return
			}
			require.NoError(t, err)
			assert.InDelta(t, tt.want, got, 1e-9)
		})
	}
}

// 溢出或无定义的结果不是数字，且 JSON 无法编码，不能当作成功返回。
func TestCalculatorsRejectNonFiniteResults(t *testing.T) {
	calc, adv := NewCalculatorTool(), NewAdvancedCalculatorTool(CalculatorOperations{Add: true, Power: true, Sqrt: true})
	for _, expr := range []string{"9^999", "0^(-1)", "(-8)^(1/3)"} {
		out, err := calc.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"expression": expr}})
		if assert.ErrorContains(t, err, "finite", expr) {
			assert.False(t, out.Success, expr)
		}
	}
	for _, tt := range []struct {
		operation string
		operands  []any
	}{{"sqrt", []any{-1.0}}, {"power", []any{9.0, 999.0}}, {"ln", []any{0.0}}} {
		out, err := adv.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"operation": tt.operation, "operands": tt.operands}})
		if assert.ErrorContains(t, err, "finite", tt.operation) {
			assert.False(t, out.Success, tt.operation)
		}
	}
	for _, operand := range []any{"NaN", "Inf", math.Inf(1)} {
		out, err := adv.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"operation": "add", "operands": []any{operand}}})
		if assert.ErrorContains(t, err, "invalid operand") {
			assert.False(t, out.Success)
		}
	}
}

// 未开放的操作既不出现在参数 Schema 中，也不会执行；没有对应开关的函数始终可用。
func TestAdvancedCalculatorTool_OnlyRunsEnabledOperations(t *testing.T) {
	calc := NewAdvancedCalculatorTool(CalculatorOperations{Add: true})
	var schema struct {
		Properties struct {
			Operation struct {
				Enum []string `json:"enum"`
			} `json:"operation"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal([]byte(calc.ArgsSchema()), &schema))
	assert.Equal(t, []string{"add", "sin", "cos", "tan", "log", "ln"}, schema.Properties.Operation.Enum)

	for operation, operands := range map[string][]any{
		"subtract": {2.0, 1.0}, "multiply": {2.0, 1.0}, "divide": {2.0, 1.0}, "power": {2.0, 10.0}, "sqrt": {4.0}, "abs": {-1.0},
	} {
		out, err := calc.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"operation": operation, "operands": operands}})
		if assert.ErrorContains(t, err, "not enabled", operation) {
			assert.False(t, out.Success, operation)
		}
	}
	out, err := calc.Invoke(context.Background(), &interfaces.ToolInput{Args: map[string]any{"operation": "cos", "operands": []any{0.0}}})
	require.NoError(t, err)
	assert.InDelta(t, 1.0, out.Result, 1e-9)
}
