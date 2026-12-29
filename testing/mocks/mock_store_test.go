package mocks_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/store"
	"github.com/kart-io/goagent/store/memory"
	"github.com/kart-io/goagent/testing/mocks"
)

// 同一组用例同时跑真实内存存储与 Mock：用 Mock 通过的测试换成真实存储也应通过。
func TestMockStoreBehavesLikeMemoryStore(t *testing.T) {
	stores := map[string]func() store.Store{
		"内存存储": func() store.Store { return memory.New() },
		"Mock": func() store.Store { return mocks.NewMockStore() },
	}
	ns := []string{"客服", "会话"}
	cases := map[string]func(*testing.T, store.Store){
		"修改返回值与输入不写回": func(t *testing.T, s store.Store) {
			input := []string{"苹果"}
			require.NoError(t, s.Put(t.Context(), ns, "购物车", input))
			input[0] = "香蕉"
			got, err := s.Get(t.Context(), ns, "购物车")
			require.NoError(t, err)
			require.Equal(t, []string{"苹果"}, got.Value)
			got.Value = []string{"苹果", "梨"}
			again, err := s.Get(t.Context(), ns, "购物车")
			require.NoError(t, err)
			require.Equal(t, []string{"苹果"}, again.Value)
			found, err := s.Search(t.Context(), ns, nil)
			require.NoError(t, err)
			found[0].Value = "已改"
			again, err = s.Get(t.Context(), ns, "购物车")
			require.NoError(t, err)
			require.Equal(t, []string{"苹果"}, again.Value)
		},
		"按元数据过滤": func(t *testing.T, s store.Store) {
			w, ok := s.(store.MetadataWriter)
			require.True(t, ok)
			require.NoError(t, w.PutWithMetadata(t.Context(), ns, "订单一", "甲", map[string]any{"tenant": "华东"}))
			require.NoError(t, w.PutWithMetadata(t.Context(), ns, "订单二", "乙", map[string]any{"tenant": "华南"}))
			require.NoError(t, s.Put(t.Context(), ns, "订单三", "丙"))
			found, err := s.Search(t.Context(), ns, map[string]any{"tenant": "华东"})
			require.NoError(t, err)
			require.Len(t, found, 1)
			require.Equal(t, "订单一", found[0].Key)
		},
		"命名空间按层级区分": func(t *testing.T, s store.Store) {
			require.NoError(t, s.Put(t.Context(), []string{"华东/上海"}, "店长", "张三"))
			_, err := s.Get(t.Context(), []string{"华东", "上海"}, "店长")
			require.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound), "%v", err)
		},
		"不存在的键返回 not_found": func(t *testing.T, s store.Store) {
			_, err := s.Get(t.Context(), ns, "没有")
			require.True(t, agentErrors.IsKind(err, agentErrors.KindNotFound), "%v", err)
		},
		"已取消的写入不生效": func(t *testing.T, s store.Store) {
			require.NoError(t, s.Put(t.Context(), ns, "客户", "李四"))
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			require.ErrorIs(t, s.Put(ctx, ns, "客户", "王五"), context.Canceled)
			require.ErrorIs(t, s.Delete(ctx, ns, "客户"), context.Canceled)
			require.ErrorIs(t, s.Clear(ctx, ns), context.Canceled)
			got, err := s.Get(t.Context(), ns, "客户")
			require.NoError(t, err)
			require.Equal(t, "李四", got.Value)
		},
	}
	for name, run := range cases {
		for kind, newStore := range stores {
			t.Run(name+"/"+kind, func(t *testing.T) { run(t, newStore()) })
		}
	}
}

func TestMockStoreControlsAndStatistics(t *testing.T) {
	s := mocks.NewMockStore()
	for _, key := range []string{"订单-1", "订单-2", "客户-1"} {
		require.NoError(t, s.Put(t.Context(), []string{"华东", "上海"}, key, key))
	}
	require.NoError(t, s.Put(t.Context(), []string{"华北"}, "订单-9", "北京"))

	found, err := s.Search(t.Context(), []string{"华东", "上海"}, map[string]any{"prefix": "订单-", "limit": 1})
	require.NoError(t, err)
	require.Len(t, found, 1)
	require.Equal(t, "订单-1", found[0].Key)
	_, err = s.Get(t.Context(), []string{"华东"}, "没有")
	require.Error(t, err)
	puts, gets := s.GetStats()
	require.Equal(t, 4, puts)
	require.Equal(t, 1, gets)
	require.Equal(t, 4, s.Size())
	require.Equal(t, []string{"华东/上海", "华北"}, s.Namespaces())
	s.Namespaces()[0] = "已改"
	require.NoError(t, s.Delete(t.Context(), []string{"华北"}, "订单-9"))
	require.Equal(t, []string{"华东/上海"}, s.Namespaces())

	s.SetError(true, "磁盘已满")
	require.EqualError(t, s.Put(t.Context(), []string{"华东"}, "新", "值"), "磁盘已满")
	_, err = s.Search(t.Context(), []string{"华东"}, nil)
	require.EqualError(t, err, "磁盘已满")
	s.SetError(false, "")
	require.NoError(t, s.Clear(t.Context(), []string{"华东", "上海"}))
	require.Empty(t, s.Namespaces())
	require.Zero(t, s.Size())
}
