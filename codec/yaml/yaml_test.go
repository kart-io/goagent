package yaml

import (
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

type yamlOut struct {
	Name    string            `json:"name"`
	Short   string            `json:"short"`
	Retries int               `json:"retries"`
	Ratio   float64           `json:"ratio"`
	Timeout time.Duration     `json:"timeout"`
	Labels  map[string]string `json:"labels"`
	Tools   []string          `json:"tools"`
	Note    string            `json:"note,omitempty"`
}

// YAML 编码先按 json 标签与框架规则得到 JSON，再转为块风格 YAML，字段保持结构体顺序。
func TestYAMLMarshalUsesJSONTagsAndRoundTrips(t *testing.T) {
	in := yamlOut{Name: "客服 <a&b>", Short: "y", Retries: 3, Ratio: 0.5, Timeout: 30 * time.Second, Labels: map[string]string{"z": "1", "a": "2"}, Tools: []string{"get_order"}}
	data, err := Marshal(in)
	require.NoError(t, err)
	text := string(data)
	require.Equal(t, []string{"name", "short", "retries", "ratio", "timeout", "labels", "tools"}, topLevelKeys(text))
	require.NotContains(t, text, "{", "输出块风格而非 JSON 流风格")
	require.NotContains(t, text, "note", "omitempty 与 JSON 一致")
	require.Contains(t, text, "timeout: 30000000000", "时长与 JSON 一致按整数纳秒")
	require.Contains(t, text, `short: "y"`, "YAML 1.1 读取方会把 y 当布尔值，须加引号")
	require.Less(t, strings.Index(text, "a: \"2\""), strings.Index(text, "z: \"1\""), "map 键排序")

	var out yamlOut
	require.NoError(t, Unmarshal(data, &out))
	require.Equal(t, in, out, "y 等字符串须加引号，往返后仍为字符串")
}

func topLevelKeys(text string) []string {
	var keys []string
	for _, line := range strings.Split(text, "\n") {
		if line != "" && line[0] != ' ' && line[0] != '-' {
			keys = append(keys, strings.SplitN(line, ":", 2)[0])
		}
	}
	return keys
}

// 编码结果对 YAML 1.1 读取方也无歧义，且能被本包读回。
func TestMarshalQuotesAmbiguousStrings(t *testing.T) {
	in := map[string]string{"a": "no", "b": "On", "c": "YES", "d": "<<", "e": "tab\there\nnext", "f": "plain", "<<": "merge-like key"}
	data, err := Marshal(in)
	require.NoError(t, err)
	text := string(data)
	for _, want := range []string{`a: "no"`, `b: "On"`, `c: "YES"`, `d: "<<"`, `"<<": merge-like key`, `e: "tab\there\nnext"`, "f: plain"} {
		require.Contains(t, text, want)
	}
	var out map[string]string
	require.NoError(t, Unmarshal(data, &out))
	require.Equal(t, in, out)
}

// 超出 int64 的整数与浮点数照常往返。
func TestMarshalLargeNumbers(t *testing.T) {
	in := map[string]any{"big": 1e20, "huge": 1e300, "neg": -12.5}
	data, err := Marshal(in)
	require.NoError(t, err)
	var out map[string]any
	require.NoError(t, Unmarshal(data, &out))
	require.Equal(t, in, out)
}

// JSON 允许而 YAML 输入不允许的控制字符也能编码并读回。
func TestMarshalControlCharacters(t *testing.T) {
	in := map[string]string{"del": "\x7f", "c1": "\u0085\u009f", "bom": "\ufeffx"}
	data, err := Marshal(in)
	require.NoError(t, err)
	var out map[string]string
	require.NoError(t, Unmarshal(data, &out))
	require.Equal(t, in, out)
}

// float64 无法精确表示的数字按原文传给 JSON 阶段；可精确表示的仍按原规则，1.0、1e3 照常解到整数字段。
func TestUnmarshalPreservesNumberPrecision(t *testing.T) {
	src := []byte("rate: 0.1234567890123456789\nbig: 123456789012345678901234567890\nanchored: &n 0.10000000000000000001\nalias: *n\nshort: .30000000000000000001\nplus: +1.00000000000000000001e+5\nlist: [12345678901234567890123]\nbase: &b {x: 1.00000000000000000001}\nmerged: {<<: *b}\n")
	var out map[string]any
	require.NoError(t, Unmarshal(src, &out, json.UseNumber))
	require.Equal(t, map[string]any{
		"rate":     json.Number("0.1234567890123456789"),
		"big":      json.Number("123456789012345678901234567890"),
		"anchored": json.Number("0.10000000000000000001"),
		"alias":    json.Number("0.10000000000000000001"),
		"short":    json.Number("0.30000000000000000001"),
		"plus":     json.Number("1.00000000000000000001e+5"),
		"list":     []any{json.Number("12345678901234567890123")},
		"base":     map[string]any{"x": json.Number("1.00000000000000000001")},
		"merged":   map[string]any{"x": json.Number("1.00000000000000000001")},
	}, out)

	var ints struct {
		A int     `json:"a"`
		B int     `json:"b"`
		C float64 `json:"c"`
	}
	require.NoError(t, Unmarshal([]byte("a: 1.0\nb: 1e3\nc: 0.1\n"), &ints))
	require.Equal(t, 1, ints.A)
	require.Equal(t, 1000, ints.B)
	require.Equal(t, 0.1, ints.C)
}

// 键按原文作字符串只作用于键本身：锚点在键上时，值处的别名仍按原类型解码；别名作键时取其目标的原文。
func TestAliasedKeysUseSourceTextWithoutChangingValues(t *testing.T) {
	for name, tc := range map[string]struct {
		src  string
		want map[string]any
	}{
		"键上的锚点在值处引用": {"端口: {&p 8080: 网页}\n默认: *p\n", map[string]any{"端口": map[string]any{"8080": "网页"}, "默认": json.Number("8080")}},
		"键上的大整数在值处引用": {"订单: {&n 123456789012345678901: 已发货}\n最新: *n\n", map[string]any{
			"订单": map[string]any{"123456789012345678901": "已发货"}, "最新": json.Number("123456789012345678901"),
		}},
		"键上的日期在值处引用": {"排班: {&d 2026-11-05: 张三}\n首日: *d\n", map[string]any{"排班": map[string]any{"2026-11-05": "张三"}, "首日": "2026-11-05"}},
		"大整数别名作键": {"编号: &n 123456789012345678901\n状态: {*n : 已发货}\n", map[string]any{
			"编号": json.Number("123456789012345678901"), "状态": map[string]any{"123456789012345678901": "已发货"},
		}},
		"布尔别名作键": {"开关: &b true\n说明: {*b : 已开启}\n", map[string]any{"开关": true, "说明": map[string]any{"true": "已开启"}}},
		"合并键不受影响": {"基础: &m {1.5: 甲}\n合并: {<<: *m, 乙: 丙}\n", map[string]any{
			"基础": map[string]any{"1.5": "甲"}, "合并": map[string]any{"1.5": "甲", "乙": "丙"},
		}},
	} {
		t.Run(name, func(t *testing.T) {
			var got map[string]any
			require.NoError(t, Unmarshal([]byte(tc.src), &got, json.UseNumber))
			require.Equal(t, tc.want, got)
		})
	}

	var v any
	require.Error(t, Unmarshal([]byte("a: &s [1]\nb: {*s : 序列}\n"), &v), "别名指向序列时不能作键")
}

func TestUnmarshalRejectsDuplicateKeyThroughAlias(t *testing.T) {
	for _, src := range []string{"姓名: &k 城市\n*k : 北京\n城市: 上海\n", "a: &x 城市\nb: &y 城市\nc: {*x : 北京, *y : 上海}\n"} {
		var v map[string]any
		require.ErrorContains(t, Unmarshal([]byte(src), &v), `"城市" already defined`, src)
	}
}

// !!binary 的内容不是 UTF-8 文本时无法经 JSON 保持原字节，须报错而不是替换成 U+FFFD。
func TestUnmarshalRejectsNonTextBinary(t *testing.T) {
	for _, src := range []string{"令牌: !!binary /w==\n", "列表: [!!binary /w==]\n", "甲: &b !!binary /w==\n乙: *b\n"} {
		var v map[string]any
		require.ErrorContains(t, Unmarshal([]byte(src), &v), "!!binary", src)
	}
	var v map[string]any
	require.NoError(t, Unmarshal([]byte("说明: !!binary 5a6i5pyN\n"), &v))
	require.Equal(t, "客服", v["说明"], "UTF-8 文本照常解码")
	require.Error(t, Unmarshal([]byte("说明: !!binary '***'\n"), &v), "非法 base64 报错")

	var raw struct {
		Data []byte `json:"data"`
	}
	require.NoError(t, Unmarshal([]byte("data: /w==\n"), &raw), "[]byte 字段直接写 base64 文本")
	require.Equal(t, []byte{0xff}, raw.Data)
}

// 仿 1:30、12:30:45 的字符串在 YAML 1.1 读取方中是六十进制数。
func TestMarshalQuotesSexagesimalStrings(t *testing.T) {
	in := map[string]string{"a": "12:30:45", "b": "1:30", "c": "-1:30.5", "d": "10:99", "e": "网址:80"}
	data, err := Marshal(in)
	require.NoError(t, err)
	require.Equal(t, "a: \"12:30:45\"\nb: \"1:30\"\nc: \"-1:30.5\"\nd: 10:99\ne: 网址:80\n", string(data))
	var out map[string]string
	require.NoError(t, Unmarshal(data, &out))
	require.Equal(t, in, out)
}

// 与底层库和 Kubernetes 一致，前导零整数按 YAML 1.1 八进制读取，文件权限 mode: 0755 得到 493。
func TestUnmarshalReadsLeadingZeroAsOctal(t *testing.T) {
	var v map[string]int
	require.NoError(t, Unmarshal([]byte("a: 0755\nb: 0o755\nc: 0800\n"), &v))
	require.Equal(t, map[string]int{"a": 493, "b": 493, "c": 800}, v)
}
