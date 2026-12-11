package agenttest_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/execution"
	"github.com/kart-io/goagent/testing/agenttest"
)

func TestHarnessDeterministicBudgetDeadline(t *testing.T) {
	t.Parallel()

	base := time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)
	clk := agenttest.NewClock().FreezeAt(base)
	ctrl, err := budget.New(budget.Config{
		RootKey:           "run-clock",
		Version:           "v1",
		MaxModelRequests:  5,
		DeadlineUnixMilli: base.Add(10 * time.Second).UnixMilli(),
	}, budget.WithClock(clk))
	require.NoError(t, err)

	// 推进前未过期，可正常预留。
	require.NoError(t, ctrl.Reserve(context.Background(), "turn-1"))

	// 推进时钟越过截止时间后，无需 sleep 立即触发 DeadlineExceeded。
	clk.Travel(11 * time.Second)
	require.ErrorIs(t, ctrl.Reserve(context.Background(), "turn-2"), context.DeadlineExceeded)
}

func TestHarnessScopeAndObservationAssertions(t *testing.T) {
	t.Parallel()

	h := agenttest.New(t,
		agenttest.WithRunID("run-1"),
		agenttest.WithDurable(),
		agenttest.WithBudget(budget.Config{MaxModelRequests: 3}),
	)
	h.Freeze()
	t0 := h.Scope().Now()
	h.Travel(5 * time.Minute)
	require.Equal(t, t0.Add(5*time.Minute), h.Scope().Now())

	observe.Emit(h.Context(), observe.Event{Type: "tool_end", Path: "lookup"})
	h.AssertEventType("tool_end")
	h.AssertNoEventType("agent_error")
	require.NotNil(t, h.Journal())
}

type upstreamFault struct{ host string }

func (e *upstreamFault) Error() string { return "upstream down: " + e.host }

func TestHarnessErrorReportingAndAssertions(t *testing.T) {
	t.Parallel()

	h := agenttest.New(t)

	// 预期业务结果（NotFound、Canceled）不应被上报为系统故障。
	execution.Report(h.Context(), agentErrors.New(agentErrors.KindNotFound, "订单不存在"))
	execution.Report(h.Context(), fmt.Errorf("client left: %w", context.Canceled))
	h.AssertNothingReported()

	// 真正的系统故障应被记录，并附带调用点 location 与底层类型名。
	root := &upstreamFault{host: "api.example.com"}
	execution.Report(h.Context(), fmt.Errorf("fetching order: %w", root))
	h.AssertReported(root)
	agenttest.AssertReportedWhere(h, func(e *upstreamFault) bool {
		return e.host == "api.example.com"
	})

	reps := h.Reported()
	require.Len(t, reps, 1)
	require.Equal(t, "*agenttest_test.upstreamFault", reps[0].Type)
	require.Contains(t, reps[0].Location, "harness_test.go:")
	require.Equal(t, "internal error", agentErrors.PublicMessage(reps[0].Err))
	require.False(t, errors.Is(reps[0].Err, context.Canceled))
}
