package budget

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
)

// 持久账本以 JSON 保存，非法 UTF-8 会变成同一个替换字符，键因此合并、限额失效。
func TestDurableBudgetRejectsInvalidUTF8(t *testing.T) {
	ctx := context.Background()
	store := newFileStore(t)
	_, err := NewDurable(Config{RootKey: "运行\xff", Version: "v1"}, store)
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
	_, err = NewDurable(Config{RootKey: "运行", Version: "v1", LineageLimits: []LineageLimit{{Prefix: []string{"客服\xff"}, MaxModelRequests: 1}}}, store)
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
	_, err = NewDurablePool(PoolConfig{Key: "租户\xff"}, store)
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))

	c, err := NewDurable(Config{RootKey: "运行", Version: "v1", MaxModelRequests: 2}, store)
	require.NoError(t, err)
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(c.Reserve(ctx, "请求\xff")))
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(c.ReserveTool(ctx, "工具\xff")))
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(c.RegisterAgent(ctx, []usage.Owner{{RunID: "运行", AgentID: "客服\xff", AgentCallKey: "调用"}})))
	s, err := c.Snapshot(ctx)
	require.NoError(t, err)
	require.Equal(t, Snapshot{}, s)
}
