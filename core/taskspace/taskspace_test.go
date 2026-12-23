package taskspace_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/taskspace"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/memory"
)

const digestA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"

var fileRef = []taskspace.Ref{{Kind: taskspace.RefFile, Locator: "main.go", SHA256: digestA}}

// checkedStore 包住 FileStore：SaveAll 时校验每个 ID 都由本 store 持锁，并可按次数注入失败。
type checkedStore struct {
	*durable.FileStore
	mu       sync.Mutex
	held     map[string]int
	saves    int
	failAt   int  // 第 failAt 次 SaveAll 失败，0 表示不注入
	commit   bool // 注入失败前先真正写入，模拟结果未知
	unlocked int
	onSave   func(ctx context.Context) // SaveAll 入口回调，用于观察传入的 ctx 或在提交期间取消调用方
	onLoad   func(ctx context.Context) // Load 入口回调
}

func newChecked(t *testing.T) *checkedStore {
	fs, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	return &checkedStore{FileStore: fs, held: map[string]int{}}
}

func (c *checkedStore) Scope(name string) durable.Store {
	return &checkedScope{Store: c.FileStore.Scope(name), owner: c, ns: name}
}

type checkedScope struct {
	durable.Store
	owner *checkedStore
	ns    string
}

func (s *checkedScope) Lock(ctx context.Context, id string) (context.Context, func() error, error) {
	ctx, unlock, err := s.Store.Lock(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	k := s.ns + "|" + id
	s.owner.mu.Lock()
	s.owner.held[k]++
	s.owner.mu.Unlock()
	return ctx, func() error {
		s.owner.mu.Lock()
		s.owner.held[k]--
		s.owner.unlocked++
		s.owner.mu.Unlock()
		return unlock()
	}, nil
}

func (s *checkedScope) Load(ctx context.Context, id string) (*durable.Snapshot, error) {
	if s.owner.onLoad != nil {
		s.owner.onLoad(ctx)
	}
	return s.Store.Load(ctx, id)
}

func (s *checkedScope) SaveAll(ctx context.Context, writes ...durable.Write) error {
	if s.owner.onSave != nil {
		s.owner.onSave(ctx)
	}
	s.owner.mu.Lock()
	for _, w := range writes {
		if s.owner.held[s.ns+"|"+w.ID] == 0 {
			s.owner.mu.Unlock()
			return fmt.Errorf("写入 %s 时未持锁", w.ID)
		}
	}
	s.owner.saves++
	fail := s.owner.saves == s.owner.failAt
	commit := s.owner.commit
	s.owner.mu.Unlock()
	if fail && !commit {
		return errors.New("注入的 SaveAll 失败")
	}
	if err := s.Store.SaveAll(ctx, writes...); err != nil {
		return err
	}
	if fail {
		return errors.New("注入的结果未知")
	}
	return nil
}

func newSpace(t *testing.T, store durable.Store, cfg taskspace.Config) taskspace.Space {
	s, err := taskspace.New(store, cfg)
	require.NoError(t, err)
	return s
}

func taskCtx(task string) context.Context {
	return taskspace.WithTask(context.Background(), task)
}

func ver(v int64) *int64 { return &v }

func requireKind(t *testing.T, err error, kind agentErrors.Kind) {
	t.Helper()
	require.Error(t, err)
	require.Equal(t, kind, agentErrors.KindOf(err), err.Error())
}

func TestNewRejectsInvalidConfig(t *testing.T) {
	plain := struct{ durable.Store }{}
	_, err := taskspace.New(plain, taskspace.Config{})
	requireKind(t, err, agentErrors.KindInvalidConfig)
	_, err = taskspace.New(newChecked(t), taskspace.Config{LedgerSize: -1})
	requireKind(t, err, agentErrors.KindInvalidConfig)
	_, err = taskspace.New(newChecked(t), taskspace.Config{MaxEntries: -1})
	requireKind(t, err, agentErrors.KindInvalidConfig)
	_, err = taskspace.New(nil, taskspace.Config{})
	requireKind(t, err, agentErrors.KindInvalidConfig)
}

// T1：分类表的每条规则。
func TestClassRules(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{})
	ctx := taskCtx("t1")
	entryRef := taskspace.Ref{Kind: taskspace.RefEntry, Locator: "note/x@1", SHA256: digestA}
	for _, tc := range []struct {
		name string
		put  taskspace.Put
		kind agentErrors.Kind
	}{
		{"未知分类", taskspace.Put{Class: "todo", Key: "a"}, agentErrors.KindInvalidInput},
		{"空键", taskspace.Put{Class: taskspace.ClassNote}, agentErrors.KindInvalidInput},
		{"以斜杠开头", taskspace.Put{Class: taskspace.ClassNote, Key: "/a"}, agentErrors.KindInvalidInput},
		{"以斜杠结尾", taskspace.Put{Class: taskspace.ClassNote, Key: "a/"}, agentErrors.KindInvalidInput},
		{"双斜杠", taskspace.Put{Class: taskspace.ClassNote, Key: "a//b"}, agentErrors.KindInvalidInput},
		{"控制字符", taskspace.Put{Class: taskspace.ClassNote, Key: "a\nb"}, agentErrors.KindInvalidInput},
		{"键超长", taskspace.Put{Class: taskspace.ClassNote, Key: strings.Repeat("k", 257)}, agentErrors.KindInvalidInput},
		{"正文非 UTF-8", taskspace.Put{Class: taskspace.ClassNote, Key: "a", Body: "\xff"}, agentErrors.KindInvalidInput},
		{"note 超出上限", taskspace.Put{Class: taskspace.ClassNote, Key: "a", Body: strings.Repeat("x", 100000+1)}, agentErrors.KindInvalidInput},
		{"plan 超出上限", taskspace.Put{Class: taskspace.ClassPlan, Key: "a", Body: strings.Repeat("x", 64<<10+1)}, agentErrors.KindInvalidInput},
		{"finding 超出上限", taskspace.Put{Class: taskspace.ClassFinding, Key: "a", Body: strings.Repeat("x", 16<<10+1), Refs: fileRef}, agentErrors.KindInvalidInput},
		{"artifact 超出上限", taskspace.Put{Class: taskspace.ClassArtifact, Key: "a", Body: strings.Repeat("x", 4<<10+1), Refs: fileRef}, agentErrors.KindInvalidInput},
		{"finding 缺引用", taskspace.Put{Class: taskspace.ClassFinding, Key: "a"}, agentErrors.KindInvalidInput},
		{"artifact 缺引用", taskspace.Put{Class: taskspace.ClassArtifact, Key: "a"}, agentErrors.KindInvalidInput},
		{"文件引用缺摘要", taskspace.Put{Class: taskspace.ClassFinding, Key: "a", Refs: []taskspace.Ref{{Kind: taskspace.RefFile, Locator: "f"}}}, agentErrors.KindInvalidInput},
		{"条目引用格式错", taskspace.Put{Class: taskspace.ClassFinding, Key: "a", Refs: []taskspace.Ref{{Kind: taskspace.RefEntry, Locator: "note/x", SHA256: digestA}}}, agentErrors.KindInvalidInput},
		{"未知引用类型", taskspace.Put{Class: taskspace.ClassFinding, Key: "a", Refs: []taskspace.Ref{{Kind: "db", Locator: "x"}}}, agentErrors.KindInvalidInput},
		{"supersedes 无版本", taskspace.Put{Class: taskspace.ClassFinding, Key: "a", Refs: fileRef, Supersedes: "b"}, agentErrors.KindInvalidInput},
		{"supersedes 键无效", taskspace.Put{Class: taskspace.ClassFinding, Key: "a", Refs: fileRef, Supersedes: "/b@1"}, agentErrors.KindInvalidInput},
		{"引用超过 16 个", taskspace.Put{Class: taskspace.ClassFinding, Key: "a", Refs: slices.Repeat(fileRef, 17)}, agentErrors.KindInvalidInput},
		{"locator 超过 1024 字节", taskspace.Put{Class: taskspace.ClassFinding, Key: "a", Refs: []taskspace.Ref{{Kind: taskspace.RefURL, Locator: strings.Repeat("u", 1025)}}}, agentErrors.KindInvalidInput},
		{"URL 引用带非法 sha256", taskspace.Put{Class: taskspace.ClassFinding, Key: "a", Refs: []taskspace.Ref{{Kind: taskspace.RefURL, Locator: "u", SHA256: strings.Repeat("x", 4096)}}}, agentErrors.KindInvalidInput},
		{"supersedes 超过 1024 字节", taskspace.Put{Class: taskspace.ClassFinding, Key: "a", Refs: fileRef, Supersedes: "b@" + strings.Repeat("0", 1024) + "1"}, agentErrors.KindInvalidInput},
		{"locator 非 UTF-8", taskspace.Put{Class: taskspace.ClassFinding, Key: "a", Refs: []taskspace.Ref{{Kind: taskspace.RefURL, Locator: "\xff"}}}, agentErrors.KindInvalidInput},
		{"模型写系统键", taskspace.Put{Class: taskspace.ClassPlan, Key: taskspace.KeyApproved}, agentErrors.KindPermissionDenied},
		{"模型写子前缀下的系统键", taskspace.Put{Class: taskspace.ClassPlan, Key: "x/" + taskspace.KeyApproved}, agentErrors.KindPermissionDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := s.Write(ctx, tc.put)
			requireKind(t, err, tc.kind)
		})
	}

	t.Run("边界内的正文与各类引用通过", func(t *testing.T) {
		for _, p := range []taskspace.Put{
			{Class: taskspace.ClassNote, Key: "n", Body: strings.Repeat("x", 100000)},
			{Class: taskspace.ClassPlan, Key: "p", Body: strings.Repeat("x", 64<<10)},
			{Class: taskspace.ClassArtifact, Key: "a", Body: strings.Repeat("x", 4<<10), Refs: fileRef},
			{Class: taskspace.ClassFinding, Key: "f", Refs: []taskspace.Ref{entryRef, {Kind: taskspace.RefURL, Locator: "https://example.com"}, {Kind: taskspace.RefSpill, Locator: "s"}, {Kind: taskspace.RefContextResult, Locator: "c"}}},
			{Class: taskspace.ClassNote, Key: strings.Repeat("k", 256)},
			{Class: taskspace.ClassFinding, Key: "max-refs", Refs: slices.Repeat(fileRef, 16)},
			{Class: taskspace.ClassFinding, Key: "url-sha", Refs: []taskspace.Ref{{Kind: taskspace.RefURL, Locator: "u", SHA256: digestA}}},
			{Class: taskspace.ClassFinding, Key: "max-locator", Refs: []taskspace.Ref{{Kind: taskspace.RefURL, Locator: strings.Repeat("u", 1024)}}},
		} {
			_, err := s.Write(ctx, p)
			require.NoError(t, err, p.Key)
		}
	})

	t.Run("宿主写系统键", func(t *testing.T) {
		res, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassPlan, Key: taskspace.KeyApproved, Body: "p", System: true})
		require.NoError(t, err)
		require.Equal(t, int64(1), res.Version)
	})

	t.Run("可变类覆盖递增版本", func(t *testing.T) {
		r1, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassPlan, Key: "todos", Body: "1"})
		require.NoError(t, err)
		r2, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassPlan, Key: "todos", Body: "2"})
		require.NoError(t, err)
		require.Equal(t, []int64{1, 2}, []int64{r1.Version, r2.Version})
		e, err := s.Read(ctx, taskspace.ClassPlan, "todos")
		require.NoError(t, err)
		require.Equal(t, "2", e.Body)
	})

	t.Run("不可变类同内容重写不加版本，不同内容冲突", func(t *testing.T) {
		p := taskspace.Put{Class: taskspace.ClassFinding, Key: "bug", Body: "b", Refs: fileRef}
		r1, err := s.Write(ctx, p)
		require.NoError(t, err)
		r2, err := s.Write(ctx, p)
		require.NoError(t, err)
		require.Equal(t, r1, r2)
		for _, changed := range []taskspace.Put{
			{Class: taskspace.ClassFinding, Key: "bug", Body: "c", Refs: fileRef},
			{Class: taskspace.ClassFinding, Key: "bug", Body: "b", Refs: []taskspace.Ref{{Kind: taskspace.RefURL, Locator: "u"}}},
			{Class: taskspace.ClassFinding, Key: "bug", Body: "b", Refs: fileRef, Supersedes: "old@1"},
		} {
			_, err = s.Write(ctx, changed)
			requireKind(t, err, agentErrors.KindConflict)
		}
	})

	t.Run("同键不同分类互不影响", func(t *testing.T) {
		_, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "bug", Body: "note"})
		require.NoError(t, err)
		e, err := s.Read(ctx, taskspace.ClassFinding, "bug")
		require.NoError(t, err)
		require.Equal(t, "b", e.Body)
	})

	t.Run("读不存在的条目", func(t *testing.T) {
		_, err := s.Read(ctx, taskspace.ClassNote, "missing")
		requireKind(t, err, agentErrors.KindNotFound)
	})
}

