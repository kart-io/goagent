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

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
)

const poolFormat = "goagent-budget-pool"

// PoolConfig is the policy of a budget pool shared by several runs, such as
// all runs of one tenant. Limits are cumulative and 0 means unlimited; the
// pool never refunds, so a host that wants a quota per time window rotates
// Key (for example tenant plus date). Limits are not persisted: every
// admission checks the limits of the PoolConfig the pool was opened with, so
// a host may raise or lower them at any time.
type PoolConfig struct {
	Key                string
	MaxModelRequests   int
	MaxReservedTokens  int
	MaxToolCalls       int
	MaxAgentCalls      int
	TokenPolicyVersion string
}

// PoolSnapshot is the usage summed over every run attached to a pool.
type PoolSnapshot struct {
	ModelRequests, ReservedTokens, ToolCalls, AgentCalls int
	Runs                                                 int
	Frozen                                               bool
	Reason                                               string
}

// Pool is a budget shared by every Controller attached to it with
// WithParent. A reservation is admitted only if both the run and the pool
// have room. Each in-memory run needs its own RootKey within a pool; durable
// controllers with the same RootKey share one ledger and count once. Freeze
// makes every later reservation of every attached run fail with
// ErrBudgetFrozen. Pool is safe for concurrent use; a durable pool
// coordinates processes through Store locks.
type Pool struct {
	config PoolConfig
	store  durable.Store
	mu     ctxMutex
	memory poolRecord
	// roots 只用于内存池：内存账本各自独立，同一 RootKey 的两个运行会在池里互相覆盖用量。
	roots map[string]bool
}

// poolUsage 是一次运行在池里登记的用量，由运行账本算出后整体覆盖。
type poolUsage struct {
	Requests int `json:",omitzero"`
	Tokens   int `json:",omitzero"`
	Tools    int `json:",omitzero"`
	Agents   int `json:",omitzero"`
}

type poolRecord struct {
	Key          string
	Frozen       bool                 `json:",omitzero"`
	Reason       string               `json:",omitempty"`
	Runs         map[string]poolUsage `json:",omitempty"`
	RunRevisions map[string]uint64    `json:",omitempty"`
}

// NewPool creates an in-memory pool; only in-memory controllers can attach to it.
func NewPool(config PoolConfig) (*Pool, error) {
	if config.Key == "" || config.MaxModelRequests < 0 || config.MaxReservedTokens < 0 || config.MaxToolCalls < 0 || config.MaxAgentCalls < 0 || (config.MaxReservedTokens > 0 && config.TokenPolicyVersion == "") {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "预算池需要 Key 与非负限额，限 Token 时需要 TokenPolicyVersion")
	}
	return &Pool{mu: newCtxMutex(), config: config, memory: poolRecord{Key: config.Key}}, nil
}

// NewDurablePool creates a pool persisted in store without accessing the store;
// persistence and validation run under the caller's context on the first pool
// operation. Only durable controllers can attach to it.
func NewDurablePool(config PoolConfig, store durable.Store) (*Pool, error) {
	if store == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "持久预算池需要 Store")
	}
	if !validText(config.Key) {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "持久预算池的 Key 须为合法 UTF-8")
	}
	p, err := NewPool(config)
	if err != nil {
		return nil, err
	}
	p.store = store
	return p, nil
}

// Freeze stops admission: every later reservation of every attached run
// fails with ErrBudgetFrozen until Unfreeze. Reason is required and
// reported by Snapshot.
func (p *Pool) Freeze(ctx context.Context, reason string) error {
	if reason == "" {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "冻结预算池须说明原因")
	}
	return p.transaction(ctx, func(r *poolRecord) (bool, error) {
		r.Frozen, r.Reason = true, reason
		return true, nil
	})
}

// Unfreeze lets attached runs reserve again.
func (p *Pool) Unfreeze(ctx context.Context) error {
	return p.transaction(ctx, func(r *poolRecord) (bool, error) {
		r.Frozen, r.Reason = false, ""
		return true, nil
	})
}

// Snapshot returns the usage summed over every attached run and the freeze state.
func (p *Pool) Snapshot(ctx context.Context) (out PoolSnapshot, err error) {
	err = p.transaction(ctx, func(r *poolRecord) (bool, error) {
		t := r.total()
		out = PoolSnapshot{ModelRequests: t.Requests, ReservedTokens: t.Tokens, ToolCalls: t.Tools, AgentCalls: t.Agents, Runs: len(r.Runs), Frozen: r.Frozen, Reason: r.Reason}
		return false, nil
	})
	return
}

