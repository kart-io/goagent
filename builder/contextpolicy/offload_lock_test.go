package contextpolicy

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

// gatedStore 让 Get（gatePut 时改为 PutIfAbsent）阻塞到 release 关闭，用来模拟慢存储。
type gatedStore struct {
	ResultStore
	gatePut bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func newGatedStore(t *testing.T, gatePut bool) *gatedStore {
	s := &gatedStore{ResultStore: NewMemoryStore(), gatePut: gatePut, entered: make(chan struct{}, 1), release: make(chan struct{})}
	t.Cleanup(s.open)
	return s
}

func (s *gatedStore) open() { s.once.Do(func() { close(s.release) }) }

func (s *gatedStore) wait() {
	select {
	case s.entered <- struct{}{}:
	default:
	}
	<-s.release
}

func (s *gatedStore) Get(ctx context.Context, ref Ref) ([]byte, error) {
	if !s.gatePut {
		s.wait()
	}
	return s.ResultStore.Get(ctx, ref)
}

func (s *gatedStore) PutIfAbsent(ctx context.Context, ref Ref, data []byte) error {
	if s.gatePut {
		s.wait()
	}
	return s.ResultStore.PutIfAbsent(ctx, ref, data)
}

func waitEntered(t *testing.T, s *gatedStore) {
	t.Helper()
	select {
	case <-s.entered:
	case <-time.After(5 * time.Second):
		t.Fatal("没有进入存储读写")
	}
}

// 一次执行在存储读写上阻塞时，其他执行的 Reduce 与 Stats 不应被串行等待。
func TestOffloadStoreIONotUnderLock(t *testing.T) {
	store := newGatedStore(t, false)
	p, err := NewOffload(OffloadConfig{Store: store, MaxToolResultRunes: 1})
	require.NoError(t, err)
	messages := []llm.Message{toolRound("a", "lookup"), {Role: "tool", ToolCallID: "a", Content: "long result"}}

	slow := WithResultScope(context.Background(), "slow")
	reduced, err := p.Reduce(slow, messages, false)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() {
		_, err := p.Reduce(slow, reduced, true)
		done <- err
	}()
	waitEntered(t, store)

	fast := make(chan error, 1)
	go func() {
		_, err := p.Reduce(WithResultScope(context.Background(), "fast"), messages, false)
		p.Stats()
		fast <- err
	}()
	select {
	case err := <-fast:
		require.NoError(t, err)
	case <-time.After(2 * time.Second):
		t.Fatal("其他执行被慢存储读取阻塞")
	}
	store.open()
	require.NoError(t, <-done)
	require.EqualValues(t, 2, p.Stats()["offloaded_results"])
}

// 同一作用域的 Release 要等进行中的 Reduce 写完再删除：否则 Reduce 在 Release 之后重建引用表，不拒绝迟到写入的自定义存储还会留下证据。
// 内置存储本身拒绝已释放作用域的写入，所以证据断言只是兜底，回归保护来自等待检查与引用表断言。
func TestOffloadReleaseWaitsForReduceOfSameScope(t *testing.T) {
	store := newGatedStore(t, true)
	p, err := NewOffload(OffloadConfig{Store: store, MaxToolResultRunes: 1})
	require.NoError(t, err)
	ctx := WithResultScope(context.Background(), "exec")
	messages := []llm.Message{toolRound("a", "lookup"), {Role: "tool", ToolCallID: "a", Content: "long result"}}

	reduced := make(chan []llm.Message, 1)
	go func() {
		out, err := p.Reduce(ctx, messages, false)
		if err != nil {
			t.Error(err)
		}
		reduced <- out
	}()
	waitEntered(t, store)
	released := make(chan error, 1)
	go func() { released <- p.Release(ctx) }()
	select {
	case err := <-released:
		t.Fatalf("Release 没有等待进行中的 Reduce：%v", err)
	case <-time.After(100 * time.Millisecond):
	}
	store.open()
	out := <-reduced
	require.NoError(t, <-released)

	_, ref, ok := parse("exec", out[1].Content)
	require.True(t, ok)
	_, err = store.ResultStore.Get(ctx, ref)
	require.Error(t, err, "Release 之后证据不应残留")
	read, err := p.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"key": "r1"}})
	require.NoError(t, err)
	require.True(t, strings.Contains(read.Result.(string), "unknown context_result key"), "Release 之后引用表不应被重建")
}
