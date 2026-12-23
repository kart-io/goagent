package workflow_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/workflow"
)

type revocableStore struct {
	durable.Store
	revoke context.CancelCauseFunc
}

func (s *revocableStore) Lock(ctx context.Context, id string) (context.Context, func() error, error) {
	_, unlock, err := s.Store.Lock(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	lockCtx, cancel := context.WithCancelCause(ctx)
	s.revoke = cancel
	return lockCtx, unlock, nil
}

func TestDurableGraphLeaseLossSurfaces(t *testing.T) {
	ctx := context.Background()
	store := &revocableStore{Store: newStore(t)}
	g := oneNode(t, func(nodeCtx context.Context, _ int) (int, error) {
		store.revoke(durable.ErrLeaseLost)
		<-nodeCtx.Done()
		return 0, nodeCtx.Err()
	})
	run, err := g.CompileDurable(ctx, workflow.DurableConfig{Store: store, Version: "v1"})
	require.NoError(t, err)
	_, err = run.Run(ctx, "run", 1, "")
	require.ErrorIs(t, err, durable.ErrLeaseLost)
}
