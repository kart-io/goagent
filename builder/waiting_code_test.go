package builder

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
)

func TestAgentWaitingCodeDoesNotChangeWaitLeaves(t *testing.T) {
	wait := &WaitingError{Waits: []*durable.WaitError{{Path: []durable.WaitStep{{ID: "approval", Key: "child"}}}}}
	require.ErrorIs(t, wait, ErrAgentWaiting)
	require.Len(t, durable.Waits(wait), 1)
	require.Nil(t, durable.Waits(errors.Join(wait, errors.New("执行失败"))))
	require.Equal(t, agentErrors.KindRejected, agentErrors.KindOf(wait))
	require.Equal(t, agentErrors.KindRejected, agentErrors.KindOf(agentErrors.Wrapf(wait, agentErrors.KindOf(wait), "attempt %d/%d failed", 1, 2)))
}
