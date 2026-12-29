// Package budget bounds model request admission across a host-owned execution.
// Reservations are conservative: a crash never refunds an uncertain request.
package budget

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"reflect"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

const ledgerFormat = "goagent-model-budget"

// Config is supplied by the host. RootKey identifies one logical run.
//
// Every limit is owned by the caller: MaxModelRequests, MaxReservedTokens,
// MaxToolCalls, MaxAgentCalls and DeadlineUnixMilli mean "unlimited" when 0.
// The configuration is persisted with a durable ledger and must not change for
// the lifetime of RootKey, so a ledger written while 0 was filled with a
// default must keep passing that default explicitly.
//
// LineageLimits adds per-branch limits on top of these root limits.
type Config struct {
	RootKey, Version   string
	MaxModelRequests   int
	MaxReservedTokens  int            `json:",omitzero"`
	MaxToolCalls       int            `json:",omitzero"`
	DeadlineUnixMilli  int64          `json:",omitzero"`
	TokenPolicyVersion string         `json:",omitempty"`
	MaxAgentCalls      int            `json:",omitzero"`
	LineageLimits      []LineageLimit `json:",omitempty"`
}

// Snapshot distinguishes conservative reservations from known token evidence.
type Snapshot struct {
	ReservedRequests, KnownUsageEntries, UnknownUsageEntries int
	KnownTokens                                              interfaces.TokenUsage
	ReservedTokens, ReservedToolCalls, KnownTokenDelta       int
}
type entry struct {
	Estimate     int `json:",omitzero"`
	Evidence     usage.Evidence
	AgentCallKey string `json:",omitempty"`
}
type ledger struct {
	Config     Config
	Entries    map[string]entry
	AgentCalls map[string]usage.Owner `json:",omitempty"`
	Tools      map[string]bool        `json:",omitempty"`
	// Parent 是挂接的预算池键；恢复时换池或去掉池都会被拒绝，运行不能借此逃出租户额度。
	Parent string `json:",omitempty"`
	// Revision 单调递增，作为预算池写入的接管代次围栏（D-09）。
	Revision uint64 `json:",omitzero"`
}

// Controller is safe for concurrent use. Durable controllers coordinate via Store locks.
type Controller struct {
	config Config
	store  durable.Store
	clock  interfaces.Clock
	mu     ctxMutex
	memory ledger
	pool   *Pool
}

// Option configures a Controller when it is created.
type Option func(*options)

type options struct {
	parent    *Pool
	parentSet bool
	clock     interfaces.Clock
	clockSet  bool
}

// WithClock supplies an instance-level clock for deadline evaluation. When
// omitted, the clock of the execution scope in the call's context is used, or
// interfaces.SystemClock() without one.
func WithClock(clock interfaces.Clock) Option {
	return func(o *options) { o.clock, o.clockSet = clock, true }
}

// WithParent attaches the controller to a shared pool: every reservation must
// fit both the run's own Config and the pool, and fails with
// ErrPoolBudgetExceeded or ErrBudgetFrozen when the pool refuses
// it. An in-memory controller needs a pool from NewPool, a durable one a pool
// from NewDurablePool. In-memory runs on one pool need distinct RootKeys. A
// durable run must be reopened with the same pool, so a run whose pool key was
// rotated cannot be resumed.
func WithParent(p *Pool) Option {
	return func(o *options) { o.parent, o.parentSet = p, true }
}

