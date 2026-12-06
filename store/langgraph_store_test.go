package store

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// TestInMemoryLangGraphStore tests
func TestInMemoryLangGraphStore_Creation(t *testing.T) {
	store := NewInMemoryLangGraphStore()
	assert.NotNil(t, store)
	assert.NotNil(t, store.data)
	assert.NotNil(t, store.watchers)
}

func TestInMemoryLangGraphStore_Put(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	// Test basic put
	err := store.Put(ctx, []string{"users"}, "123", map[string]interface{}{
		"name":  "John Doe",
		"email": "john@example.com",
	})
	assert.NoError(t, err)

	// Test put with nested namespace
	err = store.Put(ctx, []string{"org", "team", "members"}, "456", map[string]interface{}{
		"name": "Jane Smith",
		"role": "admin",
	})
	assert.NoError(t, err)

	// Test overwrite
	err = store.Put(ctx, []string{"users"}, "123", map[string]interface{}{
		"name":  "John Updated",
		"email": "john.updated@example.com",
	})
	assert.NoError(t, err)
}

func TestInMemoryLangGraphStore_PutWithTTL(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	// Test with TTL
	err := store.PutWithTTL(ctx, []string{"cache"}, "temp", "temporary data", 100*time.Millisecond)
	assert.NoError(t, err)

	// Should be accessible immediately
	value, err := store.Get(ctx, []string{"cache"}, "temp")
	assert.NoError(t, err)
	assert.Equal(t, "temporary data", value.Value)
	assert.NotNil(t, value.TTL)

	// Wait for expiration
	time.Sleep(150 * time.Millisecond)

	// Should be expired
	_, err = store.Get(ctx, []string{"cache"}, "temp")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "expired")
}

func TestInMemoryLangGraphStore_Get(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	// Setup test data
	userData := map[string]interface{}{
		"name": "Test User",
		"id":   789,
	}
	store.Put(ctx, []string{"users"}, "789", userData)

	// Test successful get
	value, err := store.Get(ctx, []string{"users"}, "789")
	assert.NoError(t, err)
	assert.NotNil(t, value)
	assert.Equal(t, userData, value.Value)
	assert.Equal(t, 1, value.Version)
	assert.NotNil(t, value.Metadata)

	// Test non-existent namespace
	_, err = store.Get(ctx, []string{"nonexistent"}, "key")
	assert.Error(t, err)
	assert.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound))

	// Test non-existent key
	_, err = store.Get(ctx, []string{"users"}, "999")
	assert.Error(t, err)
	assert.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound))
}

func TestInMemoryLangGraphStore_Search(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	// Add test data
	store.Put(ctx, []string{"documents"}, "doc1", "This is a test document about testing")
	store.Put(ctx, []string{"documents"}, "doc2", "Another document with different content")
	store.Put(ctx, []string{"documents"}, "test_doc", "Test document with test in the key")

	// Search for "test"
	results, err := store.Search(ctx, []string{"documents"}, "test", 10)
	assert.NoError(t, err)
	assert.Len(t, results, 2) // Should find doc1 and test_doc

	// Search with limit
	results, err = store.Search(ctx, []string{"documents"}, "test", 1)
	assert.NoError(t, err)
	assert.Len(t, results, 1)

	// Search in non-existent namespace
	results, err = store.Search(ctx, []string{"nonexistent"}, "test", 10)
	assert.NoError(t, err)
	assert.Len(t, results, 0)
}

func TestInMemoryLangGraphStore_Delete(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	// Setup test data
	store.Put(ctx, []string{"users"}, "123", "user data")

	// Delete existing key
	err := store.Delete(ctx, []string{"users"}, "123")
	assert.NoError(t, err)

	// Verify deletion
	_, err = store.Get(ctx, []string{"users"}, "123")
	assert.Error(t, err)
	assert.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound))

	// Delete non-existent key
	err = store.Delete(ctx, []string{"users"}, "999")
	assert.Error(t, err)
	assert.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound))

	// Delete from non-existent namespace
	err = store.Delete(ctx, []string{"nonexistent"}, "key")
	assert.Error(t, err)
	assert.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound))
}

