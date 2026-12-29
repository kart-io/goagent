package session

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
)

// 无法解码的快照事件每次读取都报错，不会在第二次变成旧快照或“不存在”。
func TestDurableStoreKeepsReportingCorruptSnapshot(t *testing.T) {
	ctx := context.Background()
	s := NewMemoryStore()
	d := DurableStore(s, "订单会话")
	require.NoError(t, d.Save(ctx, "退款", &durable.Snapshot{Version: "v", RunID: "退款"}))
	_, err := s.Append(ctx, "订单会话", 1, Event{Type: constants.SessionEventBoundarySnapshot, Data: json.RawMessage(`{"id":7,"snapshot":{}}`)})
	require.NoError(t, err)
	for range 2 {
		_, err = d.Load(ctx, "退款")
		require.ErrorContains(t, err, "事件 2")
	}
	require.ErrorContains(t, d.Save(ctx, "退款", &durable.Snapshot{Version: "v", RunID: "退款"}), "事件 2")
}
