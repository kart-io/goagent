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
	"sync"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

const ledgerFormat = "goagent-model-budget"

// Config is supplied by the host. RootKey identifies one logical run.
//
// Every limit is owned by the caller: MaxModelRequests, MaxReservedTokens,
// MaxToolCalls, MaxAgentCalls and DeadlineUnixMilli mean "unlimited" when 0.
// The configuration is persisted with a durable ledger and must not change for
// the lifetime of RootKey, so a ledger written while 0 was filled with a
// default must keep passing that default explicitly.
type Config struct {
	RootKey, Version   string
	MaxModelRequests   int
	MaxReservedTokens  int    `json:",omitzero"`
	MaxToolCalls       int    `json:",omitzero"`
	DeadlineUnixMilli  int64  `json:",omitzero"`
	TokenPolicyVersion string `json:",omitempty"`
	MaxAgentCalls      int    `json:",omitzero"`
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
}

// Controller is safe for concurrent use. Durable controllers coordinate via Store locks.
type Controller struct {
	config Config
	store  durable.Store
	mu     sync.Mutex
	memory ledger
	pool   *Pool
}

// Option configures a Controller when it is created.
type Option func(*options)

type options struct {
	parent    *Pool
	parentSet bool
}

// WithParent attaches the controller to a shared pool: every reservation must
// fit both the run's own Config and the pool, and fails with
// errors.ErrPoolBudgetExceeded or errors.ErrBudgetFrozen when the pool refuses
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
		return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "内存预算不能挂接持久预算池").WithComponent("budget").WithOperation("new")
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
		return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "budget requires root key, version and non-negative limits").WithComponent("budget").WithOperation("new")
	}
	if config.MaxAgentCalls < 0 {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "negative agent call limit").WithComponent("budget").WithOperation("new")
	}
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	if o.parentSet && o.parent == nil {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "预算池不能为 nil").WithComponent("budget").WithOperation("new")
	}
	c := &Controller{config: config, pool: o.parent, memory: ledger{Config: config, Entries: map[string]entry{}}}
	if p := c.pool; p != nil {
		c.memory.Parent = p.config.Key
		if p.config.MaxReservedTokens > 0 && (config.MaxReservedTokens == 0 || config.TokenPolicyVersion != p.config.TokenPolicyVersion) {
			return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "预算池限 Token 时，运行须限 Token 且 TokenPolicyVersion 与池相同").WithComponent("budget").WithOperation("new")
		}
	}
	return c, nil
}

// NewDurable binds an immutable budget policy to a stable root record.
func NewDurable(config Config, store durable.Store, opts ...Option) (*Controller, error) {
	if store == nil {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "budget store required").WithComponent("budget").WithOperation("new_durable")
	}
	c, err := newController(config, opts)
	if err != nil {
		return nil, err
	}
	if c.pool != nil && c.pool.store == nil {
		return nil, agentErrors.Newf(agentErrors.CodeInvalidConfig, "持久预算须挂接持久预算池").WithComponent("budget").WithOperation("new_durable")
	}
	c.store = store
	err = c.transaction(context.Background(), true, func(*ledger) error { return nil })
	return c, err
}

// IsDurable reports whether admission is persisted across processes.
func (c *Controller) IsDurable() bool { return c != nil && c.store != nil }

// Configuration returns a value copy for model intent identity.
func (c *Controller) Configuration() Config { return c.config }

type contextKey struct{}

// WithController shares one controller with child model and tool invocations.
func WithController(ctx context.Context, c *Controller) context.Context {
	return context.WithValue(ctx, contextKey{}, c)
}

// FromContext returns the host-provided budget, if any.
func FromContext(ctx context.Context) (*Controller, bool) {
	c, _ := ctx.Value(contextKey{}).(*Controller)
	return c, c != nil
}

func (c *Controller) storageID() string {
	b, _ := json.Marshal([]string{c.config.RootKey, "budget"})
	d := sha256.Sum256(b)
	return "goagent/budget/" + hex.EncodeToString(d[:])
}

func clone(l ledger) ledger {
	return ledger{Config: l.Config, Entries: maps.Clone(l.Entries), AgentCalls: maps.Clone(l.AgentCalls), Tools: maps.Clone(l.Tools), Parent: l.Parent}
}