// T2：CAS。
func TestExpectVersion(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{})
	ctx := taskCtx("t2")

	var ok, conflict atomic.Int32
	var wg sync.WaitGroup
	for i := range 8 {
		wg.Go(func() {
			_, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: fmt.Sprint(i), ExpectVersion: ver(0)})
			switch {
			case err == nil:
				ok.Add(1)
			case agentErrors.IsKind(err, agentErrors.KindConflict):
				conflict.Add(1)
			default:
				t.Errorf("意外错误：%v", err)
			}
		})
	}
	wg.Wait()
	require.Equal(t, int32(1), ok.Load())
	require.Equal(t, int32(7), conflict.Load())

	_, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "k", ExpectVersion: ver(5)})
	requireKind(t, err, agentErrors.KindConflict)
	var e *agentErrors.Error
	require.ErrorAs(t, err, &e)
	require.Len(t, e.Attrs, 1)
	require.Equal(t, taskspace.CurrentVersionAttr, e.Attrs[0].Key)
	require.Equal(t, int64(1), e.Attrs[0].Value.Int64())

	res, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: "w", ExpectVersion: ver(1), WriteKey: "call-1"})
	require.NoError(t, err)
	require.Equal(t, int64(2), res.Version)
	// 账本命中先于 CAS：重试时版本已是 2，仍返回上次结果。
	again, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: "w", ExpectVersion: ver(1), WriteKey: "call-1"})
	require.NoError(t, err)
	require.Equal(t, res, again)
}

