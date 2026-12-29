package codec

import (
	"fmt"
	"math"
	"reflect"
	"strconv"
	"strings"

	"github.com/go-viper/mapstructure/v2"

	"github.com/kart-io/goagent/codec/json"
)

// Convert 把 map、切片等通用值按 json 标签转换到 out（须为非 nil 指针），不经过 JSON 编码。
// 转换是弱类型的：字符串数字、整数布尔等自动转换，适合插件、动态配置传来的 map[string]any。
// 与 JSON 一致，json:"-" 的字段不赋值，数字超出目标整数类型的范围时报错；小数转整数时截断。
// 没有 json 名的嵌入结构体按 JSON 规则展平，外层同名字段优先；多个嵌入结构体含同名字段时都会赋值。
func Convert(in, out any) error {
	dec, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		Result:           out,
		TagName:          "json",
		WeaklyTypedInput: true,
		DecodeHook:       mapstructure.DecodeHookFuncValue(convertHook),
	})
	if err != nil {
		return err
	}
	return dec.Decode(in)
}

func convertHook(from, to reflect.Value) (any, error) {
	if err := checkIntegerRange(from, to); err != nil {
		return nil, err
	}
	if in := indirect(from); in.Kind() == reflect.Map && to.Kind() == reflect.Struct {
		if err := convertEmbedded(in, to); err != nil {
			return nil, err
		}
	}
	return dropDashKey(from, to)
}

// convertEmbedded 把 in 中外层没有的键转换到 to 的无名嵌入结构体。不用 mapstructure 的 Squash：
// 它会把带 json 名的嵌入字段也展平，并跳过空指针。
func convertEmbedded(in, to reflect.Value) error {
	var rest map[string]any
	for f, field := range to.Fields() {
		if !flattened(f) {
			continue
		}
		if rest == nil {
			rest = withoutOwnKeys(in, to.Type())
		}
		if !hasAnyKey(rest, f.Type, map[reflect.Type]bool{}) {
			continue
		}
		if f.Type.Kind() == reflect.Pointer {
			if field.IsNil() {
				if !field.CanSet() {
					return fmt.Errorf("无法给未导出类型的嵌入指针 %s 赋值", f.Type)
				}
				field.Set(reflect.New(f.Type.Elem()))
			}
			field = field.Elem()
		}
		// 未导出类型的嵌入字段不能取地址，经副本转换后只写回可赋值的字段。
		buf := reflect.New(field.Type())
		copySettable(buf.Elem(), field)
		if err := Convert(rest, buf.Interface()); err != nil {
			return err
		}
		copySettable(field, buf.Elem())
	}
	return nil
}

// flattened 报告 f 是否为没有 json 名的嵌入结构体（或其指针）。
func flattened(f reflect.StructField) bool {
	t := f.Type
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	tag := f.Tag.Get("json")
	return f.Anonymous && t.Kind() == reflect.Struct && (tag == "" || tag[0] == ',')
}

// jsonName 返回 f 在 JSON 中的字段名；不参与编解码的字段返回空。
func jsonName(f reflect.StructField) string {
	tag := f.Tag.Get("json")
	if tag == "-" || !f.IsExported() {
		return ""
	}
	if name, _, _ := strings.Cut(tag, ","); name != "" {
		return name
	}
	return f.Name
}

// withoutOwnKeys 返回 in 中不属于结构体 t 直接字段的字符串键；键名与 mapstructure 一样忽略大小写。
func withoutOwnKeys(in reflect.Value, t reflect.Type) map[string]any {
	rest := make(map[string]any, in.Len())
	for iter := in.MapRange(); iter.Next(); {
		key := indirect(iter.Key())
		if key.Kind() != reflect.String {
			continue
		}
		own := false
		for f := range t.Fields() {
			own = own || !flattened(f) && strings.EqualFold(jsonName(f), key.String())
		}
		if !own {
			rest[key.String()] = iter.Value().Interface()
		}
	}
	return rest
}

