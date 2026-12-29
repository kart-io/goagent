package leasestore

import (
	"context"
	crand "crypto/rand"
	"errors"
	"fmt"
	"math/rand/v2"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// ErrClosed means the Store is closed and accepts no new Lock.
var ErrClosed = agentErrors.New(agentErrors.KindUnavailable, "leasestore 已关闭")

// Config configures a Store. A zero duration selects the default.
type Config struct {
	// Backend carries locking, reads, writes and scope operations.
	Backend Backend
	// RenewBackend carries renewal and expired-lease cleanup, so that they do
	// not queue behind foreground work (for example a small dedicated
	// connection pool). nil uses Backend.
	RenewBackend Backend
	// LeaseTTL defaults to 30s and must exceed a failover of the backend. 0
	// selects the default; it cannot mean "no expiry", because a lease that
	// never expires would keep a crashed holder's lock forever.
	LeaseTTL time.Duration
	// RenewInterval defaults to LeaseTTL/3. 0 selects the default; it cannot
	// mean "never renew" (New requires 0 < RenewInterval < LeaseTTL).
	RenewInterval time.Duration
	// PollInterval defaults to 50ms (plus up to the same again in jitter) and
	// only paces waiting for another instance to release a lock. 0 selects the
	// default; it cannot mean "unlimited", because a zero interval would
	// busy-loop on the backend.
	PollInterval time.Duration
	// OpTimeout bounds internal operations (acquire, release, renew, cleanup);
	// the default is 3s. 0 selects the default; it cannot mean "no timeout",
	// because an unbounded backend call would stall renewal and shutdown. New
	// requires OpTimeout < LeaseTTL-2*RenewInterval and
	// 2*OpTimeout < LeaseTTL-RenewInterval, so that a lease survives one failed
	// or timed-out renewal.
	OpTimeout time.Duration
	// ExpiredGrace is how long an expired lease is kept before cleanup; the
	// default is 10*LeaseTTL. 0 selects the default; it cannot mean "keep
	// forever" or "clean immediately", because the former leaks leases and the
	// latter races a slow holder's renewal.
	ExpiredGrace time.Duration
	// Owner is stored with the lease for diagnostics only; the default is
	// hostname:pid.
	Owner string
	// OnError receives errors swallowed in the background and on unlock
	// (renew, cleanup, release), and, with op "close", a Close that timed out
	// while holders were still locked; it may be nil.
	OnError func(op string, err error)
	// Clock supplies the instance-level clock for cleanup intervals and session
	// timestamps. Nil uses interfaces.SystemClock().
	Clock interfaces.Clock
}

// Store implements durable.Store and durable.Scoped on a Backend.
//
// A lock is a lease with an expiry: it is renewed in the background, and after
// the holder crashes it expires after LeaseTTL so another instance can take
// over. Every write carries the lease token, and a holder that was taken over
// gets durable.ErrLeaseLost. Inside one process each ID also has a gate held
// until that holder unlocks, so an old holder never borrows a new holder's
// token.
type Store struct {
	cfg Config

	mu      sync.Mutex
	closed  bool
	gates   map[string]*gate
	owners  map[string]*hold
	holders sync.WaitGroup

	// bgCtx 约束后台续约与清理的在途调用，Close 停止后台时取消，避免慢后端拖住关停。
	bgCtx    context.Context
	bgCancel context.CancelFunc

	closing   chan struct{}
	stop      chan struct{}
	renewDone chan struct{}
	closeDone chan struct{}
}

// gate 是进程内某个 (ns, id) 的闸门，refs 计数等待者与持有者，归零时从表中删除。
type gate struct {
	sem  chan struct{}
	refs int
}

// hold 是本进程持有的一个租约；除 lease 与 cancel 外的字段由 mu 保护。
type hold struct {
	lease Lease
	renew bool // 置 false 后不再续约。

	// 持久锁与会话锁均通过以下字段追踪本地租约有效期，租约丢失或过期时主动取消派生 ctx。
	cancel    context.CancelCauseFunc
	deadline  time.Time // 本地有效期（单调时钟），过期即不再认为持有。
	timer     *time.Timer
	noRelease bool // 租约已确认丢失或过期，解锁时不再访问后端。
}

var (
	_ durable.Store  = (*Store)(nil)
	_ durable.Scoped = (*Store)(nil)
)

// New validates cfg and starts background renewal.
func New(cfg Config) (*Store, error) {
	if cfg.Backend == nil {
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "leasestore 需要 Backend")
	}
	if cfg.RenewBackend == nil {
		cfg.RenewBackend = cfg.Backend
	}
	if cfg.LeaseTTL == 0 {
		cfg.LeaseTTL = 30 * time.Second
	}
	if cfg.RenewInterval == 0 {
		cfg.RenewInterval = cfg.LeaseTTL / 3
	}
	if cfg.PollInterval == 0 {
		cfg.PollInterval = 50 * time.Millisecond
	}
	if cfg.OpTimeout == 0 {
		cfg.OpTimeout = min(3*time.Second, (cfg.LeaseTTL-2*cfg.RenewInterval)/2)
	}
	if cfg.ExpiredGrace == 0 {
		cfg.ExpiredGrace = 10 * cfg.LeaseTTL
	}
	if cfg.LeaseTTL < 0 || cfg.RenewInterval <= 0 || cfg.RenewInterval >= cfg.LeaseTTL || cfg.PollInterval < 0 || cfg.OpTimeout < 0 || cfg.ExpiredGrace < 0 {
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "leasestore 配置无效：须满足 0 < RenewInterval < LeaseTTL，其余时长非负")
	}
	// 本地有效期是 LeaseTTL-OpTimeout，须容得下一次续约失败后的下一次续约；失败可能立即返回，也可能等满 OpTimeout。
	if cfg.OpTimeout >= cfg.LeaseTTL-2*cfg.RenewInterval || 2*cfg.OpTimeout >= cfg.LeaseTTL-cfg.RenewInterval {
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "leasestore 配置无效：须满足 OpTimeout < LeaseTTL-2*RenewInterval 且 2*OpTimeout < LeaseTTL-RenewInterval")
	}
	if cfg.Owner == "" {
		host, _ := os.Hostname()
		cfg.Owner = fmt.Sprintf("%s:%d", host, os.Getpid())
	}
	bgCtx, bgCancel := context.WithCancel(context.Background())
	s := &Store{cfg: cfg, bgCtx: bgCtx, bgCancel: bgCancel, gates: map[string]*gate{}, owners: map[string]*hold{}, closing: make(chan struct{}), stop: make(chan struct{}), renewDone: make(chan struct{}), closeDone: make(chan struct{})}
	go s.background()
	return s, nil
}

