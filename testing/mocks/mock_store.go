package mocks

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kart-io/goagent/store"
)

// MockStore provides a mock implementation of the Store interface
type MockStore struct {
	mu           sync.RWMutex
	data         map[string]map[string]*store.Value
	namespaces   []string
	putCount     int
	getCount     atomic.Int64
	shouldError  bool
	errorMessage string
}

// NewMockStore creates a new mock store
func NewMockStore() *MockStore {
	return &MockStore{
		data: make(map[string]map[string]*store.Value),
	}
}

// Put stores an item
func (s *MockStore) Put(ctx context.Context, namespace []string, key string, value interface{}) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.shouldError {
		return fmt.Errorf("%s", s.errorMessage)
	}

	s.putCount++
	ns := joinNamespace(namespace)

	if _, exists := s.data[ns]; !exists {
		s.data[ns] = make(map[string]*store.Value)
		s.namespaces = append(s.namespaces, ns)
	}

	now := time.Now()
	item := &store.Value{
		Key:       key,
		Value:     value,
		Namespace: namespace,
		Created:   now,
		Updated:   now,
		Metadata:  make(map[string]interface{}),
	}

	if existing, exists := s.data[ns][key]; exists {
		item.Created = existing.Created
	}

	s.data[ns][key] = item
	return nil
}

// Get retrieves an item
func (s *MockStore) Get(ctx context.Context, namespace []string, key string) (*store.Value, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.shouldError {
		return nil, fmt.Errorf("%s", s.errorMessage)
	}

	s.getCount.Add(1)
	ns := joinNamespace(namespace)

	if nsData, exists := s.data[ns]; exists {
		if item, exists := nsData[key]; exists {
			return item, nil
		}
	}

	return nil, fmt.Errorf("key not found: %s", key)
}

// Delete removes an item
func (s *MockStore) Delete(ctx context.Context, namespace []string, key string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.shouldError {
		return fmt.Errorf("%s", s.errorMessage)
	}

	ns := joinNamespace(namespace)

	if nsData, exists := s.data[ns]; exists {
		delete(nsData, key)
		if len(nsData) == 0 {
			delete(s.data, ns)
			// Remove from namespaces
			newNs := []string{}
			for _, n := range s.namespaces {
				if n != ns {
					newNs = append(newNs, n)
				}
			}
			s.namespaces = newNs
		}
	}

	return nil
}

// List lists all keys in a namespace
func (s *MockStore) List(ctx context.Context, namespace []string) ([]string, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.shouldError {
		return nil, fmt.Errorf("%s", s.errorMessage)
	}

	ns := joinNamespace(namespace)

	if nsData, exists := s.data[ns]; exists {
		keys := make([]string, 0, len(nsData))
		for k := range nsData {
			keys = append(keys, k)
		}
		return keys, nil
	}

	return []string{}, nil
}

// Search searches for items
func (s *MockStore) Search(ctx context.Context, namespace []string, filter map[string]interface{}) ([]*store.Value, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	if s.shouldError {
		return nil, fmt.Errorf("%s", s.errorMessage)
	}

	ns := joinNamespace(namespace)
	results := []*store.Value{}

	if nsData, exists := s.data[ns]; exists {
		// Get prefix filter if it exists
		prefix, _ := filter["prefix"].(string)

		for _, item := range nsData {
			// Simple prefix matching
			if prefix != "" && len(item.Key) >= len(prefix) {
				if item.Key[:len(prefix)] == prefix {
					results = append(results, item)
				}
			} else if prefix == "" {
				results = append(results, item)
			}
		}
	}

	// Apply limit if specified
	if limitVal, ok := filter["limit"].(int); ok && limitVal > 0 && len(results) > limitVal {
		results = results[:limitVal]
	}

	return results, nil
}

// Clear removes all items
func (s *MockStore) Clear(ctx context.Context, namespace []string) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	if s.shouldError {
		return fmt.Errorf("%s", s.errorMessage)
	}

	ns := joinNamespace(namespace)
	delete(s.data, ns)

	// Remove from namespaces list
	newNs := []string{}
	for _, n := range s.namespaces {
		if n != ns {
			newNs = append(newNs, n)
		}
	}
	s.namespaces = newNs

	return nil
}

// Size returns the total number of items
func (s *MockStore) Size() int {
	s.mu.RLock()
	defer s.mu.RUnlock()

	count := 0
	for _, nsData := range s.data {
		count += len(nsData)
	}
	return count
}

// Namespaces returns all namespaces
func (s *MockStore) Namespaces() []string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.namespaces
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
	return s.putCount, int(s.getCount.Load())
}

// joinNamespace joins namespace components
func joinNamespace(namespace []string) string {
	result := ""
	for i, ns := range namespace {
		if i > 0 {
			result += "/"
		}
		result += ns
	}
	return result
}
