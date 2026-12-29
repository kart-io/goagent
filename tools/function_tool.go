package tools

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// FunctionTool wraps a plain Go function as a tool, with automatic argument
// conversion and result wrapping.
type FunctionTool struct {
	*BaseTool
	fn func(context.Context, map[string]interface{}) (interface{}, error)
}

// NewFunctionTool creates a function tool.
//
// Parameters:
//   - name: tool name
//   - description: tool description
//   - argsSchema: argument JSON Schema
//   - fn: function to execute
func NewFunctionTool(
	name string,
	description string,
	argsSchema string,
	fn func(context.Context, map[string]interface{}) (interface{}, error),
) *FunctionTool {
	tool := &FunctionTool{
		fn: fn,
	}

	tool.BaseTool = NewBaseTool(name, description, argsSchema, tool.run)
	return tool
}

// run 执行函数
func (f *FunctionTool) run(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	resp := NewToolErrorResponse(f.Name())

	result, err := f.fn(ctx, input.Args)
	if err != nil {
		var argErr *ArgumentError
		if errors.As(err, &argErr) {
			return nil, err
		}
		return resp.ExecutionError("function execution failed", nil, err)
	}

	return resp.Success(result, nil)
}

// FunctionToolBuilder builds function tools with a more flexible API.
type FunctionToolBuilder struct {
	name        string
	description string
	argsSchema  string
	fn          func(context.Context, map[string]interface{}) (interface{}, error)
	metadata    interfaces.ToolMetadata
}

// NewFunctionToolBuilder creates a function tool builder.
func NewFunctionToolBuilder(name string) *FunctionToolBuilder {
	return &FunctionToolBuilder{
		name: name,
	}
}

// WithDescription sets the description.
func (b *FunctionToolBuilder) WithDescription(description string) *FunctionToolBuilder {
	b.description = description
	return b
}

// WithArgsSchema sets the argument schema.
func (b *FunctionToolBuilder) WithArgsSchema(schema string) *FunctionToolBuilder {
	b.argsSchema = schema
	return b
}

// WithArgsSchemaFromStruct generates the argument schema from a struct.
func (b *FunctionToolBuilder) WithArgsSchemaFromStruct(v interface{}) *FunctionToolBuilder {
	// 简化实现：将结构体序列化为 JSON Schema
	// 实际项目中可以使用更专业的库如 jsonschema
	schema := generateJSONSchemaFromStruct(v)
	b.argsSchema = schema
	return b
}

// WithFunction sets the function to execute.
func (b *FunctionToolBuilder) WithFunction(
	fn func(context.Context, map[string]interface{}) (interface{}, error),
) *FunctionToolBuilder {
	b.fn = fn
	return b
}

// WithMetadata sets unified tool governance and capability metadata.
func (b *FunctionToolBuilder) WithMetadata(meta interfaces.ToolMetadata) *FunctionToolBuilder {
	b.metadata = meta
	return b
}

// Build builds the tool. Without a schema the tool takes no arguments.
//
// Returns an error if the function is not set.
// This replaces the previous panic behavior with proper error handling.
func (b *FunctionToolBuilder) Build() (*FunctionTool, error) {
	if b.fn == nil {
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "function is required")
	}
	if b.argsSchema == "" {
		b.argsSchema = `{"type":"object","properties":{}}`
	}
	tool := NewFunctionTool(b.name, b.description, b.argsSchema, b.fn)
	tool.WithMetadata(b.metadata)
	return tool, nil
}

// MustBuild builds the tool and panics on failure.
//
// Use it during initialization when the configuration is known to be correct.
// For runtime construction, use Build and handle the error.
func (b *FunctionToolBuilder) MustBuild() *FunctionTool {
	tool, err := b.Build()
	if err != nil {
		panic(err)
	}
	return tool
}

// generateJSONSchemaFromStruct 从结构体生成 JSON Schema
//
// 使用反射解析结构体字段，生成符合 JSON Schema 规范的字符串。
// 支持以下功能：
//   - 解析 json tag 确定字段名
//   - 自动推断字段类型
//   - 解析 description tag 添加字段描述
//   - 非指针字段自动标记为 required
//   - 匿名嵌入的结构体按 codec/json 的规则平铺
func generateJSONSchemaFromStruct(v interface{}) string {
	// 处理 nil 值
	if v == nil {
		return `{"type":"object","properties":{}}`
	}

	t := reflect.TypeOf(v)

	// 处理指针类型
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	// 如果不是结构体，返回基础 schema
	if t.Kind() != reflect.Struct {
		return `{"type":"object","properties":{}}`
	}

	properties, required := structProperties(t, 0)

	// 构建完整 schema
	schema := map[string]interface{}{
		"type":       "object",
		"properties": properties,
	}

	if len(required) > 0 {
		schema["required"] = required
	}

	// 序列化为 JSON
	data, _ := json.Marshal(schema)
	return string(data)
}

