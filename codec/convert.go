package codec

import (
	"reflect"

	"github.com/go-viper/mapstructure/v2"
)

// Convert 把 map、切片等通用值按 json 标签转换到 out（须为非 nil 指针），不经过 JSON 编码。
// 转换是弱类型的：字符串数字、整数布尔等自动转换，适合插件、动态配置传来的 map[string]any。
// 与 JSON 一致，json:"-" 的字段不赋值。
func Convert(in, out any) error {
	dec, err := mapstructure.NewDecoder(&mapstructure.DecoderConfig{
		Result:           out,
		TagName:          "json",
		WeaklyTypedInput: true,
		DecodeHook:       mapstructure.DecodeHookFuncValue(dropDashKey),
	})
	if err != nil {
		return err
	}
	return dec.Decode(in)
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
