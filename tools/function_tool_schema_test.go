package tools

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

func TestFunctionToolStructSchemaAndTypedArgumentError(t *testing.T) {
	type nestedFilter struct {
		Key string `json:"key"`
	}
	type queryInput struct {
		Tags   []string     `json:"tags"`
		Note   string       `json:",omitempty"`
		Filter nestedFilter `json:"filter"`
	}

	ft := NewFunctionToolBuilder("search").
		WithDescription("search").
		WithArgsSchemaFromStruct(queryInput{}).
		WithFunction(func(context.Context, map[string]any) (any, error) { return "ok", nil }).
		MustBuild()

	var schema map[string]any
	require.NoError(t, json.Unmarshal([]byte(ft.ArgsSchema()), &schema))
	props := schema["properties"].(map[string]any)
	// json:",omitempty" 不得产出空键名 ""，应回退为小写首字母字段名 "note"。
	require.NotContains(t, props, "")
	require.Contains(t, props, "note")
	// 切片字段必须带 items，嵌套结构体必须带 properties。
	tagsProp := props["tags"].(map[string]any)
	require.Equal(t, "array", tagsProp["type"])
	require.Equal(t, map[string]any{"type": "string"}, tagsProp["items"])
	filterProp := props["filter"].(map[string]any)
	require.Equal(t, "object", filterProp["type"])
	require.Contains(t, filterProp["properties"].(map[string]any), "key")

	// NewTypedFunctionTool 解包失败应返回 *ArgumentError（KindInvalidInput），供 Dispatcher 交还模型自纠。
	typed := NewTypedFunctionTool("typed_search", "typed", ft.ArgsSchema(), func(_ context.Context, in queryInput) (string, error) {
		return in.Note, nil
	})
	_, err := typed.Invoke(context.Background(), &interfaces.ToolInput{
		Args: map[string]any{"tags": "not-an-array"},
	})
	require.Error(t, err)
	var argErr *ArgumentError
	require.ErrorAs(t, err, &argErr)
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))

	// StopError 应归类为 KindRejected 且不可重试。
	stopErr := &StopError{Tool: "shell", Reason: "policy halt"}
	require.Equal(t, agentErrors.KindRejected, agentErrors.KindOf(stopErr))
	require.False(t, agentErrors.IsRetryable(stopErr))
}

type pageArgs struct {
	Limit int    `json:"limit"`
	Sort  string `json:"sort,omitempty"`
	City  int    `json:"city"`
}

type AuditArgs struct {
	Operator string `json:"operator"`
}

type leftArgs struct {
	Shared string `json:"shared"`
}

type rightArgs struct {
	Shared string `json:"shared"`
}

// 匿名嵌入字段的 Schema 与 codec/json 的解码规则一致：平铺、外层同名优先、同层重名互相抵消，
// 指针嵌入的字段可省略，带 json 名的嵌入仍是嵌套对象。
func TestStructSchemaFlattensEmbeddedFields(t *testing.T) {
	type cityArgs struct {
		pageArgs
		*AuditArgs
		leftArgs
		rightArgs
		City string `json:"city" description:"城市"`
	}
	type wrapped struct {
		Query    cityArgs `json:"query"`
		pageArgs `json:"paging"`
		Named    AuditArgs `json:"named"`
	}
	want := map[string]any{
		"type": "object",
		"properties": map[string]any{
			"city":     map[string]any{"type": "string", "description": "城市"},
			"limit":    map[string]any{"type": "integer"},
			"sort":     map[string]any{"type": "string"},
			"operator": map[string]any{"type": "string"},
		},
		"required": []any{"city", "limit"},
	}
	parse := func(v any) map[string]any {
		var schema map[string]any
		require.NoError(t, json.Unmarshal([]byte(generateJSONSchemaFromStruct(v)), &schema))
		return schema
	}
	require.Equal(t, want, parse(cityArgs{}))
	nested := parse(wrapped{})["properties"].(map[string]any)
	require.Equal(t, want, nested["query"])
	require.NotContains(t, nested, "limit")

	// 按 Schema 传参，工具收到的就是所传的值。
	var got cityArgs
	tool := NewTypedFunctionTool("查询城市", "分页查询城市", generateJSONSchemaFromStruct(cityArgs{}), func(_ context.Context, in cityArgs) (string, error) {
		got = in
		return "完成", nil
	})
	_, err := dispatcherWith(t, DispatchConfig{}, tool).Invoke(context.Background(), ToolRequest{Name: "查询城市", Input: &interfaces.ToolInput{Args: map[string]any{"city": "上海", "limit": 5, "operator": "王芳"}}})
	require.NoError(t, err)
	require.Equal(t, "上海", got.City)
	require.Equal(t, 5, got.Limit)
	require.Equal(t, "王芳", got.Operator)
}

// any 字段接受任意 JSON 值，Schema 不写 type。
func TestStructSchemaLeavesInterfaceFieldsUntyped(t *testing.T) {
	type attribute struct {
		Value  any   `json:"value" description:"属性值"`
		Values []any `json:"values,omitempty"`
	}
	tool := NewFunctionToolBuilder("设置属性").WithArgsSchemaFromStruct(attribute{}).
		WithFunction(func(_ context.Context, args map[string]any) (any, error) { return args["value"], nil }).MustBuild()
	d := dispatcherWith(t, DispatchConfig{}, tool)
	for _, value := range []any{"上海", 3, true, map[string]any{"城市": "上海"}, []any{"浦东", 1}} {
		_, err := d.Invoke(context.Background(), ToolRequest{Name: "设置属性", Input: &interfaces.ToolInput{Args: map[string]any{"value": value, "values": []any{value}}}})
		require.NoError(t, err, "%v", value)
	}
}

// 未设 Schema 的工具按无参数处理，能通过 Dispatcher 的 Schema 检查。
func TestFunctionToolBuilderWithoutSchemaIsDispatchable(t *testing.T) {
	tool := NewFunctionToolBuilder("查询时间").WithFunction(func(context.Context, map[string]any) (any, error) { return "十点整", nil }).MustBuild()
	reg := NewRegistry()
	require.NoError(t, reg.Register(tool))
	d, err := NewDispatcher(reg, DispatchConfig{})
	require.NoError(t, err)
	out, err := d.Invoke(context.Background(), ToolRequest{Name: "查询时间", Input: &interfaces.ToolInput{Args: map[string]any{}}})
	require.NoError(t, err)
	require.Equal(t, "十点整", out.Result)
}