// claim 登记内存运行的 RootKey，同一内存池内不得重复。
func (p *Pool) claim(root string) error {
	// 只用于内存池，持锁者不做 I/O，不需要 ctx。
	p.mu <- struct{}{}
	defer p.mu.unlock()
	if p.roots[root] {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "RootKey %q 已挂接到该内存预算池", root)
	}
	if p.roots == nil {
		p.roots = map[string]bool{}
	}
	p.roots[root] = true
	return nil
}

func (p *Pool) storageID() string {
	b, _ := json.Marshal([]string{p.config.Key, "budget-pool"})
	d := sha256.Sum256(b)
	return "goagent/budget-pool/" + hex.EncodeToString(d[:])
}

// transaction 在池锁内执行 fn；fn 返回 true 时写回记录。调用方若持有运行锁，须先取运行锁再进这里。
func (p *Pool) transaction(ctx context.Context, fn func(*poolRecord) (bool, error)) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = p.mu.lock(ctx); err != nil {
		return err
	}
	defer p.mu.unlock()
	r := poolRecord{
		Key:          p.memory.Key,
		Frozen:       p.memory.Frozen,
		Reason:       p.memory.Reason,
		Runs:         maps.Clone(p.memory.Runs),
		RunRevisions: maps.Clone(p.memory.RunRevisions),
	}
	id := p.storageID()
	if p.store != nil {
		lockCtx, unlock, e := p.store.Lock(ctx, id)
		if e != nil {
			return e
		}
		ctx = lockCtx
		defer func() { err = durable.JoinLeaseLost(lockCtx, errors.Join(err, unlock())) }()
		s, e := p.store.Load(ctx, id)
		switch {
		case errors.Is(e, os.ErrNotExist):
			r = poolRecord{Key: p.config.Key}
		case e != nil:
			return e
		case s == nil || s.RunID != id || s.Version != poolFormat:
			return agentErrors.Newf(agentErrors.KindInvalidInput, "无效的预算池记录")
		default:
			r = poolRecord{}
			if json.Unmarshal(s.Data, &r) != nil {
				return agentErrors.Newf(agentErrors.KindInvalidInput, "无效的预算池记录")
			}
		}
	}
	if err = r.validate(p.config.Key); err != nil {
		return err
	}
	write, err := fn(&r)
	if err != nil || !write {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if p.store != nil {
		data, e := json.Marshal(r)
		if e != nil {
			return e
		}
		if e = p.store.Save(ctx, id, &durable.Snapshot{RunID: id, Version: poolFormat, Data: data}); e != nil {
			return e
		}
	}
	p.memory = r
	return nil
}

func (r *poolRecord) validate(key string) error {
	if r.Key != key || (!r.Frozen && r.Reason != "") || (r.Frozen && r.Reason == "") {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "预算池记录与配置不符")
	}
	var t poolUsage
	for root, u := range r.Runs {
		if root == "" || u.Requests < 0 || u.Tokens < 0 || u.Tools < 0 || u.Agents < 0 || u == (poolUsage{}) ||
			u.Requests > math.MaxInt-t.Requests || u.Tokens > math.MaxInt-t.Tokens || u.Tools > math.MaxInt-t.Tools || u.Agents > math.MaxInt-t.Agents {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "无效的预算池用量")
		}
		t = t.add(u)
	}
	for root := range r.RunRevisions {
		if root == "" {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "无效的预算池版本记录")
		}
	}
	return nil
}

func (u poolUsage) add(v poolUsage) poolUsage {
	return poolUsage{u.Requests + v.Requests, u.Tokens + v.Tokens, u.Tools + v.Tools, u.Agents + v.Agents}
}

func (r *poolRecord) total() (t poolUsage) {
	for _, u := range r.Runs {
		t = t.add(u)
	}
	return t
}

