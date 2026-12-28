package memory

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/store"
)

func sharedCtx(shared ...[]string) context.Context {
	return WithSharedNamespaces(WithNamespace(context.Background(), wsW...), shared...)
}

func nsCtx(ns []string) context.Context { return WithNamespace(context.Background(), ns...) }

func TestSnapshotMergesSharedNamespaces(t *testing.T) {
	m := newMemory(t, Config{})
	_, err := m.Remember(nsCtx(wsW), Record{Content: "私有：用户喜欢喝美式咖啡", Importance: 0.5})
	require.NoError(t, err)
	_, err = m.Remember(nsCtx(wsS1), Record{Content: "共享：用户常去的咖啡馆在杭州", Importance: 0.5})
	require.NoError(t, err)
	_, err = m.Remember(nsCtx(wsS2), Record{Content: "无关：会议室预订规则", Importance: 0.5})
	require.NoError(t, err)

	ctx := sharedCtx(wsS1, wsS2)
	s, err := m.Snapshot(ctx, "咖啡")
	require.NoError(t, err)
	require.Equal(t, [][]string{wsW, wsS1, wsS2}, s.Turn.Read)
	var namespaces [][]string
	for _, r := range s.Refs {
		namespaces = append(namespaces, r.Namespace)
	}
	require.ElementsMatch(t, [][]string{wsW, wsS1}, namespaces, "只召回与查询相关的记录，来自写空间与共享空间")

	got, adopted, err := m.Hydrate(ctx, s, s.Refs)
	require.NoError(t, err)
	require.Equal(t, s.Refs, adopted)
	require.Contains(t, got.Text, "美式咖啡")
	require.Contains(t, got.Text, "咖啡馆在杭州")
	for _, line := range strings.Split(got.Text, "\n") {
		if strings.Contains(line, "咖啡馆在杭州") {
			require.Contains(t, line, "[共享 ", "共享记录带共享标记")
		}
		if strings.Contains(line, "美式咖啡") {
			require.NotContains(t, line, "共享")
		}
	}

	// 授权撤销：新快照不再含共享记录。
	s2, err := m.Snapshot(sharedCtx(), "咖啡")
	require.NoError(t, err)
	for _, r := range s2.Refs {
		require.Equal(t, wsW, r.Namespace)
	}
}

func TestSharedRecordsNeverPinnedAndSourcesHidden(t *testing.T) {
	m := newMemory(t, Config{})
	src := Source{Session: "other-agent-session", From: 1, To: 2}
	_, err := m.Remember(nsCtx(wsS1), Record{Content: "共享置顶：用户称呼为老张", Importance: 0.9, Pinned: true, Sources: []Source{src}})
	require.NoError(t, err)
	_, err = m.Remember(nsCtx(wsW), Record{Content: "私有置顶：用户偏好简短回答", Importance: 0.9, Pinned: true})
	require.NoError(t, err)

	ctx := sharedCtx(wsS1)
	s, err := m.Snapshot(ctx, "老张")
	require.NoError(t, err)
	got, _, err := m.Hydrate(ctx, s, s.Refs)
	require.NoError(t, err)
	lines := strings.Split(got.Text, "\n")
	for _, line := range lines {
		if strings.Contains(line, "老张") {
			require.NotContains(t, line, "核心", "共享记录的置顶不生效")
			require.Contains(t, line, "共享")
		}
	}
	require.Contains(t, got.Text, "[核心", "私有置顶仍在")
	require.Less(t, strings.Index(got.Text, "私有置顶"), strings.Index(got.Text, "共享置顶"), "私有置顶排在最前")
	require.NotContains(t, got.Sessions(), "other-agent-session", "共享记录的来源会话不暴露")
	for _, r := range got.Records {
		if strings.Contains(r.Content, "老张") {
			require.False(t, r.Pinned)
			require.Empty(t, r.Sources)
		}
	}
}

