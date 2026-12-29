package adapters

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/tools"
)

// 脱敏函数原地改写嵌套字段时，审批通过后实际执行的参数不能跟着变。
func TestRedactApprovalArgsCannotChangeCallArgs(t *testing.T) {
	args := map[string]any{
		"card":  map[string]any{"no": "6222", "limit": json.Number("9007199254740993")},
		"items": []any{map[string]any{"name": "差旅报销"}},
	}
	var seen map[string]any
	a := approver{
		r: mg.Resources{ApprovalReader: func(context.Context, string) (mg.Approval, error) { return mg.Approval{}, nil }},
		redactArgs: func(_ string, copied map[string]any) map[string]any {
			require.Equal(t, args, copied, "脱敏函数应看到原值与原类型")
			copied["card"].(map[string]any)["no"] = "***"
			copied["items"].([]any)[0].(map[string]any)["name"] = "***"
			seen = copied
			return copied
		},
	}
	// 不在持久执行中，等待审批会报错；这里只关心参数是否被改动。
	_, err := a.Approve(context.Background(), tools.ApprovalRequest{Call: &tools.Call{Tool: "付款", CallID: "调用-1", Args: args}})
	require.Error(t, err)
	require.NotNil(t, seen)
	require.Equal(t, "6222", args["card"].(map[string]any)["no"])
	require.Equal(t, "差旅报销", args["items"].([]any)[0].(map[string]any)["name"])
}