func (p *Pool) applySettle(r *poolRecord, root string, before, after poolUsage, rev uint64) (bool, error) {
	curRev := r.RunRevisions[root]
	if rev > 0 && rev < curRev {
		return false, fmt.Errorf("%w：运行 %q 的预算池写入版本过期（%d < %d）", durable.ErrLeaseLost, root, rev, curRev)
	}
	target := after
	if rev > 0 && rev == curRev {
		// 同版本重试（池已写、账本未存崩溃）或同版本旧写入竞争：逐维取较大值，
		// 既不阻断崩溃恢复，也绝不允许旧写入把池用量拉低。
		old := r.Runs[root]
		target = poolUsage{
			Requests: max(old.Requests, after.Requests),
			Tokens:   max(old.Tokens, after.Tokens),
			Tools:    max(old.Tools, after.Tools),
			Agents:   max(old.Agents, after.Agents),
		}
	}
	grew := [4]bool{after.Requests > before.Requests, after.Tokens > before.Tokens, after.Tools > before.Tools, after.Agents > before.Agents}
	if grew != [4]bool{} {
		if r.Frozen {
			return false, ErrBudgetFrozen
		}
		t := r.total()
		old := r.Runs[root]
		sum := [4]int{t.Requests - old.Requests, t.Tokens - old.Tokens, t.Tools - old.Tools, t.Agents - old.Agents}
		add := [4]int{target.Requests, target.Tokens, target.Tools, target.Agents}
		limit := [4]int{p.config.MaxModelRequests, p.config.MaxReservedTokens, p.config.MaxToolCalls, p.config.MaxAgentCalls}
		for i := range grew {
			if grew[i] && (add[i] > math.MaxInt-sum[i] || exceeds(sum[i]+add[i], limit[i])) {
				return false, ErrPoolBudgetExceeded
			}
		}
	}
	changed := r.Runs[root] != target || rev > curRev
	if !changed {
		return false, nil
	}
	if target == (poolUsage{}) {
		delete(r.Runs, root)
	} else {
		if r.Runs == nil {
			r.Runs = map[string]poolUsage{}
		}
		r.Runs[root] = target
	}
	if rev > curRev {
		if r.RunRevisions == nil {
			r.RunRevisions = map[string]uint64{}
		}
		r.RunRevisions[root] = rev
	}
	return true, nil
}

// settle 把运行 root 的用量覆盖为 after，并按单调版本 rev 拒绝旧执行者的迟到覆盖（D-09）。
func (p *Pool) settle(ctx context.Context, root string, before, after poolUsage, rev uint64) error {
	return p.transaction(ctx, func(r *poolRecord) (bool, error) {
		return p.applySettle(r, root, before, after, rev)
	})
}

// settleWithRunLedger 在同 Store 下持池锁，与调用方已持有的运行锁一起通过 SaveAll 原子提交两份快照。
func (p *Pool) settleWithRunLedger(ctx context.Context, root string, before, after poolUsage, rev uint64, runID string, runData []byte) (err error) {
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = p.mu.lock(ctx); err != nil {
		return err
	}
	defer p.mu.unlock()
	id := p.storageID()
	lockCtx, unlock, e := p.store.Lock(ctx, id)
	if e != nil {
		return e
	}
	ctx = lockCtx
	defer func() { err = durable.JoinLeaseLost(lockCtx, errors.Join(err, unlock())) }()
	s, e := p.store.Load(ctx, id)
	var r poolRecord
	switch {
	case errors.Is(e, os.ErrNotExist):
		r = poolRecord{Key: p.config.Key}
	case e != nil:
		return e
	case s == nil || s.RunID != id || s.Version != poolFormat:
		return agentErrors.Newf(agentErrors.KindInvalidInput, "无效的预算池记录")
	default:
		if json.Unmarshal(s.Data, &r) != nil {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "无效的预算池记录")
		}
	}
	if err = r.validate(p.config.Key); err != nil {
		return err
	}
	poolChanged, err := p.applySettle(&r, root, before, after, rev)
	if err != nil {
		return err
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	runSnap := &durable.Snapshot{RunID: runID, Version: ledgerFormat, Data: runData}
	if poolChanged {
		poolData, e := json.Marshal(r)
		if e != nil {
			return e
		}
		poolSnap := &durable.Snapshot{RunID: id, Version: poolFormat, Data: poolData}
		if e = p.store.SaveAll(ctx, durable.Write{ID: runID, Snapshot: runSnap}, durable.Write{ID: id, Snapshot: poolSnap}); e != nil {
			return e
		}
		p.memory = r
		return nil
	}
	return p.store.Save(ctx, runID, runSnap)
}

// remaining 返回池还能接纳的模型请求数；run 是该运行账本当前的请求数，替换池里可能多算的旧值。
func (p *Pool) remaining(ctx context.Context, root string, run int) (n int, err error) {
	err = p.transaction(ctx, func(r *poolRecord) (bool, error) {
		switch {
		case r.Frozen:
			n = 0
		case p.config.MaxModelRequests == 0:
			n = constants.BudgetUnlimited
		default:
			n = max(0, p.config.MaxModelRequests-(r.total().Requests-r.Runs[root].Requests+run))
		}
		return false, nil
	})
	return
}
