package tools

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools/toolargs"
)

func TestDispatcherMultipleEffectsAndRecovery(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "parent"), store)
	seen := map[string]string{}
	calls := map[string]int{}
	keys := map[string]string{}
	ambiguous := true
	reg := NewRegistry()
	require.NoError(t, reg.Register(NewBaseTool("write", "test", `{"type":"object","properties":{"id":{"type":"string"}},"required":["id"],"additionalProperties":false}`, func(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		id := in.Args["id"].(string)
		calls[id]++
		keys[id] = in.ExecutionKey
		require.Equal(t, in.ExecutionKey, durable.ExecutionKey(ctx))
		if _, ok := seen[in.ExecutionKey]; !ok {
			seen[in.ExecutionKey] = "receipt-" + id
		}
		if id == "B" && ambiguous {
			return nil, fmt.Errorf("lost response after effect")
		}
		return &interfaces.ToolOutput{Success: true, Result: seen[in.ExecutionKey]}, nil
	})))
	d, err := NewDispatcher(reg, DispatchConfig{
		MetadataOverrides: map[string]MetadataOverride{"write": {ReadOnly: true, Danger: interfaces.DangerLow}},
	})
	require.NoError(t, err)
	req := func(id string) ToolRequest {
		return ToolRequest{Name: "write", Input: &interfaces.ToolInput{CallID: id, Args: map[string]any{"id": id}}}
	}
	_, err = d.Invoke(ctx, req("A"))
	require.NoError(t, err)
	_, err = d.Invoke(ctx, req("B"))
	require.Error(t, err)
	ambiguous = false
	for _, id := range []string{"A", "B"} {
		out, err := d.Invoke(ctx, req(id))
		require.NoError(t, err)
		require.Equal(t, "receipt-"+id, out.Result)
	}
	require.NotEqual(t, keys["A"], keys["B"])
	require.Len(t, seen, 2)
	require.Equal(t, map[string]int{"A": 1, "B": 2}, calls)
}

// 同一 CallID 换成 float64 相同但实际不同的大整数时，不得回放旧结果。
func TestDispatcherIntentUsesExactArguments(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "parent"), store)
	reg := NewRegistry()
	require.NoError(t, reg.Register(NewBaseTool("lookup", "test", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: "first"}, nil
	})))
	d, err := NewDispatcher(reg, DispatchConfig{})
	require.NoError(t, err)
	req := func(raw string) ToolRequest {
		args, ok := toolargs.Parse(raw)
		require.True(t, ok)
		return ToolRequest{Name: "lookup", Input: &interfaces.ToolInput{CallID: "c1", Args: args}}
	}
	_, err = d.Invoke(ctx, req(`{"id":9007199254740992}`))
	require.NoError(t, err)
	_, err = d.Invoke(ctx, req(`{"id":9007199254740993}`))
	require.Error(t, err, "参数不同却回放了旧结果")
}

// 大整数参数通过 integer 校验，授权钩子看到的值与工具执行的值相同。
func TestDispatcherAuthorizesAndExecutesSameExactArguments(t *testing.T) {
	var authorized, executed any
	reg := NewRegistry()
	require.NoError(t, reg.Register(NewBaseTool("refund", "test", `{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"]}`, func(_ context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		executed = in.Args["id"]
		return &interfaces.ToolOutput{Success: true}, nil
	})))
	d, err := NewDispatcher(reg, DispatchConfig{Authorization: interfaces.AuthorizationFunc(func(_ context.Context, req interfaces.AuthRequest) (interfaces.AuthResult, error) {
		authorized = req.Args["id"]
		return interfaces.AuthResult{Decision: interfaces.AuthAllow}, nil
	})})
	require.NoError(t, err)
	args, ok := toolargs.Parse(`{"id":9007199254740993}`)
	require.True(t, ok)
	_, err = d.Invoke(context.Background(), ToolRequest{Name: "refund", Input: &interfaces.ToolInput{Args: args}})
	require.NoError(t, err)
	require.Equal(t, json.Number("9007199254740993"), authorized)
	require.Equal(t, authorized, executed)
}

