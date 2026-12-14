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
