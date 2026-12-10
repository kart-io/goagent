package decorator

import (
	"context"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/snapshot"
	"github.com/kart-io/goagent/store"
)

// WithMetadata wraps a store.Store to automatically add metadata to all operations.
type WithMetadata struct {
	store    store.Store
	metadata map[string]interface{}
	initErr  error
}

// NewWithMetadata creates a Store that adds metadata to all Put operations.
// s must implement store.MetadataWriter; when it is nil or does not, or when
// metadata cannot be copied, every method returns that error.
func NewWithMetadata(s store.Store, metadata map[string]interface{}) *WithMetadata {
	d := &WithMetadata{store: s}
	if s == nil {
		d.initErr = agentErrors.New(agentErrors.KindInvalidConfig, "元数据装饰器的存储后端为空")
		return d
	}
	if _, ok := s.(store.MetadataWriter); !ok {
		d.initErr = agentErrors.New(agentErrors.KindInvalidConfig, "存储后端不支持原子元数据写入：需要实现 store.MetadataWriter")
		return d
	}
	copy, err := snapshot.Clone(metadata)
	if err != nil {
		d.initErr = agentErrors.Wrap(err, agentErrors.KindInternal, "存储元数据快照失败")
		return d
	}
	d.metadata = copy.(map[string]interface{})
	return d
}

// Put stores a value and adds the configured metadata.
func (d *WithMetadata) Put(ctx context.Context, namespace []string, key string, value interface{}) error {
	return d.PutWithMetadata(ctx, namespace, key, value, nil)
}

// PutWithMetadata 将所有装饰层的元数据合并后以一次后端写入提交。
func (d *WithMetadata) PutWithMetadata(ctx context.Context, namespace []string, key string, value interface{}, metadata map[string]interface{}) error {
	if d.initErr != nil {
		return d.initErr
	}
	merged := make(map[string]interface{}, len(d.metadata)+len(metadata))
	for k, v := range d.metadata {
		merged[k] = v
	}
	for k, v := range metadata {
		merged[k] = v
	}
	return d.store.(store.MetadataWriter).PutWithMetadata(ctx, namespace, key, value, merged)
}

// Get retrieves a value by namespace and key.
func (d *WithMetadata) Get(ctx context.Context, namespace []string, key string) (*store.Value, error) {
	if d.initErr != nil {
		return nil, d.initErr
	}
	return d.store.Get(ctx, namespace, key)
}

// Delete removes a value by namespace and key.
func (d *WithMetadata) Delete(ctx context.Context, namespace []string, key string) error {
	if d.initErr != nil {
		return d.initErr
	}
	return d.store.Delete(ctx, namespace, key)
}

// Search finds values matching the filter within a namespace.
func (d *WithMetadata) Search(ctx context.Context, namespace []string, filter map[string]interface{}) ([]*store.Value, error) {
	if d.initErr != nil {
		return nil, d.initErr
	}
	return d.store.Search(ctx, namespace, filter)
}

// List returns all keys within a namespace.
func (d *WithMetadata) List(ctx context.Context, namespace []string) ([]string, error) {
	if d.initErr != nil {
		return nil, d.initErr
	}
	return d.store.List(ctx, namespace)
}

// Clear removes all values within a namespace.
func (d *WithMetadata) Clear(ctx context.Context, namespace []string) error {
	if d.initErr != nil {
		return d.initErr
	}
	return d.store.Clear(ctx, namespace)
}
