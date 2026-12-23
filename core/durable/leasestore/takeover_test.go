package leasestore_test

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/durable/leasestore"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// revocableBackend 是持有者 A 的视角：撤销后续约报告全部租约丢失，并让它们过期供他人接管。
type revocableBackend struct {
	*memBackend
	t       *testing.T
	revoked atomic.Bool
	// lateWrites 统计撤销后仍被后端接受的快照写入。
	lateWrites atomic.Int32
}

func (b *revocableBackend) RenewLeases(ctx context.Context, leases []leasestore.Lease, ttl time.Duration) ([]leasestore.Lease, error) {
	if !b.revoked.Load() {
		return b.memBackend.RenewLeases(ctx, leases, ttl)
	}
	for _, l := range leases {
		b.expire(b.t, l.NS, l.ID)
	}
	return leases, nil
}

func (b *revocableBackend) SaveSnapshots(ctx context.Context, ns string, writes []leasestore.SnapshotWrite, ttl time.Duration) error {
	revoked := b.revoked.Load()
	err := b.memBackend.SaveSnapshots(ctx, ns, writes, ttl)
	if revoked && err == nil {
		b.lateWrites.Add(1)
	}
	return err
}

type policyTool struct {
	interfaces.Tool
	policy durable.OperationPolicy
}

func (p policyTool) DurableOperationPolicy() durable.OperationPolicy { return p.policy }

// 两个 Store 实例共用后端：A 在工具执行中丢失租约，B 接管同一个 Run。
func TestRunTakeoverAfterLeaseLoss(t *testing.T) {
	for _, tc := range []struct {
		name   string
		policy durable.OperationPolicy
		// completes 为假时记录留待宿主处理，B 不得自动重做结果未知的调用。
		completes bool
		executed  []string
	}{
		{"可重试的工具由接管者重做并完成", durable.OperationPolicy{MaxAttempts: 2, RetryInterrupted: true}, true, []string{"first", "first", "second"}},
		{"结果未知的工具不自动重做", durable.OperationPolicy{MaxAttempts: 1}, false, []string{"first"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mem := newMemBackend()
			faulty := &revocableBackend{memBackend: mem, t: t}
			open := func(owner string, backend leasestore.Backend) *leasestore.Store {
				s, err := leasestore.New(leasestore.Config{
					Backend: backend, Owner: owner, LeaseTTL: time.Second,
					RenewInterval: 10 * time.Millisecond, OpTimeout: 200 * time.Millisecond, PollInterval: time.Millisecond,
				})
				require.NoError(t, err)
				t.Cleanup(func() { _ = s.Close(context.Background()) })
				return s
			}
			a, b := open("a", faulty), open("b", mem)

			var (
				mu       sync.Mutex
				executed []string
				cause    error
				lateSave error
			)
			started := make(chan struct{})
			registry := tools.NewRegistry()
			require.NoError(t, registry.Register(policyTool{policy: tc.policy, Tool: tools.NewBaseTool("write", "写入", `{"type":"object","properties":{"id":{"type":"string"}}}`,
				func(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
					mu.Lock()
					executed = append(executed, in.Args["id"].(string))
					blocking := len(executed) == 1
					mu.Unlock()
					if !blocking {
						return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
					}
					close(started)
					select {
					case <-ctx.Done():
					case <-time.After(10 * time.Second):
					}
					cause = context.Cause(ctx)
					return nil, ctx.Err()
				})}))
			dispatcher, err := tools.NewDispatcher(registry, tools.DispatchConfig{})
			require.NoError(t, err)

			runner := func(store durable.Store, onLost func()) *durable.Runner {
				return &durable.Runner{Version: "v1", Store: store, Steps: []durable.Step{{Name: "work", Run: func(ctx context.Context, in durable.StepInput) (json.RawMessage, error) {
					var first error
					for _, id := range []string{"first", "second"} {
						_, err := dispatcher.Invoke(ctx, tools.ToolRequest{Name: "write", Input: &interfaces.ToolInput{CallID: id, Args: map[string]any{"id": id}}})
						// 持有者 A 故意在失败后继续发起调用：丢失租约后它们必须都起不来。
						if err != nil && onLost == nil {
							return in.Data, err
						}
						if first == nil {
							first = err
						}
					}
					if first != nil && onLost != nil {
						onLost()
					}
					return in.Data, first
				}}}}
			}

			done := make(chan error, 1)
			go func() {
				_, err := runner(a, func() {
					lateSave = a.Save(context.Background(), "run", &durable.Snapshot{RunID: "run"})
				}).Run(context.Background(), "run", json.RawMessage(`{}`), "")
				done <- err
			}()
			<-started
			faulty.revoked.Store(true)

			select {
			case err = <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("丢失租约后 A 没有结束")
			}
			require.ErrorIs(t, err, durable.ErrLeaseLost)
			require.ErrorIs(t, cause, durable.ErrLeaseLost)
			require.ErrorIs(t, lateSave, durable.ErrLeaseLost)
			require.Zero(t, faulty.lateWrites.Load(), "丢失租约后 A 不能写入")
			require.Equal(t, []string{"first"}, executed, "丢失租约后 A 不能开始新的工具调用")

			snapshot, err := runner(b, nil).Run(context.Background(), "run", json.RawMessage(`{}`), "")
			if tc.completes {
				require.NoError(t, err)
				require.Equal(t, 1, snapshot.Next)
			} else {
				var attention *durable.OperationError
				require.ErrorAs(t, err, &attention)
				require.Equal(t, "ambiguous", attention.Kind)
			}
			require.Equal(t, tc.executed, executed)
		})
	}
}