// T3：账本幂等与淘汰。
func TestLedger(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{LedgerSize: 2})
	ctx := taskCtx("t3")
	write := func(key, body, wk string, ev *int64) (taskspace.Result, error) {
		return s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: key, Body: body, WriteKey: wk, ExpectVersion: ev})
	}

	r1, err := write("k", "a", "w1", nil)
	require.NoError(t, err)
	r1b, err := write("k", "a", "w1", nil)
	require.NoError(t, err)
	require.Equal(t, r1, r1b)

	got, found, err := s.Recall(ctx, taskspace.ClassNote, "k", "w1")
	require.NoError(t, err)
	require.True(t, found)
	require.Equal(t, r1, got)
	_, found, err = s.Recall(ctx, taskspace.ClassNote, "k", "")
	require.NoError(t, err)
	require.False(t, found)

	// 空 WriteKey 不登记：两次都生效。
	for range 2 {
		_, err = write("free", "x", "", nil)
		require.NoError(t, err)
	}
	e, err := s.Read(ctx, taskspace.ClassNote, "free")
	require.NoError(t, err)
	require.Equal(t, int64(2), e.Version)

	// 再写两次把 w1 挤出（K=2），w1 的重试按普通写入处理。
	_, err = write("k", "b", "w2", nil)
	require.NoError(t, err)
	_, err = write("k", "c", "w3", nil)
	require.NoError(t, err)
	_, found, err = s.Recall(ctx, taskspace.ClassNote, "k", "w1")
	require.NoError(t, err)
	require.False(t, found)
	_, found, err = s.Recall(ctx, taskspace.ClassNote, "k", "w2")
	require.NoError(t, err)
	require.True(t, found)

	_, err = write("k", "a", "w1", ver(0))
	requireKind(t, err, agentErrors.KindConflict)
	r, err := write("k", "a", "w1", nil)
	require.NoError(t, err)
	require.Equal(t, int64(4), r.Version)

	// 不可变类被淘汰后的重试因内容相同而成功，版本不变。
	fp := taskspace.Put{Class: taskspace.ClassFinding, Key: "f", Body: "x", Refs: fileRef, WriteKey: "f1"}
	fr, err := s.Write(ctx, fp)
	require.NoError(t, err)
	fp.WriteKey = "f-evicted"
	fr2, err := s.Write(ctx, fp)
	require.NoError(t, err)
	require.Equal(t, fr, fr2)
}