// structProperties 返回结构体各字段的 schema 与必填字段名，depth 是字段类型的嵌套深度。
// 匿名嵌入且无 json 名的结构体与 codec/json 解码一致地平铺：外层同名字段优先；同层重名时取唯一带 json 名的一个，
// 否则都不可用；经指针嵌入的字段默认可省略。
func structProperties(t reflect.Type, depth int) (map[string]interface{}, []string) {
	type embedded struct {
		t        reflect.Type
		optional bool
	}
	type candidate struct {
		field    reflect.StructField
		optional bool
	}
	props := make(map[string]interface{})
	var required []string
	visited := map[reflect.Type]bool{}
	seen := map[string]bool{}
	for level := []embedded{{t: t}}; len(level) > 0; {
		var next []embedded
		var names []string
		found := map[string][]candidate{}
		for _, e := range level {
			if visited[e.t] {
				continue
			}
			visited[e.t] = true
			for i := 0; i < e.t.NumField(); i++ {
				field := e.t.Field(i)
				name := getJSONFieldName(field)
				if name == "-" {
					continue
				}
				if field.Anonymous && !hasJSONName(field) {
					ft, isPtr := field.Type, field.Type.Kind() == reflect.Pointer
					if isPtr {
						ft = ft.Elem()
					}
					if ft.Kind() == reflect.Struct {
						// 指向未导出类型的嵌入指针无法由解码器赋值，不向模型提供其字段。
						if !isPtr || field.IsExported() {
							next = append(next, embedded{ft, e.optional || isPtr})
						}
						continue
					}
				}
				if !field.IsExported() || seen[name] {
					continue
				}
				if found[name] == nil {
					names = append(names, name)
				}
				found[name] = append(found[name], candidate{field, e.optional})
			}
		}
		for _, name := range names {
			seen[name] = true
			same := found[name]
			if len(same) > 1 {
				same = slices.DeleteFunc(same, func(c candidate) bool { return !hasJSONName(c.field) })
			}
			if len(same) != 1 {
				continue
			}
			field := same[0].field
			prop := buildPropertySchema(field.Type, depth)
			if desc := field.Tag.Get("description"); desc != "" {
				prop["description"] = desc
			}
			props[name] = prop
			// 显式标记 required:"true"，或非指针且没有 omitempty/omitzero。
			if field.Tag.Get("required") == "true" || (!same[0].optional && field.Type.Kind() != reflect.Pointer && !hasOmitEmpty(field)) {
				required = append(required, name)
			}
		}
		level = next
	}
	return props, required
}

// hasJSONName 判断 json tag 是否指定了字段名。
func hasJSONName(field reflect.StructField) bool {
	name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
	return name != ""
}

// getJSONFieldName 从字段中提取 JSON 字段名
func getJSONFieldName(field reflect.StructField) string {
	jsonTag := field.Tag.Get("json")
	if jsonTag == "" {
		// 没有 json tag，使用字段名的小写形式
		return strings.ToLower(field.Name[:1]) + field.Name[1:]
	}

	// 解析 json tag，格式可能是 "name"、"name,omitempty" 或 ",omitempty"
	parts := strings.Split(jsonTag, ",")
	if parts[0] == "" {
		return strings.ToLower(field.Name[:1]) + field.Name[1:]
	}
	return parts[0]
}

// hasOmitEmpty 检查字段是否有 omitempty 或 omitzero 标记（v2 中数字、布尔用 omitzero 表示可省略）
func hasOmitEmpty(field reflect.StructField) bool {
	_, opts, _ := strings.Cut(field.Tag.Get("json"), ",")
	for opt := range strings.SplitSeq(opts, ",") {
		if opt == "omitempty" || opt == "omitzero" {
			return true
		}
	}
	return false
}

// buildPropertySchema 递归生成字段的 JSON Schema，避免数组缺 items 或嵌套结构体缺 properties。
func buildPropertySchema(t reflect.Type, depth int) map[string]interface{} {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t.Kind() == reflect.Interface {
		// any 可为任意 JSON 值，不限定类型。
		return map[string]interface{}{}
	}
	prop := map[string]interface{}{
		"type": getTypeString(t),
	}
	if depth >= 8 {
		return prop
	}
	switch t.Kind() {
	case reflect.Slice, reflect.Array:
		prop["items"] = buildPropertySchema(t.Elem(), depth+1)
	case reflect.Struct:
		// time.Time 等常见标量结构体保持 string/object 默认语义不展开内部未导出字段。
		if t.PkgPath() == "time" && t.Name() == "Time" {
			prop["type"] = "string"
			return prop
		}
		nestedProps, nestedReq := structProperties(t, depth+1)
		if len(nestedProps) > 0 {
			prop["properties"] = nestedProps
		}
		if len(nestedReq) > 0 {
			prop["required"] = nestedReq
		}
	}
	return prop
}

