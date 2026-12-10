package memory

import (
	"context"
	"math"
	"testing"

	"github.com/stretchr/testify/require"
)

// NaN 不等于自身，不能作为倒排索引的键；带 NaN 元数据的记录照常写入，按其他字段仍能查到。
func TestStore_NaNMetadataIndex(t *testing.T) {
	tests := []struct {
		name  string
		value interface{}
	}{
		{name: "float64 NaN", value: math.NaN()},
		{name: "float32 NaN", value: float32(math.NaN())},
		{name: "complex NaN 实部", value: complex(math.NaN(), 0)},
		{name: "complex64 NaN 虚部", value: complex64(complex(0, math.NaN()))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			s := New()
			ctx := context.Background()
			ns := []string{"n"}
			require.NotPanics(t, func() {
				require.NoError(t, s.PutWithMetadata(ctx, ns, "k", "v1", map[string]interface{}{"score": tt.value, "tag": "a"}))
				require.NoError(t, s.PutWithMetadata(ctx, ns, "k", "v2", map[string]interface{}{"tag": "b"}))
			})

			got, err := s.Search(ctx, ns, map[string]interface{}{"tag": "b"})
			require.NoError(t, err)
			require.Len(t, got, 1)
			require.Equal(t, "v2", got[0].Value)

			stale, err := s.Search(ctx, ns, map[string]interface{}{"tag": "a"})
			require.NoError(t, err)
			require.Empty(t, stale)

			nan, err := s.Search(ctx, ns, map[string]interface{}{"score": tt.value})
			require.NoError(t, err)
			require.Empty(t, nan, "NaN 与任何值都不相等")

			require.NoError(t, s.Delete(ctx, ns, "k"))
			require.Empty(t, s.index, "删除后索引不留残余")
		})
	}
}