func TestInMemoryLangGraphStore_List(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	// Add test data
	store.Put(ctx, []string{"items"}, "item1", "data1")
	store.Put(ctx, []string{"items"}, "item2", "data2")
	store.Put(ctx, []string{"items"}, "item3", "data3")

	// List all keys
	keys, err := store.List(ctx, []string{"items"})
	assert.NoError(t, err)
	assert.Len(t, keys, 3)
	assert.Contains(t, keys, "item1")
	assert.Contains(t, keys, "item2")
	assert.Contains(t, keys, "item3")

	// List from empty namespace
	keys, err = store.List(ctx, []string{"empty"})
	assert.NoError(t, err)
	assert.Len(t, keys, 0)

	// Add expired item
	store.PutWithTTL(ctx, []string{"items"}, "temp", "data", 1*time.Millisecond)
	time.Sleep(5 * time.Millisecond)

	// List should not include expired items
	keys, err = store.List(ctx, []string{"items"})
	assert.NoError(t, err)
	assert.Len(t, keys, 3)
	assert.NotContains(t, keys, "temp")
}

func TestInMemoryLangGraphStore_ListWithPrefix(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	// Add test data
	store.Put(ctx, []string{"keys"}, "prefix_1", "data1")
	store.Put(ctx, []string{"keys"}, "prefix_2", "data2")
	store.Put(ctx, []string{"keys"}, "other_1", "data3")
	store.Put(ctx, []string{"keys"}, "prefix_3", "data4")

	// List with prefix
	keys, err := store.ListWithPrefix(ctx, []string{"keys"}, "prefix_")
	assert.NoError(t, err)
	assert.Len(t, keys, 3)
	assert.Contains(t, keys, "prefix_1")
	assert.Contains(t, keys, "prefix_2")
	assert.Contains(t, keys, "prefix_3")
	assert.NotContains(t, keys, "other_1")

	// List with non-matching prefix
	keys, err = store.ListWithPrefix(ctx, []string{"keys"}, "nonexistent_")
	assert.NoError(t, err)
	assert.Len(t, keys, 0)
}

func TestInMemoryLangGraphStore_Update(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	// Add initial data
	store.Put(ctx, []string{"counters"}, "count", 0)

	// Update with increment
	err := store.Update(ctx, []string{"counters"}, "count", func(sv *StoreValue) (*StoreValue, error) {
		count := sv.Value.(int)
		sv.Value = count + 1
		return sv, nil
	})
	assert.NoError(t, err)

	// Verify update
	value, err := store.Get(ctx, []string{"counters"}, "count")
	assert.NoError(t, err)
	assert.Equal(t, 1, value.Value)
	assert.Equal(t, 2, value.Version) // Version should be incremented

	// Update non-existent key (should create)
	err = store.Update(ctx, []string{"counters"}, "new", func(sv *StoreValue) (*StoreValue, error) {
		sv.Value = "created"
		return sv, nil
	})
	assert.NoError(t, err)

	value, err = store.Get(ctx, []string{"counters"}, "new")
	assert.NoError(t, err)
	assert.Equal(t, "created", value.Value)

	// Update with error
	err = store.Update(ctx, []string{"counters"}, "count", func(sv *StoreValue) (*StoreValue, error) {
		return nil, fmt.Errorf("update failed")
	})
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "update failed")
}

