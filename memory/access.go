package memory

import (
	"context"
	"errors"
	"slices"
	"sync"
	"time"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/store"
)

// accessID 是作用域内的访问记录（TrackAccess），与 state 分开存放、独立加锁：召回不写 state。
const accessID = "memory/access"

// accessEntry 是一条记录最近一次被召回的时间与累计次数。
type accessEntry struct {
	At time.Time `json:"at"`
	N  int64     `json:"n"`
}

// loadAccess 读取作用域的访问记录；不存在或作用域已删除时为空。
func (m *Memory) loadAccess(ctx context.Context, ns []string, scope string) (map[string]accessEntry, error) {
	a := map[string]accessEntry{}
	_, _, err := loadJSON(ctx, m.scoped(ns, scope), accessID, &a)
	if errors.Is(err, durable.ErrScopeRemoved) {
		return map[string]accessEntry{}, nil
	}
	return a, err
}

// editAccess 在访问记录的锁内修改并保存。
func (m *Memory) editAccess(ctx context.Context, ns []string, scope string, fn func(map[string]accessEntry)) error {
	err := editJSON(ctx, m.scoped(ns, scope), accessID, func(a *map[string]accessEntry) bool {
		if *a == nil {
			*a = map[string]accessEntry{}
		}
		fn(*a)
		return true
	})
	if errors.Is(err, durable.ErrScopeRemoved) {
		return nil
	}
	return err
}

// editJSON 锁住 id，读取、修改并保存；fn 返回 false 时不保存。
func editJSON[T any](ctx context.Context, st durable.Store, id string, fn func(*T) bool) error {
	lockCtx, unlock, err := st.Lock(ctx, id)
	if err != nil {
		return err
	}
	ctx = lockCtx
	defer func() { _ = unlock() }()
	var v T
	if _, _, err := loadJSON(ctx, st, id, &v); err != nil {
		return err
	}
	if !fn(&v) {
		return nil
	}
	snap, err := encodeSnapshot(id, v)
	if err != nil {
		return err
	}
	return st.Save(context.WithoutCancel(ctx), id, snap)
}

// accessBatcher 合并召回产生的访问，按 (命名空间, 作用域) 由一个后台协程串行写入：同一键同时最多一次写入，期间到达的访问并入下一批。
// 写入失败时丢弃这一批（访问时间只影响排序与淘汰）。
type accessBatcher struct {
	mu      sync.Mutex
	pending map[string]*accessBatch
	wg      sync.WaitGroup
	// closed 在锁内置位，保证 Close 等待期间不会再有 wg.Add。
	closed bool
}

type accessBatch struct {
	ns      []string
	scope   string
	hits    map[string]time.Time
	running bool
}

// touch 登记 out 中的记录在此刻被召回。TrackAccess 关闭时不做任何事。
func (m *Memory) touch(ns []string, scope string, out []Scored) {
	if !m.cfg.TrackAccess || len(out) == 0 {
		return
	}
	now := m.now()
	b := &m.access
	key := store.NamespaceKey(ns) + "#" + scope
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.closed {
		return
	}
	if b.pending == nil {
		b.pending = map[string]*accessBatch{}
	}
	p := b.pending[key]
	if p == nil {
		p = &accessBatch{ns: slices.Clone(ns), scope: scope}
		b.pending[key] = p
	}
	if p.hits == nil {
		p.hits = map[string]time.Time{}
	}
	for _, r := range out {
		p.hits[r.ID] = now
	}
	if p.running {
		return
	}
	p.running = true
	b.wg.Add(1)
	go m.flushAccess(key, p)
}

// flushAccess 写入键 key 的待写访问，直到没有新的访问为止。
func (m *Memory) flushAccess(key string, p *accessBatch) {
	b := &m.access
	defer func() {
		if recover() != nil {
			b.mu.Lock()
			p.running = false
			if len(p.hits) == 0 {
				delete(b.pending, key)
			}
			b.mu.Unlock()
		}
		b.wg.Done()
	}()
	for {
		b.mu.Lock()
		hits := p.hits
		p.hits = nil
		if len(hits) == 0 {
			p.running = false
			delete(b.pending, key)
			b.mu.Unlock()
			return
		}
		b.mu.Unlock()
		m.flushAccessBatch(p, hits)
	}
}

func (m *Memory) flushAccessBatch(p *accessBatch, hits map[string]time.Time) {
	ctx, cancel := context.WithTimeout(context.Background(), m.commitTimeout)
	defer cancel()
	_ = m.editAccess(ctx, p.ns, p.scope, func(a map[string]accessEntry) {
		for id, at := range hits {
			e := a[id]
			e.N++
			if at.After(e.At) {
				e.At = at
			}
			a[id] = e
		}
	})
}

// waitAccess 等待已登记的访问写完（测试与关闭时使用）。
func (m *Memory) waitAccess() { m.access.wg.Wait() }

// Close 等待后台的访问记录写完（每批受 constants.MemoryCommitTimeout 约束），之后的召回照常可用但不再登记访问。
// 存储由宿主拥有，Close 不关闭它们；重复调用无害，返回值恒为 nil，便于作为 io.Closer 使用。
func (m *Memory) Close() error {
	b := &m.access
	b.mu.Lock()
	b.closed = true
	b.mu.Unlock()
	m.waitAccess()
	return nil
}
