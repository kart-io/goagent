// Package toolargs parses tool arguments produced by the model: numbers that
// float64 cannot represent are kept as json.Number, so validation,
// authorization, approval, durable intents, caching and execution all see the
// same value.
package toolargs

import (
	"fmt"
	"math"
	"math/big"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
)

// Parse parses JSON argument text and only accepts objects (null does not
// count). Numbers that float64 represents exactly are decoded as float64;
// numbers that would lose precision, such as large integers and
// high-precision decimals, are kept as json.Number to avoid acting on the
// wrong object after rounding. Numbers outside the float64 range (such as
// 1e400) are treated as invalid arguments, as with default decoding.
func Parse(raw string) (map[string]any, bool) {
	var args map[string]any
	if json.Unmarshal([]byte(raw), &args, json.UseNumber) != nil || args == nil {
		return nil, false
	}
	for k, v := range args {
		var ok bool
		if args[k], ok = restore(v); !ok {
			return nil, false
		}
	}
	return args, true
}

// ParseValue parses any JSON value with the same number rule as Parse: only
// numbers that would lose precision as float64 are kept as json.Number.
// Numbers outside the float64 range are kept as json.Number too, because the
// value is data to pass on rather than arguments to act on.
func ParseValue(raw []byte) (any, error) {
	var v any
	if err := json.Unmarshal(raw, &v, json.UseNumber); err != nil {
		return nil, err
	}
	v, _ = restore(v)
	return v, nil
}

// floatView 返回把 json.Number 换成 float64 的参数，供只认 float64 的 jsonschema 校验结构；
// 不含 json.Number 时返回 args 本身。json.Number 底层是字符串，转换失败时不能原样交给 jsonschema，
// 否则会被当作字符串通过校验。
func floatView(args map[string]any) (map[string]any, error) {
	if !hasNumber(args) {
		return args, nil
	}
	out := make(map[string]any, len(args))
	for k, v := range args {
		f, err := toFloat(v, "/"+k)
		if err != nil {
			return nil, err
		}
		out[k] = f
	}
	return out, nil
}

// Float64 returns the value of a JSON number argument, accepting float64 and
// json.Number; a json.Number is rounded to the nearest float64.
func Float64(v any) (float64, bool) {
	switch n := v.(type) {
	case float64:
		return n, true
	case json.Number:
		f, err := n.Float64()
		return f, err == nil
	}
	return 0, false
}

// Compare compares n with the decimal bound f from the schema by its literal
// text and returns -1, 0 or 1; it returns 0 when n is not a valid number.
func Compare(n json.Number, f float64) int {
	x, ok := numberRat(string(n))
	if !ok {
		return 0
	}
	return x.Cmp(schemaRat(f))
}

// IsInteger reports, by its literal text, whether n is an integer:
// 1.0000000000000001 rounds to 1 as a float64 but is not an integer.
func IsInteger(n json.Number) bool {
	x, ok := numberRat(string(n))
	return ok && x.IsInt()
}

