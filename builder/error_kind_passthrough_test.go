package builder

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// expiringCtx 前 live 次 Err 返回 nil，此后返回 DeadlineExceeded，模拟构建过程中截止时间到达。
type expiringCtx struct {
	context.Context
	live   int32
	checks atomic.Int32
}

func (c *expiringCtx) Err() error {
	if c.checks.Add(1) <= c.live {
		return nil
	}
	return context.DeadlineExceeded
}

func TestBuildDeadlineDuringInitializeStaysTimeout(t *testing.T) {
	// live=1 在 Initialize 内到期，live=2 在 Initialize 之后的复查处到期。
	for _, live := range []int32{1, 2} {
		ctx := &expiringCtx{Context: context.Background(), live: live}
		_, err := Build(ctx, Spec{Client: NewMockLLMClient("ok"), Identity: IdentityConfig{AgentID: "root"}})
		require.Error(t, err, "live=%d", live)
		assert.Equal(t, live+1, ctx.checks.Load(), "到期点应落在预期的检查处")
		assert.ErrorIs(t, err, context.DeadlineExceeded)
		assert.Equal(t, agentErrors.KindTimeout, agentErrors.KindOf(err))
		assert.True(t, agentErrors.IsRetryable(err))
	}
}

func TestRetrieveContextPreservesRetrieverErrorClassification(t *testing.T) {
	for _, inner := range []error{
		agentErrors.New(agentErrors.KindRateLimited, "quota"),
		agentErrors.New(agentErrors.KindUnavailable, "index down"),
		agentErrors.New(agentErrors.KindPermissionDenied, "no access"),
	} {
		t.Run(string(agentErrors.KindOf(inner)), func(t *testing.T) {
			retriever := documentRetrieverFunc(func(context.Context, string) ([]*interfaces.Document, error) { return nil, inner })
			_, _, err := retrieveContext(context.Background(), retriever, RetrievalConfig{}, "q")
			require.ErrorIs(t, err, inner)
			assert.Equal(t, agentErrors.KindOf(inner), agentErrors.KindOf(err))
			assert.Equal(t, agentErrors.IsRetryable(inner), agentErrors.IsRetryable(err))
			assert.Equal(t, agentErrors.PublicMessage(inner), agentErrors.PublicMessage(err))
		})
	}
}
