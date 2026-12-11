package memory

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
)

// Close 返回时召回登记的访问已经落盘；之后的召回照常返回结果，但不再登记访问，也不再启动后台协程。
func TestCloseWaitsForAccessWrites(t *testing.T) {
	m := newMemory(t, Config{Index: NewMemoryIndex(), Embedder: bigramEmbedder{}, EmbedModel: "v1", TrackAccess: true})
	ctx := WithNamespace(context.Background(), testNS...)
	_, err := m.Remember(ctx, Record{ID: "a", Content: "项目代号青鸟", Importance: 0.5})
	require.NoError(t, err)
	got, err := m.Recall(ctx, Query{Text: "青鸟"})
	require.NoError(t, err)
	require.NotEmpty(t, got)

	require.NoError(t, m.Close())
	access, err := m.loadAccess(ctx, testNS, initialScope)
	require.NoError(t, err)
	require.EqualValues(t, 1, access["a"].N, "Close 返回前访问已写入")

	got, err = m.Recall(ctx, Query{Text: "青鸟"})
	require.NoError(t, err)
	require.NotEmpty(t, got, "关闭后召回仍可用")
	require.NoError(t, m.Close(), "重复关闭无害")
	access, err = m.loadAccess(ctx, testNS, initialScope)
	require.NoError(t, err)
	require.EqualValues(t, 1, access["a"].N, "关闭后不再登记访问")
}

// 召回与 Close 并发：-race 下不得出现 WaitGroup 的 Add 与 Wait 竞争，Close 返回后不再有后台写入。
func TestCloseConcurrentWithRecall(t *testing.T) {
	m := newMemory(t, Config{Index: NewMemoryIndex(), Embedder: bigramEmbedder{}, EmbedModel: "v1", TrackAccess: true})
	ctx := WithNamespace(context.Background(), testNS...)
	_, err := m.Remember(ctx, Record{ID: "a", Content: "项目代号青鸟", Importance: 0.5})
	require.NoError(t, err)
	var wg sync.WaitGroup
	started := make(chan struct{}, 4)
	for range 4 {
		wg.Go(func() {
			for i := range 5 {
				if _, err := m.Recall(ctx, Query{Text: "青鸟"}); err != nil {
					t.Error(err)
				}
				if i == 0 {
					started <- struct{}{}
				}
			}
		})
	}
	<-started
	require.NoError(t, m.Close())
	wg.Wait()
	before, err := m.loadAccess(ctx, testNS, initialScope)
	require.NoError(t, err)
	require.NoError(t, m.Close())
	after, err := m.loadAccess(ctx, testNS, initialScope)
	require.NoError(t, err)
	require.Equal(t, before, after, "Close 之后没有新的访问写入")
}
