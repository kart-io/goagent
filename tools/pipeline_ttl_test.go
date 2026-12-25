package tools

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kart-io/goagent/internal/execscope"
	"github.com/stretchr/testify/require"
)

func TestPipelineGrantTTLExpiresAndPrunes(t *testing.T) {
	var approvals atomic.Int32
	p := &Pipeline{GrantTTL: time.Hour, Pre: []PreRule{{Spec: HookSpec{Name: "pre-0"}, Hook: askWithGrant}}, Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
		approvals.Add(1)
		return ApprovalResult{Outcome: ApprovalAllowedSession}, nil
	})}
	require.NoError(t, p.prepare())
	call := &Call{Tool: "run", SessionID: "s", Args: map[string]any{"cmd": "go test"}}
	for i := 0; i < 2; i++ {
		out, _, err := p.gate(context.Background(), call, true, true, nil, nil)
		require.NoError(t, err)
		require.Nil(t, out)
	}
	require.EqualValues(t, 1, approvals.Load())
	// Set an already expired deadline rather than waiting for wall-clock expiry.
	v, _ := p.grants.Load(grantStorageID("", "s"))
	set := v.(*grantSet)
	set.mu.Lock()
	for i := range set.grants {
		set.grants[i].expiresAt = time.Now().Add(-time.Second)
	}
	set.mu.Unlock()
	require.Empty(t, listGrants(t, p, "s"))
	require.Equal(t, 1, p.PruneGrants(context.Background()))
	_, ok := p.grants.Load(grantStorageID("", "s"))
	require.False(t, ok)
	out, _, err := p.gate(context.Background(), call, true, true, nil, nil)
	require.NoError(t, err)
	require.Nil(t, out)
	require.EqualValues(t, 2, approvals.Load())
}

func TestPipelineExpiredGrantRequiresApprovalBeforePrune(t *testing.T) {
	var approvals atomic.Int32
	p := &Pipeline{GrantTTL: time.Hour, Pre: []PreRule{{Spec: HookSpec{Name: "pre-0"}, Hook: askWithGrant}}, Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
		approvals.Add(1)
		return ApprovalResult{Outcome: ApprovalAllowedSession}, nil
	})}
	require.NoError(t, p.prepare())
	call := &Call{Tool: "run", SessionID: "s", Args: map[string]any{"cmd": "go test"}}
	_, _, err := p.gate(context.Background(), call, true, true, nil, nil)
	require.NoError(t, err)
	v, _ := p.grants.Load(grantStorageID("", "s"))
	set := v.(*grantSet)
	set.mu.Lock()
	set.grants[0].expiresAt = time.Now().Add(-time.Second)
	set.mu.Unlock()
	out, _, err := p.gate(context.Background(), call, true, true, nil, nil)
	require.NoError(t, err)
	require.Nil(t, out)
	require.EqualValues(t, 2, approvals.Load())
	require.Equal(t, 1, p.PruneGrants(context.Background()))
	require.Len(t, listGrants(t, p, "s"), 1)
}

func TestPipelineZeroTTLAndInflightApprovalSurvivePrune(t *testing.T) {
	entered := make(chan struct{})
	release := make(chan struct{})
	var approvals atomic.Int32
	p := &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "pre-0"}, Hook: askWithGrant}}, Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
		approvals.Add(1)
		close(entered)
		<-release
		return ApprovalResult{Outcome: ApprovalAllowedSession}, nil
	})}
	require.NoError(t, p.prepare())
	call := &Call{Tool: "run", SessionID: "s", Args: map[string]any{"cmd": "go test"}}
	done := make(chan error, 1)
	go func() { _, _, err := p.gate(context.Background(), call, true, true, nil, nil); done <- err }()
	<-entered
	require.Zero(t, p.PruneGrants(context.Background()))
	var pending int
	p.inflight.Range(func(_, _ any) bool { pending++; return true })
	require.Equal(t, 1, pending)
	close(release)
	require.NoError(t, <-done)
	require.Zero(t, p.PruneGrants(context.Background()))
	require.Len(t, listGrants(t, p, "s"), 1)
	out, _, err := p.gate(context.Background(), call, true, true, nil, nil)
	require.NoError(t, err)
	require.Nil(t, out)
	require.EqualValues(t, 1, approvals.Load())
}

func TestPipelinePruneGrantsUsesExecutionClock(t *testing.T) {
	wall := time.Now()
	tests := []struct {
		name        string
		clockNow    time.Time
		wantRemoved int
	}{
		{"注入时钟落后于墙钟且授权在该时钟下仍有效时保留授权", wall.Add(-2 * time.Hour), 0},
		{"注入时钟已越过授权到期时间时清除授权", wall.Add(2 * time.Hour), 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := &Pipeline{GrantTTL: time.Hour, Pre: []PreRule{{Spec: HookSpec{Name: "pre-0"}, Hook: askWithGrant}}, Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
				return ApprovalResult{Outcome: ApprovalAllowedSession}, nil
			})}
			require.NoError(t, p.prepare())
			ctx := execscope.With(context.Background(), clockView{clk: fixedClock{now: tt.clockNow}})
			call := &Call{Tool: "run", SessionID: "s", Args: map[string]any{"cmd": "go test"}}
			_, _, err := p.gate(ctx, call, true, true, nil, nil)
			require.NoError(t, err)
			// 授权到期时间固定在墙钟之前：墙钟判断会清除它，执行域时钟（落后时）不会。
			v, _ := p.grants.Load(grantStorageID("", "s"))
			set := v.(*grantSet)
			set.mu.Lock()
			set.grants[0].expiresAt = wall.Add(-time.Hour)
			set.mu.Unlock()
			if tt.clockNow.After(wall) {
				set.mu.Lock()
				set.grants[0].expiresAt = tt.clockNow.Add(-time.Minute)
				set.mu.Unlock()
			}
			require.Equal(t, tt.wantRemoved, p.PruneGrants(ctx))
			_, ok := p.grants.Load(grantStorageID("", "s"))
			require.Equal(t, tt.wantRemoved == 0, ok)
		})
	}
}