var validNumber = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?([eE][+-]?[0-9]+)?$`)

// Schema is a compiled JSON Schema used for exact argument validation.
type Schema struct {
	resolved *jsonschema.Resolved
}

// Compile parses and resolves raw JSON Schema text into a reusable Schema.
// External $ref loaders are intentionally omitted so remote references fail closed.
func Compile(raw string) (*Schema, error) {
	var s jsonschema.Schema
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		return nil, err
	}
	r, err := s.Resolve(nil)
	if err != nil {
		return nil, err
	}
	return &Schema{resolved: r}, nil
}

// Type returns the root JSON Schema "type" keyword (for example "object"), or ""
// when unspecified.
func (s *Schema) Type() string {
	if s == nil || s.resolved == nil || s.resolved.Schema() == nil {
		return ""
	}
	return s.resolved.Schema().Type
}

// Validate validates args against s. The underlying validator only understands
// float64, so a json.Number is first converted to float64 to validate the
// structure, then checked exactly by its literal text for type integer,
// minimum, maximum, exclusiveMinimum, exclusiveMaximum and multipleOf, so that
// 1.0000000000000001 cannot bypass a constraint by rounding to 1. If a schema
// on the path of a json.Number uses any keyword outside exactKeywords (anyOf,
// patternProperties, tuple items, non-local $ref, etc.), it cannot be judged
// exactly and an error is returned directly, for the caller to hand back to
// the model for correction. Structural validation looks at the rounded value
// first, so valid values that only go out of bounds after rounding (such as
// 9007199254740993 against multipleOf 3, or 1.0000000000000001 against
// exclusiveMinimum 1) are conservatively rejected; such false rejections are
// only handed back to the model and never execute an out-of-bounds value.
func (s *Schema) Validate(args map[string]any) error {
	if s == nil || s.resolved == nil {
		return agentErrors.New(agentErrors.KindInvalidConfig, "toolargs: nil schema")
	}
	view, err := floatView(args)
	if err != nil {
		return err
	}
	if err := s.resolved.Validate(view); err != nil {
		return err
	}
	if !hasNumber(args) {
		return nil
	}
	root := s.resolved.Schema()
	return checkExact(root, root, args, "")
}

func checkExact(root, s *jsonschema.Schema, v any, path string) error {
	if s == nil || !hasNumber(v) {
		return nil
	}
	for range 32 {
		if s.Ref == "" {
			break
		}
		next := localRef(root, s.Ref)
		if next == nil || !usesOnly(s, annotationKeywords, "Ref") {
			return unchecked(path)
		}
		s = next
	}
	if s.Ref != "" || !usesOnly(s, annotationKeywords, exactKeywords...) {
		return unchecked(path)
	}
	switch t := v.(type) {
	case json.Number:
		return checkNumber(s, t, path)
	case map[string]any:
		for k, c := range t {
			sub, ok := s.Properties[k]
			if !ok {
				sub = s.AdditionalProperties
			}
			if err := checkExact(root, sub, c, path+"/"+k); err != nil {
				return err
			}
		}
	case []any:
		for i, c := range t {
			sub := s.Items
			if i < len(s.PrefixItems) {
				sub = s.PrefixItems[i]
			}
			if err := checkExact(root, sub, c, fmt.Sprintf("%s/%d", path, i)); err != nil {
				return err
			}
		}
	}
	return nil
}

func checkNumber(s *jsonschema.Schema, n json.Number, path string) error {
	x, ok := numberRat(string(n))
	if !ok {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "validating %s: invalid number %s", path, n)
	}
	types := s.Types
	if s.Type != "" {
		types = []string{s.Type}
	}
	if slices.Contains(types, "integer") && !slices.Contains(types, "number") && !x.IsInt() {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "validating %s: %s is not an integer", path, n)
	}
	bound := func(f *float64, bad func(int) bool, name string) error {
		if f != nil && bad(x.Cmp(schemaRat(*f))) {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "validating %s: %s violates %s %v", path, n, name, *f)
		}
		return nil
	}
	if err := bound(s.Minimum, func(c int) bool { return c < 0 }, "minimum"); err != nil {
		return err
	}
	if err := bound(s.Maximum, func(c int) bool { return c > 0 }, "maximum"); err != nil {
		return err
	}
	if err := bound(s.ExclusiveMinimum, func(c int) bool { return c <= 0 }, "exclusiveMinimum"); err != nil {
		return err
	}
	if err := bound(s.ExclusiveMaximum, func(c int) bool { return c >= 0 }, "exclusiveMaximum"); err != nil {
		return err
	}
	if s.MultipleOf != nil {
		if m := schemaRat(*s.MultipleOf); m.Sign() != 0 && !new(big.Rat).Quo(x, m).IsInt() {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "validating %s: %s is not a multiple of %v", path, n, *s.MultipleOf)
		}
	}
	return nil
}

// numberRat 把数字原文转成有理数。超出 float64 范围的数以 ±1e400 或 ±1e-400 代替：
// 它们与任何 float64 边界的大小关系不变，而展开 1e-1000000 这类指数要耗上毫秒级 CPU。
func numberRat(text string) (*big.Rat, bool) {
	f, _ := strconv.ParseFloat(text, 64)
	mantissa, _, _ := strings.Cut(strings.ToLower(text), "e")
	limit := ""
	switch {
	case math.IsInf(f, 0):
		limit = "1e400"
	case f == 0 && strings.ContainsAny(mantissa, "123456789"):
		limit = "1e-400"
	}
	if limit != "" {
		if !validNumber.MatchString(text) {
			return nil, false
		}
		if text[0] == '-' {
			limit = "-" + limit
		}
		text = limit
	}
	return new(big.Rat).SetString(text)
}

// schemaRat 按 schema 作者写下的十进制值比较：0.1 取 1/10，而不是 float64 0.1 的二进制近似值。
func schemaRat(f float64) *big.Rat {
	r, _ := new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 64))
	return r
}

func localRef(root *jsonschema.Schema, ref string) *jsonschema.Schema {
	if name, ok := strings.CutPrefix(ref, "#/$defs/"); ok {
		return root.Defs[name]
	}
	if name, ok := strings.CutPrefix(ref, "#/definitions/"); ok {
		return root.Definitions[name]
	}
	if ref == "#" {
		return root
	}
	return nil
}

// annotationKeywords 不约束取值，或只约束字符串、数组长度、属性名等与数字精度无关的方面；
// uniqueItems 按 float64 比较只会更严格，不会放过原文不同的重复值。
var annotationKeywords = map[string]bool{
	"ID": true, "Schema": true, "Comment": true, "Defs": true, "Definitions": true, "Anchor": true, "DynamicAnchor": true,
	"Vocabulary": true, "Title": true, "Description": true, "Default": true, "Deprecated": true, "ReadOnly": true,
	"WriteOnly": true, "Examples": true, "PropertyOrder": true, "Format": true, "ContentEncoding": true,
	"ContentMediaType": true, "Extra": true, "MinLength": true, "MaxLength": true, "Pattern": true, "MinItems": true,
	"MaxItems": true, "UniqueItems": true, "MinProperties": true, "MaxProperties": true, "Required": true,
	"DependentRequired": true, "DependencyStrings": true, "PropertyNames": true,
}

// exactKeywords 是 checkExact 按原文检查或逐层下探的关键字。
var exactKeywords = []string{
	"Type", "Types", "MultipleOf", "Minimum", "Maximum", "ExclusiveMinimum", "ExclusiveMaximum",
	"Properties", "AdditionalProperties", "PrefixItems", "Items",
}

// usesOnly 报告 s 是否只用了 allowed 与 extra 中的关键字；采用白名单，jsonschema 新增关键字时默认拒绝。
func usesOnly(s *jsonschema.Schema, allowed map[string]bool, extra ...string) bool {
	v := reflect.ValueOf(s).Elem()
	for i := range v.NumField() {
		f := v.Type().Field(i)
		if !f.IsExported() || allowed[f.Name] || slices.Contains(extra, f.Name) {
			continue
		}
		if !v.Field(i).IsZero() {
			return false
		}
	}
	return true
}

func unchecked(path string) error {
	return agentErrors.Newf(agentErrors.KindInvalidInput, "validating %s: number exceeds float64 precision and the schema here cannot be checked exactly", path)
}

// restore 把 float64 能精确表示的 json.Number 换回 float64，其余保留原文；有数字超出 float64 范围时返回 false。
func restore(v any) (any, bool) {
	switch t := v.(type) {
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return t, false
		}
		if exactFloat(string(t), f) {
			return f, true
		}
	case map[string]any:
		all := true
		for k, c := range t {
			var ok bool
			t[k], ok = restore(c)
			all = all && ok
		}
		return t, all
	case []any:
		all := true
		for i, c := range t {
			var ok bool
			t[i], ok = restore(c)
			all = all && ok
		}
		return t, all
	}
	return v, true
}

func toFloat(v any, path string) (any, error) {
	switch t := v.(type) {
	case json.Number:
		f, err := t.Float64()
		if err != nil {
			return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "validating %s: %s is not a finite float64 number", path, t)
		}
		return f, nil
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, c := range t {
			f, err := toFloat(c, path+"/"+k)
			if err != nil {
				return nil, err
			}
			out[k] = f
		}
		return out, nil
	case []any:
		out := make([]any, len(t))
		for i, c := range t {
			f, err := toFloat(c, fmt.Sprintf("%s/%d", path, i))
			if err != nil {
				return nil, err
			}
			out[i] = f
		}
		return out, nil
	}
	return v, nil
}

func hasNumber(v any) bool {
	switch t := v.(type) {
	case json.Number:
		return true
	case map[string]any:
		for _, c := range t {
			if hasNumber(c) {
				return true
			}
		}
	case []any:
		for _, c := range t {
			if hasNumber(c) {
				return true
			}
		}
	}
	return false
}

// exactFloat 报告 f 的最短十进制表示是否与 text 数值相等，即解成 float64 不丢信息。
func exactFloat(text string, f float64) bool {
	want, ok := numberRat(text)
	if !ok {
		return false
	}
	got, ok := new(big.Rat).SetString(strconv.FormatFloat(f, 'g', -1, 64))
	return ok && want.Cmp(got) == 0
}
