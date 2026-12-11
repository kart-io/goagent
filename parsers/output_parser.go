package parsers

import (
	"context"
	"fmt"
	"iter"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

// OutputParser 定义输出解析器接口
//
// 借鉴 LangChain 的 OutputParser 设计，提供结构化的 LLM 输出解析
// 泛型参数 T 指定输出类型
type OutputParser[T any] interface {
	// Parse 解析文本输出为结构化数据
	Parse(ctx context.Context, text string) (T, error)

	// GetFormatInstructions 获取格式化指令
	// 这些指令会添加到 prompt 中，告诉 LLM 如何格式化输出
	GetFormatInstructions() string

	// GetType 获取输出类型描述
	GetType() string
}

// BaseOutputParser 提供 OutputParser 的基础实现
type BaseOutputParser[T any] struct {
	typeName string
}

// NewBaseOutputParser 创建基础输出解析器
func NewBaseOutputParser[T any]() *BaseOutputParser[T] {
	var zero T
	t := reflect.TypeOf(zero)
	typeName := "unknown"
	if t != nil {
		typeName = t.String()
	}

	return &BaseOutputParser[T]{
		typeName: typeName,
	}
}

// GetType 获取类型名称
func (p *BaseOutputParser[T]) GetType() string {
	return p.typeName
}

// Parse 需要由子类实现
func (p *BaseOutputParser[T]) Parse(ctx context.Context, text string) (T, error) {
	var zero T
	return zero, agentErrors.New(agentErrors.KindInternal, "Parse method must be implemented")
}

// GetFormatInstructions 需要由子类实现
func (p *BaseOutputParser[T]) GetFormatInstructions() string {
	return ""
}

// JSONOutputParser JSON 输出解析器
//
// 解析 LLM 输出中的 JSON 内容
type JSONOutputParser[T any] struct {
	*BaseOutputParser[T]
	strict bool // 是否严格模式（要求完整的 JSON 格式）
}

// NewJSONOutputParser 创建 JSON 输出解析器
func NewJSONOutputParser[T any](strict bool) *JSONOutputParser[T] {
	return &JSONOutputParser[T]{
		BaseOutputParser: NewBaseOutputParser[T](),
		strict:           strict,
	}
}

// Parse 解析 JSON 输出
func (p *JSONOutputParser[T]) Parse(ctx context.Context, text string) (T, error) {
	var result T

	// 提取 JSON（支持 markdown 代码块）
	jsonStr := p.extractJSON(text)
	if jsonStr == "" {
		return result, agentErrors.Wrap(ErrParseFailed, agentErrors.KindInternal, "no JSON found in output")
	}

	err := json.Unmarshal([]byte(jsonStr), &result)
	if err == nil {
		return result, nil
	}
	// "[1]" 这类引用本身是合法 JSON，但解码不进 T，继续尝试后面的合法片段。
	for span := range jsonSpans(text) {
		var next T
		if json.Unmarshal([]byte(span), &next) == nil {
			return next, nil
		}
	}
	return result, agentErrors.Wrap(err, agentErrors.KindInternal, "failed to unmarshal JSON")
}

// extractJSON 从文本中提取 JSON
func (p *JSONOutputParser[T]) extractJSON(text string) string {
	// 尝试提取 markdown 代码块中的 JSON
	// 优化：直接使用 Index，避免 Contains 的重复查找
	if start := strings.Index(text, "```json"); start != -1 {
		start += 7 // len("```json")
		if end := strings.Index(text[start:], "```"); end != -1 {
			// 优化：使用 strings.Clone 避免保留大字符串引用
			extracted := text[start : start+end]
			trimmed := strings.TrimSpace(extracted)
			// 如果提取的 JSON 小于原文本的 10%，使用 Clone 释放原字符串
			if len(text) > 1000 && len(trimmed) < len(text)/10 {
				return strings.Clone(trimmed)
			}
			return trimmed
		}
	}

	for span := range jsonSpans(text) {
		return detach(text, span)
	}
	first := strings.IndexAny(text, "{[")
	if first == -1 {
		return ""
	}

	// 没有合法候选时沿用首个候选：配平片段交给 Unmarshal 报出具体错误，非严格模式取到末尾。
	if end := balancedEnd(text, first); end != -1 {
		return detach(text, text[first:end+1])
	}
	if !p.strict {
		return detach(text, text[first:])
	}
	return ""
}

// jsonSpans 依次产出文本中配平且合法的顶层 JSON 片段：前置文本里的 "{name}"、未闭合的 "[" 都会被跳过。
// 产出过的片段整段跳过，不再拆出其中的子对象，否则外层解码失败时会拿内层对象解码成零值；
// 不合法的配平片段（如 "[见附录 {...}]"）仍会进入内部继续找。
func jsonSpans(text string) iter.Seq[string] {
	return func(yield func(string) bool) {
		failed := 0
		for i := 0; i < len(text) && failed < maxFailedCandidates; i++ {
			if text[i] != '{' && text[i] != '[' {
				continue
			}
			end := balancedEnd(text, i)
			if end == -1 || !json.Valid([]byte(text[i:end+1])) {
				failed++
				continue
			}
			if !yield(text[i : end+1]) {
				return
			}
			i = end
		}
	}
}

// maxFailedCandidates 限制未能取出合法 JSON 的起点数：每个都可能扫到文本末尾，不设上限时括号密集的文本是平方复杂度。
const maxFailedCandidates = 16

// balancedEnd 返回从 start 处的 '{' 或 '[' 开始、与之配平的结束符下标，未配平时返回 -1。字符串内的括号不参与配对。
func balancedEnd(text string, start int) int {
	open := text[start]
	closing := byte('}')
	if open == '[' {
		closing = ']'
	}
	depth := 0
	inString := false
	escaped := false
	for i := start; i < len(text); i++ {
		ch := text[i]
		if inString {
			switch {
			case escaped:
				escaped = false
			case ch == '\\':
				escaped = true
			case ch == '"':
				inString = false
			}
			continue
		}
		switch ch {
		case '"':
			inString = true
		case open:
			depth++
		case closing:
			depth--
			if depth == 0 {
				return i
			}
		}
	}
	return -1
}

// detach 对大文本中的小片段做拷贝，避免片段长期引用整段原文。
func detach(text, extracted string) string {
	if len(text) > 1000 && len(extracted) < len(text)/10 {
		return strings.Clone(extracted)
	}
	return extracted
}

// extractJSONOptimized 是优化后的 extractJSON 实现（用于基准测试对比）
// 这个方法仅用于性能测试，实际使用 extractJSON
func (p *JSONOutputParser[T]) extractJSONOptimized(text string) string {
	return p.extractJSON(text)
}

// GetFormatInstructions 获取格式化指令
func (p *JSONOutputParser[T]) GetFormatInstructions() string {
	var zero T
	t := reflect.TypeOf(zero)

	var builder strings.Builder
	builder.WriteString("You must format your response as a JSON object")

	// 如果是结构体，生成字段说明
	if t != nil && t.Kind() == reflect.Struct {
		builder.WriteString(" with the following fields:\n\n")
		for i := 0; i < t.NumField(); i++ {
			field := t.Field(i)
			jsonTag := field.Tag.Get("json")
			if jsonTag == "" {
				jsonTag = field.Name
			} else {
				// 提取 json 标签的名称部分
				jsonTag = strings.Split(jsonTag, ",")[0]
			}

			fmt.Fprintf(&builder, "- `%s`: (%s) %s\n",
				jsonTag,
				field.Type.String(),
				field.Tag.Get("description"))
		}
	}

	builder.WriteString("\nExample format:\n```json\n")
	builder.WriteString(p.generateExample())
	builder.WriteString("\n```")

	return builder.String()
}

// generateExample 生成示例 JSON
func (p *JSONOutputParser[T]) generateExample() string {
	var zero T
	example, _ := json.Marshal(zero, json.Pretty)
	return string(example)
}

// StructuredOutputParser 结构化输出解析器
//
// 支持自定义字段的结构化解析
type StructuredOutputParser[T any] struct {
	*BaseOutputParser[T]
	schema   map[string]FieldSchema    // 字段模式
	patterns map[string]*regexp.Regexp // 字段名到行首匹配模式
}

// FieldSchema 字段模式定义
type FieldSchema struct {
	Name        string // 字段名称
	Type        string // 字段类型
	Description string // 字段描述
	Required    bool   // 是否必需
}

// NewStructuredOutputParser 创建结构化输出解析器
func NewStructuredOutputParser[T any](schema map[string]FieldSchema) *StructuredOutputParser[T] {
	patterns := make(map[string]*regexp.Regexp, len(schema))
	for fieldName := range schema {
		patterns[fieldName] = regexp.MustCompile(`(?m)^[\t ]*(?:(?:[-*+>]|\d+[.)])[\t ]+)?(?:\*\*)?` + regexp.QuoteMeta(fieldName) + `(?:\*\*)?:(?:\*\*)?[\t ]*(.*)$`)
	}
	return &StructuredOutputParser[T]{
		BaseOutputParser: NewBaseOutputParser[T](),
		schema:           schema,
		patterns:         patterns,
	}
}

// Parse 解析结构化输出
func (p *StructuredOutputParser[T]) Parse(ctx context.Context, text string) (T, error) {
	var result T

	// 提取所有字段
	fields := make(map[string]string)
	for fieldName := range p.schema {
		value := p.extractField(text, fieldName)
		if value != "" {
			fields[fieldName] = value
		}
	}

	// 检查必需字段
	for fieldName, schema := range p.schema {
		if schema.Required && fields[fieldName] == "" {
			return result, agentErrors.Wrap(ErrMissingField, agentErrors.KindInvalidInput, "required field not found")
		}
	}

	typed := make(map[string]any, len(fields))
	for fieldName, value := range fields {
		converted, err := convertFieldValue(value, p.schema[fieldName].Type)
		if err != nil {
			return result, agentErrors.Wrap(ErrTypeConversion, agentErrors.KindInternal, "field value does not match schema type")
		}
		typed[fieldName] = converted
	}

	// 构造 JSON 并解析
	jsonData, err := json.Marshal(typed)
	if err != nil {
		return result, agentErrors.Wrap(err, agentErrors.KindInternal, "failed to marshal fields to JSON")
	}

	if err := json.Unmarshal(jsonData, &result); err != nil {
		return result, agentErrors.Wrap(err, agentErrors.KindInternal, "failed to unmarshal to result type")
	}

	return result, nil
}

// convertFieldValue 按 Schema 声明的类型转换文本值，使其能解码到非字符串字段。
func convertFieldValue(value, fieldType string) (any, error) {
	switch strings.ToLower(fieldType) {
	case "int", "int64", "integer":
		return strconv.ParseInt(value, 10, 64)
	case "float", "float64", "number":
		return strconv.ParseFloat(value, 64)
	case "bool", "boolean":
		return strconv.ParseBool(value)
	}
	return value, nil
}

// extractField 从文本中提取字段值。字段名须位于行首，允许缩进、列表或引用前缀与 ** 加粗，避免 id 命中 paid: 这类子串。
func (p *StructuredOutputParser[T]) extractField(text, fieldName string) string {
	re := p.patterns[fieldName]
	if re == nil {
		return ""
	}
	if m := re.FindStringSubmatch(text); m != nil {
		return strings.TrimSpace(m[1])
	}
	return ""
}

// GetFormatInstructions 获取格式化指令
func (p *StructuredOutputParser[T]) GetFormatInstructions() string {
	var builder strings.Builder
	builder.WriteString("You must format your response with the following fields:\n\n")

	for fieldName, schema := range p.schema {
		required := ""
		if schema.Required {
			required = " (REQUIRED)"
		}
		fmt.Fprintf(&builder, "**%s**%s: %s\n", fieldName, required, schema.Description)
	}

	builder.WriteString("\nExample format:\n")
	for fieldName := range p.schema {
		fmt.Fprintf(&builder, "%s: <value>\n", fieldName)
	}

	return builder.String()
}

// ListOutputParser 列表输出解析器
//
// 解析列表格式的输出（如逗号分隔、换行分隔等）
type ListOutputParser struct {
	*BaseOutputParser[[]string]
	separator string // 分隔符
}

// NewListOutputParser 创建列表输出解析器
func NewListOutputParser(separator string) *ListOutputParser {
	if separator == "" {
		separator = "\n"
	}

	return &ListOutputParser{
		BaseOutputParser: NewBaseOutputParser[[]string](),
		separator:        separator,
	}
}

// Parse 解析列表输出
func (p *ListOutputParser) Parse(ctx context.Context, text string) ([]string, error) {
	text = strings.TrimSpace(text)

	// 如果是编号列表，移除编号
	lines := strings.Split(text, "\n")
	result := make([]string, 0, len(lines))

	for _, line := range lines {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}

		line = stripListMarker(line)
		if line != "" {
			result = append(result, line)
		}
	}

	// 如果使用自定义分隔符
	if p.separator != "\n" && len(result) == 1 {
		result = strings.Split(result[0], p.separator)
		for i, item := range result {
			result[i] = strings.TrimSpace(item)
		}
	}

	return result, nil
}

