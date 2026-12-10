package store

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

func TestLangGraphDeleteMissingKeyIsNoop(t *testing.T) {
	ctx := context.Background()
	backend := NewInMemoryLangGraphStore()
	defer backend.Close()
	ns := []string{"删除"}
	require.NoError(t, backend.Put(ctx, ns, "存在", 1))
	events, err := backend.Watch(ctx, ns)
	require.NoError(t, err)
	cached := NewStoreWithCache(backend, 0)
	defer cached.Close()

	tests := []struct {
		name  string
		store LangGraphStore
		ns    []string
	}{
		{"命名空间不存在", backend, []string{"无"}},
		{"键不存在", backend, ns},
		{"缓存包装器", cached, ns},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.NoError(t, tt.store.Delete(ctx, tt.ns, "缺失"))
		})
	}
	select {
	case event := <-events:
		t.Fatalf("删除缺失键不应发事件，收到 %+v", event)
	default:
	}
}

func TestLangGraphReadsReclaimExpiredEntries(t *testing.T) {
	ctx := context.Background()
	ns := []string{"回收"}
	tests := []struct {
		name string
		read func(LangGraphStore) error
	}{
		{"Get", func(s LangGraphStore) error {
			_, err := s.Get(ctx, ns, "k1")
			if agentErrors.KindOf(err) != agentErrors.KindNotFound {
				return err
			}
			_, err = s.Get(ctx, ns, "k2")
			if agentErrors.KindOf(err) == agentErrors.KindNotFound {
				return nil
			}
			return err
		}},
		{"List", func(s LangGraphStore) error { _, err := s.List(ctx, ns); return err }},
		{"ListWithPrefix", func(s LangGraphStore) error { _, err := s.ListWithPrefix(ctx, ns, "k"); return err }},
		{"Search", func(s LangGraphStore) error { _, err := s.Search(ctx, ns, "k", 10); return err }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
			s := NewInMemoryLangGraphStore(WithClock(interfaces.ClockFunc(func() time.Time { return now })))
			defer s.Close()
			require.NoError(t, s.PutWithTTL(ctx, ns, "k1", 1, time.Minute))
			require.NoError(t, s.PutWithTTL(ctx, ns, "k2", 2, time.Minute))
			require.NoError(t, s.Put(ctx, ns, "长期", 3))
			now = now.Add(2 * time.Minute)
			require.NoError(t, tt.read(s))
			s.mu.RLock()
			defer s.mu.RUnlock()
			require.Equal(t, []string{"长期"}, keysOf(s.data[namespaceToString(ns)]))
		})
	}
}

func TestLangGraphReclaimKeepsRewrittenEntry(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := NewInMemoryLangGraphStore(WithClock(interfaces.ClockFunc(func() time.Time { return now })))
	defer s.Close()
	ns := []string{"回收"}
	require.NoError(t, s.PutWithTTL(ctx, ns, "k", 1, time.Minute))
	now = now.Add(2 * time.Minute)
	s.mu.RLock()
	stale := s.data[namespaceToString(ns)]["k"]
	s.mu.RUnlock()
	require.NoError(t, s.Put(ctx, ns, "k", 2))
	s.reclaim(namespaceToString(ns), map[string]*StoreValue{"k": stale})
	got, err := s.Get(ctx, ns, "k")
	require.NoError(t, err)
	require.Equal(t, 2, got.Value)
}

func TestLangGraphListIsSorted(t *testing.T) {
	ctx := context.Background()
	s := NewInMemoryLangGraphStore()
	defer s.Close()
	ns := []string{"排序"}
	for _, key := range []string{"kc", "ka", "kb", "x"} {
		require.NoError(t, s.Put(ctx, ns, key, key))
	}
	for i := 0; i < 20; i++ {
		keys, err := s.List(ctx, ns)
		require.NoError(t, err)
		require.Equal(t, []string{"ka", "kb", "kc", "x"}, keys)
		keys, err = s.ListWithPrefix(ctx, ns, "k")
		require.NoError(t, err)
		require.Equal(t, []string{"ka", "kb", "kc"}, keys)
	}
}

func TestStoreWithCacheCloseLeavesBackendOpen(t *testing.T) {
	ctx := context.Background()
	backend := NewInMemoryLangGraphStore()
	defer backend.Close()
	ns := []string{"宿主"}
	require.NoError(t, backend.Put(ctx, ns, "k", 1))
	cached := NewStoreWithCache(backend, 0)
	require.NoError(t, cached.Close())
	got, err := backend.Get(ctx, ns, "k")
	require.NoError(t, err)
	require.Equal(t, 1, got.Value)
}

