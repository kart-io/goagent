package execscope

import (
	"context"
	"testing"
	"time"

	"github.com/kart-io/goagent/interfaces"
)

type stubView struct {
	clk interfaces.Clock
	id  string
}

func (s stubView) Clock() interfaces.Clock { return s.clk }
func (s stubView) RunID() string           { return s.id }

func TestWithFindAndClock(t *testing.T) {
	fixed := time.Date(2026, 12, 6, 10, 0, 0, 0, time.UTC)
	clk := interfaces.ClockFunc(func() time.Time { return fixed })

	ctx := With(context.Background(), stubView{clk: clk, id: "run-42"})

	got, ok := Find[interface{ RunID() string }](ctx)
	if !ok || got.RunID() != "run-42" {
		t.Fatalf("expected run-42, got ok=%v id=%q", ok, got)
	}
	if _, ok := Find[interface{ Missing() }](ctx); ok {
		t.Fatal("expected Missing interface lookup to fail")
	}
	if !Now(ctx).Equal(fixed) {
		t.Fatalf("expected %v, got %v", fixed, Now(ctx))
	}
}

// nilContext 用变量传入而非字面量 nil，刻意验证对 nil context 的容错。
var nilContext context.Context

func TestFallbackSystemClock(t *testing.T) {
	if _, ok := Find[interface{ RunID() string }](nilContext); ok {
		t.Fatal("nil context should not match")
	}
	before := time.Now().Add(-time.Second)
	now := Now(context.Background())
	after := time.Now().Add(time.Second)
	if now.Before(before) || now.After(after) {
		t.Fatalf("fallback clock out of range: %v", now)
	}
	// View with nil clock should also fall back to SystemClock.
	ctx := With(context.Background(), stubView{clk: nil})
	if Clock(ctx) == nil {
		t.Fatal("expected non-nil fallback clock")
	}
}