func TestSharedSameIDDoesNotDeduplicateAcrossNamespaces(t *testing.T) {
	m := newMemory(t, Config{})
	_, err := m.Remember(nsCtx(wsW), Record{ID: "same", Content: "私有咖啡偏好：美式", Importance: 0.5})
	require.NoError(t, err)
	_, err = m.Remember(nsCtx(wsS1), Record{ID: "same", Content: "共享咖啡偏好：拿铁", Importance: 0.5})
	require.NoError(t, err)

	ctx := sharedCtx(wsS1)
	s, err := m.Snapshot(ctx, "咖啡偏好")
	require.NoError(t, err)
	require.Len(t, s.Refs, 2, "同 ID 不同命名空间互不去重")
	got, _, err := m.Hydrate(ctx, s, s.Refs)
	require.NoError(t, err)
	require.Contains(t, got.Text, "美式")
	require.Contains(t, got.Text, "拿铁")
}

func TestSharedRespectsRecallBudget(t *testing.T) {
	m := newMemory(t, Config{RecallRunes: recallHeaderRunes + 60})
	for i := range 6 {
		ns := wsS1
		if i%2 == 0 {
			ns = wsW
		}
		_, err := m.Remember(nsCtx(ns), Record{Content: "咖啡记录：用户每天早上都会喝一杯咖啡并且记录第" + string(rune('一'+i)) + "次", Importance: 0.5})
		require.NoError(t, err)
	}
	ctx := sharedCtx(wsS1)
	s, err := m.Snapshot(ctx, "咖啡")
	require.NoError(t, err)
	got, _, err := m.Hydrate(ctx, s, s.Refs)
	require.NoError(t, err)
	require.LessOrEqual(t, len([]rune(got.Text)), m.cfg.RecallRunes)
}

func TestSharedNotTouched(t *testing.T) {
	m := newMemory(t, Config{TrackAccess: true})
	rec, err := m.Remember(nsCtx(wsS1), Record{Content: "共享：用户喜欢咖啡", Importance: 0.5})
	require.NoError(t, err)
	_, sBefore, err := m.read(context.Background(), wsS1)
	require.NoError(t, err)

	s, err := m.Snapshot(sharedCtx(wsS1), "咖啡")
	require.NoError(t, err)
	require.Len(t, s.Refs, 1)
	require.NoError(t, m.Close())

	scope, _, err := m.read(context.Background(), wsS1)
	require.NoError(t, err)
	acc, err := m.loadAccess(context.Background(), wsS1, scope)
	require.NoError(t, err)
	require.NotContains(t, acc, rec.ID, "共享空间不记录访问")
	_, sAfter, err := m.read(context.Background(), wsS1)
	require.NoError(t, err)
	require.Equal(t, sBefore.Seq, sAfter.Seq)
}

// 共享空间读取失败时丢弃该空间并计数，写空间的召回照常；取消错误照常返回。
func TestSharedReadFailureDropsOnlyThatNamespace(t *testing.T) {
	st := newHookStore(t)
	m := newMemory(t, Config{Durable: st})
	_, err := m.Remember(nsCtx(wsW), Record{Content: "私有：用户喜欢咖啡", Importance: 0.5})
	require.NoError(t, err)
	_, err = m.Remember(nsCtx(wsS1), Record{Content: "共享：用户喜欢咖啡馆", Importance: 0.5})
	require.NoError(t, err)

	ctx := sharedCtx(wsS1)
	s, err := m.Snapshot(ctx, "咖啡")
	require.NoError(t, err)
	require.Len(t, s.Refs, 2)

	bad := store.NamespaceKey(wsS1)
	st.h.before = func(op, scope, id string) error {
		if strings.Contains(id, bad) {
			return errors.New("注入：共享空间读取失败")
		}
		return nil
	}
	before := m.sharedReadErrors.Load()
	got, err := m.Snapshot(ctx, "咖啡")
	require.NoError(t, err)
	require.Len(t, got.Refs, 1)
	require.Equal(t, wsW, got.Refs[0].Namespace)
	require.Equal(t, before+1, m.sharedReadErrors.Load())

	text, adopted, err := m.Hydrate(ctx, s, s.Refs)
	require.NoError(t, err, "还原时读不到共享空间只丢弃其引用")
	require.Len(t, adopted, 1)
	require.NotContains(t, text.Text, "咖啡馆")

	st.h.before = func(op, scope, id string) error {
		if strings.Contains(id, store.NamespaceKey(wsW)) {
			return errors.New("注入：写空间读取失败")
		}
		return nil
	}
	_, err = m.Snapshot(ctx, "咖啡")
	require.Error(t, err, "写空间读取失败仍整体失败")

	st.h.before = nil
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	_, err = m.Snapshot(cctx, "咖啡")
	require.Error(t, err)
	_, _, err = m.Hydrate(cctx, s, s.Refs)
	require.ErrorIs(t, err, context.Canceled, "取消错误不被当作共享空间读取失败吞掉")
}