func key(ns, id string) string { return ns + "\x00" + id }

// ScopeNS is the namespace a Backend receives for the scope name; the prefix
// keeps it apart from the root namespace "".
func ScopeNS(name string) string { return "s:" + name }

// SessionNS is the namespace a Backend receives for the locks of session id.
func SessionNS(id string) string { return "session:" + id }

func (s *Store) report(op string, err error) {
	if err != nil && s.cfg.OnError != nil {
		s.cfg.OnError(op, err)
	}
}

func (s *Store) opContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.Background(), s.cfg.OpTimeout)
}

// bgOpContext 给后台续约与清理使用，Close 取消 bgCtx 后在途调用随之结束。
func (s *Store) bgOpContext() (context.Context, context.CancelFunc) {
	return context.WithTimeout(s.bgCtx, s.cfg.OpTimeout)
}

// reportBackground 在后台被 Close 取消后不再上报，避免关停时产生伪错误。
func (s *Store) reportBackground(op string, err error) {
	if s.bgCtx.Err() == nil {
		s.report(op, err)
	}
}

func lockUnavailable(ctx context.Context) error {
	return fmt.Errorf("%w: %w", durable.ErrLockUnavailable, ctx.Err())
}

// Lock implements durable.Store. The returned context is canceled with cause
// durable.ErrLeaseLost when the backend reports the lease lost, when a save is
// rejected, when Close times out, or when the lease has not been confirmed for
// LeaseTTL-OpTimeout. The returned unlock reports a failed lease
// release through OnError and still returns nil; the lease then blocks this ID,
// in this process too, until it expires after LeaseTTL.
func (s *Store) Lock(ctx context.Context, id string) (context.Context, func() error, error) {
	lockCtx, _, unlock, err := s.lockLease(ctx, "", id)
	return lockCtx, unlock, err
}

