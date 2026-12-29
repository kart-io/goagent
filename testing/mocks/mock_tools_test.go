package mocks

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
)

// 自定义函数可以按调用次数决定结果，例如“第一次失败、第二次成功”。
func TestMockToolExecutorCallbackCanReadCallCount(t *testing.T) {
	e := NewMockToolExecutor()
	e.SetExecuteFunc(func(context.Context, []interfaces.Tool, []map[string]interface{}) ([]interface{}, error) {
		if e.GetExecuteCalls() == 1 {
			return nil, errors.New("库存服务超时")
		}
		return []interface{}{"有货"}, nil
	})
	finishes(t, func() {
		_, err := e.ExecuteParallel(t.Context(), nil, nil)
		require.EqualError(t, err, "库存服务超时")
		got, err := e.ExecuteParallel(t.Context(), nil, nil)
		require.NoError(t, err)
		require.Equal(t, []interface{}{"有货"}, got)
	})
}
