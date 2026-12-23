package memory

import (
	"context"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
)

type panicOnceAccessStore struct {
	durable.Store
	durable.Scoped
	panicOnce *atomic.Bool
}

func (s *panicOnceAccessStore) Scope(name string) durable.Store {
	return &panicOnceAccessStore{Store: s.Scoped.Scope(name), Scoped: s.Scoped, panicOnce: s.panicOnce}
}

func (s *panicOnceAccessStore) Lock(ctx context.Context, id string) (context.Context, func() error, error) {
	if s.panicOnce.Swap(false) {
		panic("simulated access store panic")
	}
	return s.Store.Lock(ctx, id)
}

func TestFlushAccessRecoversStorePanicAndAllowsSubsequentFlush(t *testing.T) {
	base, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	var panicOnce atomic.Bool
	store := &panicOnceAccessStore{Store: base, Scoped: base, panicOnce: &panicOnce}

	m, err := New(Config{
		Durable:     store,
		Index:       NewMemoryIndex(),
		Embedder:    bigramEmbedder{},
		EmbedModel:  "v1",
		TrackAccess: true,
	})
	require.NoError(t, err)
	defer func() { _ = m.Close() }()

	ctx := WithNamespace(context.Background(), testNS...)
	_, err = m.Remember(ctx, Record{ID: "a", Content: "项目代号青鸟", Importance: 0.5})
	require.NoError(t, err)

	// 首次后台访问刷盘在 Lock 时 panic，必须被 recover 隔离且重置 running 状态、不阻塞 waitAccess/Close。
	panicOnce.Store(true)
	got, err := m.Recall(ctx, Query{Text: "青鸟"})
	require.NoError(t, err)
	require.NotEmpty(t, got)
	m.waitAccess()

	// 后续召回仍可正常重启后台刷盘并落盘访问计数。
	got, err = m.Recall(ctx, Query{Text: "青鸟"})
	require.NoError(t, err)
	require.NotEmpty(t, got)
	m.waitAccess()

	access, err := m.loadAccess(ctx, testNS, initialScope)
	require.NoError(t, err)
	require.EqualValues(t, 1, access["a"].N)
}