var (
	numberedListMarker = regexp.MustCompile(`^\d+[.)、]`)
	bulletListMarker   = regexp.MustCompile(`^[-*•][\t ]+`)
)

// stripListMarker 只移除真正的列表标记，保留 "3D printing"、"1.5 apples"、"-1 degrees" 这类内容。
func stripListMarker(line string) string {
	if marker := bulletListMarker.FindString(line); marker != "" {
		return line[len(marker):]
	}
	marker := numberedListMarker.FindString(line)
	if marker == "" {
		return line
	}
	rest := line[len(marker):]
	if rest != "" && rest[0] >= '0' && rest[0] <= '9' {
		return line // 点后紧跟数字是小数
	}
	return strings.TrimLeft(rest, "\t ")
}

// GetFormatInstructions 获取格式化指令
func (p *ListOutputParser) GetFormatInstructions() string {
	if p.separator == "\n" {
		return "Format your response as a numbered or bulleted list, one item per line."
	}
	return fmt.Sprintf("Format your response as a list of items separated by '%s'.", p.separator)
}

// EnumOutputParser 枚举输出解析器
//
// 限制输出必须是预定义的枚举值之一
type EnumOutputParser struct {
	*BaseOutputParser[string]
	allowedValues []string
	caseSensitive bool
}