func TestInMemoryLangGraphStore_Watch(t *testing.T) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	// Start watching
	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	events, err := store.Watch(watchCtx, []string{"watched"})
	assert.NoError(t, err)
	assert.NotNil(t, events)

	// Collect events in background
	receivedEvents := make([]StoreEvent, 0)
	done := make(chan bool)
	go func() {
		for event := range events {
			receivedEvents = append(receivedEvents, event)
		}
		done <- true
	}()

	// Generate events
	store.Put(ctx, []string{"watched"}, "key1", "value1")
	store.Update(ctx, []string{"watched"}, "key1", func(sv *StoreValue) (*StoreValue, error) {
		sv.Value = "updated"
		return sv, nil
	})
	store.Delete(ctx, []string{"watched"}, "key1")

	// Give some time for events to be processed
	time.Sleep(100 * time.Millisecond)

	// Cancel watch
	cancel()
	<-done

	// Verify events
	assert.Len(t, receivedEvents, 3)
	assert.Equal(t, EventTypePut, receivedEvents[0].Type)
	assert.Equal(t, EventTypeUpdate, receivedEvents[1].Type)
	assert.Equal(t, EventTypeDelete, receivedEvents[2].Type)
}

func TestInMemoryLangGraphStore_Close(t *testing.T) {
	store := NewInMemoryLangGraphStore()
	ctx := context.Background()

	// Add some data
	store.Put(ctx, []string{"test"}, "key", "value")

	// Start watching
	events, err := store.Watch(ctx, []string{"test"})
	assert.NoError(t, err)

	// Close store
	err = store.Close()
	assert.NoError(t, err)

	// Operations should fail after close
	err = store.Put(ctx, []string{"test"}, "new", "data")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "closed")

	_, err = store.Get(ctx, []string{"test"}, "key")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "closed")

	// Watch channel should be closed
	_, ok := <-events
	assert.False(t, ok)

	// Multiple close calls should be safe
	err = store.Close()
	assert.NoError(t, err)
}

func TestStoreValue_IsExpired(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	ttl := time.Hour
	tests := []struct {
		name  string
		value StoreValue
		want  bool
	}{
		{"无 TTL 永不过期", StoreValue{Timestamp: now.Add(-24 * time.Hour)}, false},
		{"TTL 未到", StoreValue{Timestamp: now.Add(-59 * time.Minute), TTL: &ttl}, false},
		{"恰好到 TTL 仍有效", StoreValue{Timestamp: now.Add(-time.Hour), TTL: &ttl}, false},
		{"超过 TTL", StoreValue{Timestamp: now.Add(-time.Hour - time.Nanosecond), TTL: &ttl}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, tt.value.IsExpired(now))
		})
	}
}

// 时间戳与 TTL 都按注入的时钟计算，测试与回放不受真实时间影响。
func TestInMemoryStoreUsesInjectedClock(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := interfaces.ClockFunc(func() time.Time { return now })
	ctx := context.Background()
	ns := []string{"clock"}
	for name, s := range map[string]LangGraphStore{
		"内存存储":  NewInMemoryLangGraphStore(WithClock(clock)),
		"带缓存存储": NewStoreWithCache(NewInMemoryLangGraphStore(WithClock(clock)), time.Hour, WithClock(clock)),
	} {
		t.Run(name, func(t *testing.T) {
			now = time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
			require.NoError(t, s.PutWithTTL(ctx, ns, "k", "v", time.Minute))
			got, err := s.Get(ctx, ns, "k")
			require.NoError(t, err)
			require.Equal(t, now, got.Timestamp)

			now = now.Add(time.Minute + time.Second)
			_, err = s.Get(ctx, ns, "k")
			require.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound), "%v", err)
		})
	}
}

// 缓存条目的淘汰期限同样按注入时钟计算：期限一到就回源读取后端的新值。
func TestStoreWithCacheExpiresEntriesByInjectedClock(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := interfaces.ClockFunc(func() time.Time { return now })
	ctx := context.Background()
	ns := []string{"cache"}
	backend := NewInMemoryLangGraphStore(WithClock(clock))
	s := NewStoreWithCache(backend, time.Minute, WithClock(clock))
	require.NoError(t, s.Put(ctx, ns, "k", "旧值"))
	got, err := s.Get(ctx, ns, "k")
	require.NoError(t, err)
	require.Equal(t, "旧值", got.Value)

	require.NoError(t, backend.Put(ctx, ns, "k", "新值"))
	got, err = s.Get(ctx, ns, "k")
	require.NoError(t, err)
	require.Equal(t, "旧值", got.Value, "期限内命中缓存")

	now = now.Add(time.Minute)
	got, err = s.Get(ctx, ns, "k")
	require.NoError(t, err)
	require.Equal(t, "新值", got.Value, "期限已到须回源")
}

