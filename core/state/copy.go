package state

import (
	"reflect"
	"time"

	"github.com/kart-io/goagent/codec/json"
)

var timeType = reflect.TypeFor[time.Time]()

// deepCopyValue 按原类型深拷贝 map、切片、指针、数组与结构体的导出字段，不改变任何值。
// 通道、函数等无法拷贝的值，以及未导出字段引用的数据，与原值共享。
func deepCopyValue(v any) any {
	if v == nil {
		return nil
	}
	return (&copier{seen: make(map[visit]reflect.Value)}).any(reflect.ValueOf(v)).Interface()
}

// visit 标识已拷贝过的引用，使循环引用在副本内闭合而不是无限递归。
type visit struct {
	ptr uintptr
	len int
	typ reflect.Type
}

type copier struct{ seen map[visit]reflect.Value }

// any 拷贝接口中的动态值。这几种常用类型的 nil 拷贝成空值，绑定到工具参数时编码为 [] 或 {} 而不是 null。
func (c *copier) any(v reflect.Value) reflect.Value {
	switch v.Interface().(type) {
	case map[string]any:
		if v.IsNil() {
			return reflect.MakeMap(v.Type())
		}
	case []any, []string, []int, []float64:
		if v.IsNil() {
			return reflect.MakeSlice(v.Type(), 0, 0)
		}
	}
	return c.value(v)
}

func (c *copier) value(v reflect.Value) reflect.Value {
	t := v.Type()
	switch v.Kind() {
	case reflect.Interface:
		if v.IsNil() {
			return v
		}
		out := reflect.New(t).Elem()
		out.Set(c.any(v.Elem()))
		return out
	case reflect.Pointer, reflect.Map, reflect.Slice:
		if v.IsNil() {
			return v
		}
		key := visit{ptr: v.Pointer(), typ: t}
		if v.Kind() != reflect.Pointer {
			key.len = v.Len()
		}
		if out, ok := c.seen[key]; ok {
			return out
		}
		return c.reference(key, v)
	case reflect.Array:
		out := reflect.New(t).Elem()
		for i := range v.Len() {
			out.Index(i).Set(c.value(v.Index(i)))
		}
		return out
	case reflect.Struct:
		return c.structure(v)
	default:
		return v
	}
}

// reference 先登记副本再拷贝内容，内容中指回自身的引用才能取到副本。
func (c *copier) reference(key visit, v reflect.Value) reflect.Value {
	t := v.Type()
	switch v.Kind() {
	case reflect.Pointer:
		out := reflect.New(t.Elem())
		if out.Type() != t {
			out = out.Convert(t)
		}
		c.seen[key] = out
		out.Elem().Set(c.value(v.Elem()))
		return out
	case reflect.Map:
		out := reflect.MakeMapWithSize(t, v.Len())
		c.seen[key] = out
		for it := v.MapRange(); it.Next(); {
			out.SetMapIndex(it.Key(), c.value(it.Value()))
		}
		return out
	default:
		out := reflect.MakeSlice(t, v.Len(), v.Len())
		c.seen[key] = out
		for i := range v.Len() {
			out.Index(i).Set(c.value(v.Index(i)))
		}
		return out
	}
}

func (c *copier) structure(v reflect.Value) reflect.Value {
	t := v.Type()
	if t == timeType {
		return v
	}
	out := reflect.New(t).Elem()
	out.Set(v)
	hidden := false
	for i := range t.NumField() {
		if !t.Field(i).IsExported() {
			hidden = true
			continue
		}
		out.Field(i).Set(c.value(v.Field(i)))
	}
	if !hidden {
		return out
	}
	// 反射够不到未导出字段引用的数据；类型自身的 JSON 编码能完整还原时（例如 big.Int）改用它，不与原值共享。
	if decoded := reflect.New(t); roundTrip(v, decoded) && reflect.DeepEqual(decoded.Elem().Interface(), v.Interface()) {
		return decoded.Elem()
	}
	return out
}

func roundTrip(v, into reflect.Value) bool {
	// 取地址后编码，指针接收者的 MarshalJSON 才会生效。
	src := reflect.New(v.Type())
	src.Elem().Set(v)
	data, err := json.Marshal(src.Interface())
	return err == nil && json.Unmarshal(data, into.Interface()) == nil
}