// New creates an in-memory request budget.
func New(config Config, opts ...Option) (*Controller, error) {
	c, err := newController(config, opts)
	if err != nil {
		return nil, err
	}
	if c.pool != nil && c.pool.store != nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "内存预算不能挂接持久预算池")
	}
	if c.pool != nil {
		if err = c.pool.claim(config.RootKey); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func newController(config Config, opts []Option) (*Controller, error) {
	if config.RootKey == "" || config.Version == "" || config.MaxModelRequests < 0 || config.MaxReservedTokens < 0 || config.MaxToolCalls < 0 || config.DeadlineUnixMilli < 0 || (config.MaxReservedTokens > 0 && config.TokenPolicyVersion == "") {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "budget requires root key, version and non-negative limits")
	}
	if config.MaxAgentCalls < 0 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "negative agent call limit")
	}
	if err := validateLimits(config); err != nil {
		return nil, err
	}
	config.LineageLimits = cloneLimits(config.LineageLimits)
	var o options
	for _, opt := range opts {
		if opt != nil {
			opt(&o)
		}
	}
	if o.parentSet && o.parent == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "预算池不能为 nil")
	}
	if o.clockSet && o.clock == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "时钟不能为 nil")
	}
	c := &Controller{mu: newCtxMutex(), config: config, clock: o.clock, pool: o.parent, memory: ledger{Config: config, Entries: map[string]entry{}}}
	if p := c.pool; p != nil {
		c.memory.Parent = p.config.Key
		if p.config.MaxReservedTokens > 0 && (config.MaxReservedTokens == 0 || config.TokenPolicyVersion != p.config.TokenPolicyVersion) {
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "预算池限 Token 时，运行须限 Token 且 TokenPolicyVersion 与池相同")
		}
	}
	return c, nil
}

// NewDurable binds an immutable budget policy to a stable root record without
// accessing the store; store validation and persistence run under the caller's
// context on the first budget operation (such as Reserve, Snapshot, or Attribution).
// Config strings and later reservation, tool and owner keys must be valid UTF-8,
// because the ledger is stored as JSON.
func NewDurable(config Config, store durable.Store, opts ...Option) (*Controller, error) {
	if store == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "budget store required")
	}
	if !validText(config.RootKey, config.Version, config.TokenPolicyVersion) || slices.ContainsFunc(config.LineageLimits, func(l LineageLimit) bool { return !validText(l.Prefix...) }) {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "持久预算的 RootKey、版本与分支路径须为合法 UTF-8")
	}
	c, err := newController(config, opts)
	if err != nil {
		return nil, err
	}
	if c.pool != nil && c.pool.store == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "持久预算须挂接持久预算池")
	}
	c.store = store
	return c, nil
}

// validText 判断各字符串能否原样存入 JSON 账本：非法 UTF-8 会变成替换字符，不同的键因此合并。
func validText(values ...string) bool {
	return !slices.ContainsFunc(values, func(s string) bool { return !utf8.ValidString(s) })
}

// checkKeys 只约束持久账本；内存账本以原文为键，不受影响。
func (c *Controller) checkKeys(keys ...string) error {
	if c.store != nil && !validText(keys...) {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "持久预算的键须为合法 UTF-8：%q", keys)
	}
	return nil
}

// IsDurable reports whether admission is persisted across processes.
func (c *Controller) IsDurable() bool { return c != nil && c.store != nil }

// Configuration returns a value copy for model intent identity.
func (c *Controller) Configuration() Config {
	config := c.config
	config.LineageLimits = cloneLimits(config.LineageLimits)
	return config
}

// Bounded reports whether a limit on the run or its pool eventually stops a
// model loop: model requests, reserved tokens or a deadline. MaxToolCalls,
// MaxAgentCalls and LineageLimits do not count, because a loop can keep going
// on rejected or invalid tool calls, without calling a sub-agent or without
// matching a branch.
func (c *Controller) Bounded() bool {
	if c.config.MaxModelRequests > 0 || c.config.MaxReservedTokens > 0 || c.config.DeadlineUnixMilli > 0 {
		return true
	}
	p := c.pool
	return p != nil && (p.config.MaxModelRequests > 0 || p.config.MaxReservedTokens > 0)
}

type contextKey struct{}

// WithController shares one controller with child model and tool invocations.
func WithController(ctx context.Context, c *Controller) context.Context {
	return context.WithValue(ctx, contextKey{}, c)
}