func TestStoreWithCacheMaxEntriesEvictsOldest(t *testing.T) {
	ctx := context.Background()
	backend := NewInMemoryLangGraphStore()
	defer backend.Close()
	cached := NewStoreWithCache(backend, 0, WithMaxEntries(2))
	defer cached.Close()
	ns := []string{"上限"}
	for _, key := range []string{"k1", "k2", "k3"} {
		require.NoError(t, cached.Put(ctx, ns, key, key))
	}
	require.Equal(t, []string{"k2", "k3"}, cachedKeys(cached, ns))
	// 重新发布的条目排到最后，下一次淘汰的是 k3。
	require.NoError(t, cached.Put(ctx, ns, "k2", "新"))
	require.NoError(t, cached.Put(ctx, ns, "k4", "k4"))
	require.Equal(t, []string{"k2", "k4"}, cachedKeys(cached, ns))
	for _, key := range []string{"k1", "k3"} {
		got, err := cached.Get(ctx, ns, key)
		require.NoError(t, err, "被淘汰的条目仍应从后端读到")
		require.Equal(t, key, got.Value)
	}
	cached.mu.Lock()
	defer cached.mu.Unlock()
	require.Len(t, cached.entries, 2)
	require.Equal(t, 2, cached.order.Len())
}

func TestStoreWithCacheDeleteDropsEvictionSlot(t *testing.T) {
	ctx := context.Background()
	backend := NewInMemoryLangGraphStore()
	defer backend.Close()
	cached := NewStoreWithCache(backend, 0, WithMaxEntries(2))
	defer cached.Close()
	ns := []string{"上限"}
	require.NoError(t, cached.Put(ctx, ns, "k1", 1))
	require.NoError(t, cached.Put(ctx, ns, "k2", 2))
	require.NoError(t, cached.Delete(ctx, ns, "k1"))
	require.NoError(t, cached.Put(ctx, ns, "k3", 3))
	require.Equal(t, []string{"k2", "k3"}, cachedKeys(cached, ns))
}

func TestInMemoryStoreIgnoresMaxEntries(t *testing.T) {
	ctx := context.Background()
	s := NewInMemoryLangGraphStore(WithMaxEntries(1))
	defer s.Close()
	ns := []string{"主存储"}
	require.NoError(t, s.Put(ctx, ns, "k1", 1))
	require.NoError(t, s.Put(ctx, ns, "k2", 2))
	keys, err := s.List(ctx, ns)
	require.NoError(t, err)
	require.Equal(t, []string{"k1", "k2"}, keys)
}

func cachedKeys(s *StoreWithCache, namespace []string) []string {
	s.cache.mu.RLock()
	defer s.cache.mu.RUnlock()
	return keysOf(s.cache.data[namespaceToString(namespace)])
}

func keysOf(values map[string]*StoreValue) []string {
	keys := make([]string, 0, len(values))
	for key := range values {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return keys
}

func TestStoreWithCacheReleasesSlotOfExpiredEntry(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	clock := WithClock(interfaces.ClockFunc(func() time.Time { return now }))
	backend := NewInMemoryLangGraphStore(clock)
	defer backend.Close()
	cached := NewStoreWithCache(backend, 0, clock)
	defer cached.Close()
	ns := []string{"过期"}
	require.NoError(t, cached.PutWithTTL(ctx, ns, "k", 1, time.Minute))
	now = now.Add(2 * time.Minute)
	_, err := cached.Get(ctx, ns, "k")
	require.Equal(t, agentErrors.KindNotFound, agentErrors.KindOf(err))
	cached.mu.Lock()
	defer cached.mu.Unlock()
	require.Empty(t, cached.entries)
	require.Zero(t, cached.order.Len())
}

func TestLangGraphDeleteExpiredKeyReclaimsSilently(t *testing.T) {
	ctx := context.Background()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	s := NewInMemoryLangGraphStore(WithClock(interfaces.ClockFunc(func() time.Time { return now })))
	defer s.Close()
	ns := []string{"过期"}
	require.NoError(t, s.PutWithTTL(ctx, ns, "k", 1, time.Minute))
	events, err := s.Watch(ctx, ns)
	require.NoError(t, err)
	now = now.Add(2 * time.Minute)
	require.NoError(t, s.Delete(ctx, ns, "k"))
	select {
	case event := <-events:
		t.Fatalf("删除已过期的键不应发事件，收到 %+v", event)
	default:
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	require.Empty(t, s.data[namespaceToString(ns)])
}

func TestStoreWithCacheRejectsUseAfterClose(t *testing.T) {
	ctx := context.Background()
	backend := NewInMemoryLangGraphStore()
	defer backend.Close()
	ns := []string{"关闭后"}
	require.NoError(t, backend.Put(ctx, ns, "k", 1))
	cached := NewStoreWithCache(backend, 0)
	require.NoError(t, cached.Close())

	keep := func(v *StoreValue) (*StoreValue, error) { return v, nil }
	tests := []struct {
		name string
		call func() error
	}{
		{"Get", func() error { _, err := cached.Get(ctx, ns, "k"); return err }},
		{"Put", func() error { return cached.Put(ctx, ns, "k", 2) }},
		{"PutWithTTL", func() error { return cached.PutWithTTL(ctx, ns, "k", 2, time.Hour) }},
		{"Delete", func() error { return cached.Delete(ctx, ns, "k") }},
		{"Update", func() error { return cached.Update(ctx, ns, "k", keep) }},
		{"Search", func() error { _, err := cached.Search(ctx, ns, "", 10); return err }},
		{"List", func() error { _, err := cached.List(ctx, ns); return err }},
		{"ListWithPrefix", func() error { _, err := cached.ListWithPrefix(ctx, ns, ""); return err }},
		{"Watch", func() error { _, err := cached.Watch(ctx, ns); return err }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, agentErrors.KindUnavailable, agentErrors.KindOf(tt.call()))
		})
	}
	got, err := backend.Get(ctx, ns, "k")
	require.NoError(t, err)
	require.Equal(t, 1, got.Value, "关闭后的写入不应到达后端")
}

