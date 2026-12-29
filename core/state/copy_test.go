package state

import (
	"math"
	"math/big"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type orderFacts struct {
	ID     string
	Amount any
	Tags   map[string][]string
	Next   *orderFacts
	note   string
	Secret string `json:"-"`
}

// 单元值按原类型复制：任意位置的大整数、未导出字段、不参与 JSON 的字段与 NaN 都不变。
func TestStateCellCloneKeepsValueExactly(t *testing.T) {
	const id int64 = 9007199254740993 // 2^53+1，float64 无法表示
	for name, value := range map[string]any{
		"对象列表":  []map[string]any{{"订单号": id}},
		"结构体":   orderFacts{ID: "A-42", Amount: id, note: "加急", Secret: "内部编号"},
		"结构体指针": &orderFacts{ID: "A-42", Amount: []int64{id}, note: "加急"},
		"具名映射":  map[int64]any{id: [2]any{id, "已付款"}},
		"时间":    time.Date(2026, 12, 3, 12, 0, 0, 5, time.FixedZone("北京", 8*3600)),
		"空指针":   (*orderFacts)(nil),
	} {
		t.Run(name, func(t *testing.T) {
			require.Equal(t, value, StateCell{Value: value}.Clone().Value)
		})
	}
	nan := StateCell{Value: map[string]float64{"汇率": math.NaN()}}.Clone().Value.(map[string]float64)
	require.True(t, math.IsNaN(nan["汇率"]))
}

func TestStateCellCloneIsIndependent(t *testing.T) {
	in := &orderFacts{Tags: map[string][]string{"状态": {"待付款"}}, Amount: []map[string]any{{"数量": 1}}}
	in.Next = in
	ch := make(chan int)
	mixed := map[string]any{"通道": ch, "明细": []int64{1}}
	total := big.NewInt(100)

	out := StateCell{Value: in}.Clone().Value.(*orderFacts)
	require.Same(t, out, out.Next, "循环引用在副本内闭合")
	out.Tags["状态"][0] = "已付款"
	out.Amount.([]map[string]any)[0]["数量"] = 2
	require.Equal(t, "待付款", in.Tags["状态"][0])
	require.Equal(t, 1, in.Amount.([]map[string]any)[0]["数量"])

	copied := StateCell{Value: mixed}.Clone().Value.(map[string]any)
	copied["明细"].([]int64)[0] = 9
	require.Equal(t, ch, copied["通道"])
	require.Equal(t, int64(1), mixed["明细"].([]int64)[0])

	// 内容在未导出字段里的类型经自身的 JSON 编码复制。
	clone := StateCell{Value: total}.Clone().Value.(*big.Int)
	clone.Bits()[0] = 7
	require.Equal(t, "100", total.String())
}