// Load implements durable.Store.
func (s *Store) Load(ctx context.Context, id string) (*durable.Snapshot, error) {
	return s.load(ctx, "", id)
}

// Save implements durable.Store.
func (s *Store) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	return s.saveAll(ctx, "", []durable.Write{{ID: id, Snapshot: snap}})
}

// SaveAll implements durable.Store: one backend transaction verifies every
// lease and saves every snapshot.
func (s *Store) SaveAll(ctx context.Context, writes ...durable.Write) error {
	return s.saveAll(ctx, "", writes)
}

func (s *Store) enterGate(k string) *gate {
	s.mu.Lock()
	defer s.mu.Unlock()
	g := s.gates[k]
	if g == nil {
		g = &gate{sem: make(chan struct{}, 1)}
		s.gates[k] = g
	}
	g.refs++
	return g
}

func (s *Store) leaveGate(k string, g *gate, held bool) {
	if held {
		<-g.sem
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if g.refs--; g.refs == 0 {
		delete(s.gates, k)
	}
}

// lockLease 获取租约并返回随租约丢失取消的 lockCtx、本次租约令牌与解锁函数。
func (s *Store) lockLease(ctx context.Context, ns, id string) (context.Context, Lease, func() error, error) {
	s.mu.Lock()
	closed := s.closed
	if !closed {
		s.holders.Add(1)
	}
	s.mu.Unlock()
	if closed {
		return nil, Lease{}, nil, ErrClosed
	}
	lockCtx, l, unlock, err := s.acquire(ctx, ns, id)
	if err != nil {
		s.holders.Done()
	}
	// 嵌套加锁时 ctx 可能来自已丢失的外层锁。
	return lockCtx, l, unlock, durable.JoinLeaseLost(ctx, err)
}

func (s *Store) acquire(ctx context.Context, ns, id string) (context.Context, Lease, func() error, error) {
	k := key(ns, id)
	g := s.enterGate(k)
	select {
	case g.sem <- struct{}{}:
	case <-s.closing:
		s.leaveGate(k, g, false)
		return nil, Lease{}, nil, ErrClosed
	case <-ctx.Done():
		s.leaveGate(k, g, false)
		return nil, Lease{}, nil, lockUnavailable(ctx)
	}
	for {
		select {
		case <-s.closing:
			s.leaveGate(k, g, true)
			return nil, Lease{}, nil, ErrClosed
		default:
		}
		if ctx.Err() != nil {
			s.leaveGate(k, g, true)
			return nil, Lease{}, nil, lockUnavailable(ctx)
		}
		l := Lease{NS: ns, ID: id, Token: crand.Text()}
		start := time.Now()
		ok, err := s.tryAcquire(ctx, l)
		if err != nil {
			s.leaveGate(k, g, true)
			if ctx.Err() != nil {
				return nil, Lease{}, nil, lockUnavailable(ctx)
			}
			return nil, Lease{}, nil, err
		}
		if ok {
			h := &hold{lease: l, renew: true}
			s.mu.Lock()
			if s.closed || ctx.Err() != nil {
				closed := s.closed
				s.mu.Unlock()
				// 已提交但尚未交给调用方，按自身令牌清理，不能登记为活跃持有者。
				s.release(l)
				s.leaveGate(k, g, true)
				if closed {
					return nil, Lease{}, nil, ErrClosed
				}
				return nil, Lease{}, nil, lockUnavailable(ctx)
			}
			lockCtx, cancel := context.WithCancelCause(ctx)
			h.cancel = cancel
			h.deadline = start.Add(s.validity())
			h.timer = time.AfterFunc(time.Until(h.deadline), func() { s.expire(k, h) })
			s.owners[k] = h
			s.mu.Unlock()
			return lockCtx, l, s.unlocker(k, g, h), nil
		}
		// #nosec G404 -- 轮询抖动，与安全无关
		wait := s.cfg.PollInterval + rand.N(s.cfg.PollInterval+1)
		select {
		case <-time.After(wait):
		case <-s.closing:
			s.leaveGate(k, g, true)
			return nil, Lease{}, nil, ErrClosed
		case <-ctx.Done():
			s.leaveGate(k, g, true)
			return nil, Lease{}, nil, lockUnavailable(ctx)
		}
	}
}

// tryAcquire 响应调用方取消，同时受 OpTimeout 限制。后端报告写入结果不确定时，
// 用独立期限补偿：取消不能取消补偿。
func (s *Store) tryAcquire(caller context.Context, l Lease) (bool, error) {
	ctx, cancel := context.WithTimeout(caller, s.cfg.OpTimeout)
	defer cancel()
	ok, err := s.cfg.Backend.AcquireLease(ctx, l, s.cfg.Owner, s.cfg.LeaseTTL)
	var u uncertain
	if errors.As(err, &u) {
		s.release(l)
		return false, u.err
	}
	return ok, err
}

func (s *Store) release(l Lease) {
	ctx, cancel := s.opContext()
	defer cancel()
	s.releaseWith(ctx, l)
}

func (s *Store) releaseWith(ctx context.Context, l Lease) {
	s.report("delete_lease", s.cfg.Backend.ReleaseLease(ctx, l))
}

// unlocker 返回的函数可重复调用。租约已被接管或删除失败时返回 nil，经 OnError 报告：此前的写入都受令牌保护。
func (s *Store) unlocker(k string, g *gate, h *hold) func() error {
	var once sync.Once
	return func() error {
		once.Do(func() {
			s.mu.Lock()
			if s.owners[k] == h {
				delete(s.owners, k)
			}
			if h.timer != nil {
				h.timer.Stop()
			}
			if h.cancel != nil {
				h.cancel(nil)
			}
			skip := h.noRelease
			s.mu.Unlock()
			if !skip {
				s.release(h.lease)
			}
			s.leaveGate(k, g, true)
			s.holders.Done()
		})
		return nil
	}
}

// validity 是一次获取或续约成功后、从发出请求起算的本地有效时长。
func (s *Store) validity() time.Duration { return s.cfg.LeaseTTL - s.cfg.OpTimeout }

// loseLocked 移除已丢失的持有并取消其 ctx；abandon 为 true 时解锁不再删除后端租约。调用方持有 mu。
func (s *Store) loseLocked(k string, h *hold, abandon bool) {
	delete(s.owners, k)
	h.noRelease = abandon
	if h.timer != nil {
		h.timer.Stop()
	}
	if h.cancel != nil {
		h.cancel(durable.ErrLeaseLost)
	}
}

// expire 由持有的定时器调用：有效期已被续约推后时重新定时，否则判定丢失。
func (s *Store) expire(k string, h *hold) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.owners[k] != h {
		return
	}
	if d := time.Until(h.deadline); d > 0 {
		h.timer.Reset(d)
		return
	}
	s.loseLocked(k, h, true)
}