// FromContext returns the host-provided budget, if any.
func FromContext(ctx context.Context) (*Controller, bool) {
	if ctx == nil {
		return nil, false
	}
	if c, _ := ctx.Value(contextKey{}).(*Controller); c != nil {
		return c, true
	}
	if view, ok := execscope.Find[interface{ Budget() *Controller }](ctx); ok {
		if c := view.Budget(); c != nil {
			return c, true
		}
	}
	return nil, false
}

func (c *Controller) storageID() string {
	b, _ := json.Marshal([]string{c.config.RootKey, "budget"})
	d := sha256.Sum256(b)
	return "goagent/budget/" + hex.EncodeToString(d[:])
}

func clone(l ledger) ledger {
	return ledger{Config: l.Config, Entries: maps.Clone(l.Entries), AgentCalls: maps.Clone(l.AgentCalls), Tools: maps.Clone(l.Tools), Parent: l.Parent, Revision: l.Revision}
}

// ctxMutex 是等待时响应 ctx 的互斥锁：持有者可能正在等持久锁或慢存储，后来者不能因此失去自己的超时与取消。
type ctxMutex chan struct{}

func newCtxMutex() ctxMutex { return make(ctxMutex, 1) }

func (m ctxMutex) lock(ctx context.Context) error {
	select {
	case m <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m ctxMutex) unlock() { <-m }

func (c *Controller) transaction(ctx context.Context, write bool, fn func(*ledger) error) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = c.mu.lock(ctx); err != nil {
		return err
	}
	defer c.mu.unlock()
	var l ledger
	if c.store == nil {
		l = clone(c.memory)
	}
	if c.store != nil {
		id := c.storageID()
		lockCtx, unlock, e := c.store.Lock(ctx, id)
		if e != nil {
			return e
		}
		ctx = lockCtx
		defer func() { err = durable.JoinLeaseLost(lockCtx, errors.Join(err, unlock())) }()
		s, e := c.store.Load(ctx, id)
		if errors.Is(e, os.ErrNotExist) {
			l = ledger{Config: c.config, Entries: map[string]entry{}, Parent: c.memory.Parent}
		} else if e != nil {
			return e
		} else {
			// 从零值解码，避免JSON缺省字段继承当前配置或上次内存快照。
			l = ledger{}
			if s != nil && s.Version != ledgerFormat {
				return agentErrors.Newf(agentErrors.KindInvalidInput, "unsupported budget record format %q; expected %q", s.Version, ledgerFormat)
			}
			if s == nil || s.RunID != id || json.Unmarshal(s.Data, &l) != nil {
				return agentErrors.Newf(agentErrors.KindInvalidInput, "invalid budget record")
			}
		}
	}
	if l.Parent != c.memory.Parent {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "运行账本挂接的预算池 %q 与本次 %q 不同，不能换池、去池或在池键轮换后续跑", l.Parent, c.memory.Parent)
	}
	if !reflect.DeepEqual(l.Config, c.config) || l.Entries == nil || exceeds(len(l.Entries), c.config.MaxModelRequests) {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "budget configuration or record changed")
	}
	for key, item := range l.Entries {
		if key == "" || item.Estimate < 0 || (c.config.MaxReservedTokens > 0 && item.Estimate == 0) {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "invalid reservation record")
		}
		if err := item.Evidence.Validate(); err != nil {
			return agentErrors.Wrap(err, agentErrors.KindInvalidInput, "invalid reservation record")
		}
	}

	if reserved, e := reservedTokens(&l); e != nil || (c.config.MaxReservedTokens > 0 && reserved > c.config.MaxReservedTokens) {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "无效的 Token 预算记录")
	}
	if c.config.MaxToolCalls > 0 && len(l.Tools) > c.config.MaxToolCalls {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "无效的工具预算记录")
	}
	for key, used := range l.Tools {
		if key == "" || !used {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "无效的工具执行记录")
		}
	}
	if err = c.validateAttribution(&l); err != nil {
		return err
	}
	before, err := ledgerUsage(&l)
	if err != nil {
		return err
	}
	if err = fn(&l); err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if write {
		l.Revision++
	}
	// 同 Store 时将运行账本与共享池通过 SaveAll 原子提交并同时校验两把锁；
	// 跨 Store 时先带单调 Revision 围栏写池再写账本，旧执行者迟到写入无法令池少算（D-09）。
	if write && c.pool != nil {
		after, e := ledgerUsage(&l)
		if e != nil {
			return e
		}
		if c.store != nil && sameStore(c.store, c.pool.store) {
			data, e := json.Marshal(l)
			if e != nil {
				return e
			}
			id := c.storageID()
			if e = c.pool.settleWithRunLedger(ctx, c.config.RootKey, before, after, l.Revision, id, data); e != nil {
				return e
			}
			c.memory = l
			return nil
		}
		if e = c.pool.settle(ctx, c.config.RootKey, before, after, l.Revision); e != nil {
			return e
		}
	}
	if write && c.store != nil {
		data, e := json.Marshal(l)
		if e != nil {
			return e
		}
		id := c.storageID()
		if e = c.store.Save(ctx, id, &durable.Snapshot{RunID: id, Version: ledgerFormat, Data: data}); e != nil {
			return e
		}
	}
	if write {
		c.memory = l
	}
	return nil
}

