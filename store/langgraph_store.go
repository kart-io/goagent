package store

import (
	"container/list"
	"context"
	"sort"
	"strings"
	"sync"
	"time"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/snapshot"
)

// StoreValue represents a stored value with metadata
type StoreValue struct {
	Value     interface{}            `json:"value"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
	Timestamp time.Time              `json:"timestamp"`
	TTL       *time.Duration         `json:"ttl,omitzero"`
	Version   int                    `json:"version"`
}

// IsExpired reports whether the value's TTL has elapsed at now.
func (v *StoreValue) IsExpired(now time.Time) bool {
	if v.TTL == nil {
		return false
	}
	return now.Sub(v.Timestamp) > *v.TTL
}

// Option configures the in-memory store implementations.
type Option func(*options)

type options struct {
	clock      interfaces.Clock
	maxEntries int
}

// WithClock supplies the clock used for value and event timestamps and TTL
// checks. A nil clock is ignored; the default is interfaces.SystemClock().
// The store reads the clock while holding its locks, so the clock must not
// call back into the store. A StoreWithCache judges business TTL against the
// backend's Timestamp, so give the backend and the cache the same clock.
func WithClock(clock interfaces.Clock) Option {
	return func(o *options) {
		if clock != nil {
			o.clock = clock
		}
	}
}

// WithMaxEntries caps how many entries a StoreWithCache keeps locally; when
// full it evicts the entry published longest ago. n <= 0, the default, means
// no cap. Only NewStoreWithCache reads it: an InMemoryLangGraphStore holds
// primary data and never evicts.
func WithMaxEntries(n int) Option {
	return func(o *options) { o.maxEntries = max(n, 0) }
}

func buildOptions(opts []Option) options {
	o := options{clock: interfaces.SystemClock()}
	for _, opt := range opts {
		opt(&o)
	}
	return o
}

// LangGraphStore 定义带版本、TTL与通知的存储接口。
// 内存实现的输入、读取、更新回调与每个Watch事件均为独立快照。
// Update回调返回错误或panic时不得发布数据或事件；回调不得重入同一存储。
type LangGraphStore interface {
	// Put stores a value at the specified namespace and key
	Put(ctx context.Context, namespace []string, key string, value interface{}) error

	// PutWithTTL stores a value with TTL
	PutWithTTL(ctx context.Context, namespace []string, key string, value interface{}, ttl time.Duration) error

	// Get retrieves a value from the specified namespace and key
	Get(ctx context.Context, namespace []string, key string) (*StoreValue, error)

	// Search performs similarity search within a namespace and returns at most
	// limit results. A limit <= 0 is rejected with KindInvalidInput.
	Search(ctx context.Context, namespace []string, query string, limit int) ([]*StoreValue, error)

	// Delete removes a value. Deleting a missing or expired key is not an
	// error and emits no event.
	Delete(ctx context.Context, namespace []string, key string) error

	// List returns all keys in a namespace, sorted
	List(ctx context.Context, namespace []string) ([]string, error)

	// ListWithPrefix returns keys with a specific prefix, sorted
	ListWithPrefix(ctx context.Context, namespace []string, prefix string) ([]string, error)

	// Update atomically updates a value
	Update(ctx context.Context, namespace []string, key string, updateFunc func(*StoreValue) (*StoreValue, error)) error

	// Watch watches for changes in a namespace. Delivery is best effort: the
	// in-memory store buffers 100 events per watcher and drops events while the
	// buffer is full, so a watcher that falls behind must re-read the namespace.
	Watch(ctx context.Context, namespace []string) (<-chan StoreEvent, error)

	// Close closes the store
	Close() error
}

// StoreEvent represents a change event in the store
type StoreEvent struct {
	Type      EventType              `json:"type"`
	Namespace []string               `json:"namespace"`
	Key       string                 `json:"key"`
	Value     *StoreValue            `json:"value,omitzero"`
	Timestamp time.Time              `json:"timestamp"`
	Metadata  map[string]interface{} `json:"metadata,omitempty"`
}

// EventType defines the type of store event
type EventType string

const (
	EventTypePut    EventType = "put"
	EventTypeUpdate EventType = "update"
	EventTypeDelete EventType = "delete"
)

// InMemoryLangGraphStore for development and testing
type InMemoryLangGraphStore struct {
	data      map[string]map[string]*StoreValue
	watchers  map[string][]*storeWatcher
	clock     interfaces.Clock
	mu        sync.RWMutex
	closed    bool
	closeOnce sync.Once
}

type storeWatcher struct {
	ch   chan StoreEvent
	stop func() bool
}

// NewInMemoryLangGraphStore creates a new in-memory store
func NewInMemoryLangGraphStore(opts ...Option) *InMemoryLangGraphStore {
	return &InMemoryLangGraphStore{
		data:     make(map[string]map[string]*StoreValue),
		watchers: make(map[string][]*storeWatcher),
		clock:    buildOptions(opts).clock,
	}
}

// Put stores a value
func (s *InMemoryLangGraphStore) Put(ctx context.Context, namespace []string, key string, value interface{}) error {
	return s.PutWithTTL(ctx, namespace, key, value, 0)
}

// PutWithTTL stores a value with TTL
func (s *InMemoryLangGraphStore) PutWithTTL(ctx context.Context, namespace []string, key string, value interface{}, ttl time.Duration) error {
	storeValue := &StoreValue{Value: value, Metadata: map[string]interface{}{"namespace": namespace, "key": key}}
	if ttl > 0 {
		storeValue.TTL = &ttl
	}
	storeValue, err := s.copyStoreValue(storeValue)
	if err != nil {
		return err
	}
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return agentErrors.New(agentErrors.KindInternal, "store is closed")
	}

	ns := namespaceToString(namespace)

	// Get current version
	// 过期记录视为不存在，版本不因是否已被读时回收而不同。
	version := 1
	if existing, exists := s.data[ns][key]; exists && !existing.IsExpired(s.clock.Now()) {
		version = existing.Version + 1
	}

	storeValue.Timestamp = s.clock.Now()
	storeValue.Version = version

	// Notify watchers
	if err := s.notifyWatchers(namespace, StoreEvent{
		Type:      EventTypePut,
		Namespace: namespace,
		Key:       key,
		Value:     storeValue,
		Timestamp: storeValue.Timestamp,
	}); err != nil {
		return err
	}
	if s.data[ns] == nil {
		s.data[ns] = make(map[string]*StoreValue)
	}
	s.data[ns][key] = storeValue

	return nil
}

// Get retrieves a value
func (s *InMemoryLangGraphStore) Get(ctx context.Context, namespace []string, key string) (*StoreValue, error) {
	value, expired, err := s.readValue(namespace, key)
	if expired != nil {
		s.reclaim(namespaceToString(namespace), map[string]*StoreValue{key: expired})
	}
	if err != nil {
		return nil, err
	}
	// 已发布记录不再原地修改；锁外复制不会调用持锁的业务协议。
	return s.copyStoreValue(value)
}

// readValue 读到过期记录时一并返回它，由调用方释放读锁后回收。
func (s *InMemoryLangGraphStore) readValue(namespace []string, key string) (value, expired *StoreValue, err error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.closed {
		return nil, nil, agentErrors.New(agentErrors.KindInternal, "store is closed")
	}

	ns := namespaceToString(namespace)
	if s.data[ns] == nil {
		return nil, nil, agentErrors.New(agentErrors.KindNotFound, "namespace not found")
	}

	value, exists := s.data[ns][key]
	if !exists {
		return nil, nil, agentErrors.Newf(agentErrors.KindNotFound, "store item not found: %s", key)
	}

	if value.IsExpired(s.clock.Now()) {
		return nil, value, agentErrors.New(agentErrors.KindNotFound, "value has expired")
	}

	// 已发布记录保持不可变，由公共读取入口在锁外复制。
	return value, nil, nil
}

// reclaim 删除读取时发现的过期记录；记录已被改写或删除时保持原状。回收不发 Watch 事件。
func (s *InMemoryLangGraphStore) reclaim(ns string, expired map[string]*StoreValue) {
	if len(expired) == 0 {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for key, value := range expired {
		if s.data[ns][key] == value {
			s.deleteKey(ns, key)
		}
	}
}

// Search performs similarity search (simplified for in-memory)
func (s *InMemoryLangGraphStore) Search(ctx context.Context, namespace []string, query string, limit int) ([]*StoreValue, error) {
	results, expired, err := s.searchValues(namespace, query, limit)
	s.reclaim(namespaceToString(namespace), expired)
	if err != nil {
		return nil, err
	}
	for i, value := range results {
		copy, err := s.copyStoreValue(value)
		if err != nil {
			return nil, err
		}
		results[i] = copy
	}
	return results, nil
}

func (s *InMemoryLangGraphStore) searchValues(namespace []string, query string, limit int) ([]*StoreValue, map[string]*StoreValue, error) {
	if limit <= 0 {
		return nil, nil, agentErrors.New(agentErrors.KindInvalidInput, "search limit 必须大于 0")
	}
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.closed {
		return nil, nil, agentErrors.New(agentErrors.KindInternal, "store is closed")
	}

	ns := namespaceToString(namespace)
	if s.data[ns] == nil {
		return []*StoreValue{}, nil, nil
	}

	keys := make([]string, 0)
	queryLower := strings.ToLower(query)
	now := s.clock.Now()
	var expired map[string]*StoreValue

	for key, value := range s.data[ns] {
		if value.IsExpired(now) {
			expired = addExpired(expired, key, value)
			continue
		}

		// Simple string matching for in-memory implementation
		// In production, you'd use vector similarity search
		matched := false

		// Check if key contains query
		if strings.Contains(strings.ToLower(key), queryLower) {
			matched = true
		}

		// Check value content if it's a string
		if str, ok := value.Value.(string); ok {
			if strings.Contains(strings.ToLower(str), queryLower) {
				matched = true
			}
		}

		if matched {
			keys = append(keys, key)
		}
	}

	// map 遍历无序，按键排序后截断，同样的数据每次返回同样的前 limit 条。
	sort.Strings(keys)
	keys = keys[:min(limit, len(keys))]
	results := make([]*StoreValue, len(keys))
	for i, key := range keys {
		results[i] = s.data[ns][key]
	}
	return results, expired, nil
}

func addExpired(expired map[string]*StoreValue, key string, value *StoreValue) map[string]*StoreValue {
	if expired == nil {
		expired = make(map[string]*StoreValue)
	}
	expired[key] = value
	return expired
}

// Delete removes a value
func (s *InMemoryLangGraphStore) Delete(ctx context.Context, namespace []string, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return agentErrors.New(agentErrors.KindInternal, "store is closed")
	}

	ns := namespaceToString(namespace)
	value, exists := s.data[ns][key]
	if !exists {
		return nil
	}
	if value.IsExpired(s.clock.Now()) {
		s.deleteKey(ns, key)
		return nil
	}

	// Notify watchers
	if err := s.notifyWatchers(namespace, StoreEvent{
		Type:      EventTypeDelete,
		Namespace: namespace,
		Key:       key,
		Timestamp: s.clock.Now(),
	}); err != nil {
		return err
	}
	s.deleteKey(ns, key)

	return nil
}

// deleteKey 须持写锁调用；命名空间空了一并删除，按会话等动态生成的命名空间不会只增不减。
func (s *InMemoryLangGraphStore) deleteKey(ns, key string) {
	delete(s.data[ns], key)
	if len(s.data[ns]) == 0 {
		delete(s.data, ns)
	}
}

// List returns all keys in a namespace, sorted
func (s *InMemoryLangGraphStore) List(ctx context.Context, namespace []string) ([]string, error) {
	return s.ListWithPrefix(ctx, namespace, "")
}

// ListWithPrefix returns keys with a specific prefix, sorted
func (s *InMemoryLangGraphStore) ListWithPrefix(ctx context.Context, namespace []string, prefix string) ([]string, error) {
	ns := namespaceToString(namespace)
	keys, expired, err := s.listKeys(ns, prefix)
	s.reclaim(ns, expired)
	return keys, err
}

func (s *InMemoryLangGraphStore) listKeys(ns, prefix string) ([]string, map[string]*StoreValue, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.closed {
		return nil, nil, agentErrors.New(agentErrors.KindInternal, "store is closed")
	}

	keys := make([]string, 0, len(s.data[ns]))
	now := s.clock.Now()
	var expired map[string]*StoreValue
	for key, value := range s.data[ns] {
		switch {
		case value.IsExpired(now):
			expired = addExpired(expired, key, value)
		case strings.HasPrefix(key, prefix):
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)

	return keys, expired, nil
}

// Update atomically updates a value
func (s *InMemoryLangGraphStore) Update(ctx context.Context, namespace []string, key string, updateFunc func(*StoreValue) (*StoreValue, error)) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return agentErrors.New(agentErrors.KindInternal, "store is closed")
	}

	ns := namespaceToString(namespace)

	current, exists := s.data[ns][key]
	if !exists || current.IsExpired(s.clock.Now()) {
		current = &StoreValue{
			Timestamp: s.clock.Now(),
			Version:   0,
		}
	}

	// 回调只操作隔离快照，错误或panic不会发布局部修改。
	updateCopy, err := s.copyStoreValue(current)
	if err != nil {
		return err
	}

	// Apply update
	updated, err := updateFunc(updateCopy)
	if err != nil {
		return err
	}
	if updated == nil {
		return agentErrors.New(agentErrors.KindInvalidInput, "存储更新回调不能返回空记录")
	}
	updated, err = s.copyStoreValue(updated)
	if err != nil {
		return err
	}

	// Update version
	updated.Version = current.Version + 1
	updated.Timestamp = s.clock.Now()

	// Notify watchers
	if err := s.notifyWatchers(namespace, StoreEvent{
		Type:      EventTypeUpdate,
		Namespace: namespace,
		Key:       key,
		Value:     updated,
		Timestamp: updated.Timestamp,
	}); err != nil {
		return err
	}
	if s.data[ns] == nil {
		s.data[ns] = make(map[string]*StoreValue)
	}
	s.data[ns][key] = updated

	return nil
}

// Watch watches for changes in a namespace
func (s *InMemoryLangGraphStore) Watch(ctx context.Context, namespace []string) (<-chan StoreEvent, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.closed {
		return nil, agentErrors.New(agentErrors.KindInternal, "store is closed")
	}

	ns := namespaceToString(namespace)
	ch := make(chan StoreEvent, 100)

	w := &storeWatcher{ch: ch}
	s.watchers[ns] = append(s.watchers[ns], w)
	// AfterFunc 不为 Background 或尚未取消的标准context永久占用等待goroutine。
	w.stop = context.AfterFunc(ctx, func() {
		s.mu.Lock()
		defer s.mu.Unlock()
		for i, registered := range s.watchers[ns] {
			if registered == w {
				s.watchers[ns] = append(s.watchers[ns][:i], s.watchers[ns][i+1:]...)
				if len(s.watchers[ns]) == 0 {
					delete(s.watchers, ns)
				}
				close(w.ch)
				return
			}
		}
	})

	return ch, nil
}

// Close closes the store
func (s *InMemoryLangGraphStore) Close() error {
	s.closeOnce.Do(func() {
		s.mu.Lock()
		defer s.mu.Unlock()

		s.closed = true

		// Close all watcher channels
		for _, watchers := range s.watchers {
			for _, w := range watchers {
				w.stop()
				close(w.ch)
			}
		}

		s.watchers = make(map[string][]*storeWatcher)
		s.data = make(map[string]map[string]*StoreValue)
	})

	return nil
}

// notifyWatchers notifies all watchers of an event
func (s *InMemoryLangGraphStore) notifyWatchers(namespace []string, event StoreEvent) error {
	ns := namespaceToString(namespace)
	if watchers, exists := s.watchers[ns]; exists {
		// 所有快照成功后才发事件，避免克隆失败时发布一半通知。
		events := make([]StoreEvent, len(watchers))
		for i := range watchers {
			copy, err := snapshot.Clone(event)
			if err != nil {
				return agentErrors.Wrap(err, agentErrors.KindInternal, "存储事件快照失败")
			}
			events[i] = copy.(StoreEvent)
		}
		for i, w := range watchers {
			select {
			case w.ch <- events[i]:
			default:
				// Don't block if channel is full
			}
		}
	}
	return nil
}

// copyStoreValue creates a deep copy of a StoreValue
func (s *InMemoryLangGraphStore) copyStoreValue(value *StoreValue) (*StoreValue, error) {
	if value == nil {
		return nil, nil
	}
	copy, err := snapshot.Clone(value)
	if err != nil {
		return nil, agentErrors.Wrap(err, agentErrors.KindInternal, "存储记录快照失败")
	}
	return copy.(*StoreValue), nil
}

// namespaceToString converts namespace array to string
func namespaceToString(namespace []string) string {
	return NamespaceKey(namespace)
}

// StoreWithCache 缓存完整业务条目。ttl<=0 表示不额外限制缓存寿命，业务TTL始终有效。
// 后端读写不持有包装器的锁；冷读只在读取期间没有经本包装器的写入时发布结果，防止写入失效后发布旧缓存。
// 写入频繁时冷读可能因此不进缓存，但不会读到旧值。
// 直接改写backend可能在配置期限内读到旧缓存，跨包装器一致性由宿主负责。
type StoreWithCache struct {
	backend    LangGraphStore
	cache      *InMemoryLangGraphStore
	ttl        time.Duration
	maxEntries int
	mu         sync.Mutex // 保护 entries、order、writes 与 closed
	entries    map[cacheKey]*list.Element
	order      *list.List // 按发布先后排列的 *cacheSlot，表头最早
	writes     uint64     // 写入提交到后端后递增
	closed     bool
}

type cacheKey struct{ namespace, key string }

type cacheSlot struct {
	id       cacheKey
	deadline time.Time // 零值表示不另设本地淘汰期限
}

// NewStoreWithCache creates a cached store. opts configure the local cache;
// its clock must match the backend's, because business TTL is checked against
// the Timestamp the backend recorded. WithMaxEntries caps the local cache. The
// caller owns backend: Close does not close it.
func NewStoreWithCache(backend LangGraphStore, ttl time.Duration, opts ...Option) *StoreWithCache {
	return &StoreWithCache{
		maxEntries: buildOptions(opts).maxEntries,
		order:      list.New(),
		backend:    backend,
		cache:      NewInMemoryLangGraphStore(opts...),
		ttl:        ttl,
		entries:    make(map[cacheKey]*list.Element),
	}
}

// checkOpen 让关闭后的包装器整体失效；后端仍归宿主，可以继续直接使用。
func (s *StoreWithCache) checkOpen() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.closed {
		return agentErrors.New(agentErrors.KindUnavailable, "缓存存储已关闭")
	}
	return nil
}

// Get retrieves with cache
func (s *StoreWithCache) Get(ctx context.Context, namespace []string, key string) (*StoreValue, error) {
	id := cacheKey{namespaceToString(namespace), key}
	s.mu.Lock()
	if s.closed {
		s.mu.Unlock()
		return nil, agentErrors.New(agentErrors.KindUnavailable, "缓存存储已关闭")
	}
	if slot := s.entries[id]; slot != nil {
		if deadline := slot.Value.(*cacheSlot).deadline; !deadline.IsZero() && !s.cache.clock.Now().Before(deadline) {
			s.invalidate(namespace, key)
		}
	}
	writes := s.writes
	s.mu.Unlock()
	if cached, err := s.cache.Get(ctx, namespace, key); err == nil {
		return cached, nil
	}
	// 本地条目可能已按业务TTL被回收，释放它占的淘汰位置；误删并发发布的新条目只会多一次冷读。
	s.mu.Lock()
	if s.entries[id] != nil {
		s.invalidate(namespace, key)
	}
	s.mu.Unlock()

	// Get from backend
	value, err := s.backend.Get(ctx, namespace, key)
	if err != nil {
		return nil, err
	}

	if value == nil || value.IsExpired(s.cache.clock.Now()) {
		return nil, agentErrors.Newf(agentErrors.KindNotFound, "store item not found: %s", key)
	}
	if err := s.populate(namespace, key, value, writes); err != nil {
		return nil, err
	}
	return s.cache.copyStoreValue(value)
}

// populate 缓存完整业务记录，淘汰期限与业务TTL分别判断，避免改变版本及过期语义。
// writes 是读取后端前记下的写入计数；期间有写入时放弃发布，读到的值可能已被覆盖。
func (s *StoreWithCache) populate(namespace []string, key string, value *StoreValue, writes uint64) error {
	copy, err := s.cache.copyStoreValue(value)
	if err != nil {
		return err
	}
	if copy.IsExpired(s.cache.clock.Now()) {
		return nil
	}
	ns := namespaceToString(namespace)
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.writes != writes {
		return nil
	}
	s.cache.mu.Lock()
	defer s.cache.mu.Unlock()
	if s.cache.closed {
		return agentErrors.New(agentErrors.KindUnavailable, "缓存已关闭")
	}
	if s.cache.data[ns] == nil {
		s.cache.data[ns] = make(map[string]*StoreValue)
	}
	s.cache.data[ns][key] = copy
	slot := &cacheSlot{id: cacheKey{ns, key}}
	if s.ttl > 0 {
		slot.deadline = s.cache.clock.Now().Add(s.ttl)
	}
	if old := s.entries[slot.id]; old != nil {
		s.order.Remove(old)
	}
	s.entries[slot.id] = s.order.PushBack(slot)
	for s.maxEntries > 0 && s.order.Len() > s.maxEntries {
		oldest := s.order.Remove(s.order.Front()).(*cacheSlot).id
		delete(s.entries, oldest)
		s.cache.deleteKey(oldest.namespace, oldest.key)
	}
	return nil
}

// invalidate 须在持有 s.mu 时调用；成功与否不影响已经提交的后端写入，冷缓存缺失也是正常状态。
func (s *StoreWithCache) invalidate(namespace []string, key string) {
	_ = s.cache.Delete(context.Background(), namespace, key)
	id := cacheKey{namespaceToString(namespace), key}
	if slot := s.entries[id]; slot != nil {
		s.order.Remove(slot)
		delete(s.entries, id)
	}
}

// committed 在写入提交到后端后调用：递增写入计数并失效缓存，refresh 时重新读取并发布。
func (s *StoreWithCache) committed(ctx context.Context, namespace []string, key string, refresh bool) {
	s.mu.Lock()
	s.writes++
	writes := s.writes
	s.invalidate(namespace, key)
	s.mu.Unlock()
	if !refresh {
		return
	}
	if value, err := s.backend.Get(ctx, namespace, key); err == nil && value != nil && !value.IsExpired(s.cache.clock.Now()) {
		_ = s.populate(namespace, key, value, writes)
	}
}

// Put stores in both cache and backend
func (s *StoreWithCache) Put(ctx context.Context, namespace []string, key string, value interface{}) error {
	if err := s.checkOpen(); err != nil {
		return err
	}
	owned, err := snapshot.Clone(value)
	if err != nil {
		return agentErrors.Wrap(err, agentErrors.KindInternal, "存储写入快照失败")
	}
	if err := s.backend.Put(ctx, namespace, key, owned); err != nil {
		return err
	}
	s.committed(ctx, namespace, key, true)
	return nil
}

// PutWithTTL stores with TTL in both cache and backend
func (s *StoreWithCache) PutWithTTL(ctx context.Context, namespace []string, key string, value interface{}, ttl time.Duration) error {
	if err := s.checkOpen(); err != nil {
		return err
	}
	owned, err := snapshot.Clone(value)
	if err != nil {
		return agentErrors.Wrap(err, agentErrors.KindInternal, "存储写入快照失败")
	}
	if err := s.backend.PutWithTTL(ctx, namespace, key, owned, ttl); err != nil {
		return err
	}
	s.committed(ctx, namespace, key, true)
	return nil
}

// Search performs search on backend
func (s *StoreWithCache) Search(ctx context.Context, namespace []string, query string, limit int) ([]*StoreValue, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	values, err := s.backend.Search(ctx, namespace, query, limit)
	if err != nil {
		return nil, err
	}
	owned, err := snapshot.Clone(values)
	if err != nil {
		return nil, agentErrors.Wrap(err, agentErrors.KindInternal, "存储查询快照失败")
	}
	return owned.([]*StoreValue), nil
}

// Delete removes from both cache and backend
func (s *StoreWithCache) Delete(ctx context.Context, namespace []string, key string) error {
	if err := s.checkOpen(); err != nil {
		return err
	}
	if err := s.backend.Delete(ctx, namespace, key); err != nil {
		return err
	}
	s.committed(ctx, namespace, key, false)
	return nil
}

// List returns keys from backend
func (s *StoreWithCache) List(ctx context.Context, namespace []string) ([]string, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	return s.backend.List(ctx, namespace)
}

// ListWithPrefix returns keys with prefix from backend
func (s *StoreWithCache) ListWithPrefix(ctx context.Context, namespace []string, prefix string) ([]string, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	return s.backend.ListWithPrefix(ctx, namespace, prefix)
}

// Update atomically updates in backend and invalidates cache
func (s *StoreWithCache) Update(ctx context.Context, namespace []string, key string, updateFunc func(*StoreValue) (*StoreValue, error)) error {
	if err := s.checkOpen(); err != nil {
		return err
	}
	if err := s.backend.Update(ctx, namespace, key, func(current *StoreValue) (*StoreValue, error) {
		copy, err := s.cache.copyStoreValue(current)
		if err != nil {
			return nil, err
		}
		updated, err := updateFunc(copy)
		if err != nil {
			return nil, err
		}
		if updated == nil {
			return nil, agentErrors.New(agentErrors.KindInvalidInput, "存储更新回调不能返回空记录")
		}
		return s.cache.copyStoreValue(updated)
	}); err != nil {
		return err
	}

	s.committed(ctx, namespace, key, false)
	return nil
}

// Watch watches backend for changes
func (s *StoreWithCache) Watch(ctx context.Context, namespace []string) (<-chan StoreEvent, error) {
	if err := s.checkOpen(); err != nil {
		return nil, err
	}
	return s.backend.Watch(ctx, namespace)
}

// Close releases the local cache; every later call on s fails with
// KindUnavailable, while calls already in progress may still reach the
// backend. The backend stays open: its creator closes it.
func (s *StoreWithCache) Close() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.closed = true
	clear(s.entries)
	s.order.Init()
	return s.cache.Close()
}