func TestWithClockIgnoresNil(t *testing.T) {
	s := NewInMemoryLangGraphStore(WithClock(nil))
	require.NoError(t, s.Put(context.Background(), []string{"n"}, "k", "v"))
	got, err := s.Get(context.Background(), []string{"n"}, "k")
	require.NoError(t, err)
	require.False(t, got.Timestamp.IsZero())
}

func TestNamespaceToString(t *testing.T) {
	tests := []struct {
		namespace []string
		expected  string
	}{
		{[]string{"users"}, "5:users"},
		{[]string{"org", "team"}, "3:org4:team"},
		{[]string{"a", "b", "c", "d"}, "1:a1:b1:c1:d"},
		{[]string{}, ""},
	}

	for _, tt := range tests {
		result := namespaceToString(tt.namespace)
		assert.Equal(t, tt.expected, result)
	}
}

// TestStoreWithCache tests
func TestStoreWithCache_Creation(t *testing.T) {
	backend := NewInMemoryLangGraphStore()
	ttl := 5 * time.Minute
	cached := NewStoreWithCache(backend, ttl)

	assert.NotNil(t, cached)
	assert.NotNil(t, cached.backend)
	assert.NotNil(t, cached.cache)
	assert.Equal(t, ttl, cached.ttl)
}

func TestStoreWithCache_Get(t *testing.T) {
	ctx := context.Background()
	backend := NewInMemoryLangGraphStore()
	cached := NewStoreWithCache(backend, 1*time.Hour)

	// Add data to backend
	backend.Put(ctx, []string{"users"}, "123", "user data")

	// First get - should hit backend
	value, err := cached.Get(ctx, []string{"users"}, "123")
	assert.NoError(t, err)
	assert.Equal(t, "user data", value.Value)

	// Modify backend directly
	backend.Put(ctx, []string{"users"}, "123", "modified data")

	// Second get - should hit cache
	value, err = cached.Get(ctx, []string{"users"}, "123")
	assert.NoError(t, err)
	assert.Equal(t, "user data", value.Value) // Still old value from cache
}

func TestStoreWithCache_Put(t *testing.T) {
	ctx := context.Background()
	backend := NewInMemoryLangGraphStore()
	cached := NewStoreWithCache(backend, 1*time.Hour)

	// Put through cache
	err := cached.Put(ctx, []string{"items"}, "item1", "data1")
	assert.NoError(t, err)

	// Verify in backend
	backendValue, err := backend.Get(ctx, []string{"items"}, "item1")
	assert.NoError(t, err)
	assert.Equal(t, "data1", backendValue.Value)

	// Verify in cache
	cacheValue, err := cached.cache.Get(ctx, []string{"items"}, "item1")
	assert.NoError(t, err)
	assert.Equal(t, "data1", cacheValue.Value)
}

func TestStoreWithCache_Delete(t *testing.T) {
	ctx := context.Background()
	backend := NewInMemoryLangGraphStore()
	cached := NewStoreWithCache(backend, 1*time.Hour)

	// Add data
	cached.Put(ctx, []string{"items"}, "item1", "data1")

	// Delete
	err := cached.Delete(ctx, []string{"items"}, "item1")
	assert.NoError(t, err)

	// Verify deletion in backend
	_, err = backend.Get(ctx, []string{"items"}, "item1")
	assert.Error(t, err)

	// Verify deletion in cache
	_, err = cached.cache.Get(ctx, []string{"items"}, "item1")
	assert.Error(t, err)
}

