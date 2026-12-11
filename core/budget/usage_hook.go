package budget

import (
	"context"
	"time"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

// UsageEvent contains one attempt's evidence and an optional cumulative ledger
// snapshot. Statistics may include concurrent attempts: never sum its snapshots.
type UsageEvent struct {
	Model           usage.ModelEvidence
	Statistics      AttributionReport
	HasStatistics   bool
	StatisticsError error
	ErrorKind       string
}

// UsageHook is a read-only notification, including failures and replay. It must
// support concurrent calls and return promptly. Panics cannot fail execution.
type (
	UsageHook           func(context.Context, UsageEvent)
	usageHookKey        struct{}
	usageHookBinding    struct{ hook UsageHook }
	usageHookTimeoutKey struct{}
)

// WithUsageHookTimeout sets how long NotifyUsage may spend on one statistics
// query plus hook call; children inherit it. 0 selects constants.DefaultUsageHookTimeout
// and negative values are rejected. It cannot mean unlimited: the call runs on
// a context detached from execution cancellation, so a hung hook would never
// be released.
func WithUsageHookTimeout(ctx context.Context, d time.Duration) (context.Context, error) {
	if d < 0 {
		return ctx, agentErrors.Newf(agentErrors.KindInvalidInput, "usage hook timeout must not be negative")
	}
	return context.WithValue(ctx, usageHookTimeoutKey{}, d), nil
}

func usageHookTimeout(ctx context.Context) time.Duration {
	d, _ := ctx.Value(usageHookTimeoutKey{}).(time.Duration)
	if d <= 0 {
		return constants.DefaultUsageHookTimeout
	}
	return d
}

// WithUsageHook binds the single inherited usage sink. A child may replace it;
// nil explicitly clears it. It does not replace an Observer or create a ledger.
func WithUsageHook(ctx context.Context, hook UsageHook) context.Context {
	return context.WithValue(ctx, usageHookKey{}, usageHookBinding{hook: hook})
}

func usageHookFrom(ctx context.Context) UsageHook {
	if ctx == nil {
		return nil
	}
	if b, ok := ctx.Value(usageHookKey{}).(usageHookBinding); ok {
		return b.hook
	}
	if view, ok := execscope.Find[interface{ UsageHook() UsageHook }](ctx); ok {
		return view.UsageHook()
	}
	return nil
}

// HasUsageHook reports whether usage notifications have an active sink.
func HasUsageHook(ctx context.Context) bool {
	return usageHookFrom(ctx) != nil
}

// NotifyUsage delivers a copy after accounting, outside ledger locks. The
// statistics query and callback get a context bounded by WithUsageHookTimeout and detached from execution
// cancellation so completed usage can still be observed after cancellation.
// Hook/query failures never change the business outcome. Hooks are not durable
// delivery: reconcile projections from Attribution using attempt keys/revisions.
func NotifyUsage(ctx context.Context, model usage.ModelEvidence, errorKind string) {
	hook := usageHookFrom(ctx)
	if hook == nil {
		return
	}
	defer func() { _ = recover() }()
	callCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), usageHookTimeout(ctx))
	defer cancel()
	event := UsageEvent{Model: model, ErrorKind: errorKind}
	if c, ok := FromContext(ctx); ok {
		event.Statistics, event.StatisticsError = usageStatistics(callCtx, c)
		event.HasStatistics = event.StatisticsError == nil
	}
	hook(callCtx, event)
}

func usageStatistics(ctx context.Context, c *Controller) (report AttributionReport, err error) {
	defer func() {
		if recover() != nil {
			report = AttributionReport{}
			err = agentErrors.Newf(agentErrors.KindInternal, "usage statistics query panicked")
		}
	}()
	return c.Attribution(ctx)
}