func TestStoreWithCacheNonPositiveMaxEntriesIsUnbounded(t *testing.T) {
	for _, n := range []int{0, -1} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			ctx := context.Background()
			backend := NewInMemoryLangGraphStore()
			defer backend.Close()
			cached := NewStoreWithCache(backend, 0, WithMaxEntries(n))
			defer cached.Close()
			ns := []string{"不限"}
			for _, key := range []string{"k1", "k2", "k3"} {
				require.NoError(t, cached.Put(ctx, ns, key, key))
			}
			require.Equal(t, []string{"k1", "k2", "k3"}, cachedKeys(cached, ns))
		})
	}
}

func TestEmptyNamespacesAreDropped(t *testing.T) {
	ctx := context.Background()
	now := time.Unix(1000, 0)
	clock := WithClock(interfaces.ClockFunc(func() time.Time { return now }))
	tests := []struct {
		name   string
		remove func(s *InMemoryLangGraphStore, ns []string) error
	}{
		{"Delete", func(s *InMemoryLangGraphStore, ns []string) error { return s.Delete(ctx, ns, "k") }},
		{"Delete 过期键", func(s *InMemoryLangGraphStore, ns []string) error {
			now = now.Add(2 * time.Second)
			return s.Delete(ctx, ns, "k")
		}},
		{"读时回收", func(s *InMemoryLangGraphStore, ns []string) error {
			now = now.Add(2 * time.Second)
			_, err := s.List(ctx, ns)
			return err
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := NewInMemoryLangGraphStore(clock)
			defer s.Close()
			ns := []string{"会话", tt.name}
			require.NoError(t, s.PutWithTTL(ctx, ns, "k", 1, time.Second))
			require.NoError(t, tt.remove(s, ns))
			s.mu.RLock()
			defer s.mu.RUnlock()
			require.Empty(t, s.data)
		})
	}

	t.Run("缓存淘汰", func(t *testing.T) {
		backend := NewInMemoryLangGraphStore()
		defer backend.Close()
		cached := NewStoreWithCache(backend, 0, WithMaxEntries(1))
		defer cached.Close()
		for _, id := range []string{"a", "b", "c"} {
			require.NoError(t, cached.Put(ctx, []string{"会话", id}, "k", id))
		}
		cached.cache.mu.RLock()
		defer cached.cache.mu.RUnlock()
		require.Len(t, cached.cache.data, 1)
	})
}

func TestExpiredRecordRestartsVersion(t *testing.T) {
	ctx := context.Background()
	update := func(s *InMemoryLangGraphStore, ns []string) error {
		return s.Update(ctx, ns, "k", func(v *StoreValue) (*StoreValue, error) {
			if v.Value != nil {
				return nil, fmt.Errorf("过期记录不应交给更新回调: %v", v.Value)
			}
			v.Value = 2
			return v, nil
		})
	}
	tests := []struct {
		name  string
		read  bool
		write func(s *InMemoryLangGraphStore, ns []string) error
	}{
		{"Put 未回收", false, func(s *InMemoryLangGraphStore, ns []string) error { return s.Put(ctx, ns, "k", 2) }},
		{"Put 已回收", true, func(s *InMemoryLangGraphStore, ns []string) error { return s.Put(ctx, ns, "k", 2) }},
		{"Update 未回收", false, update},
		{"Update 已回收", true, update},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			now := time.Unix(1000, 0)
			s := NewInMemoryLangGraphStore(WithClock(interfaces.ClockFunc(func() time.Time { return now })))
			defer s.Close()
			ns := []string{"版本"}
			require.NoError(t, s.Put(ctx, ns, "k", 1))
			require.NoError(t, s.PutWithTTL(ctx, ns, "k", 1, time.Second))
			now = now.Add(2 * time.Second)
			if tt.read {
				_, err := s.Get(ctx, ns, "k")
				require.Equal(t, agentErrors.KindNotFound, agentErrors.KindOf(err))
			}
			require.NoError(t, tt.write(s, ns))
			got, err := s.Get(ctx, ns, "k")
			require.NoError(t, err)
			require.Equal(t, 2, got.Value)
			require.Equal(t, 1, got.Version)
		})
	}
}