// T4：原子写入、加锁与结果未知时的重读判定。
func TestAtomicWriteAndLocks(t *testing.T) {
	t.Run("SaveAll 失败时条目和清单都不变", func(t *testing.T) {
		store := newChecked(t)
		s := newSpace(t, store, taskspace.Config{})
		ctx := taskCtx("t4")
		_, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: "1"})
		require.NoError(t, err)
		store.failAt = 2
		_, err = s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: "2"})
		require.ErrorContains(t, err, "注入的 SaveAll 失败")
		_, err = s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "other", Body: "x"})
		require.NoError(t, err)
		e, err := s.Read(ctx, taskspace.ClassNote, "k")
		require.NoError(t, err)
		require.Equal(t, "1", e.Body)
		list, err := s.List(ctx, "", "")
		require.NoError(t, err)
		require.Len(t, list, 2)
		require.Equal(t, int64(1), list[0].Version)
		require.Equal(t, int64(2), list[1].Seq)
		store.mu.Lock()
		defer store.mu.Unlock()
		for k, n := range store.held {
			require.Zero(t, n, k)
		}
	})

	t.Run("结果未知但已写入时视为成功", func(t *testing.T) {
		store := newChecked(t)
		s := newSpace(t, store, taskspace.Config{})
		store.failAt, store.commit = 1, true
		res, err := s.Write(taskCtx("t4b"), taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: "1"})
		require.NoError(t, err)
		require.Equal(t, int64(1), res.Version)
	})

	t.Run("每个写入的 ID 都持锁", func(t *testing.T) {
		store := newChecked(t)
		s := newSpace(t, store, taskspace.Config{})
		// checkedScope 对未持锁的 ID 返回错误，写入成功即说明锁覆盖了 SaveAll 的全部 ID。
		_, err := s.Write(taskCtx("t4c"), taskspace.Put{Class: taskspace.ClassNote, Key: "k"})
		require.NoError(t, err)
		require.Equal(t, 2, store.unlocked)
	})
}

