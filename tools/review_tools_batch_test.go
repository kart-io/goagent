package tools

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
)

// 同一会话、相同工具与参数的并发审批只在同一主体内合并：别的租户或主体的调用不能沿用 leader 的答复。
func TestApprovalCoalescingIsPerPrincipal(t *testing.T) {
	principals := []struct {
		name string
		p    interfaces.Principal
	}{
		{"同主体", interfaces.Principal{Subject: "alice", TenantID: "acme"}},
		{"不同主体", interfaces.Principal{Subject: "bob", TenantID: "acme"}},
		{"不同租户", interfaces.Principal{Subject: "alice", TenantID: "other"}},
	}
	for _, tc := range principals[1:] {
		t.Run(tc.name, func(t *testing.T) {
			var asked atomic.Int32
			release := make(chan struct{})
			var once sync.Once
			defer once.Do(func() { close(release) })
			approver := ApproverFunc(func(ctx context.Context, req ApprovalRequest) (ApprovalResult, error) {
				asked.Add(1)
				select {
				case <-release:
				case <-ctx.Done():
					return ApprovalResult{}, ctx.Err()
				}
				return ApprovalResult{Outcome: ApprovalAllowedOnce}, nil
			})
			f := newPipelineFixture(t, &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "ask"}, Hook: decide(PreAsk, "")}}, Approver: approver}, DispatchConfig{})
			base := WithSessionID(context.Background(), "s")
			var wg sync.WaitGroup
			for _, p := range []interfaces.Principal{principals[0].p, tc.p} {
				ctx, err := interfaces.BindAuthority(base, p, interfaces.AuthorityScope{})
				require.NoError(t, err)
				wg.Go(func() {
					out, err := f.call(ctx, "ls")
					require.NoError(t, err)
					require.True(t, out.Success)
				})
			}
			require.Eventually(t, func() bool { return asked.Load() == 2 }, 2*time.Second, time.Millisecond, "两个主体各自询问")
			once.Do(func() { close(release) })
			wg.Wait()
			require.EqualValues(t, 2, f.calls.Load())
		})
	}
}

// 同一幂等键换了 Payload 时不能报 NOOP 吞掉新的变更：判为阻断，交给模型修正。
func TestWritebackIdempotencyKeyReusedWithDifferentPayload(t *testing.T) {
	f := newTicketFixture(t, nil)
	ms := state.NewMechanicalState()
	require.NoError(t, ms.SetCell(plainCell(ticketRef("t-0"), map[string]any{"status": "open"}, 1, false)))
	ctx := state.WithMechanicalState(context.Background(), ms)
	f.call(t, ctx, "c0", ticketArgs(nil))
	before, _ := ms.GetCell(ticketRef("t-1"))

	out, res := f.call(t, ctx, "c1", ticketArgs(func(a map[string]any) {
		a["patch"] = map[string]any{"status": "reopened"}
	}))
	require.EqualValues(t, 1, f.calls.Load())
	require.Equal(t, WritebackBlocked, res.Writeback.Verdict)
	require.Len(t, res.Writeback.Violations, 1)
	require.Equal(t, "idempotency_key", res.Writeback.Violations[0].Check)
	_, rejected := RejectedResult(out)
	require.True(t, rejected)
	after, _ := ms.GetCell(ticketRef("t-1"))
	require.Equal(t, before, after)

	_, res = f.call(t, ctx, "c2", ticketArgs(nil))
	require.Equal(t, WritebackNoop, res.Writeback.Verdict, "同键同载荷仍是 NOOP")
	require.NotEmpty(t, res.Writeback.Receipt.PayloadDigest)
}

// 没有 PayloadDigest 的旧回执无法证明载荷相同，同一幂等键的任何复用（包括原样重放）都判为阻断。
func TestWritebackLegacyReceiptWithoutDigestBlocksReuse(t *testing.T) {
	f := newTicketFixture(t, nil)
	seed := state.NewMechanicalState()
	require.NoError(t, seed.SetCell(plainCell(ticketRef("t-0"), map[string]any{"status": "open"}, 1, false)))
	_, res := f.call(t, state.WithMechanicalState(context.Background(), seed), "c0", ticketArgs(nil))
	require.NotNil(t, res.Writeback.Receipt)

	ref := state.CellRef{Scope: state.WritebackScope, Key: res.Writeback.Receipt.Tool + "/" + res.Writeback.Receipt.IdempotencyKey}
	receiptCell, ok := seed.GetCell(ref)
	require.True(t, ok)
	legacy := jsonValue(t, receiptCell.Value).(map[string]any)
	delete(legacy, "payload_digest")
	receiptCell.Value = legacy
	target, ok := seed.GetCell(ticketRef("t-1"))
	require.True(t, ok)

	ms := state.NewMechanicalState()
	for _, cell := range []state.StateCell{plainCell(ticketRef("t-0"), map[string]any{"status": "open"}, 1, false), receiptCell, target} {
		require.NoError(t, ms.SetCell(cell))
	}
	_, res = f.call(t, state.WithMechanicalState(context.Background(), ms), "c1", ticketArgs(nil))
	require.Equal(t, WritebackBlocked, res.Writeback.Verdict)
	require.Equal(t, "idempotency_key", res.Writeback.Violations[0].Check)
	require.EqualValues(t, 1, f.calls.Load(), "阻断时工具不执行")
}
