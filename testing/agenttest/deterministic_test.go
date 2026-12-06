package agenttest_test

import (
	"context"
	"testing"
	"time"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/cache"
	"github.com/kart-io/goagent/testing/agenttest"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

func TestDeterministicClockAcrossObserveSessionAndCache(t *testing.T) {
	h := agenttest.New(t, agenttest.WithDurable())
	h.Freeze()
	t0 := h.Clock().Now()

	echoTool := tools.NewFunctionTool(
		"echo_order",
		"查询订单状态",
		`{"type":"object","properties":{"id":{"type":"string"}},"required":["id"]}`,
		func(_ context.Context, args map[string]any) (any, error) {
			return map[string]any{"id": args["id"], "status": "shipped"}, nil
		},
	)
	disp := h.NewDispatcher(tools.DispatchConfig{ReturnArgumentErrors: true}, echoTool)

	client := mocks.NewScriptedClient(
		mocks.ToolCallReply("call-echo", mocks.ToolCall("c1", "echo_order", `{"id":"A-1"}`)),
		mocks.TextReply("final", "订单 A-1 已发货"),
	)
	agent := h.BuildAgent(builder.Spec{
		Client: client,
		Tools:  disp.Tools(),
		Config: builder.AgentConfig{MaxIterations: 3},
	}, "order-agent")

	out, err := agent.AsRunnable().Invoke(h.Context(), "订单 A-1 到哪了？")
	if err != nil {
		t.Fatalf("agent invoke failed: %v", err)
	}
	if out.Result != "订单 A-1 已发货" {
		t.Fatalf("unexpected result: %v", out.Result)
	}
	h.AssertNothingReported()
	h.AssertEventType("agent_end")

	// 验证观测事件时间戳与冻结时钟完全一致。
	for _, ev := range h.Events() {
		if !ev.At.Equal(t0) {
			t.Fatalf("observe event %q timestamp=%v, want frozen %v", ev.Type, ev.At, t0)
		}
	}

	// 验证会话日志事件时间戳与冻结时钟完全一致。
	sessEvents, err := h.SessionStore().Read(h.Context(), h.Scope().SessionID(), 0)
	if err != nil || len(sessEvents) == 0 {
		t.Fatalf("expected non-empty session events, got len=%d err=%v", len(sessEvents), err)
	}
	for _, ev := range sessEvents {
		if !ev.Time.Equal(t0.UTC()) {
			t.Fatalf("session event %q time=%v, want frozen %v", ev.Type, ev.Time, t0.UTC())
		}
	}

	// 验证 SimpleCache 通过 WithClock 响应 Travel 而无需 time.Sleep。
	c := cache.NewSimpleCache(5*time.Minute, cache.WithoutBackgroundCleanup(), cache.WithClock(h.Clock().Now))
	defer c.Close()
	if err := c.Set(h.Context(), "k1", "v1", 5*time.Minute); err != nil {
		t.Fatalf("cache set failed: %v", err)
	}
	if _, err := c.Get(h.Context(), "k1"); err != nil {
		t.Fatalf("expected cache hit before travel, got %v", err)
	}
	h.Travel(6 * time.Minute)
	if _, err := c.Get(h.Context(), "k1"); err == nil {
		t.Fatal("expected cache miss after traveling past TTL")
	}
}
