package store

import (
	"context"
	"fmt"
	"testing"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

func TestInMemorySearchLimit(t *testing.T) {
	s := NewInMemoryLangGraphStore()
	defer s.Close()
	ctx := context.Background()
	ns := []string{"docs"}
	for i := 9; i >= 0; i-- {
		key := fmt.Sprintf("doc-%d", i)
		require.NoError(t, s.Put(ctx, ns, key, key))
	}

	tests := []struct {
		name    string
		limit   int
		want    []string
		invalid bool
	}{
		{name: "负数拒绝", limit: -1, invalid: true},
		{name: "零拒绝", limit: 0, invalid: true},
		{name: "取前一个", limit: 1, want: []string{"doc-0"}},
		{name: "取前三个按键排序", limit: 3, want: []string{"doc-0", "doc-1", "doc-2"}},
		{name: "超大上限不预分配且返回全部", limit: 1 << 60, want: []string{"doc-0", "doc-1", "doc-2", "doc-3", "doc-4", "doc-5", "doc-6", "doc-7", "doc-8", "doc-9"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for range 5 {
				results, err := s.Search(ctx, ns, "doc", tt.limit)
				if tt.invalid {
					require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "err=%v", err)
					return
				}
				require.NoError(t, err)
				keys := make([]string, 0, len(results))
				for _, r := range results {
					keys = append(keys, r.Value.(string))
				}
				require.Equal(t, tt.want, keys)
			}
		})
	}
}