// hasAnyKey 报告 in 是否含嵌入结构体 t（及其内层无名嵌入）的字段；没有时空指针保持为空，与 JSON 一致。
func hasAnyKey(in map[string]any, t reflect.Type, seen map[reflect.Type]bool) bool {
	if t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	for f := range t.Fields() {
		if flattened(f) {
			if hasAnyKey(in, f.Type, seen) {
				return true
			}
			continue
		}
		for key := range in {
			if name := jsonName(f); name != "" && strings.EqualFold(name, key) {
				return true
			}
		}
	}
	return false
}

// copySettable 复制导出字段，以及未导出的嵌入结构体中的导出字段。
func copySettable(dst, src reflect.Value) {
	for f, field := range src.Fields() {
		switch to := dst.FieldByIndex(f.Index); {
		case f.IsExported():
			to.Set(field)
		case f.Anonymous && field.Kind() == reflect.Struct:
			copySettable(to, field)
		}
	}
}

// checkIntegerRange 在数字解到装不下它的整数类型时报错：mapstructure 只检查字符串，数字直接回绕。
func checkIntegerRange(from, to reflect.Value) error {
	if !to.CanInt() && !to.CanUint() {
		return nil
	}
	in := indirect(from)
	overflow := false
	switch {
	case in.CanInt():
		n := in.Int()
		overflow = to.CanInt() && to.OverflowInt(n) || to.CanUint() && (n < 0 || to.OverflowUint(uint64(n)))
	case in.CanUint():
		n := in.Uint()
		overflow = to.CanInt() && (n > math.MaxInt64 || to.OverflowInt(int64(n))) || to.CanUint() && to.OverflowUint(n)
	case in.CanFloat():
		lower, upper := 0.0, math.Ldexp(1, to.Type().Bits())
		if to.CanInt() {
			upper /= 2
			lower = -upper
		}
		n := math.Trunc(in.Float())
		overflow = !(n >= lower && n < upper) // 取反写法使 NaN 也判为超出
	case in.IsValid() && in.Type() == reflect.TypeFor[json.Number]():
		// 语法错误与超出 64 位由 mapstructure 报错，这里只补目标更窄时的检查。
		if to.CanInt() {
			n, err := strconv.ParseInt(in.String(), 10, 64)
			overflow = err == nil && to.OverflowInt(n)
		} else {
			n, err := strconv.ParseUint(in.String(), 10, 64)
			overflow = err == nil && to.OverflowUint(n)
		}
	}
	if overflow {
		return fmt.Errorf("数字 %v 超出 %s 的范围", in, to.Type())
	}
	return nil
}

// dropDashKey 在 map 解到含 json:"-" 字段的结构体前去掉键 "-"：mapstructure 把标签 "-" 当作字段名。
// 与 mapstructure 一样接受指向 map 的指针和 map[any]any。
func dropDashKey(from, to reflect.Value) (any, error) {
	in := indirect(from)
	if in.Kind() != reflect.Map || to.Kind() != reflect.Struct || !hasDashField(to.Type()) {
		return from.Interface(), nil
	}
	kept := reflect.MakeMapWithSize(in.Type(), in.Len())
	for iter := in.MapRange(); iter.Next(); {
		if key := indirect(iter.Key()); key.Kind() != reflect.String || key.String() != "-" {
			kept.SetMapIndex(iter.Key(), iter.Value())
		}
	}
	return kept.Interface(), nil
}

// indirect 取指针与接口最终指向的值；空指针、空接口返回零 Value。
func indirect(v reflect.Value) reflect.Value {
	for v.Kind() == reflect.Pointer || v.Kind() == reflect.Interface {
		v = v.Elem()
	}
	return v
}

func hasDashField(t reflect.Type) bool {
	for f := range t.Fields() {
		if f.Tag.Get("json") == "-" {
			return true
		}
	}
	return false
}