// NewEnumOutputParser 创建枚举输出解析器
func NewEnumOutputParser(allowedValues []string, caseSensitive bool) *EnumOutputParser {
	return &EnumOutputParser{
		BaseOutputParser: NewBaseOutputParser[string](),
		allowedValues:    allowedValues,
		caseSensitive:    caseSensitive,
	}
}

// Parse 解析枚举输出
func (p *EnumOutputParser) Parse(ctx context.Context, text string) (string, error) {
	text = strings.TrimSpace(text)

	for _, allowed := range p.allowedValues {
		if p.caseSensitive {
			if text == allowed {
				return text, nil
			}
		} else {
			if strings.EqualFold(text, allowed) {
				return allowed, nil // 返回标准格式
			}
		}
	}

	return "", agentErrors.Wrap(ErrInvalidFormat, agentErrors.KindInternal, "value is not in allowed enum values")
}

// GetFormatInstructions 获取格式化指令
func (p *EnumOutputParser) GetFormatInstructions() string {
	return fmt.Sprintf("Your response must be exactly one of the following values: %s",
		strings.Join(p.allowedValues, ", "))
}

// BooleanOutputParser 布尔输出解析器
//
// 解析是/否类型的输出
type BooleanOutputParser struct {
	*BaseOutputParser[bool]
	trueValues  []string
	falseValues []string
}