// getTypeString 将 Go 类型映射为 JSON Schema 类型
func getTypeString(t reflect.Type) string {
	// 处理指针类型
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}

	switch t.Kind() {
	case reflect.String:
		return "string"
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64,
		reflect.Uint, reflect.Uint8, reflect.Uint16, reflect.Uint32, reflect.Uint64:
		return "integer"
	case reflect.Float32, reflect.Float64:
		return "number"
	case reflect.Bool:
		return "boolean"
	case reflect.Slice, reflect.Array:
		return "array"
	case reflect.Struct, reflect.Map:
		return "object"
	default:
		return "string" // 默认类型
	}
}

// SimpleFunction is a function type for quickly creating tools that need no
// complex arguments.
type SimpleFunction func(context.Context) (interface{}, error)

// NewSimpleFunctionTool creates a simple function tool.
//
// Use it to quickly wrap functions with no or simple arguments.
func NewSimpleFunctionTool(
	name string,
	description string,
	fn SimpleFunction,
) *FunctionTool {
	return NewFunctionTool(
		name,
		description,
		`{"type": "object", "properties": {}}`,
		func(ctx context.Context, args map[string]interface{}) (interface{}, error) {
			return fn(ctx)
		},
	)
}

// TypedFunction is a type-safe function type using generics.
type TypedFunction[I, O any] func(context.Context, I) (O, error)

// NewTypedFunctionTool creates a type-safe function tool.
//
// Generics provide compile-time type checking.
func NewTypedFunctionTool[I, O any](
	name string,
	description string,
	argsSchema string,
	fn TypedFunction[I, O],
) *FunctionTool {
	return NewFunctionTool(
		name,
		description,
		argsSchema,
		func(ctx context.Context, args map[string]interface{}) (interface{}, error) {
			// 将 map 转换为类型化输入
			var input I
			data, err := json.Marshal(args)
			if err != nil {
				return nil, agentErrors.Wrap(err, agentErrors.KindInternal, "failed to marshal args")
			}
			if err := json.Unmarshal(data, &input); err != nil {
				return nil, &ArgumentError{Message: fmt.Sprintf("tool %q arguments: %v", name, err), Err: err}
			}

			// 执行类型化函数
			output, err := fn(ctx, input)
			if err != nil {
				return nil, err
			}

			return output, nil
		},
	)
}

// Example: 使用示例
//
// // 1. 基础用法
// tool := NewFunctionTool(
//     "calculator",
//     "Performs basic arithmetic operations",
//     `{"type": "object", "properties": {"operation": {"type": "string"}, "a": {"type": "number"}, "b": {"type": "number"}}}`,
//     func(ctx context.Context, args map[string]interface{}) (interface{}, error) {
//         op := args["operation"].(string)
//         a := args["a"].(float64)
//         b := args["b"].(float64)
//         switch op {
//         case "add":
//             return a + b, nil
//         case "subtract":
//             return a - b, nil
//         default:
//             return nil, fmt.Errorf("unknown operation: %s", op)
//         }
//     },
// )
//
// // 2. 使用构建器
// tool, err := NewFunctionToolBuilder("calculator").
//     WithDescription("Performs basic arithmetic operations").
//     WithArgsSchema(`{...}`).
//     WithFunction(func(ctx context.Context, args map[string]interface{}) (interface{}, error) {
//         // ...
//     }).
//     Build()
// if err != nil {
//     return err
// }
//
// // 2b. 使用 MustBuild (用于初始化时确定配置正确的场景)
// tool := NewFunctionToolBuilder("calculator").
//     WithDescription("Performs basic arithmetic operations").
//     WithArgsSchema(`{...}`).
//     WithFunction(func(ctx context.Context, args map[string]interface{}) (interface{}, error) {
//         // ...
//     }).
//     MustBuild()
//
// // 3. 简单函数工具
// tool := NewSimpleFunctionTool(
//     "get_time",
//     "Gets current time",
//     func(ctx context.Context) (interface{}, error) {
//         return time.Now().String(), nil
//     },
// )
//
// // 4. 类型安全工具
// type CalculatorInput struct {
//     Operation string  `json:"operation"`
//     A         float64 `json:"a"`
//     B         float64 `json:"b"`
// }
//
// tool := NewTypedFunctionTool[CalculatorInput, float64](
//     "calculator",
//     "Performs basic arithmetic operations",
//     `{...}`,
//     func(ctx context.Context, input CalculatorInput) (float64, error) {
//         switch input.Operation {
//         case "add":
//             return input.A + input.B, nil
//         default:
//             return 0, fmt.Errorf("unknown operation")
//         }
//     },
// )
