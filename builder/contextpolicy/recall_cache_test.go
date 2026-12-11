package contextpolicy

import (
	"context"
	"fmt"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// recordingStore 记录每次 Read 的 after，用来判断 recall_history 是否只读新增事件。
type recordingStore struct {
	session.Store
	mu     sync.Mutex
	afters []int64
}

func (s *recordingStore) Read(ctx context.Context, id string, after int64) ([]session.Event, error) {
	s.mu.Lock()
	s.afters = append(s.afters, after)
	s.mu.Unlock()
	return s.Store.Read(ctx, id, after)
}

func (s *recordingStore) takeAfters() []int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.afters
	s.afters = nil
	return out
}

func recallContents(t *testing.T, r *RecallTool, id string) []string {
	t.Helper()
	out, err := r.Invoke(tools.WithSessionID(context.Background(), id), &interfaces.ToolInput{Args: map[string]any{"limit": 100}})
	require.NoError(t, err)
	var res recallResult
	require.NoError(t, json.Unmarshal([]byte(out.Result.(string)), &res))
	var got []string
	for _, m := range res.Messages {
		got = append(got, fmt.Sprintf("%d:%s", m.Seq, m.Content))
	}
	return got
}

// logBytes 是会话所有事件 Data 的字节数，与 RecallConfig.CacheBytes 的计量一致。
func logBytes(t *testing.T, store session.Store, id string) int {
	t.Helper()
	events, err := store.Read(context.Background(), id, 0)
	require.NoError(t, err)
	n := 0
	for _, e := range events {
		n += len(e.Data)
	}
	return n
}

func appendArchived(t *testing.T, store session.Store, id string, expected int64, content string) {
	t.Helper()
	msg, err := session.NewEvent(constants.SessionEventUserMessage, session.MessageData{Message: llm.Message{Role: "user", Content: content}})
	require.NoError(t, err)
	rewrite, err := session.NewEvent(constants.SessionEventHistoryRewrite, session.RewriteData{
		Messages: []session.MessageData{{Message: llm.Message{Role: "user", Content: "摘要二"}}},
	})
	require.NoError(t, err)
	rewrite.Surface = &session.Surface{Start: expected + 1, End: expected + 1}
	_, err = store.Append(context.Background(), id, expected, msg, rewrite)
	require.NoError(t, err)
}

func TestRecallReadsOnlyNewEvents(t *testing.T) {
	store := &recordingStore{Store: session.NewMemoryStore()}
	archivedSession(t, store.Store, "s1")
	r, err := NewRecallTool(store)
	require.NoError(t, err)
	want := []string{"1:苹果 一", "2:香蕉 二", "3:苹果 三", "4:苹果 四号很长的内容"}

	require.Equal(t, want, recallContents(t, r, "s1"))
	require.Equal(t, want, recallContents(t, r, "s1"))
	require.Equal(t, []int64{0, 4}, store.takeAfters(), "第二次只从缓存的最后一个事件读起")

	// 两次调用之间追加的事件能被看到，且仍只读新增部分。
	appendArchived(t, store.Store, "s1", 5, "新消息")
	require.Equal(t, append(want, "6:新消息"), recallContents(t, r, "s1"))
	require.Equal(t, append(want, "6:新消息"), recallContents(t, r, "s1"))
	require.Equal(t, []int64{4, 6}, store.takeAfters())
}

func TestRecallCacheRevalidatesSession(t *testing.T) {
	cases := []struct {
		name     string
		recreate func(t *testing.T, store session.Store)
		want     []string
		// 重读后的缓存换成新日志：再次调用只从新日志末事件起读。
		nextAfters []int64
	}{
		{
			name: "删除后以不同内容重建",
			recreate: func(t *testing.T, store session.Store) {
				appendArchived(t, store, "s1", 0, "重建一")
				appendArchived(t, store, "s1", 2, "重建二")
				appendArchived(t, store, "s1", 4, "重建三")
			},
			want:       []string{"1:重建一", "3:重建二", "5:重建三"},
			nextAfters: []int64{5},
		},
		{
			name: "删除后重建为更短的日志",
			recreate: func(t *testing.T, store session.Store) {
				appendArchived(t, store, "s1", 0, "短")
			},
			want:       []string{"1:短"},
			nextAfters: []int64{1},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			mem := session.NewMemoryStore()
			store := &recordingStore{Store: mem}
			archivedSession(t, mem, "s1")
			r, err := NewRecallTool(store)
			require.NoError(t, err)
			require.Len(t, recallContents(t, r, "s1"), 4)

			require.NoError(t, mem.Delete(context.Background(), "s1"))
			tc.recreate(t, mem)
			require.Equal(t, tc.want, recallContents(t, r, "s1"), "缓存的末事件对不上时整段重读")
			afters := store.takeAfters()
			require.Equal(t, int64(0), afters[len(afters)-1])

			require.Equal(t, tc.want, recallContents(t, r, "s1"))
			require.Equal(t, tc.nextAfters, store.takeAfters())
		})
	}
}

