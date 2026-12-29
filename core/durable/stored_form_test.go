package durable

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

// 落盘会压缩空白并转义 <>&；首次执行与恢复须看到相同字节，否则以步骤数据为意图的操作无法回放。
func TestRunnerStepDataSameOnResume(t *testing.T) {
	for name, tc := range map[string]struct{ initial, output string }{
		"初始数据有空白":   {`{"金额": 100}`, ""},
		"上一步输出有空白":  {`null`, `{"金额": 100}`},
		"上一步输出有尖括号": {`null`, `"甲<乙&丙"`},
	} {
		t.Run(name, func(t *testing.T) {
			store, err := NewFileStore(t.TempDir())
			require.NoError(t, err)
			var seen []string
			charged, crash := 0, true
			steps := []Step{{Name: "扣款", Run: func(ctx context.Context, in StepInput) (json.RawMessage, error) {
				seen = append(seen, string(in.Data))
				rec, err := Do(ctx, "charge", in.Data, OperationPolicy{MaxAttempts: 1}, func(context.Context) (json.RawMessage, error) {
					charged++
					return json.RawMessage(`"回执"`), nil
				})
				if err != nil {
					return nil, err
				}
				if crash {
					crash = false
					return nil, errors.New("扣款完成后步骤中断")
				}
				return rec.Value, nil
			}}}
			if tc.output != "" {
				steps = append([]Step{{Name: "取数", Run: func(context.Context, StepInput) (json.RawMessage, error) { return json.RawMessage(tc.output), nil }}}, steps...)
			}
			r := &Runner{Store: store, Version: "v1", Steps: steps}
			_, err = r.Run(context.Background(), "订单", json.RawMessage(tc.initial), "")
			require.ErrorContains(t, err, "扣款完成后步骤中断")
			_, err = r.Run(context.Background(), "订单", json.RawMessage(tc.initial), "")
			require.NoError(t, err)
			require.Equal(t, 1, charged)
			require.Len(t, seen, 2)
			require.Equal(t, seen[0], seen[1])
		})
	}
}

func TestDoValueSameOnReplay(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := WithJournal(WithExecutionKey(context.Background(), "订单"), store)
	do := func() string {
		rec, err := Do(ctx, "查询", json.RawMessage(`{}`), OperationPolicy{MaxAttempts: 1}, func(context.Context) (json.RawMessage, error) {
			return json.RawMessage(`{"备注": "甲<乙", "金额": 1.50}`), nil
		})
		require.NoError(t, err)
		return string(rec.Value)
	}
	first := do()
	require.Equal(t, first, do())
	require.Contains(t, first, `"金额":1.50`, "键序与数字写法不变")
}

func TestReconciledValueSameOnReplay(t *testing.T) {
	store, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := WithJournal(WithExecutionKey(context.Background(), "订单"), store)
	policy := OperationPolicy{MaxAttempts: 1, Reconcile: func(context.Context) (json.RawMessage, bool, error) {
		return json.RawMessage(`{"回执": "甲&乙"}`), true, nil
	}}
	run := func(context.Context) (json.RawMessage, error) { return nil, errors.New("连接中断") }
	_, err = Do(ctx, "扣款", json.RawMessage(`{}`), OperationPolicy{MaxAttempts: 1}, run)
	require.Error(t, err)
	first, err := Do(ctx, "扣款", json.RawMessage(`{}`), policy, run)
	require.NoError(t, err)
	again, err := Do(ctx, "扣款", json.RawMessage(`{}`), policy, run)
	require.NoError(t, err)
	require.Equal(t, string(first.Value), string(again.Value))
}
