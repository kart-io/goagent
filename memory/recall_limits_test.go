package memory

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// distinctBigramText 返回恰好含 n 个不同字符对的文本（字符取自 CJK，规范化后不变）。
func distinctBigramText(n int) string {
	var sb strings.Builder
	seen := map[[2]rune]bool{}
	var prev rune
	add := func(r rune) {
		if prev != 0 && !seen[[2]rune{prev, r}] {
			if len(seen) == n {
				return
			}
			seen[[2]rune{prev, r}] = true
		}
		sb.WriteRune(r)
		prev = r
	}
	for a := rune(0); len(seen) < n; a++ {
		for b := rune(0); b < 300 && len(seen) < n; b++ {
			add(0x4E00 + a)
			add(0x4E00 + b)
		}
	}
	return sb.String()
}

// 查询与记录共有的字符对多于 65535 时，索引路径的计数不能回绕：回绕到 0 会把完全匹配的记录丢掉。
func TestRecallIndexCountDoesNotWrap(t *testing.T) {
	ctx := context.Background()
	huge := distinctBigramText(1 << 16)
	require.Len(t, queryBigrams(huge), 1<<16)

	m := manualCompaction(durableMemory(t, newHookStore(t), Config{}))
	now := time.Unix(1_800_500_000, 0).UTC()
	m.now = func() time.Time { return now }
	gen := benchDatasets(t)[0].gen
	_, err := m.mutate(ctx, testNS, "", func(t *tx) error {
		if err := benchState(minIndexedRecords, gen)(t); err != nil {
			return err
		}
		r, _ := t.Records.Get("rec-000005")
		r.ID, r.Content, r.Keywords = "huge", huge, nil
		r.InvalidAt, r.InvalidReason = time.Time{}, ""
		t.Records.Put(r.ID, r)
		return nil
	})
	require.NoError(t, err)
	require.NoError(t, m.compact(ctx, testNS, true, true))
	_, v, err := m.readView(ctx, testNS)
	require.NoError(t, err)
	require.True(t, v.idx.indexed())

	got, err := m.recallState(ctx, testNS, Query{Text: huge, K: 1})
	require.NoError(t, err)
	require.NotEmpty(t, got)
	require.Equal(t, "huge", got[0].ID)
	require.InDelta(t, 1.0, got[0].Relevance, 1e-9)
}

// memory_search 的 query 有长度上限，模型不能用超长查询放大检索开销。
func TestMemorySearchQueryLengthLimit(t *testing.T) {
	m := newMemory(t, Config{})
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(memoryToolNamed(m, constants.ToolMemorySearch)))
	disp, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)
	ctx := WithNamespace(context.Background(), "u1")

	tests := []struct {
		name  string
		query string
		ok    bool
	}{
		{"上限以内", strings.Repeat("a", 2000), true},
		{"超过上限", strings.Repeat("a", 2001), false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := disp.Invoke(ctx, tools.ToolRequest{
				Name:  constants.ToolMemorySearch,
				Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{"query": tt.query}},
			})
			if tt.ok {
				require.NoError(t, err)
				return
			}
			require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidInput), "%v", err)
		})
	}
}