// T5：任务隔离。
func TestTaskIsolation(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{})
	_, err := s.Write(taskCtx("A"), taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: "a"})
	require.NoError(t, err)
	_, err = s.Read(taskCtx("B"), taskspace.ClassNote, "k")
	requireKind(t, err, agentErrors.KindNotFound)
	list, err := s.List(taskCtx("B"), "", "")
	require.NoError(t, err)
	require.Empty(t, list)

	bare := context.Background()
	_, err = s.Read(bare, taskspace.ClassNote, "k")
	requireKind(t, err, agentErrors.KindPermissionDenied)
	_, err = s.List(bare, "", "")
	requireKind(t, err, agentErrors.KindPermissionDenied)
	_, err = s.Write(bare, taskspace.Put{Class: taskspace.ClassNote, Key: "k"})
	requireKind(t, err, agentErrors.KindPermissionDenied)
	_, _, err = s.Recall(bare, taskspace.ClassNote, "k", "w")
	requireKind(t, err, agentErrors.KindPermissionDenied)
}

// T6：Release。
func TestRelease(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{})
	ctx := taskCtx("rel")
	_, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: "a"})
	require.NoError(t, err)
	require.NoError(t, s.Release(context.Background(), "rel"))
	require.NoError(t, s.Release(context.Background(), "rel"), "重复释放应成功")
	requireKind(t, s.Release(context.Background(), ""), agentErrors.KindInvalidInput)

	_, err = s.Read(ctx, taskspace.ClassNote, "k")
	require.ErrorIs(t, err, durable.ErrScopeRemoved)
	_, err = s.List(ctx, "", "")
	require.ErrorIs(t, err, durable.ErrScopeRemoved)
	_, err = s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "k"})
	require.ErrorIs(t, err, durable.ErrScopeRemoved)

	t.Run("与写入并发不死锁", func(t *testing.T) {
		ctx := taskCtx("race")
		var wg sync.WaitGroup
		for i := range 8 {
			wg.Go(func() {
				_, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: fmt.Sprint(i)})
				if err != nil && !errors.Is(err, durable.ErrScopeRemoved) {
					t.Errorf("意外错误：%v", err)
				}
			})
		}
		wg.Go(func() { require.NoError(t, s.Release(context.Background(), "race")) })
		done := make(chan struct{})
		go func() { wg.Wait(); close(done) }()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			t.Fatal("Release 与写入死锁")
		}
		_, err := s.List(ctx, "", "")
		require.ErrorIs(t, err, durable.ErrScopeRemoved)
	})
}

