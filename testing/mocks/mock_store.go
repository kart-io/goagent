package mocks

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"

	"github.com/kart-io/goagent/store"
	"github.com/kart-io/goagent/store/memory"
)

var (
	_ store.Store          = (*MockStore)(nil)
	_ store.MetadataWriter = (*MockStore)(nil)
)

// MockStore is a store.Store for tests. It stores data in a memory.Store, so
// snapshots, namespaces, metadata filters, not-found errors and canceled writes
// behave as they do in a real store. On top of that it can be told to fail and
// counts calls.
type MockStore struct {
	mu           sync.RWMutex
	inner        *memory.Store
	namespaces   []string
	putCount     int
	getCount     int
	shouldError  bool
	errorMessage string
}

// NewMockStore creates a new mock store
func NewMockStore() *MockStore {
	return &MockStore{inner: memory.New()}
}

// failure 返回 SetError 配置的错误；调用方须持锁。
func (s *MockStore) failure() error {
	if s.shouldError {
		return errors.New(s.errorMessage)
	}
	return nil
}

// Put stores an item
func (s *MockStore) Put(ctx context.Context, namespace []string, key string, value interface{}) error {
	return s.PutWithMetadata(ctx, namespace, key, value, nil)
}

// PutWithMetadata stores an item and merges metadata into the existing record,
// so that Search can filter on it. It counts as a put.
func (s *MockStore) PutWithMetadata(ctx context.Context, namespace []string, key string, value interface{}, metadata map[string]interface{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failure(); err != nil {
		return err
	}
	if err := s.inner.PutWithMetadata(ctx, namespace, key, value, metadata); err != nil {
		return err
	}
	s.putCount++
	s.syncNamespaces()
	return nil
}

// Get retrieves an item
func (s *MockStore) Get(ctx context.Context, namespace []string, key string) (*store.Value, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failure(); err != nil {
		return nil, err
	}
	s.getCount++
	return s.inner.Get(ctx, namespace, key)
}

// Delete removes an item
func (s *MockStore) Delete(ctx context.Context, namespace []string, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failure(); err != nil {
		return err
	}
	defer s.syncNamespaces()
	return s.inner.Delete(ctx, namespace, key)
}

// List lists all keys in a namespace, sorted
func (s *MockStore) List(ctx context.Context, namespace []string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.failure(); err != nil {
		return nil, err
	}
	return s.inner.List(ctx, namespace)
}

// Search returns the items whose metadata matches filter, sorted by key. Two
// filter keys are reserved and never compared with metadata: "prefix" (string)
// selects keys by prefix and "limit" (positive int) caps the number of results.
func (s *MockStore) Search(ctx context.Context, namespace []string, filter map[string]interface{}) ([]*store.Value, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if err := s.failure(); err != nil {
		return nil, err
	}
	metadata := maps.Clone(filter)
	delete(metadata, "prefix")
	delete(metadata, "limit")
	results, err := s.inner.Search(ctx, namespace, metadata)
	if err != nil {
		return nil, err
	}
	if prefix, ok := filter["prefix"].(string); ok {
		results = slices.DeleteFunc(results, func(v *store.Value) bool { return !strings.HasPrefix(v.Key, prefix) })
	}
	if limit, ok := filter["limit"].(int); ok && limit > 0 && len(results) > limit {
		results = results[:limit]
	}
	return results, nil
}

// Clear removes all items of a namespace
func (s *MockStore) Clear(ctx context.Context, namespace []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if err := s.failure(); err != nil {
		return err
	}
	defer s.syncNamespaces()
	return s.inner.Clear(ctx, namespace)
}

// Size returns the total number of items
func (s *MockStore) Size() int {
	return s.inner.Size()
}

// Namespaces returns every namespace that holds an item, in creation order, with
// its components joined by "/". The text is for display: ["a", "b"] and ["a/b"]
// are separate namespaces that read the same.
func (s *MockStore) Namespaces() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return slices.Clone(s.namespaces)
}

// SetError configures the store to return errors
func (s *MockStore) SetError(shouldError bool, message string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.shouldError = shouldError
	s.errorMessage = message
}

// GetStats returns statistics
func (s *MockStore) GetStats() (putCount, getCount int) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.putCount, s.getCount
}

// syncNamespaces 按底层存储增删命名空间文本并保持创建顺序；调用方须持写锁。
func (s *MockStore) syncNamespaces() {
	added := make([]string, 0, len(s.namespaces)+1)
	for _, namespace := range s.inner.Namespaces() {
		added = append(added, strings.Join(namespace, "/"))
	}
	kept := s.namespaces[:0]
	for _, name := range s.namespaces {
		if i := slices.Index(added, name); i >= 0 {
			added = slices.Delete(added, i, i+1)
			kept = append(kept, name)
		}
	}
	s.namespaces = append(kept, added...)
}
