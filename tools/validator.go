package tools

import (
	"context"
	"errors"
	"log/slog"
	"math"
	"net/mail"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools/toolargs"
)

// InputValidator validates tool input.
type InputValidator struct {
	// StrictMode rejects extra, undefined arguments.
	StrictMode bool

	// ValidateTypes controls whether argument types are validated.
	ValidateTypes bool

	// ValidateRequired controls whether required arguments are validated.
	ValidateRequired bool
}

// NewInputValidator creates a validator with the default configuration.
func NewInputValidator() *InputValidator {
	return &InputValidator{
		StrictMode:       false,
		ValidateTypes:    true,
		ValidateRequired: true,
	}
}

// NewStrictInputValidator creates a strict-mode validator.
func NewStrictInputValidator() *InputValidator {
	return &InputValidator{
		StrictMode:       true,
		ValidateTypes:    true,
		ValidateRequired: true,
	}
}

// toolUnwrapper 是可选的工具解包接口（如 tools/middleware.WrappedTool）。
type toolUnwrapper interface {
	Unwrap() interfaces.Tool
}

// unwrapToolAs 沿 Unwrap() 链查找实现了目标能力接口的内层工具。
func unwrapToolAs[T any](tool interfaces.Tool) (T, bool) {
	var zero T
	cur := tool
	for range 16 {
		if cur == nil {
			return zero, false
		}
		if matched, ok := cur.(T); ok {
			return matched, true
		}
		u, ok := cur.(toolUnwrapper)
		if !ok {
			return zero, false
		}
		cur = u.Unwrap()
	}
	return zero, false
}

// Validate validates tool input.
//
// Validation steps:
// 1. If the tool implements the ValidatableTool interface, call its Validate method
// 2. Parse the tool's JSON Schema
// 3. Validate required arguments
// 4. Validate argument types
// 5. In strict mode, check for undefined arguments
func (v *InputValidator) Validate(ctx context.Context, tool interfaces.Tool, input *interfaces.ToolInput) error {
	if tool == nil {
		return agentErrors.New(agentErrors.KindInvalidInput, "tool cannot be nil")
	}

	if input == nil {
		return agentErrors.New(agentErrors.KindInvalidInput, "input cannot be nil")
	}

	// 1. 如果工具（或其 Unwrap 链内层工具）实现了 ValidatableTool，调用自定义验证
	if validatable, ok := unwrapToolAs[interfaces.ValidatableTool](tool); ok {
		if err := validatable.Validate(ctx, input); err != nil {
			return agentErrors.New(agentErrors.KindInvalidInput, "tool custom validation failed: "+validationReason(err))
		}
	}

	// 2. 解析 JSON Schema
	schema, err := v.parseSchema(tool.ArgsSchema())
	if err != nil {
		return agentErrors.New(agentErrors.KindInvalidInput, "schema parsing failed: "+validationReason(err))
	}

	// 3. 验证必需参数
	if v.ValidateRequired {
		if err := v.validateRequired(schema, input.Args); err != nil {
			return agentErrors.New(agentErrors.KindInvalidInput, "required parameter validation failed: "+validationReason(err))
		}
	}

	// 4. 验证参数类型
	if v.ValidateTypes {
		if err := v.validateTypes(schema, input.Args); err != nil {
			return agentErrors.New(agentErrors.KindInvalidInput, "parameter type validation failed: "+validationReason(err))
		}
	}

	// 5. 严格模式：验证是否有未定义的参数
	if v.StrictMode {
		if err := v.validateNoExtraArgs(schema, input.Args); err != nil {
			return agentErrors.New(agentErrors.KindInvalidInput, "extra parameters not allowed: "+validationReason(err))
		}
	}

	return nil
}