func sameStore(a, b durable.Store) bool {
	if a == nil || b == nil {
		return false
	}
	// 按值判断：包装器可能内嵌含 map 等不可比较值的 Store，只看类型会在比较时 panic。
	if !reflect.ValueOf(a).Comparable() || !reflect.ValueOf(b).Comparable() {
		return false
	}
	return a == b
}

// Reserve persists admission before a network call. Reusing an uncertain key is rejected.
func (c *Controller) Reserve(ctx context.Context, key string) error {
	if err := c.checkDeadline(ctx); err != nil {
		return err
	}
	if c.config.MaxReservedTokens > 0 {
		return ErrTokenEstimateRequired
	}
	return c.ReserveEstimated(ctx, key, 0)
}

// Remaining returns the number of model requests that can still be reserved;
// a durable budget is read under the Store lock and counts reservations from
// other processes. The result is only a point-in-time snapshot and concurrent
// reservations may consume the remainder immediately; admission is still
// decided by Reserve. With a parent pool the result is the smaller of the
// run's and the pool's remainder, and 0 while the pool is frozen. A nil
// receiver, or no request limit on the run or its pool, returns
// constants.BudgetUnlimited, so it can be used directly with FromContext.
func (c *Controller) Remaining(ctx context.Context) (remaining int, err error) {
	if c == nil {
		return constants.BudgetUnlimited, nil
	}
	err = c.transaction(ctx, false, func(l *ledger) error {
		remaining = constants.BudgetUnlimited
		if c.config.MaxModelRequests > 0 {
			remaining = c.config.MaxModelRequests - len(l.Entries)
		}
		if c.pool == nil {
			return nil
		}
		n, e := c.pool.remaining(ctx, c.config.RootKey, len(l.Entries))
		remaining = min(remaining, n)
		return e
	})
	return
}

// Frozen reports whether the parent pool is frozen, so a caller can skip
// work that must precede a reservation. Like Remaining it is a point-in-time
// snapshot; Reserve still decides admission. A nil receiver or a run without
// a parent pool is never frozen.
func (c *Controller) Frozen(ctx context.Context) (bool, error) {
	if c == nil || c.pool == nil {
		return false, nil
	}
	s, err := c.pool.Snapshot(ctx)
	return s.Frozen, err
}

// RecordUsage records complete basic usage through the same evidence path.
// nil records unknown usage. Source remains unspecified unless the caller uses RecordEvidence.
func (c *Controller) RecordUsage(ctx context.Context, key string, u *interfaces.TokenUsage) error {
	e := usage.Evidence{}
	if u != nil {
		e.Tokens = *u
		e.KnownFields = usage.BasicFields
		if u.ReasoningTokens > 0 {
			e.KnownFields |= usage.Reasoning
		}
		if u.ToolUsePromptTokens > 0 {
			e.KnownFields |= usage.ToolUsePrompt
		}
		if u.CachedTokens > 0 {
			e.KnownFields |= usage.Cached
		}
	}
	_, err := c.RecordEvidence(ctx, key, usage.Lineage(ctx), e)
	return err
}