// 共享空间的版本读不到时 CacheVersion 返回错误而不是略过它：模型缓存据此停用，不会用一份缺了共享空间版本的键去命中。
func TestCacheVersionFailsWhenSharedVersionUnreadable(t *testing.T) {
	st := newHookStore(t)
	m := newMemory(t, Config{Durable: st})
	_, err := m.Remember(nsCtx(wsW), Record{Content: "私有：用户喜欢咖啡", Importance: 0.5})
	require.NoError(t, err)
	_, err = m.Remember(nsCtx(wsS1), Record{Content: "共享：用户喜欢咖啡馆", Importance: 0.5})
	require.NoError(t, err)
	turn, err := m.Turn(sharedCtx(wsS1))
	require.NoError(t, err)
	_, err = m.NamespaceCacheVersions(context.Background(), turn.Read)
	require.NoError(t, err)

	bad := store.NamespaceKey(wsS1)
	st.h.before = func(op, scope, id string) error {
		if strings.Contains(id, bad) {
			return errors.New("注入：共享空间版本读取失败")
		}
		return nil
	}
	_, err = m.NamespaceCacheVersions(context.Background(), turn.Read)
	require.Error(t, err)
}

// 各共享空间并行读取：每个空间的首次读取都等到另一个空间也开始读取后才放行，串行实现会等到超时；
// 结果仍按读集顺序返回，与哪个空间先读完无关。
func TestRecallSharedReadsInParallel(t *testing.T) {
	st := newHookStore(t)
	m := newMemory(t, Config{Durable: st})
	for _, ns := range [][]string{wsS1, wsS2} {
		_, err := m.Remember(nsCtx(ns), Record{Content: "共享：用户常去杭州的咖啡馆", Importance: 0.5})
		require.NoError(t, err)
	}
	ctx := sharedCtx(wsS1, wsS2)
	turn, err := m.Turn(ctx)
	require.NoError(t, err)

	started := map[string]chan struct{}{store.NamespaceKey(wsS1): make(chan struct{}), store.NamespaceKey(wsS2): make(chan struct{})}
	first, second := store.NamespaceKey(wsS1), store.NamespaceKey(wsS2)
	var once sync.Map
	st.h.before = func(op, scope, id string) error {
		for key, other := range map[string]string{first: second, second: first} {
			if !strings.Contains(id, key) {
				continue
			}
			if _, seen := once.LoadOrStore(key, true); seen {
				return nil
			}
			close(started[key])
			select {
			case <-started[other]:
			case <-time.After(5 * time.Second):
				return errors.New("另一个共享空间没有同时开始读取")
			}
			if key == first {
				time.Sleep(20 * time.Millisecond) // 让读集里靠前的空间后读完
			}
		}
		return nil
	}
	got, err := m.recallShared(ctx, turn, Query{Text: "咖啡"})
	require.NoError(t, err)
	require.Zero(t, m.SharedReadErrors())
	require.Len(t, got, 2)
	require.Equal(t, wsS1, got[0].ns)
	require.Equal(t, wsS2, got[1].ns)
}