// validationReason 返回校验失败的具体原因：*errors.Error 取固定描述的 Message 与参数名，不含参数值，
// 因为 Error() 会交还模型。非 *errors.Error（如自定义校验的 fmt.Errorf）原文可能含参数值，只返回固定文本，
// 原文由调用方放入 Context。
func validationReason(err error) string {
	var agentErr *agentErrors.Error
	if !errors.As(err, &agentErr) {
		return "校验未通过"
	}
	for _, attr := range agentErr.Attrs {
		if (attr.Key == "parameter" || attr.Key == "field" || attr.Key == "property") && attr.Value.String() != "" {
			return agentErr.Message + ": " + attr.Value.String()
		}
	}
	return agentErr.Message
}

// schema 表示简化的 JSON Schema
type schema struct {
	Type       string                 `json:"type"`
	Properties map[string]property    `json:"properties"`
	Required   []string               `json:"required"`
	Additional map[string]interface{} `json:"-"` // other unparsed fields
}

// property 表示属性定义
type property struct {
	Type        typeNames     `json:"type"`
	Description string        `json:"description"`
	Format      string        `json:"format"`
	Enum        []interface{} `json:"enum"`
	Minimum     *float64      `json:"minimum"`
	Maximum     *float64      `json:"maximum"`
	MinLength   *int          `json:"minLength"`
	MaxLength   *int          `json:"maxLength"`
}

// typeNames 是属性允许的类型；JSON Schema 中 type 可为单个名称或名称数组。
type typeNames []string

// UnmarshalJSON 接受字符串或字符串数组。
func (n *typeNames) UnmarshalJSON(data []byte) error {
	var one string
	if json.Unmarshal(data, &one) == nil {
		*n = typeNames{one}
		return nil
	}
	var many []string
	if err := json.Unmarshal(data, &many); err != nil {
		return err
	}
	*n = many
	return nil
}

// parseSchema 解析 JSON Schema
func (v *InputValidator) parseSchema(schemaStr string) (*schema, error) {
	if strings.TrimSpace(schemaStr) == "" {
		// 空 schema 视为不需要参数
		return &schema{
			Type:       "object",
			Properties: make(map[string]property),
			Required:   []string{},
		}, nil
	}

	var s schema
	if err := json.Unmarshal([]byte(schemaStr), &s); err != nil {
		return nil, agentErrors.Wrap(err, agentErrors.KindInvalidInput, "failed to parse schema")
	}

	if s.Properties == nil {
		s.Properties = make(map[string]property)
	}

	if s.Required == nil {
		s.Required = []string{}
	}

	// 验证 schema 结构
	// 1. 验证 Type 字段（应为空或 "object"）
	if s.Type != "" && s.Type != "object" {
		return nil, agentErrors.New(agentErrors.KindInvalidInput, "tool schema type must be 'object'")
	}

	// 2. 验证属性类型
	validTypes := map[string]bool{
		"string": true, "number": true, "integer": true,
		"boolean": true, "object": true, "array": true, "null": true, "": true,
	}
	for propName, prop := range s.Properties {
		for _, typ := range prop.Type {
			if !validTypes[typ] {
				return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "invalid property type for %q", propName)
			}
		}
	}

	return &s, nil
}

// validateRequired 验证必需参数
func (v *InputValidator) validateRequired(s *schema, args map[string]interface{}) error {
	for _, required := range s.Required {
		if _, exists := args[required]; !exists {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "required parameter is missing: %s", required)
		}
	}
	return nil
}

// validateTypes 验证参数类型
func (v *InputValidator) validateTypes(s *schema, args map[string]interface{}) error {
	for key, value := range args {
		prop, exists := s.Properties[key]
		if !exists {
			// 如果不是严格模式，未定义的参数跳过类型检查
			continue
		}

		if err := v.validateType(key, value, prop); err != nil {
			// validateType 每次新建错误，补上参数名供 validationReason 交还模型。
			var agentErr *agentErrors.Error
			if errors.As(err, &agentErr) {
				agentErr.Attrs = append(agentErr.Attrs, slog.String("parameter", key))
			}
			return err
		}
	}
	return nil
}