// extendLocked 按一次成功请求的发出时刻推后本地有效期。调用方持有 mu。
func (s *Store) extendLocked(h *hold, start time.Time) {
	if d := start.Add(s.validity()); h.cancel != nil && d.After(h.deadline) {
		h.deadline = d
	}
}

// ownedLocked 返回仍由本进程持有且令牌为 l 的记录。调用方持有 mu。
func (s *Store) ownedLocked(l Lease) (string, *hold, bool) {
	k := key(l.NS, l.ID)
	h := s.owners[k]
	return k, h, h != nil && h.lease == l
}

// held 返回本进程持有且本地有效期未过的 (ns, id) 租约。
func (s *Store) held(ns, id string) (Lease, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k := key(ns, id)
	h := s.owners[k]
	if h == nil {
		return Lease{}, false
	}
	if h.cancel != nil && time.Until(h.deadline) <= 0 {
		s.loseLocked(k, h, true)
		return Lease{}, false
	}
	return h.lease, true
}

func (s *Store) load(ctx context.Context, ns, id string) (_ *durable.Snapshot, err error) {
	defer func() { err = durable.JoinLeaseLost(ctx, err) }()
	data, found, err := s.cfg.Backend.LoadSnapshot(ctx, ns, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, fmt.Errorf("持久快照 %q 不存在：%w", id, os.ErrNotExist)
	}
	var snap durable.Snapshot
	if err := json.Unmarshal(data, &snap); err != nil {
		return nil, fmt.Errorf("持久快照 %q 已损坏：%w", id, err)
	}
	return &snap, nil
}