// 读取途中取消时返回取消错误，不计入共享空间读取失败。
func TestRecallSharedCancelledMidRead(t *testing.T) {
	st := newHookStore(t)
	m := newMemory(t, Config{Durable: st})
	ctx, cancel := context.WithCancel(sharedCtx(wsS1, wsS2))
	defer cancel()
	turn, err := m.Turn(ctx)
	require.NoError(t, err)
	st.h.before = func(op, scope, id string) error {
		cancel()
		return ctx.Err()
	}
	_, err = m.recallShared(ctx, turn, Query{Text: "咖啡"})
	require.ErrorIs(t, err, context.Canceled)
	require.Zero(t, m.SharedReadErrors())
}

// 存储、嵌入器等宿主代码在读取共享空间时 panic，应作为错误返回给调用方，不使进程崩溃，也不当作读取失败丢弃。
func TestRecallSharedPanicReturnsError(t *testing.T) {
	st := newHookStore(t)
	m := newMemory(t, Config{Durable: st})
	ctx := sharedCtx(wsS1, wsS2)
	turn, err := m.Turn(ctx)
	require.NoError(t, err)
	st.h.before = func(op, scope, id string) error {
		if strings.Contains(id, store.NamespaceKey(wsS2)) {
			panic("注入：存储驱动崩溃")
		}
		return nil
	}
	_, err = m.recallShared(ctx, turn, Query{Text: "咖啡"})
	var pe *agentErrors.PanicError
	require.ErrorAs(t, err, &pe)
	require.Zero(t, m.SharedReadErrors())
}

// 基础快照在 singleflight 的协程里解码，那里的 panic 同样要作为错误返回：私有空间与共享空间都走这条路径。
func TestBaseDecodePanicReturnsError(t *testing.T) {
	st := newHookStore(t)
	writer := manualCompaction(durableMemory(t, st, Config{}))
	for _, ns := range [][]string{wsW, wsS1} {
		_, err := writer.mutate(context.Background(), ns, "", addRecord("用户常去杭州的咖啡馆"))
		require.NoError(t, err)
		require.NoError(t, writer.compact(context.Background(), ns, true, true))
	}
	m := durableMemory(t, st, Config{})
	ctx := sharedCtx(wsS1)
	turn, err := m.Turn(ctx)
	require.NoError(t, err)
	hits := 0
	st.h.before = func(op, _, id string) error {
		if op == "load" && strings.HasPrefix(id, "memory/base/") {
			hits++
			panic("注入：读取基础快照时存储驱动崩溃")
		}
		return nil
	}
	var pe *agentErrors.PanicError
	_, err = m.recallShared(ctx, turn, Query{Text: "咖啡"})
	require.ErrorAs(t, err, &pe)
	require.Zero(t, m.SharedReadErrors())
	// 换新实例：Turn 已把私有空间读进 m 的缓存，不会再读基础快照。
	_, _, err = durableMemory(t, st, Config{}).read(context.Background(), wsW)
	require.ErrorAs(t, err, &pe)
	require.Equal(t, 2, hits)
}

// 靠前的空间先普通失败、随后调用方取消时，返回的仍是取消错误，调用方据此区分取消与故障。
func TestRecallSharedCancelledAfterFailure(t *testing.T) {
	st := newHookStore(t)
	m := newMemory(t, Config{Durable: st})
	ctx, cancel := context.WithCancel(sharedCtx(wsS1, wsS2))
	defer cancel()
	turn, err := m.Turn(ctx)
	require.NoError(t, err)
	failure := errors.New("注入：磁盘故障")
	failed := make(chan struct{})
	st.h.before = func(op, scope, id string) error {
		if strings.Contains(id, store.NamespaceKey(wsS1)) {
			close(failed)
			return failure
		}
		<-failed
		cancel()
		return ctx.Err()
	}
	_, err = m.recallShared(ctx, turn, Query{Text: "咖啡"})
	require.ErrorIs(t, err, context.Canceled)
	require.ErrorIs(t, err, failure)
	require.Zero(t, m.SharedReadErrors())
}