func TestStoreWithCache_Update(t *testing.T) {
	ctx := context.Background()
	backend := NewInMemoryLangGraphStore()
	cached := NewStoreWithCache(backend, 1*time.Hour)

	// Add initial data
	cached.Put(ctx, []string{"counters"}, "count", 0)

	// Update
	err := cached.Update(ctx, []string{"counters"}, "count", func(sv *StoreValue) (*StoreValue, error) {
		sv.Value = sv.Value.(int) + 1
		return sv, nil
	})
	assert.NoError(t, err)

	// Verify update in backend
	value, err := backend.Get(ctx, []string{"counters"}, "count")
	assert.NoError(t, err)
	assert.Equal(t, 1, value.Value)

	// Cache should be invalidated, next get should fetch from backend
	value, err = cached.Get(ctx, []string{"counters"}, "count")
	assert.NoError(t, err)
	assert.Equal(t, 1, value.Value)
}

// Benchmark tests
func BenchmarkInMemoryLangGraphStore_Put(b *testing.B) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		store.Put(ctx, []string{"bench"}, fmt.Sprintf("key_%d", i), fmt.Sprintf("value_%d", i))
	}
}

func BenchmarkInMemoryLangGraphStore_Get(b *testing.B) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	// Setup data
	for i := 0; i < 1000; i++ {
		store.Put(ctx, []string{"bench"}, fmt.Sprintf("key_%d", i), fmt.Sprintf("value_%d", i))
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		store.Get(ctx, []string{"bench"}, fmt.Sprintf("key_%d", i%1000))
	}
}

func BenchmarkInMemoryLangGraphStore_Search(b *testing.B) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	// Setup data
	for i := 0; i < 1000; i++ {
		store.Put(ctx, []string{"docs"}, fmt.Sprintf("doc_%d", i), fmt.Sprintf("content with test data %d", i))
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		store.Search(ctx, []string{"docs"}, "test", 10)
	}
}

func BenchmarkInMemoryLangGraphStore_Update(b *testing.B) {
	ctx := context.Background()
	store := NewInMemoryLangGraphStore()

	// Setup initial value
	store.Put(ctx, []string{"counter"}, "value", 0)

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		store.Update(ctx, []string{"counter"}, "value", func(sv *StoreValue) (*StoreValue, error) {
			sv.Value = sv.Value.(int) + 1
			return sv, nil
		})
	}
}

func BenchmarkStoreWithCache(b *testing.B) {
	ctx := context.Background()
	backend := NewInMemoryLangGraphStore()
	cached := NewStoreWithCache(backend, 1*time.Hour)

	// Setup data
	for i := 0; i < 1000; i++ {
		backend.Put(ctx, []string{"bench"}, fmt.Sprintf("key_%d", i), fmt.Sprintf("value_%d", i))
	}

	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		// Mix of cache hits and misses
		cached.Get(ctx, []string{"bench"}, fmt.Sprintf("key_%d", i%100))
	}
}

// Helper function tests
func TestCopyStoreValue(t *testing.T) {
	store := &InMemoryLangGraphStore{}

	original := &StoreValue{
		Value: map[string]interface{}{
			"nested": map[string]interface{}{
				"key": "value",
			},
		},
		Metadata: map[string]interface{}{
			"test": true,
		},
		Timestamp: time.Now(),
		Version:   1,
	}

	copy, err := store.copyStoreValue(original)
	assert.NoError(t, err)

	// Verify deep copy
	assert.Equal(t, original.Value, copy.Value)
	assert.Equal(t, original.Version, copy.Version)

	// Modify copy should not affect original
	copyMap := copy.Value.(map[string]interface{})
	copyMap["new"] = "data"

	originalMap := original.Value.(map[string]interface{})
	_, exists := originalMap["new"]
	assert.False(t, exists)

	// Test nil input
	nilCopy, err := store.copyStoreValue(nil)
	assert.NoError(t, err)
	assert.Nil(t, nilCopy)
}