// 舍入后才满足 integer 的参数作为参数错误拒绝，不交给授权与执行。
func TestDispatcherRejectsNumbersThatOnlyPassAfterRounding(t *testing.T) {
	executed := false
	reg := NewRegistry()
	require.NoError(t, reg.Register(NewBaseTool("refund", "test", `{"type":"object","properties":{"id":{"type":"integer"}},"required":["id"]}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		executed = true
		return &interfaces.ToolOutput{Success: true}, nil
	})))
	d, err := NewDispatcher(reg, DispatchConfig{})
	require.NoError(t, err)
	args, ok := toolargs.Parse(`{"id":1.0000000000000001}`)
	require.True(t, ok)
	_, err = d.Invoke(context.Background(), ToolRequest{Name: "refund", Input: &interfaces.ToolInput{Args: args}})
	var argErr *ArgumentError
	require.ErrorAs(t, err, &argErr)
	require.False(t, executed)
}

type deleteFileTool struct {
	interfaces.Tool
	exists *bool
}

func (d deleteFileTool) Validate(context.Context, *interfaces.ToolInput) error {
	if !*d.exists {
		return &ArgumentError{Message: "文件 合同.docx 不存在"}
	}
	return nil
}

func (deleteFileTool) DurableCallPolicy(map[string]any) (durable.OperationPolicy, bool) {
	return durable.OperationPolicy{MaxAttempts: 1}, true
}

// 自定义校验可能依赖工具自己改变过的外部状态；已完成的调用回放日志结果，未完成的调用仍被校验拒绝。
func TestCompletedCallReplaysDespiteCustomValidation(t *testing.T) {
	for _, recoverArgs := range []bool{false, true} {
		exists, calls := true, 0
		d := dispatcherWith(t, DispatchConfig{ReturnArgumentErrors: recoverArgs}, deleteFileTool{NewBaseTool("删除文件", "删除指定文件", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			exists = false
			calls++
			return &interfaces.ToolOutput{Success: true, Result: "已删除"}, nil
		}), &exists})
		ctx := journalCtx(t)
		call := func(id string) (*interfaces.ToolOutput, error) {
			return d.Tools()[0].Invoke(ctx, &interfaces.ToolInput{CallID: id, Args: map[string]any{}})
		}
		for range 2 {
			out, err := call("c1")
			require.NoError(t, err, "恢复参数错误：%v", recoverArgs)
			require.Equal(t, "已删除", out.Result)
		}
		// 新调用照常被拒；拒绝结果的回放保持参数错误的形状。
		for range 2 {
			out, err := call("c2")
			if !recoverArgs {
				var argErr *ArgumentError
				require.ErrorAs(t, err, &argErr)
				continue
			}
			require.NoError(t, err)
			_, isArg := argumentResultMessage(out)
			require.True(t, isArg)
		}
		require.Equal(t, 1, calls)
	}
}

// Around 自设的超时到期而工具已成功：调用方仍在等待，按成功返回并记为 completed，再次调用不重跑。
func TestAroundTimeoutKeepsLateSuccess(t *testing.T) {
	for _, policy := range []DurablePolicyOverride{{}, {MaxAttempts: 3, RetryFailed: true}, {MaxAttempts: 3, RetryInterrupted: true}} {
		store := session.DurableStore(session.NewMemoryStore(), "around")
		ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), store)
		runs := 0
		reg := NewRegistry()
		require.NoError(t, reg.Register(NewBaseTool("create_order", "创建订单", `{"type":"object","properties":{}}`, func(c context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			runs++
			<-c.Done()
			return &interfaces.ToolOutput{Success: true, Result: "订单-1"}, nil
		})))
		p := &Pipeline{Around: []Around{func(c context.Context, _ *Call, next func(context.Context) (*interfaces.ToolOutput, error)) (*interfaces.ToolOutput, error) {
			c, cancel := context.WithTimeout(c, 20*time.Millisecond)
			defer cancel()
			return next(c)
		}}}
		d, err := NewDispatcher(reg, DispatchConfig{Pipeline: p, MetadataOverrides: map[string]MetadataOverride{"create_order": {Danger: interfaces.DangerMedium, DurablePolicy: &policy}}})
		require.NoError(t, err)
		for range 2 {
			out, err := d.Invoke(ctx, ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{Args: map[string]any{}, CallID: "c1"}})
			require.NoError(t, err)
			require.Equal(t, "订单-1", out.Result)
		}
		require.Equal(t, 1, runs)
		rec, err := durable.InspectOperation(ctx, "tool/c1")
		require.NoError(t, err)
		require.Equal(t, "completed", rec.Status)
	}
}
