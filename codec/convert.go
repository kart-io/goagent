package codec

import (
	"fmt"
	"math"
	"reflect"
	"strconv"

	"github.com/go-viper/mapstructure/v2"

	"github.com/kart-io/goagent/codec/json"
)

// Convert 把 map、切片等通用值按 json 标签转换到 out（须为非 nil 指针），不经过 JSON 编码。
// 转换是弱类型的：字符串数字、整数布尔等自动转换，适合插件、动态配置传来的 map[string]any。
// 与 JSON 一致，json:"-" 的字段不赋值，数字超出目标整数类型的范围时报错；小数转整数时截断。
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
	return dropDashKey(from, to)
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