// NewBooleanOutputParser 创建布尔输出解析器
func NewBooleanOutputParser() *BooleanOutputParser {
	return &BooleanOutputParser{
		BaseOutputParser: NewBaseOutputParser[bool](),
		trueValues:       []string{"yes", "true", "y", "1", "是", "对", "correct"},
		falseValues:      []string{"no", "false", "n", "0", "否", "错", "incorrect"},
	}
}

// Parse 解析布尔输出
func (p *BooleanOutputParser) Parse(ctx context.Context, text string) (bool, error) {
	text = strings.ToLower(strings.TrimSpace(text))

	if value, ok := p.matchWords(text); ok {
		return value, nil
	}
	for _, rule := range chineseBooleanPhrases {
		if strings.Contains(text, rule.phrase) {
			return rule.value, nil
		}
	}

	return false, agentErrors.Wrap(ErrParseFailed, agentErrors.KindInternal, "cannot determine boolean value from text")
}

// chineseBooleanPhrases 按顺序匹配：中文没有词边界，否定和固定搭配须先于单字判断。
var chineseBooleanPhrases = []struct {
	phrase string
	value  bool
}{
	{"不是", false},
	{"不对", false},
	{"不正确", false},
	{"不错", true},
	{"没错", true},
	{"正确", true},
	{"错", false},
	{"否", false},
	{"是", true},
	{"对", true},
}

