package decorator_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/store"
	"github.com/kart-io/goagent/store/decorator"
	"github.com/kart-io/goagent/store/memory"
)

type legacyOnly struct{ store.Store }

func TestMetadataUsesAtomicSnapshotEntry(t *testing.T) {
	ctx := context.Background()
	backend := memory.New()
	metadata := map[string]interface{}{"分类": "原始", "数组": []int{1}}
	d := decorator.NewWithMetadata(backend, metadata)
	metadata["分类"] = "篡改"
	metadata["数组"].([]int)[0] = 9
	ns := []string{"metadata"}
	require.NoError(t, d.Put(ctx, ns, "k", 1))
	results, err := backend.Search(ctx, ns, map[string]interface{}{"分类": "原始"})
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.Equal(t, []int{1}, results[0].Metadata["数组"])
	outer := decorator.NewWithMetadata(d, map[string]interface{}{"层": 2})
	require.NoError(t, outer.Put(ctx, ns, "k", 2))
	results, err = backend.Search(ctx, ns, map[string]interface{}{"分类": "原始", "层": 2})
	require.NoError(t, err)
	require.Len(t, results, 1)
	require.Equal(t, 2, results[0].Value)
}

func TestMetadataUnsupportedBackendFailsBeforeWrite(t *testing.T) {
	ctx := context.Background()
	backend := memory.New()
	d := decorator.NewWithMetadata(legacyOnly{Store: backend}, map[string]interface{}{"分类": "值"})
	err := d.Put(ctx, nil, "k", 1)
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
	_, err = backend.Get(ctx, nil, "k")
	require.Error(t, err)
	d = decorator.NewWithMetadata(backend, map[string]interface{}{"资源": make(chan int)})
	err = d.Put(ctx, nil, "k", 1)
	require.Equal(t, agentErrors.KindInternal, agentErrors.KindOf(err))
	require.Equal(t, 0, backend.Size())
}

func TestMetadataRejectsUnusableBackendAtConstruction(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name    string
		backend store.Store
	}{
		{"nil 后端", nil},
		{"不支持元数据写入", legacyOnly{Store: memory.New()}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			d := decorator.NewWithMetadata(tt.backend, nil)
			_, err := d.Get(ctx, nil, "k")
			require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
			require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(d.Delete(ctx, nil, "k")))
			_, err = d.Search(ctx, nil, nil)
			require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
			_, err = d.List(ctx, nil)
			require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
			require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(d.Clear(ctx, nil)))
			require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(d.Put(ctx, nil, "k", 1)))
		})
	}
}
