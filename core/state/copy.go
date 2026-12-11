package state

import (
	"reflect"

	"github.com/kart-io/goagent/codec/json"
)

// deepCopyValue 对单个值进行深拷贝
func deepCopyValue(v interface{}) interface{} {
	if v == nil {
		return nil
	}

	// 对于复杂类型，使用 JSON 序列化/反序列化实现深拷贝
	switch val := v.(type) {
	case map[string]interface{}:
		// 深拷贝 map
		copied := make(map[string]interface{}, len(val))
		for k, v := range val {
			copied[k] = deepCopyValue(v)
		}
		return copied
	case []interface{}:
		// 深拷贝 slice
		copied := make([]interface{}, len(val))
		for i, v := range val {
			copied[i] = deepCopyValue(v)
		}
		return copied
	case []string:
		copied := make([]string, len(val))
		copy(copied, val)
		return copied
	case []int:
		copied := make([]int, len(val))
		copy(copied, val)
		return copied
	case []float64:
		copied := make([]float64, len(val))
		copy(copied, val)
		return copied
	case string, int, int32, int64, float32, float64, bool:
		// 基本类型直接返回（值类型，自动复制）
		return v
	default:
		// 对于其他复杂类型，用 JSON 往返深拷贝并解码回原类型：解到 interface{} 会把结构体变成 map、
		// 时间变成字符串、大整数变成 float64
		data, err := json.Marshal(v)
		if err != nil {
			// JSON 序列化失败，返回原值（浅拷贝）
			return v
		}
		copied := reflect.New(reflect.TypeOf(v))
		if err := json.Unmarshal(data, copied.Interface()); err != nil {
			// JSON 反序列化失败，返回原值
			return v
		}
		return copied.Elem().Interface()
	}
}
