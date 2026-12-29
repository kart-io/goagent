package codec

import (
	"math"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

func TestConvertSkipsDashFieldForAnyMapShape(t *testing.T) {
	type target struct {
		Name   string `json:"name"`
		Secret string `json:"-"`
	}
	byPointer := map[string]any{"name": "客服", "-": "密钥"}
	pointer := &byPointer
	var held any = map[any]any{"name": "客服", "-": "密钥"}
	for _, in := range []any{&byPointer, &pointer, held, &held} {
		var out target
		require.NoError(t, Convert(in, &out))
		require.Equal(t, target{Name: "客服"}, out, "%T", in)
	}
	require.Equal(t, "密钥", byPointer["-"], "不改动输入")
}

// 数字超出目标整数类型的范围时报错，不回绕。
func TestConvertRejectsIntegerOverflow(t *testing.T) {
	type target struct {
		I8  int8    `json:"i8"`
		I64 int64   `json:"i64"`
		U8  uint8   `json:"u8"`
		U   uint    `json:"u"`
		P   *uint8  `json:"p"`
		L   []uint8 `json:"l"`
	}
	n := 300
	for _, in := range []map[string]any{
		{"i8": 300}, {"i8": uint(200)}, {"i8": 128.0}, {"i8": json.Number("300")}, {"i8": "300"}, {"i8": &n},
		{"i64": uint64(math.MaxUint64)}, {"i64": 1e30}, {"i64": math.NaN()}, {"i64": math.Inf(-1)}, {"i64": float64(math.MaxInt64)},
		{"u8": 256}, {"u8": uint16(256)}, {"u8": 256.0}, {"u8": json.Number("256")}, {"u": -1}, {"u": -1.0}, {"u": 1e30},
		{"p": 256}, {"l": []any{1, -1}},
	} {
		var out target
		require.Error(t, Convert(in, &out), "%v", in)
	}

	var out target
	require.NoError(t, Convert(map[string]any{
		"i8": -128, "i64": float64(math.MinInt64), "u8": 255.9, "u": json.Number("7"), "p": "8", "l": []any{true, 3.9},
	}, &out))
	require.Equal(t, int8(-128), out.I8)
	require.Equal(t, int64(math.MinInt64), out.I64)
	require.Equal(t, uint8(255), out.U8, "小数部分照旧截断")
	require.Equal(t, uint(7), out.U)
	require.Equal(t, uint8(8), *out.P)
	require.Equal(t, []uint8{1, 3}, out.L)
}

type BaseTool struct {
	Name    string `json:"name"`
	Retries int    `json:"retries"`
	Secret  string `json:"-"`
}

type baseLimits struct {
	Timeout int `json:"timeout"`
}

type OwnerInfo struct {
	Owner string `json:"owner"`
	*OwnerInfo
}

type NamedBase struct {
	Region string `json:"region"`
}

type embeddedConfig struct {
	BaseTool
	baseLimits
	*OwnerInfo
	NamedBase `json:"base"`
	Name      string `json:"name"`
}

// 没有 json 名的嵌入结构体展平，有名的按该名嵌套，与 JSON 解码一致。
func TestConvertFlattensEmbeddedStructsLikeJSON(t *testing.T) {
	for _, in := range []map[string]any{
		{"name": "客服", "retries": 3, "timeout": 30, "owner": "张三", "base": map[string]any{"region": "华东"}, "-": "密钥"},
		{"name": "客服", "region": "不属于外层"},
		{"NAME": "客服", "Retries": 2},
	} {
		data, err := json.Marshal(in)
		require.NoError(t, err)
		var viaJSON, out embeddedConfig
		require.NoError(t, json.Unmarshal(data, &viaJSON))
		require.NoError(t, Convert(in, &out))
		require.Equal(t, viaJSON, out)
	}

	out := embeddedConfig{BaseTool: BaseTool{Retries: 5}, baseLimits: baseLimits{Timeout: 9}, OwnerInfo: &OwnerInfo{Owner: "李四"}}
	kept := out.OwnerInfo
	require.NoError(t, Convert(map[any]any{"retries": "6", "owner": "王五"}, &out))
	require.Equal(t, 6, out.Retries)
	require.Equal(t, 9, out.Timeout, "未提供的字段保留原值")
	require.Same(t, kept, out.OwnerInfo)
	require.Equal(t, "王五", kept.Owner)

	require.Error(t, Convert(map[string]any{"retries": "三次"}, &out), "嵌入字段的转换错误照常返回")
	var unexported struct{ *baseLimits }
	require.Error(t, Convert(map[string]any{"timeout": 1}, &unexported), "未导出类型的空嵌入指针无法赋值，与 JSON 一样报错")
}