// validateType 验证单个值的类型
func (v *InputValidator) validateType(key string, value interface{}, prop property) error {
	if value == nil {
		return nil // nil 值跳过类型检查
	}

	// 值非 nil 时 null 不可能匹配，排除后可空类型仍能给出具体原因。
	types := slices.DeleteFunc(slices.Clone(prop.Type), func(typ string) bool { return typ == "null" })
	switch {
	case len(types) == 1:
		return v.validateAs(types[0], value, prop)
	case len(types) > 1:
		for _, typ := range types {
			if v.validateAs(typ, value, prop) == nil {
				return nil
			}
		}
		return agentErrors.New(agentErrors.KindInvalidInput, "parameter matches none of its declared types")
	case len(prop.Type) > 0:
		return agentErrors.New(agentErrors.KindInvalidInput, "parameter must be null")
	}
	return v.validateAs("", value, prop)
}

// validateAs 按单个类型验证非 nil 值；typ 为空表示不限类型。
func (v *InputValidator) validateAs(typ string, value interface{}, prop property) error {
	switch typ {
	case "string":
		if _, ok := value.(string); !ok {
			return agentErrors.New(agentErrors.KindInvalidInput, "parameter must be string")
		}
		// 验证字符串长度
		if s, ok := value.(string); ok {
			// JSON Schema 的长度按字符计，不是字节。
			n := utf8.RuneCountInString(s)
			if prop.MinLength != nil && n < *prop.MinLength {
				return agentErrors.New(agentErrors.KindInvalidInput, "parameter length must be at least minimum")
			}
			if prop.MaxLength != nil && n > *prop.MaxLength {
				return agentErrors.New(agentErrors.KindInvalidInput, "parameter length must be at most maximum")
			}
			// 验证格式
			if prop.Format != "" {
				if err := validateFormat(s, prop.Format); err != nil {
					return err
				}
			}
		}

	case "number", "integer":
		num, ok := numberValue(value)
		if !ok {
			return agentErrors.New(agentErrors.KindInvalidInput, "parameter must be number")
		}

		// 验证数值范围；json.Number 按原文比较，避免舍入成 float64 后绕过界限
		exact, isExact := value.(json.Number)
		cmp := func(f float64) int {
			if isExact {
				return toolargs.Compare(exact, f)
			}
			return cmpFloat(num, f)
		}
		if prop.Minimum != nil && cmp(*prop.Minimum) < 0 {
			return agentErrors.New(agentErrors.KindInvalidInput, "parameter must be >= minimum")
		}
		if prop.Maximum != nil && cmp(*prop.Maximum) > 0 {
			return agentErrors.New(agentErrors.KindInvalidInput, "parameter must be <= maximum")
		}

		// 对于 integer 类型，验证是否为整数
		if typ == "integer" && ((isExact && !toolargs.IsInteger(exact)) || (!isExact && (math.IsInf(num, 0) || num != math.Trunc(num)))) {
			return agentErrors.New(agentErrors.KindInvalidInput, "parameter must be integer")
		}

	case "boolean":
		if _, ok := value.(bool); !ok {
			return agentErrors.New(agentErrors.KindInvalidInput, "parameter must be boolean")
		}

	case "array":
		// []byte 编码为 JSON 字符串，不是数组。
		if t := reflect.TypeOf(value); (t.Kind() != reflect.Slice && t.Kind() != reflect.Array) || (t.Kind() == reflect.Slice && t.Elem().Kind() == reflect.Uint8) {
			return agentErrors.New(agentErrors.KindInvalidInput, "parameter must be array")
		}

	case "object":
		if t := reflect.TypeOf(value); t.Kind() != reflect.Map || t.Key().Kind() != reflect.String {
			return agentErrors.New(agentErrors.KindInvalidInput, "parameter must be object")
		}
	}

	// 验证枚举值
	if len(prop.Enum) > 0 {
		found := false
		form := enumForm(value)
		for _, enumVal := range prop.Enum {
			if enumMatches(value, form, enumVal) {
				found = true
				break
			}
		}
		if !found {
			return agentErrors.New(agentErrors.KindInvalidInput, "parameter must be one of enum values")
		}
	}

	return nil
}

