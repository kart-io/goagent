package management

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

type acceptFunc func(context.Context, Delivery) error

func (f acceptFunc) Accept(ctx context.Context, d Delivery) error { return f(ctx, d) }

// lockedStore 让投递器与测试并发读写同一个 reviewStore。
type lockedStore struct {
	mu sync.Mutex
	reviewStore
}

func (s *lockedStore) Get(ctx context.Context, k, t, id string) (Document, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reviewStore.Get(ctx, k, t, id)
}

func (s *lockedStore) List(ctx context.Context, k string, q Selection) ([]Document, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reviewStore.List(ctx, k, q)
}

func (s *lockedStore) WithinTx(_ context.Context, fn func(Tx) error) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return fn(s.reviewStore)
}

func TestOutboxRunReleasesSlotWhenCanceledDuringClaim(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := &cancelOnCommitStore{reviewStore: reviewStore{}, cancel: cancel}
	sink := acceptFunc(func(context.Context, Delivery) error { return nil })
	d := NewOutboxDispatcher(&Service{cfg: Config{Store: st, Now: time.Now, Limits: DefaultLimits(), Delivery: sink}})

	_ = d.Run(parent)

	o, err := read[WorkerOwner](context.Background(), st, "workers", "__system", "outbox")
	require.NoError(t, err)
	require.Empty(t, o.OwnerID, "认领途中取消后槽位不得留给已退出的投递器")
}

func TestOutboxRunStopsDeliveringAfterLosingSlot(t *testing.T) {
	ctx := context.Background()
	st := &lockedStore{reviewStore: reviewStore{}}
	var calls atomic.Int32
	sink := acceptFunc(func(context.Context, Delivery) error { calls.Add(1); return nil })
	limits := DefaultLimits()
	limits.OutboxPollInterval = 5 * time.Millisecond
	d := NewOutboxDispatcher(&Service{cfg: Config{Store: st, Now: time.Now, Limits: limits, Delivery: sink}})
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	require.Eventually(t, func() bool {
		o, err := read[WorkerOwner](ctx, st, "workers", "__system", "outbox")
		return err == nil && o.OwnerID != ""
	}, 5*time.Second, time.Millisecond)

	// 槽位被恢复后由另一个投递器认领，之后出现的待投递记录只能由新属主投递。
	require.NoError(t, st.WithinTx(ctx, func(tx Tx) error {
		o, err := read[WorkerOwner](ctx, tx, "workers", "__system", "outbox")
		if err != nil {
			return err
		}
		old := o.Revision
		o.Revision++
		o.OwnerID, o.Generation = "other", o.Generation+1
		if err = update(ctx, tx, "workers", o, old); err != nil {
			return err
		}
		return insert(ctx, tx, "outbox", Delivery{Meta: Meta{ID: "d1", TenantID: "t1", Revision: 1, CreatedAt: time.Now().UTC()}, Kind: "task", State: "pending"})
	}))

	select {
	case err := <-done:
		require.True(t, errors.Is(err, ErrManagementOwner), "失去槽位后应以 ErrManagementOwner 退出，实际：%v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("失去槽位后投递器仍在运行")
	}
	require.Zero(t, calls.Load(), "失去槽位后不得再投递")
	o, err := read[WorkerOwner](ctx, st, "workers", "__system", "outbox")
	require.NoError(t, err)
	require.Equal(t, "other", o.OwnerID, "退出时不得释放新属主的槽位")
}

// 投递期间记录被新属主推进或终结时，旧投递器的保存必须以冲突失败，不得覆盖新状态。
func TestOutboxSaveDoesNotOverwriteAdvancedDelivery(t *testing.T) {
	cases := []struct {
		name string
		// rival 在投递进行中改写记录；cur 是投递器标记 applying 后的记录
		rival     func(cur Delivery) Delivery
		wantState string
		wantRev   int64
		fenced    bool
	}{
		{
			name:      "无人干预时正常完成",
			rival:     func(cur Delivery) Delivery { return cur },
			wantState: "done", wantRev: 3,
		},
		{
			name:      "修订号被推进且状态仍是 applying",
			rival:     func(cur Delivery) Delivery { cur.Revision++; cur.Attempts++; return cur },
			wantState: "applying", wantRev: 3, fenced: true,
		},
		{
			name:      "同一修订号下被他人终结为 done",
			rival:     func(cur Delivery) Delivery { cur.State = "done"; return cur },
			wantState: "done", wantRev: 2, fenced: true,
		},
		{
			name:      "同一修订号下被他人判为 dead",
			rival:     func(cur Delivery) Delivery { cur.State = "dead"; return cur },
			wantState: "dead", wantRev: 2, fenced: true,
		},
		{
			name:      "同一修订号下被他人放回 pending",
			rival:     func(cur Delivery) Delivery { cur.State = "pending"; return cur },
			wantState: "pending", wantRev: 2, fenced: true,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			st := &lockedStore{reviewStore: reviewStore{}}
			require.NoError(t, insert(ctx, st, "outbox", Delivery{Meta: Meta{ID: "d1", TenantID: "t1", Revision: 1, CreatedAt: time.Now().UTC()}, Kind: "task", State: "pending"}))

			var once sync.Once
			sink := acceptFunc(func(ctx context.Context, d Delivery) error {
				var err error
				once.Do(func() {
					err = st.WithinTx(ctx, func(tx Tx) error {
						cur, e := read[Delivery](ctx, tx, "outbox", d.TenantID, d.ID)
						if e != nil {
							return e
						}
						old := cur.Revision
						return update(ctx, tx, "outbox", tc.rival(cur), old)
					})
				})
				return err
			})
			limits := DefaultLimits()
			limits.OutboxPollInterval = 5 * time.Millisecond
			reported := make(chan error, 1)
			report := func(kind string, err error) {
				if kind == "outbox_save" {
					select {
					case reported <- err:
					default:
					}
				}
			}
			d := NewOutboxDispatcher(&Service{cfg: Config{Store: st, Now: time.Now, Limits: limits, Delivery: sink, Report: report}})
			done := make(chan error, 1)
			go func() { done <- d.Run(ctx) }()

			if tc.fenced {
				select {
				case err := <-reported:
					require.ErrorIs(t, err, ErrManagementConflict)
				case <-time.After(5 * time.Second):
					t.Fatal("旧投递器的保存应以冲突失败并上报")
				}
			} else {
				require.Eventually(t, func() bool {
					cur, err := read[Delivery](ctx, st, "outbox", "t1", "d1")
					return err == nil && cur.State == "done"
				}, 5*time.Second, time.Millisecond)
			}
			// 保存冲突后投递器退避至少 1 秒才重新认领，须在退避期内停掉它，下面读到的才是冲突当时的记录。
			cancel()
			select {
			case <-done:
			case <-time.After(5 * time.Second):
				t.Fatal("取消后投递器未退出")
			}

			got, err := read[Delivery](context.Background(), st, "outbox", "t1", "d1")
			require.NoError(t, err)
			require.Equal(t, tc.wantState, got.State)
			require.Equal(t, tc.wantRev, got.Revision, "记录应保持他人写入时的修订号")
			if !tc.fenced {
				require.Empty(t, reported, "无冲突时不应上报保存失败")
			}
		})
	}
}

