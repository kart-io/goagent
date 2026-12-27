package memory

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
)

// listFixture 写入 7 条记录：前 4 条同一时刻创建（考验 ID 并列排序），后 3 条依次晚 1 秒。
func listFixture(t *testing.T) (*Memory, context.Context) {
	t.Helper()
	base := time.Date(2026, 12, 1, 9, 0, 0, 0, time.UTC)
	tick := 0
	m := newMemory(t, Config{Now: func() time.Time {
		tick++
		if tick <= 4 {
			return base
		}
		return base.Add(time.Duration(tick-4) * time.Second)
	}})
	ctx := WithNamespace(context.Background(), "t1", "alice")
	for i, k := range []Kind{KindFact, KindFact, KindEpisode, KindSkill, KindFact, KindEpisode, KindFact} {
		_, err := m.Remember(ctx, Record{Kind: k, Content: fmt.Sprintf("用户的第%d条记忆", i+1), Importance: 0.5})
		require.NoError(t, err)
	}
	return m, ctx
}

func listAll(t *testing.T, m *Memory, ctx context.Context, opts ListOptions) []Record {
	t.Helper()
	var out []Record
	for range 20 {
		p, err := m.List(ctx, opts)
		require.NoError(t, err)
		out = append(out, p.Records...)
		if p.Next == "" {
			return out
		}
		opts.Cursor = p.Next
	}
	t.Fatal("分页没有结束")
	return nil
}

// 没有并发写入时，分页不重复、不遗漏，且按 CreatedAt、ID 降序。
func TestListPagesWithoutDuplicatesOrGaps(t *testing.T) {
	m, ctx := listFixture(t)
	for _, limit := range []int{1, 2, 3, 7, 100} {
		got := listAll(t, m, ctx, ListOptions{Limit: limit})
		require.Len(t, got, 7, "limit=%d", limit)
		seen := map[string]bool{}
		for i, r := range got {
			require.False(t, seen[r.ID], "重复记录 %s", r.ID)
			seen[r.ID] = true
			if i > 0 {
				prev := got[i-1]
				require.True(t, prev.CreatedAt.After(r.CreatedAt) || (prev.CreatedAt.Equal(r.CreatedAt) && prev.ID > r.ID), "排序错误")
			}
		}
	}
}

func TestListFilters(t *testing.T) {
	m, ctx := listFixture(t)
	facts := listAll(t, m, ctx, ListOptions{Kinds: []Kind{KindFact}, Limit: 2})
	require.Len(t, facts, 4)
	for _, r := range facts {
		require.Equal(t, KindFact, r.Kind)
	}
	require.Len(t, listAll(t, m, ctx, ListOptions{Kinds: []Kind{KindEpisode, KindSkill}}), 3)

	// 失效记录默认不列出，IncludeInvalid 时列出。
	require.NoError(t, m.Forget(ctx, facts[0].ID))
	require.Len(t, listAll(t, m, ctx, ListOptions{}), 6)
	all := listAll(t, m, ctx, ListOptions{IncludeInvalid: true})
	require.Len(t, all, 7)
	var forgotten int
	for _, r := range all {
		if r.InvalidReason == ReasonForgotten {
			forgotten++
			require.Empty(t, r.Content, "遗忘后的正文必须为空")
		}
	}
	require.Equal(t, 1, forgotten)
}

func TestListLimitDefaultsAndCaps(t *testing.T) {
	m, ctx := listFixture(t)
	p, err := m.List(ctx, ListOptions{Limit: -5})
	require.NoError(t, err)
	require.Len(t, p.Records, 7)
	require.Empty(t, p.Next, "恰好取完时不应给出游标")
	p, err = m.List(ctx, ListOptions{Limit: 7})
	require.NoError(t, err)
	require.Empty(t, p.Next)
	p, err = m.List(ctx, ListOptions{Limit: 6})
	require.NoError(t, err)
	require.NotEmpty(t, p.Next)
}

func TestListRejectsBadInput(t *testing.T) {
	m, ctx := listFixture(t)
	_, err := m.List(context.Background(), ListOptions{})
	require.Error(t, err, "缺少命名空间")
	_, err = m.List(ctx, ListOptions{Kinds: []Kind{"bogus"}})
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
	_, err = m.List(ctx, ListOptions{Cursor: "不是游标"})
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
}

// 游标用于别的命名空间、别的过滤条件，或 Purge 之后，返回 KindInvalidInput。
func TestListCursorBindings(t *testing.T) {
	m, ctx := listFixture(t)
	p, err := m.List(ctx, ListOptions{Limit: 2})
	require.NoError(t, err)
	require.NotEmpty(t, p.Next)

	bob := WithNamespace(context.Background(), "t1", "bob")
	_, err = m.List(bob, ListOptions{Limit: 2, Cursor: p.Next})
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), "别的命名空间")

	_, err = m.List(ctx, ListOptions{Limit: 2, Cursor: p.Next, Kinds: []Kind{KindFact}})
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), "别的过滤条件")
	_, err = m.List(ctx, ListOptions{Limit: 2, Cursor: p.Next, IncludeInvalid: true})
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), "别的失效过滤")

	// Kinds 的顺序与重复不影响过滤条件摘要。
	q, err := m.List(ctx, ListOptions{Limit: 2, Kinds: []Kind{KindFact, KindEpisode}})
	require.NoError(t, err)
	_, err = m.List(ctx, ListOptions{Limit: 2, Kinds: []Kind{KindEpisode, KindFact, KindFact}, Cursor: q.Next})
	require.NoError(t, err)

	_, err = m.List(ctx, ListOptions{Limit: 2, Cursor: p.Next})
	require.NoError(t, err, "原条件下游标仍可用")
	require.NoError(t, m.Purge(ctx))
	_, err = m.List(ctx, ListOptions{Limit: 2, Cursor: p.Next})
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err), "Purge 之后")
}

// 翻页期间新写入不会让已出现的记录重复出现；返回的记录是副本，改动不影响存储。
func TestListWeakConsistencyAndCopies(t *testing.T) {
	m, ctx := listFixture(t)
	p1, err := m.List(ctx, ListOptions{Limit: 3})
	require.NoError(t, err)
	_, err = m.Remember(ctx, Record{Kind: KindFact, Content: "翻页期间新写入", Importance: 0.5})
	require.NoError(t, err)
	seen := map[string]bool{}
	for _, r := range p1.Records {
		seen[r.ID] = true
	}
	p2, err := m.List(ctx, ListOptions{Limit: 3, Cursor: p1.Next})
	require.NoError(t, err)
	for _, r := range p2.Records {
		require.False(t, seen[r.ID], "已出现的记录不得重复")
	}
	p1.Records[0].Content = "被改写"
	got, err := m.Get(ctx, p1.Records[0].ID)
	require.NoError(t, err)
	require.NotEqual(t, "被改写", got.Content)
}
