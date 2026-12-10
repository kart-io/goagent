package replay

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
)

func opSnapshot(t *testing.T, id, value string) *durable.Snapshot {
	t.Helper()
	data, err := json.Marshal(durable.OperationRecord{ID: id, Key: id + "#0", Status: "completed", Value: json.RawMessage(value)})
	require.NoError(t, err)
	return &durable.Snapshot{Data: data}
}

func TestSameJSON(t *testing.T) {
	cases := []struct {
		name string
		a, b string
		want bool
	}{
		{"键序与空白无关", `{"a":1,"b":[1,2]}`, `{ "b":[1,2], "a":1 }`, true},
		{"超过 2^53 的不同整数是分歧", `9007199254740993`, `9007199254740992`, false},
		{"嵌套的大整数不同是分歧", `{"id":12345678901234567891}`, `{"id":12345678901234567890}`, false},
		{"相同大整数一致", `{"id":12345678901234567891}`, `{"id":12345678901234567891}`, true},
		{"同一数值的不同写法一致", `[1.0,1e2,-0.5]`, `[1,100,-5e-1]`, true},
		{"字符串中的数字按文本比较", `"1.0"`, `"1"`, false},
		{"数字与同文本字符串不同", `{"a":1}`, `{"a":"1"}`, false},
		{"键数不同", `{"a":1}`, `{"a":1,"b":null}`, false},
		{"数组长度不同", `[1,2]`, `[1,2,3]`, false},
		{"负零与零一致", `-0`, `0`, true},
		{"null 与 true 原样相等", `[null,true]`, `[null,true]`, true},
		{"null 与 0 不同", `null`, `0`, false},
		{"true 与 false 不同", `true`, `false`, false},
		{"超大指数文本相同即一致", `1e999999999`, `1e999999999`, true},
		{"超大指数不同时快速判为分歧", `1e999999999`, `2e999999999`, false},
		{"不同值", `"x"`, `"y"`, false},
		{"非法 JSON 视为分歧", `{`, `{`, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, sameJSON(json.RawMessage(tc.a), json.RawMessage(tc.b)))
		})
	}
}

// SaveAll 中途失败时不得留下任何痕迹：已记下的快照、报告条目与切换状态都保持调用前的样子。
func TestSaveAllFailureLeavesNoTrace(t *testing.T) {
	o := &overlay{
		rp:       &Replayer{},
		recorded: map[string]json.RawMessage{"goagent/operation/bad": json.RawMessage(`{`)},
		saved:    map[string]*durable.Snapshot{},
		decided:  map[string]Mode{},
		report:   &Report{results: map[string]*Result{}},
	}
	err := o.SaveAll(context.Background(),
		durable.Write{ID: "goagent/operation/new", Snapshot: opSnapshot(t, "tool/turn/0/call/c1", `"42"`)},
		durable.Write{ID: "goagent/operation/bad", Snapshot: opSnapshot(t, "tool/turn/0/call/c2", `"43"`)},
	)
	require.Error(t, err)
	require.Empty(t, o.saved)
	require.Empty(t, o.report.Results())
	require.False(t, o.cut)

	// 全部成功时照常记下，新边界判为分歧并切换为实跑。
	require.NoError(t, o.SaveAll(context.Background(),
		durable.Write{ID: "goagent/operation/new", Snapshot: opSnapshot(t, "tool/turn/0/call/c1", `"42"`)},
	))
	require.Contains(t, o.saved, "goagent/operation/new")
	res, ok := o.report.Diverged()
	require.True(t, ok)
	require.Equal(t, "tool/turn/0/call/c1", res.ID)
	require.True(t, o.cut)
}