// enumMatches 判断参数值是否等于某个枚举值：顶层 json.Number 按原文与数值枚举精确比较，
// 其余先把数值统一成 float64、切片与 map 统一成 JSON 解码形态，再按内容比较。
// form 是 enumForm(value)，由调用方在枚举循环外算一次。
func enumMatches(value, form, enumVal interface{}) bool {
	if exact, isExact := value.(json.Number); isExact {
		want, ok := numberValue(enumVal)
		got, valid := numberValue(exact)
		// Compare 对 NaN、Inf 等非法数字返回 0，必须先排除
		return ok && valid && !math.IsNaN(got) && !math.IsInf(got, 0) && toolargs.Compare(exact, want) == 0
	}
	return reflect.DeepEqual(form, enumForm(enumVal))
}

// enumForm 把调用方构造的值转成 schema 枚举经 JSON 解码后的形态。
func enumForm(v interface{}) interface{} {
	if f, ok := numberValue(v); ok {
		return f
	}
	rv := reflect.ValueOf(v)
	switch rv.Kind() {
	case reflect.Slice, reflect.Array:
		out := make([]interface{}, rv.Len())
		for i := range out {
			out[i] = enumForm(rv.Index(i).Interface())
		}
		return out
	case reflect.Map:
		if rv.Type().Key().Kind() != reflect.String {
			return v
		}
		out := make(map[string]interface{}, rv.Len())
		for it := rv.MapRange(); it.Next(); {
			out[it.Key().String()] = enumForm(it.Value().Interface())
		}
		return out
	}
	return v
}

// numberValue 把 JSON 解码或调用方直接构造的数值统一成 float64。
func numberValue(v interface{}) (float64, bool) {
	switch rv := reflect.ValueOf(v); {
	case rv.CanInt():
		return float64(rv.Int()), true
	case rv.CanUint():
		return float64(rv.Uint()), true
	case rv.CanFloat():
		return rv.Float(), true
	}
	return toolargs.Float64(v)
}

// validateNoExtraArgs 验证是否有未定义的参数
func (v *InputValidator) validateNoExtraArgs(s *schema, args map[string]interface{}) error {
	for key := range args {
		if _, exists := s.Properties[key]; !exists && !slices.Contains(s.Required, key) {
			return agentErrors.New(agentErrors.KindInvalidInput, "unexpected parameter not defined in schema")
		}
	}
	return nil
}

// ValidateAndInvoke validates the input and then calls tool.Invoke directly.
//
// WARNING: This helper bypasses tools.Dispatcher governance (authorization,
// approvals, taint tracking, budgets, writeback gates, and durable replay).
// Production governed flows must dispatch through tools.Dispatcher.
func ValidateAndInvoke(ctx context.Context, tool interfaces.Tool, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	validator := NewInputValidator()
	if err := validator.Validate(ctx, tool, input); err != nil {
		return &interfaces.ToolOutput{
			Success: false,
			Error:   err.Error(),
		}, err
	}
	return tool.Invoke(ctx, input)
}

// validateFormat 验证格式
func validateFormat(value, format string) error {
	switch format {
	case "email":
		// 使用标准库进行 email 验证
		_, err := mail.ParseAddress(value)
		if err != nil {
			return agentErrors.New(agentErrors.KindInvalidInput, "invalid email format")
		}
	case "uri", "url":
		if u, err := url.Parse(value); err != nil || !u.IsAbs() {
			return agentErrors.New(agentErrors.KindInvalidInput, "invalid URL format")
		}
	case "uuid":
		// 简单的 UUID 格式验证
		if matched, _ := regexp.MatchString(`(?i)^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`, value); !matched {
			return agentErrors.New(agentErrors.KindInvalidInput, "invalid UUID format")
		}
	}
	return nil
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}