// T8：视图与保留前缀。
func TestView(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{})
	root := taskCtx("t8")
	put := func(ctx context.Context, key string) error {
		_, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: key, Body: key})
		return err
	}
	child := func(parent context.Context, name, inst string) context.Context {
		t.Helper()
		v := taskspace.ViewFrom(parent)
		prefix, err := taskspace.ChildPrefix(v.Write[0], name, inst)
		require.NoError(t, err)
		ctx, err := taskspace.WithView(parent, taskspace.View{Read: v.Read, Write: []string{prefix}})
		require.NoError(t, err)
		return ctx
	}

	require.NoError(t, put(root, "top"))
	requireKind(t, put(root, "agents/x"), agentErrors.KindPermissionDenied)

	a1 := child(root, "A", "1")
	require.NoError(t, put(a1, "agents/A/1/n"))
	for _, key := range []string{"top", "agents/A/2/n", "agents/AB/1/n", "agents/A/1/agents/g/1/n"} {
		requireKind(t, put(a1, key), agentErrors.KindPermissionDenied)
	}
	e, err := s.Read(a1, taskspace.ClassNote, "top")
	require.NoError(t, err, "子级可读父任务全部条目")
	require.Equal(t, "top", e.Body)

	grand := child(a1, "g", "1")
	require.NoError(t, put(grand, "agents/A/1/agents/g/1/n"))
	requireKind(t, put(grand, "agents/A/1/n"), agentErrors.KindPermissionDenied)

	t.Run("放宽视图被拒", func(t *testing.T) {
		for _, v := range []taskspace.View{
			{Write: []string{""}},
			{Write: []string{"agents/A/"}},
			{Read: []string{"x/"}, Write: []string{"agents/A/1/"}},
		} {
			ro, _ := taskspace.WithView(root, taskspace.View{Read: []string{"x/"}})
			narrowed := a1
			if len(v.Read) > 0 {
				narrowed = ro
			}
			_, err := taskspace.WithView(narrowed, v)
			requireKind(t, err, agentErrors.KindPermissionDenied)
		}
		_, err := taskspace.WithView(root, taskspace.View{Write: []string{"bad"}})
		requireKind(t, err, agentErrors.KindInvalidInput)
		_, err = taskspace.ChildPrefix("", "a/b", "1")
		requireKind(t, err, agentErrors.KindInvalidInput)
	})

	t.Run("写视图不能进入保留区或兄弟实例", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			from  context.Context
			write string
		}{
			{"根视图授予 agents/", root, "agents/"},
			{"根视图授予不完整的子前缀", root, "agents/A/"},
			{"根视图授予多一段的子前缀", root, "agents/A/1/x/"},
			{"子级授予自己的 agents/", a1, "agents/A/1/agents/"},
			{"子级授予兄弟实例", a1, "agents/A/2/"},
		} {
			_, err := taskspace.WithView(tc.from, taskspace.View{Write: []string{tc.write}})
			requireKind(t, err, agentErrors.KindPermissionDenied)
		}
		nested, err := taskspace.WithView(root, taskspace.View{Read: []string{""}, Write: []string{"a/", "a/b/"}})
		require.NoError(t, err)
		requireKind(t, put(nested, "a/b/agents/X/1/k"), agentErrors.KindPermissionDenied)
		for _, write := range [][]string{{"a/"}, {""}} {
			_, err := taskspace.WithView(nested, taskspace.View{Read: []string{""}, Write: write})
			requireKind(t, err, agentErrors.KindPermissionDenied) // 丢掉内层写前缀会解除其保留区
		}
		kept, err := taskspace.WithView(nested, taskspace.View{Read: []string{""}, Write: []string{"a/", "a/b/"}})
		require.NoError(t, err, "保留内层写前缀可以")
		requireKind(t, put(kept, "a/b/agents/X/1/k"), agentErrors.KindPermissionDenied)
		for _, tc := range []struct {
			name  string
			from  context.Context
			write string
		}{
			{"根视图授予普通子目录", root, "x/"},
			{"根视图授予子 Agent 前缀", root, "agents/A/1/"},
			{"子级授予自己的子目录", a1, "agents/A/1/sub/"},
			{"子级授予孙级前缀", a1, "agents/A/1/agents/g/1/"},
		} {
			_, err := taskspace.WithView(tc.from, taskspace.View{Write: []string{tc.write}})
			require.NoError(t, err, tc.name)
		}
	})

	t.Run("Recall 受写视图约束", func(t *testing.T) {
		_, err := s.Write(root, taskspace.Put{Class: taskspace.ClassNote, Key: "rk", Body: "b", WriteKey: "w"})
		require.NoError(t, err)
		_, _, err = s.Recall(a1, taskspace.ClassNote, "rk", "w")
		requireKind(t, err, agentErrors.KindPermissionDenied)
		_, found, err := s.Recall(root, taskspace.ClassNote, "rk", "w")
		require.NoError(t, err)
		require.True(t, found)
	})

	t.Run("受限读视图", func(t *testing.T) {
		ro, err := taskspace.WithView(root, taskspace.View{Read: []string{"agents/A/1/"}})
		require.NoError(t, err)
		_, err = s.Read(ro, taskspace.ClassNote, "top")
		requireKind(t, err, agentErrors.KindPermissionDenied)
		requireKind(t, put(ro, "agents/A/1/z"), agentErrors.KindPermissionDenied)
		list, err := s.List(ro, "", "")
		require.NoError(t, err)
		var keys []string
		for _, it := range list {
			keys = append(keys, it.Key)
		}
		require.Equal(t, []string{"agents/A/1/n", "agents/A/1/agents/g/1/n"}, keys)
	})

	t.Run("两个实例并发写各自前缀", func(t *testing.T) {
		var wg sync.WaitGroup
		for _, inst := range []string{"p", "q"} {
			ctx := child(root, "W", inst)
			for i := range 5 {
				wg.Go(func() { require.NoError(t, put(ctx, fmt.Sprintf("agents/W/%s/%d", inst, i))) })
			}
		}
		wg.Wait()
		list, err := s.List(root, taskspace.ClassNote, "agents/W/")
		require.NoError(t, err)
		require.Len(t, list, 10)
	})
}