func (c *Controller) transaction(ctx context.Context, write bool, fn func(*ledger) error) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var l ledger
	if c.store == nil {
		l = clone(c.memory)
	}
	if c.store != nil {
		id := c.storageID()
		unlock, e := c.store.Lock(ctx, id)
		if e != nil {
			return e
		}
		defer func() { err = errors.Join(err, unlock()) }()
		s, e := c.store.Load(ctx, id)
		if errors.Is(e, os.ErrNotExist) {
			l = ledger{Config: c.config, Entries: map[string]entry{}, Parent: c.memory.Parent}
		} else if e != nil {
			return e
		} else {
			// 从零值解码，避免JSON缺省字段继承当前配置或上次内存快照。
			l = ledger{}
			if s != nil && s.Version != ledgerFormat {
				return agentErrors.Newf(agentErrors.CodeStateValidation, "unsupported budget record format %q; expected %q", s.Version, ledgerFormat).WithComponent("budget").WithOperation("transaction")
			}
			if s == nil || s.RunID != id || json.Unmarshal(s.Data, &l) != nil {
				return agentErrors.Newf(agentErrors.CodeStateValidation, "invalid budget record").WithComponent("budget").WithOperation("transaction")
			}
		}
	}
	if l.Parent != c.memory.Parent {
		return agentErrors.Newf(agentErrors.CodeStateValidation, "运行账本挂接的预算池 %q 与本次 %q 不同，不能换池、去池或在池键轮换后续跑", l.Parent, c.memory.Parent).WithComponent("budget").WithOperation("transaction")
	}
	if l.Config != c.config || l.Entries == nil || exceeds(len(l.Entries), c.config.MaxModelRequests) {
		return agentErrors.Newf(agentErrors.CodeStateValidation, "budget configuration or record changed").WithComponent("budget").WithOperation("transaction")
	}
	for key, item := range l.Entries {
		if key == "" || item.Estimate < 0 || (c.config.MaxReservedTokens > 0 && item.Estimate == 0) {
			return agentErrors.Newf(agentErrors.CodeStateValidation, "invalid reservation record").WithComponent("budget").WithOperation("transaction")
		}
		if err := item.Evidence.Validate(); err != nil {
			return agentErrors.Wrap(err, agentErrors.CodeStateValidation, "invalid reservation record").WithComponent("budget").WithOperation("transaction")
		}
	}

	if reserved, e := reservedTokens(&l); e != nil || (c.config.MaxReservedTokens > 0 && reserved > c.config.MaxReservedTokens) {
		return agentErrors.Newf(agentErrors.CodeStateValidation, "无效的 Token 预算记录").WithComponent("budget").WithOperation("transaction")
	}
	if c.config.MaxToolCalls > 0 && len(l.Tools) > c.config.MaxToolCalls {
		return agentErrors.Newf(agentErrors.CodeStateValidation, "无效的工具预算记录").WithComponent("budget").WithOperation("transaction")
	}
	for key, used := range l.Tools {
		if key == "" || !used {
			return agentErrors.Newf(agentErrors.CodeStateValidation, "无效的工具执行记录").WithComponent("budget").WithOperation("transaction")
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
	// 先写池后写运行：两次写之间崩溃只会让池多算，该运行下一次写事务按账本覆盖纠正。
	if write && c.pool != nil {
		after, e := ledgerUsage(&l)
		if e != nil {
			return e
		}
		if e = c.pool.settle(ctx, c.config.RootKey, before, after); e != nil {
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

// Reserve persists admission before a network call. Reusing an uncertain key is rejected.
func (c *Controller) Reserve(ctx context.Context, key string) error {
	if err := c.checkDeadline(ctx); err != nil {
		return err
	}
	if c.config.MaxReservedTokens > 0 {
		return agentErrors.ErrTokenEstimateRequired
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
		return agentErrors.Newf(agentErrors.CodeInvalidConfig, "持久工具执行必须绑定持久根预算").WithComponent("budget").WithOperation("reserve_tool")
	}
	if key == "" {
		return agentErrors.Newf(agentErrors.CodeInvalidInput, "工具执行键必填").WithComponent("budget").WithOperation("reserve_tool")
	}
	return c.transaction(ctx, true, func(l *ledger) error {
		if err := c.checkDeadline(ctx); err != nil {
			return err
		}
		if l.Tools[key] {
			return agentErrors.ErrReservationExists
		}
		if c.config.MaxToolCalls > 0 && len(l.Tools) >= c.config.MaxToolCalls {
			return agentErrors.ErrModelBudgetExceeded
		}
		if l.Tools == nil {
			l.Tools = map[string]bool{}
		}
		l.Tools[key] = true
		return nil
	})
}

// Bind binds the root budget and absolute deadline, propagating the deadline to
// graph nodes and all subtasks.
func Bind(ctx context.Context, c *Controller) (context.Context, context.CancelFunc) {
	ctx = WithController(ctx, c)
	if c != nil && c.config.DeadlineUnixMilli > 0 {
		return context.WithDeadline(ctx, time.UnixMilli(c.config.DeadlineUnixMilli))
	}
	return context.WithCancel(ctx)
}

func (c *Controller) checkDeadline(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if c.config.DeadlineUnixMilli > 0 && !time.Now().Before(time.UnixMilli(c.config.DeadlineUnixMilli)) {
		return fmt.Errorf("根预算截止时间已到: %w", context.DeadlineExceeded)
	}
	return nil
}

func reservedTokens(l *ledger) (int, error) {
	total := 0
	for _, item := range l.Entries {
		if item.Estimate < 0 || item.Estimate > math.MaxInt-total {
			return 0, agentErrors.Newf(agentErrors.CodeStateValidation, "invalid token reservation").WithComponent("budget").WithOperation("reserved_tokens")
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