// matchWords 按整词匹配，第一个可判定的词决定结果，避免 "incorrect" 命中 "correct"、"sorry" 命中 "y"。
func (p *BooleanOutputParser) matchWords(text string) (value, ok bool) {
	words := strings.FieldsFunc(text, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r) && r != '\''
	})
	for i, word := range words {
		if slices.Contains(p.trueValues, word) {
			negated := i > 0 && slices.Contains([]string{"not", "isn't", "never"}, words[i-1])
			return !negated, true
		}
		if slices.Contains(p.falseValues, word) {
			return false, true
		}
	}
	return false, false
}

// GetFormatInstructions 获取格式化指令
func (p *BooleanOutputParser) GetFormatInstructions() string {
	return "Answer with either 'yes' or 'no'."
}

// RegexOutputParser 正则表达式输出解析器
//
// 使用正则表达式提取输出
type RegexOutputParser struct {
	*BaseOutputParser[map[string]string]
	patterns map[string]string // field name -> regex pattern
}

// NewRegexOutputParser 创建正则表达式输出解析器
func NewRegexOutputParser(patterns map[string]string) *RegexOutputParser {
	return &RegexOutputParser{
		BaseOutputParser: NewBaseOutputParser[map[string]string](),
		patterns:         patterns,
	}
}

// Parse 解析输出
func (p *RegexOutputParser) Parse(ctx context.Context, text string) (map[string]string, error) {
	result := make(map[string]string)

	// 遍历每个模式进行正则匹配
	for fieldName, pattern := range p.patterns {
		re, err := regexp.Compile(pattern)
		if err != nil {
			return nil, agentErrors.Wrap(err, agentErrors.KindInvalidInput, "invalid regex pattern")
		}

		matches := re.FindStringSubmatch(text)
		if len(matches) > 1 {
			// 使用第一个捕获组
			result[fieldName] = matches[1]
		} else if len(matches) == 1 {
			// 没有捕获组，使用完整匹配
			result[fieldName] = matches[0]
		}
		// 没有匹配则该字段为空字符串
	}

	return result, nil
}

// GetFormatInstructions 获取格式化指令
func (p *RegexOutputParser) GetFormatInstructions() string {
	return "Format your response according to the specified pattern."
}

// ChainOutputParser 链式输出解析器
//
// 尝试多个解析器，使用第一个成功的
type ChainOutputParser[T any] struct {
	parsers []OutputParser[T]
}

// NewChainOutputParser 创建链式输出解析器
func NewChainOutputParser[T any](parsers ...OutputParser[T]) *ChainOutputParser[T] {
	return &ChainOutputParser[T]{
		parsers: parsers,
	}
}

// Parse 尝试所有解析器
func (p *ChainOutputParser[T]) Parse(ctx context.Context, text string) (T, error) {
	var lastErr error
	for _, parser := range p.parsers {
		result, err := parser.Parse(ctx, text)
		if err == nil {
			return result, nil
		}
		lastErr = err
	}

	if lastErr == nil {
		lastErr = ErrNoParsers
	}
	var zero T
	return zero, agentErrors.Wrap(lastErr, agentErrors.KindInternal, "all parsers in chain failed")
}

// GetFormatInstructions 获取格式化指令
func (p *ChainOutputParser[T]) GetFormatInstructions() string {
	if len(p.parsers) > 0 {
		return p.parsers[0].GetFormatInstructions()
	}
	return ""
}

// GetType 获取类型
func (p *ChainOutputParser[T]) GetType() string {
	if len(p.parsers) > 0 {
		return p.parsers[0].GetType()
	}
	return "unknown"
}
