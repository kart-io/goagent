package durable_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
)

func TestDoMigrateIntentAcceptsAndUpgradesCompletedRecord(t *testing.T) {
	ctx := context.Background()
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	jctx := durable.WithJournal(durable.WithExecutionKey(ctx, "run-1"), store)

	oldIntent := json.RawMessage(`{"prompt":"v1"}`)
	newIntent := json.RawMessage(`{"prompt":"v2"}`)
	calls := 0
	rec, err := durable.Do(jctx, "op", oldIntent, durable.OperationPolicy{}, func(context.Context) (json.RawMessage, error) {
		calls++
		return json.RawMessage(`{"answer":"ok"}`), nil
	})
	require.NoError(t, err)
	require.False(t, rec.Replayed)
	require.Equal(t, 1, calls)

	// Without MigrateIntent, new intent is refused.
	_, err = durable.Do(jctx, "op", newIntent, durable.OperationPolicy{}, func(context.Context) (json.RawMessage, error) {
		calls++
		return json.RawMessage(`{"answer":"new"}`), nil
	})
	require.ErrorIs(t, err, agentErrors.ErrOperationIntentChanged)
	require.Equal(t, 1, calls)

	// With MigrateIntent rejecting, still refused.
	_, err = durable.Do(jctx, "op", newIntent, durable.OperationPolicy{
		MigrateIntent: func(_ context.Context, stored durable.OperationRecord, newHash string) (bool, error) {
			require.Equal(t, durable.IntentHash(oldIntent), stored.InputHash)
			require.Equal(t, durable.IntentHash(newIntent), newHash)
			return false, nil
		},
	}, func(context.Context) (json.RawMessage, error) {
		calls++
		return json.RawMessage(`{"answer":"new"}`), nil
	})
	require.ErrorIs(t, err, agentErrors.ErrOperationIntentChanged)

	// Under ReplayOnly, accepting replays without mutating the store.
	roRec, err := durable.Do(durable.WithReplayOnly(jctx), "op", newIntent, durable.OperationPolicy{
		MigrateIntent: func(_ context.Context, stored durable.OperationRecord, _ string) (bool, error) {
			return stored.InputHash == durable.IntentHash(oldIntent), nil
		},
	}, func(context.Context) (json.RawMessage, error) {
		calls++
		return nil, nil
	})
	require.NoError(t, err)
	require.True(t, roRec.Replayed)
	require.Equal(t, `{"answer":"ok"}`, string(roRec.Value))
	inspected, err := durable.InspectOperation(jctx, "op")
	require.NoError(t, err)
	require.Equal(t, durable.IntentHash(oldIntent), inspected.InputHash)

	// Normal mode upgrades InputHash so subsequent resumes need no migrator.
	migRec, err := durable.Do(jctx, "op", newIntent, durable.OperationPolicy{
		MigrateIntent: func(_ context.Context, stored durable.OperationRecord, _ string) (bool, error) {
			return stored.InputHash == durable.IntentHash(oldIntent), nil
		},
	}, func(context.Context) (json.RawMessage, error) {
		calls++
		return nil, nil
	})
	require.NoError(t, err)
	require.True(t, migRec.Replayed)
	require.Equal(t, durable.IntentHash(newIntent), migRec.InputHash)
	require.Equal(t, 1, calls)

	// Subsequent resume succeeds without MigrateIntent.
	again, err := durable.Do(jctx, "op", newIntent, durable.OperationPolicy{}, func(context.Context) (json.RawMessage, error) {
		calls++
		return nil, nil
	})
	require.NoError(t, err)
	require.True(t, again.Replayed)
	require.Equal(t, 1, calls)
}

func TestDoMigrateIntentRejectsNonCompletedAndHandlesErrorsAndPanic(t *testing.T) {
	ctx := context.Background()
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	jctx := durable.WithJournal(durable.WithExecutionKey(ctx, "run-2"), store)

	// Failed record must not invoke MigrateIntent.
	_, err = durable.Do(jctx, "failed-op", json.RawMessage(`{"v":1}`), durable.OperationPolicy{}, func(context.Context) (json.RawMessage, error) {
		return nil, errors.New("boom")
	})
	require.Error(t, err)
	called := false
	_, err = durable.Do(jctx, "failed-op", json.RawMessage(`{"v":2}`), durable.OperationPolicy{
		MigrateIntent: func(context.Context, durable.OperationRecord, string) (bool, error) {
			called = true
			return true, nil
		},
	}, func(context.Context) (json.RawMessage, error) { return nil, nil })
	require.ErrorIs(t, err, agentErrors.ErrOperationIntentChanged)
	require.False(t, called)

	// Completed record: error and panic are surfaced cleanly.
	_, err = durable.Do(jctx, "ok-op", json.RawMessage(`{"v":1}`), durable.OperationPolicy{}, func(context.Context) (json.RawMessage, error) {
		return json.RawMessage(`"done"`), nil
	})
	require.NoError(t, err)

	sentinel := errors.New("migration failed")
	_, err = durable.Do(jctx, "ok-op", json.RawMessage(`{"v":2}`), durable.OperationPolicy{
		MigrateIntent: func(context.Context, durable.OperationRecord, string) (bool, error) {
			return false, sentinel
		},
	}, func(context.Context) (json.RawMessage, error) { return nil, nil })
	require.ErrorIs(t, err, sentinel)

	_, err = durable.Do(jctx, "ok-op", json.RawMessage(`{"v":2}`), durable.OperationPolicy{
		MigrateIntent: func(context.Context, durable.OperationRecord, string) (bool, error) {
			panic("unexpected")
		},
	}, func(context.Context) (json.RawMessage, error) { return nil, nil })
	var panicErr *agentErrors.PanicError
	require.ErrorAs(t, err, &panicErr)
}