// blipStore 在 failing 期间让列表读取失败，模拟存储短暂不可用。
type blipStore struct {
	lockedStore
	failing atomic.Bool
}

func (s *blipStore) List(ctx context.Context, k string, q Selection) ([]Document, error) {
	if k == "outbox" && s.failing.Load() {
		return nil, errors.New("存储暂时不可用")
	}
	return s.lockedStore.List(ctx, k, q)
}

// 读取短暂失败时投递器上报并重试，恢复后继续投递，不能退出。
func TestOutboxRunSurvivesReadFailure(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	st := &blipStore{lockedStore: lockedStore{reviewStore: reviewStore{}}}
	st.failing.Store(true)
	require.NoError(t, insert(ctx, st, "outbox", Delivery{Meta: Meta{ID: "d1", TenantID: "t1", Revision: 1, CreatedAt: time.Now().UTC()}, Kind: "task", State: "pending"}))
	limits := DefaultLimits()
	limits.OutboxPollInterval = 5 * time.Millisecond
	limits.DeliveryBackoffMax = 5 * time.Millisecond
	reported, delivered := make(chan string, 100), make(chan struct{}, 1)
	d := NewOutboxDispatcher(&Service{cfg: Config{
		Store: st, Now: time.Now, Limits: limits,
		Delivery: acceptFunc(func(context.Context, Delivery) error { delivered <- struct{}{}; return nil }),
		Report: func(kind string, _ error) {
			select {
			case reported <- kind:
			default:
			}
		},
	}})
	done := make(chan error, 1)
	go func() { done <- d.Run(ctx) }()
	select {
	case kind := <-reported:
		require.Equal(t, "outbox_poll", kind)
	case err := <-done:
		t.Fatalf("读取失败后投递器退出：%v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("读取失败未上报")
	}
	st.failing.Store(false)
	select {
	case <-delivered:
	case err := <-done:
		t.Fatalf("读取失败后投递器退出：%v", err)
	case <-time.After(5 * time.Second):
		t.Fatal("读取恢复后未继续投递")
	}
	cancel()
	require.NoError(t, <-done)
}

// 属主按实例区分，同一实例并发运行须被拒绝，否则会并行投递；停止后可再次运行。
func TestOutboxRunRejectsConcurrentRun(t *testing.T) {
	st := &lockedStore{reviewStore: reviewStore{}}
	d := NewOutboxDispatcher(&Service{cfg: Config{
		Store: st, Now: time.Now, Limits: DefaultLimits(),
		Delivery: acceptFunc(func(context.Context, Delivery) error { return nil }),
	}})
	for range 2 {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- d.Run(ctx) }()
		require.Eventually(t, func() bool {
			o, err := read[WorkerOwner](context.Background(), st, "workers", "__system", "outbox")
			return err == nil && o.OwnerID != ""
		}, 5*time.Second, time.Millisecond)
		second, stop := context.WithTimeout(context.Background(), 200*time.Millisecond)
		require.ErrorIs(t, d.Run(second), ErrManagementConflict)
		stop()
		cancel()
		require.NoError(t, <-done)
	}
}