// saveAll 按 ID 排序后交给后端，避免并发批量写入互相等待行锁。
func (s *Store) saveAll(ctx context.Context, ns string, writes []durable.Write) (err error) {
	defer func() { err = durable.JoinLeaseLost(ctx, err) }()
	if err := durable.ValidateWrites(writes); err != nil {
		return err
	}
	if len(writes) == 0 {
		return nil
	}
	rows := make([]SnapshotWrite, len(writes))
	for i, write := range writes {
		l, ok := s.held(ns, write.ID)
		if !ok {
			return fmt.Errorf("%w：本进程未持有 %q 的锁", durable.ErrLeaseLost, write.ID)
		}
		data, err := json.Marshal(write.Snapshot)
		if err != nil {
			return err
		}
		rows[i] = SnapshotWrite{Lease: l, Data: data}
	}
	slices.SortFunc(rows, func(a, b SnapshotWrite) int { return strings.Compare(a.Lease.ID, b.Lease.ID) })
	start := time.Now()
	err = s.cfg.Backend.SaveSnapshots(ctx, ns, rows, s.cfg.LeaseTTL)
	lost := errors.Is(err, durable.ErrLeaseLost)
	if err == nil || lost {
		s.mu.Lock()
		defer s.mu.Unlock()
		for _, row := range rows {
			k, h, ok := s.ownedLocked(row.Lease)
			switch {
			case !ok:
			case lost:
				// 后端不指明是哪一行被拒：整批按丢失处理，解锁时仍按令牌删除。
				s.loseLocked(k, h, false)
			default:
				s.extendLocked(h, start)
			}
		}
	}
	return err
}

// finishFences 在带租约校验的写操作返回后，按结果同步推后本地有效期或立即取消已丢失租约。
func (s *Store) finishFences(leases []Lease, start time.Time, err error) {
	if len(leases) == 0 {
		return
	}
	lost := errors.Is(err, durable.ErrLeaseLost)
	if err != nil && !lost {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range leases {
		k, h, ok := s.ownedLocked(l)
		switch {
		case !ok:
		case lost:
			s.loseLocked(k, h, false)
		default:
			s.extendLocked(h, start)
		}
	}
}

// scope 是 Store 的作用域，与根 Store 共享进程内闸门、持有表与续约。
type scope struct {
	root *Store
	ns   string
}

// Scope implements durable.Scoped: it returns an independent namespace without
// writing anything.
func (s *Store) Scope(name string) durable.Store { return &scope{root: s, ns: ScopeNS(name)} }

func (c *scope) Lock(ctx context.Context, id string) (context.Context, func() error, error) {
	lockCtx, _, unlock, err := c.root.lockLease(ctx, c.ns, id)
	return lockCtx, unlock, err
}

func (c *scope) Load(ctx context.Context, id string) (*durable.Snapshot, error) {
	return c.root.load(ctx, c.ns, id)
}

func (c *scope) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	return c.root.saveAll(ctx, c.ns, []durable.Write{{ID: id, Snapshot: snap}})
}

func (c *scope) SaveAll(ctx context.Context, writes ...durable.Write) error {
	return c.root.saveAll(ctx, c.ns, writes)
}

// RemoveScope implements durable.Scoped. It does not wait for holders in
// progress.
func (s *Store) RemoveScope(ctx context.Context, name string) error {
	return s.cfg.Backend.RemoveScope(ctx, ScopeNS(name))
}

// PruneRemoved implements durable.Scoped. After a tombstone is reclaimed a
// late write to the same name succeeds, so olderThan must exceed the longest
// retry or recovery window.
func (s *Store) PruneRemoved(ctx context.Context, olderThan time.Duration) error {
	if olderThan < 0 {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "墓碑保留时长不能为负：%v", olderThan)
	}
	return s.cfg.Backend.PruneScopes(ctx, olderThan)
}