// T9：条目引用在父级解析，目标更新后旧引用失效。
func TestResolve(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{})
	root := taskCtx("t9")
	sub, err := taskspace.WithView(root, taskspace.View{Read: []string{""}, Write: []string{"agents/a/1/"}})
	require.NoError(t, err)
	res, err := s.Write(sub, taskspace.Put{Class: taskspace.ClassNote, Key: "agents/a/1/out", Body: "v1"})
	require.NoError(t, err)
	ref := taskspace.Ref{Kind: taskspace.RefEntry, Locator: taskspace.EntryLocator(res.Class, res.Key, res.Version), SHA256: res.Digest}

	e, err := s.Resolve(root, ref)
	require.NoError(t, err)
	require.Equal(t, "v1", e.Body)

	_, err = s.Write(sub, taskspace.Put{Class: taskspace.ClassNote, Key: "agents/a/1/out", Body: "v2"})
	require.NoError(t, err)
	_, err = s.Resolve(root, ref)
	requireKind(t, err, agentErrors.KindConflict)

	forged := ref
	forged.Locator = taskspace.EntryLocator(res.Class, res.Key, 2)
	_, err = s.Resolve(root, forged)
	requireKind(t, err, agentErrors.KindConflict)

	_, err = s.Resolve(root, taskspace.Ref{Kind: taskspace.RefURL, Locator: "u"})
	requireKind(t, err, agentErrors.KindInvalidInput)
}

// T10：同一 Store 上的 Memory 与 Space 互不影响。
func TestCoexistsWithMemory(t *testing.T) {
	fs, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	mem, err := memory.New(memory.Config{Durable: fs})
	require.NoError(t, err)
	s := newSpace(t, fs, taskspace.Config{})

	mctx := memory.WithNamespace(context.Background(), "ns", "u")
	rec, err := mem.Remember(mctx, memory.Record{Content: "keep me", Importance: 0.5})
	require.NoError(t, err)
	ctx := taskCtx("t10")
	_, err = s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: "v"})
	require.NoError(t, err)

	require.NoError(t, s.Release(context.Background(), "t10"))
	got, err := mem.Get(mctx, rec.ID)
	require.NoError(t, err)
	require.Equal(t, "keep me", got.Content)

	ctx2 := taskCtx("t10b")
	_, err = s.Write(ctx2, taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: "v"})
	require.NoError(t, err)
	require.NoError(t, mem.Purge(mctx))
	e, err := s.Read(ctx2, taskspace.ClassNote, "k")
	require.NoError(t, err)
	require.Equal(t, "v", e.Body)
}

