package state

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestWithUnifiedStateNilDoesNotPanic(t *testing.T) {
	ctx := WithUnifiedState(context.Background(), nil)
	u, ok := UnifiedStateFrom(ctx)
	require.False(t, ok)
	require.Nil(t, u)
	m, mOK := MechanicalStateFrom(ctx)
	require.False(t, mOK)
	require.Nil(t, m)
}