// Snapshot returns the same root aggregation as Attribution.
func (c *Controller) Snapshot(ctx context.Context) (out Snapshot, err error) {
	err = c.transaction(ctx, false, func(l *ledger) error { var e error; out, e = rootSnapshot(l); return e })
	return
}

// ReserveEstimated conservatively reserves one request and its host token estimate.
func (c *Controller) ReserveEstimated(ctx context.Context, key string, tokens int) error {
	return c.ReserveAttributed(ctx, key, tokens, usage.Lineage(ctx))
}

// ReserveTool reserves one actual tool execution; journal replay should not
// call it. A retry is a new actual execution and should use a new key.
func (c *Controller) ReserveTool(ctx context.Context, key string) error {
	if durable.HasJournal(ctx) && !c.IsDurable() {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "持久工具执行必须绑定持久根预算")
	}
	if key == "" {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "工具执行键必填")
	}
	if err := c.checkKeys(key); err != nil {
		return err
	}
	return c.transaction(ctx, true, func(l *ledger) error {
		if err := c.checkDeadline(ctx); err != nil {
			return err
		}
		if l.Tools[key] {
			return ErrReservationExists
		}
		if c.config.MaxToolCalls > 0 && len(l.Tools) >= c.config.MaxToolCalls {
			return ErrModelBudgetExceeded
		}
		if l.Tools == nil {
			l.Tools = map[string]bool{}
		}
		l.Tools[key] = true
		return nil
	})
}

func (c *Controller) nowFrom(ctx context.Context) time.Time {
	if c != nil && c.clock != nil {
		return c.clock.Now()
	}
	return execscope.Now(ctx)
}

// Bind binds the root budget and absolute deadline, propagating the deadline to
// graph nodes and all subtasks.
func Bind(ctx context.Context, c *Controller) (context.Context, context.CancelFunc) {
	ctx = WithController(ctx, c)
	if c != nil && c.config.DeadlineUnixMilli > 0 {
		deadline := time.UnixMilli(c.config.DeadlineUnixMilli)
		before := time.Now() // wallclock: 判断时钟是否就是墙钟。
		now := c.nowFrom(ctx)
		after := time.Now() // wallclock: 同上。
		if !now.Before(before) && !now.After(after) {
			// 与墙钟一致时保留准确的截止时间，不经剩余时长换算。
			return context.WithDeadline(ctx, deadline)
		}
		if !now.Before(deadline) {
			// wallclock: 立即构造已过期的 context.DeadlineExceeded。
			return context.WithDeadline(ctx, time.Now().Add(-time.Nanosecond))
		}
		return context.WithTimeout(ctx, deadline.Sub(now))
	}
	return context.WithCancel(ctx)
}

func (c *Controller) checkDeadline(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.config.DeadlineUnixMilli > 0 && !c.nowFrom(ctx).Before(time.UnixMilli(c.config.DeadlineUnixMilli)) {
		return fmt.Errorf("%w: %w", ErrDeadlineReached, context.DeadlineExceeded)
	}
	return nil
}

func reservedTokens(l *ledger) (int, error) {
	total := 0
	for _, item := range l.Entries {
		if item.Estimate < 0 || item.Estimate > math.MaxInt-total {
			return 0, agentErrors.Newf(agentErrors.KindInvalidInput, "invalid token reservation")
		}
		total += item.Estimate
	}
	return total, nil
}

func ledgerUsage(l *ledger) (poolUsage, error) {
	tokens, err := reservedTokens(l)
	return poolUsage{Requests: len(l.Entries), Tokens: tokens, Tools: len(l.Tools), Agents: len(l.AgentCalls)}, err
}

// exceeds reports whether n is above limit, where limit 0 means unlimited.
func exceeds(n, limit int) bool { return limit > 0 && n > limit }