func TestAuthorFromPrincipal(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{})
	ctx, err := interfaces.BindAuthority(taskCtx("au"), interfaces.Principal{Subject: "u", DelegationChain: []string{"root", "sub"}}, interfaces.AuthorityScope{})
	require.NoError(t, err)
	_, err = s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "k"})
	require.NoError(t, err)
	e, err := s.Read(ctx, taskspace.ClassNote, "k")
	require.NoError(t, err)
	require.Equal(t, []string{"root", "sub"}, e.Author)
}

func TestListFiltersAndOrder(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{})
	ctx := taskCtx("ls")
	for _, p := range []taskspace.Put{
		{Class: taskspace.ClassNote, Key: "b/1", Body: "xx"},
		{Class: taskspace.ClassPlan, Key: "b/2"},
		{Class: taskspace.ClassNote, Key: "a/1"},
		{Class: taskspace.ClassNote, Key: "b/1", Body: "yyy"},
	} {
		_, err := s.Write(ctx, p)
		require.NoError(t, err)
	}
	list, err := s.List(ctx, taskspace.ClassNote, "b/")
	require.NoError(t, err)
	require.Len(t, list, 1)
	require.Equal(t, taskspace.Summary{Class: taskspace.ClassNote, Key: "b/1", Version: 2, Digest: list[0].Digest, Seq: 4, Bytes: 3}, list[0])
	all, err := s.List(ctx, "", "")
	require.NoError(t, err)
	var keys []string
	for _, it := range all {
		keys = append(keys, string(it.Class)+":"+it.Key)
	}
	require.Equal(t, []string{"plan:b/2", "note:a/1", "note:b/1"}, keys)
	_, err = s.List(ctx, "bogus", "")
	requireKind(t, err, agentErrors.KindInvalidInput)
}

func TestMaxEntries(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{MaxEntries: 2})
	ctx := taskCtx("t-max")
	note := taskspace.Put{Class: taskspace.ClassNote, Key: "a", Body: "1", WriteKey: "call-a"}
	finding := taskspace.Put{Class: taskspace.ClassFinding, Key: "b", Body: "f", Refs: fileRef}
	for _, p := range []taskspace.Put{note, finding} {
		_, err := s.Write(ctx, p)
		require.NoError(t, err)
	}
	_, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "c", Body: "x"})
	requireKind(t, err, agentErrors.KindRejected)
	_, err = s.Write(ctx, taskspace.Put{Class: taskspace.ClassPlan, Key: "a", Body: "x"})
	requireKind(t, err, agentErrors.KindRejected) // 同名不同类也是新条目

	replay, err := s.Write(ctx, note)
	require.NoError(t, err, "写满后按原执行键重放应命中账本")
	require.Equal(t, int64(1), replay.Version)

	note.Body, note.WriteKey = "2", ""
	res, err := s.Write(ctx, note)
	require.NoError(t, err, "已有条目可覆盖")
	require.Equal(t, int64(2), res.Version)
	_, err = s.Write(ctx, finding)
	require.NoError(t, err, "不可变条目相同内容重写不受上限影响")

	_, err = s.Write(ctx, taskspace.Put{Class: taskspace.ClassPlan, Key: taskspace.KeyApproved, Body: "p", System: true})
	require.NoError(t, err, "宿主写系统键不受上限限制")

	_, err = s.Write(taskCtx("t-other"), taskspace.Put{Class: taskspace.ClassNote, Key: "c", Body: "x"})
	require.NoError(t, err, "上限按任务计算")
}

func TestCheckKey(t *testing.T) {
	for _, tc := range []struct {
		key string
		ok  bool
	}{
		{"todos", true},
		{"agents/a/1/approved", true},
		{strings.Repeat("k", 256), true},
		{strings.Repeat("k", 257), false},
		{"", false},
		{"/a", false},
		{"a/", false},
		{"a//b", false},
		{"a\nb", false},
		{"\xff", false},
	} {
		err := taskspace.CheckKey(tc.key)
		if tc.ok {
			require.NoError(t, err, tc.key)
			continue
		}
		requireKind(t, err, agentErrors.KindInvalidInput)
	}
}