func TestRecallCacheDropsDeletedSession(t *testing.T) {
	mem := session.NewMemoryStore()
	archivedSession(t, mem, "s1")
	r, err := NewRecallTool(mem)
	require.NoError(t, err)
	require.Len(t, recallContents(t, r, "s1"), 4)

	require.NoError(t, mem.Delete(context.Background(), "s1"))
	_, err = r.Invoke(tools.WithSessionID(context.Background(), "s1"), nil)
	require.ErrorIs(t, err, session.ErrSessionNotFound)
	r.cache.mu.Lock()
	defer r.cache.mu.Unlock()
	require.Zero(t, r.cache.used, "会话不存在时释放它占用的缓存")
	require.Empty(t, r.cache.byID)
}

func TestRecallCacheBytes(t *testing.T) {
	size := logBytes(t, func() session.Store {
		s := session.NewMemoryStore()
		archivedSession(t, s, "probe")
		return s
	}(), "probe")
	cases := []struct {
		name   string
		bytes  int
		calls  []string
		afters []int64
	}{
		{"0 关闭缓存", 0, []string{"s1", "s1", "s1"}, []int64{0, 0, 0}},
		{"超过上限的会话不缓存", size - 1, []string{"s1", "s1"}, []int64{0, 0}},
		{"恰好放得下", size, []string{"s1", "s1"}, []int64{0, 4}},
		{"淘汰最久未用的会话", size, []string{"s1", "s2", "s1", "s1", "s2"}, []int64{0, 0, 0, 4, 0}},
		{"放得下两个会话", 2 * size, []string{"s1", "s2", "s1", "s2"}, []int64{0, 0, 4, 4}},
		{"超过上限的会话不挤掉其他缓存", size, []string{"s1", "big", "s1"}, []int64{0, 0, 4}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			store := &recordingStore{Store: session.NewMemoryStore()}
			archivedSession(t, store.Store, "s1")
			archivedSession(t, store.Store, "s2")
			archivedSession(t, store.Store, "big")
			appendArchived(t, store.Store, "big", 5, "多出的一条")
			r, err := NewRecallToolConfig(store, RecallConfig{CacheBytes: tc.bytes})
			require.NoError(t, err)
			for _, id := range tc.calls {
				require.NotEmpty(t, recallContents(t, r, id))
			}
			require.Equal(t, tc.afters, store.takeAfters())
			r.cache.mu.Lock()
			defer r.cache.mu.Unlock()
			require.LessOrEqual(t, r.cache.used, tc.bytes)
		})
	}

	_, err := NewRecallToolConfig(session.NewMemoryStore(), RecallConfig{CacheBytes: -1})
	require.Equal(t, agentErrors.KindInvalidConfig, agentErrors.KindOf(err))
}

func TestRecallCacheConcurrent(t *testing.T) {
	mem := session.NewMemoryStore()
	archivedSession(t, mem, "s1")
	r, err := NewRecallTool(mem)
	require.NoError(t, err)

	var wg sync.WaitGroup
	for i := range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 20 {
				out, err := r.Invoke(tools.WithSessionID(context.Background(), "s1"), &interfaces.ToolInput{Args: map[string]any{"limit": 100}})
				if !assertNoErr(t, err) {
					return
				}
				var res recallResult
				if !assertNoErr(t, json.Unmarshal([]byte(out.Result.(string)), &res)) {
					return
				}
				if len(res.Messages) < 4 {
					t.Errorf("goroutine %d 只取回 %d 条", i, len(res.Messages))
					return
				}
			}
		}()
	}
	for i := range 10 {
		appendArchived(t, mem, "s1", int64(5+2*i), fmt.Sprintf("并发 %d", i))
	}
	wg.Wait()
	got := recallContents(t, r, "s1")
	require.Len(t, got, 14)
	require.Equal(t, "24:并发 9", got[13])
}

func assertNoErr(t *testing.T, err error) bool {
	t.Helper()
	if err != nil {
		t.Error(err)
		return false
	}
	return true
}

// RecallTool 须保持可比较：缓存状态只能放在指针后面。
func TestRecallToolComparable(t *testing.T) {
	r, err := NewRecallTool(session.NewMemoryStore())
	require.NoError(t, err)
	require.True(t, *r == *r)
}