// StopRenew stops renewing the held leases match selects, without releasing
// them: the holder still believes it holds the lock. It simulates a paused or
// crashed holder in tests of a Backend.
func (s *Store) StopRenew(match func(Lease) bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, h := range s.owners {
		if match(h.lease) {
			h.renew = false
		}
	}
}

func (s *Store) now() time.Time {
	if s == nil || s.cfg.Clock == nil {
		return time.Now()
	}
	return s.cfg.Clock.Now()
}

// background 定期批量续约本进程持有的租约，并清理过期已久的租约。
func (s *Store) background() {
	defer close(s.renewDone)
	ticker := time.NewTicker(s.cfg.RenewInterval)
	defer ticker.Stop()
	lastCleanup := s.now()
	for {
		select {
		case <-s.stop:
			return
		case <-ticker.C:
		}
		s.renew()
		if s.now().Sub(lastCleanup) >= s.cfg.ExpiredGrace {
			lastCleanup = s.now()
			// 持久操作 ID 由执行键派生，崩溃留下的租约可能永远不会再被获取；
			// 删除是安全的，旧持有者写入时因令牌不存在而被拒。
			ctx, cancel := s.bgOpContext()
			s.reportBackground("cleanup", s.cfg.RenewBackend.DeleteExpiredLeases(ctx, s.cfg.ExpiredGrace))
			cancel()
		}
	}
}

func (s *Store) renew() {
	var leases []Lease
	s.mu.Lock()
	for _, h := range s.owners {
		if h.renew {
			leases = append(leases, h.lease)
		}
	}
	s.mu.Unlock()
	if len(leases) == 0 {
		return
	}
	ctx, cancel := s.bgOpContext()
	defer cancel()
	start := time.Now()
	lost, err := s.cfg.RenewBackend.RenewLeases(ctx, leases, s.cfg.LeaseTTL)
	if err != nil {
		// 结果未知：不判丢失，由本地有效期兜底。
		s.reportBackground("renew", err)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, l := range leases {
		k, h, ok := s.ownedLocked(l)
		switch {
		case !ok || h.cancel == nil:
		case slices.Contains(lost, l):
			s.loseLocked(k, h, true)
		default:
			s.extendLocked(h, start)
		}
	}
}

// Close rejects new Locks, waits until ctx ends for current holders to unlock,
// then stops renewal and releases the remaining leases within one shared budget
// of OpTimeout, so Close takes at most about the wait ctx allows plus OpTimeout
// however many leases remain. Leases not released in time expire after
// LeaseTTL. It does not close the Backend. On timeout it returns the ctx
// error, and later writes of holders still running may fail because their
// lease was taken over; a goroutine keeps waiting for them until they all
// unlock. A concurrent or later Close only waits
// for that first Close to finish its cleanup: it returns nil even if the first
// one timed out, so nil from it does not mean every holder has unlocked.
func (s *Store) Close(ctx context.Context) error {
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		select {
		case <-s.closeDone:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	s.closed = true
	close(s.closing)
	s.mu.Unlock()
	defer close(s.closeDone)
	done := make(chan struct{})
	go func() {
		s.holders.Wait()
		close(done)
	}()
	var err error
	select {
	case <-done:
	case <-ctx.Done():
		err = ctx.Err()
		s.report("close", fmt.Errorf("关闭超时，仍有持有者未解锁，其租约将被强制释放: %w", err))
	}
	close(s.stop)
	s.bgCancel()
	<-s.renewDone
	s.mu.Lock()
	remaining := make([]Lease, 0, len(s.owners))
	for k, h := range s.owners {
		h.renew = false
		remaining = append(remaining, h.lease)
		if h.cancel != nil {
			s.loseLocked(k, h, false)
		}
	}
	s.mu.Unlock()
	releaseCtx, cancel := s.opContext()
	defer cancel()
	for i, l := range remaining {
		if releaseCtx.Err() != nil {
			s.report("close", fmt.Errorf("释放预算用尽，%d 个租约未释放，将在 LeaseTTL 后过期: %w", len(remaining)-i, releaseCtx.Err()))
			break
		}
		s.releaseWith(releaseCtx, l)
	}
	return err
}
