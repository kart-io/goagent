package session

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/llm"
)

var errInjected = errors.New("注入的写入失败")

// faultyStore 在 Append 与 Read 上注入失败：lose 表示事件已落盘但确认丢失（结果未知）。
type faultyStore struct {
	Store
	mu          sync.Mutex
	appendFails int
	lose        bool
	readFails   int
}

func (s *faultyStore) Append(ctx context.Context, id string, expected int64, events ...Event) (int64, error) {
	s.mu.Lock()
	fail, lose := s.appendFails > 0, s.lose
	if fail {
		s.appendFails--
	}
	s.mu.Unlock()
	if fail && !lose {
		return 0, errInjected
	}
	last, err := s.Store.Append(ctx, id, expected, events...)
	if fail && err == nil {
		return 0, errInjected
	}
	return last, err
}

func (s *faultyStore) Read(ctx context.Context, id string, after int64) ([]Event, error) {
	s.mu.Lock()
	fail := s.readFails > 0
	if fail {
		s.readFails--
	}
	s.mu.Unlock()
	if fail {
		return nil, errInjected
	}
	return s.Store.Read(ctx, id, after)
}

func backends(t *testing.T) map[string]func() Store {
	return map[string]func() Store{
		"memory": func() Store { return NewMemoryStore() },
		"file": func() Store {
			s, err := NewFileStore(t.TempDir())
			require.NoError(t, err)
			return s
		},
	}
}

func conversation(texts ...string) []llm.Message {
	msgs := make([]llm.Message, len(texts))
	for i, text := range texts {
		msgs[i] = llm.UserMessage(text)
	}
	return msgs
}

func storedMessages(t *testing.T, store Store, id string) []llm.Message {
	t.Helper()
	events, err := store.Read(context.Background(), id, 0)
	if errors.Is(err, ErrSessionNotFound) {
		return nil
	}
	require.NoError(t, err)
	msgs, err := DeriveMessages(events)
	require.NoError(t, err)
	return msgs
}

// 写入失败后 Recorder 的视图与存储都保持原状，同一个 Recorder 重试即可成功且不重复。
func TestRecorderSyncWriteFailure(t *testing.T) {
	tests := []struct {
		name    string
		lose    bool
		wantErr error
	}{
		{"写入被拒绝，重试成功", false, nil},
		{"事件已落盘但确认丢失，原 Recorder 重试得到冲突", true, ErrSessionConflict},
	}
	for backend, newStore := range backends(t) {
		for _, tt := range tests {
			t.Run(backend+"/"+tt.name, func(t *testing.T) {
				ctx := context.Background()
				fs := &faultyStore{Store: newStore()}
				r, _, err := OpenRecorder(ctx, fs, "s")
				require.NoError(t, err)
				require.NoError(t, r.Sync(ctx, conversation("一"), nil, nil))

				fs.appendFails, fs.lose = 1, tt.lose
				err = r.Sync(ctx, conversation("一", "二", "三"), nil, nil)
				require.ErrorIs(t, err, errInjected)
				require.EqualValues(t, 1, r.Seq(), "失败后 Seq 不得前进")
				require.Len(t, r.Events(), 1, "失败后内存视图不得包含未确认的事件")

				err = r.Sync(ctx, conversation("一", "二", "三"), nil, nil)
				if tt.wantErr != nil {
					require.ErrorIs(t, err, tt.wantErr, "不改变 CAS 冲突契约")
					r, _, err = OpenRecorder(ctx, fs, "s")
					require.NoError(t, err)
					require.NoError(t, r.Sync(ctx, conversation("一", "二", "三"), nil, nil), "重开后同步是幂等的")
				} else {
					require.NoError(t, err)
				}
				require.Equal(t, conversation("一", "二", "三"), storedMessages(t, fs, "s"), "消息不得缺失或重复")
				require.EqualValues(t, 3, r.Seq())
			})
		}
	}
}

// 冲突后补读失败时返回读错误，Recorder 状态不变，恢复后可继续写。
func TestRecorderConflictReadFailure(t *testing.T) {
	for backend, newStore := range backends(t) {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			fs := &faultyStore{Store: newStore()}
			a, _, err := OpenRecorder(ctx, fs, "s")
			require.NoError(t, err)
			b, _, err := OpenRecorder(ctx, fs, "s")
			require.NoError(t, err)
			require.NoError(t, a.Sync(ctx, conversation("一"), nil, nil))

			fs.readFails = 1
			err = b.Sync(ctx, conversation("二"), nil, nil)
			require.ErrorIs(t, err, errInjected)
			require.Zero(t, b.Seq())
			require.Empty(t, b.Events())

			err = b.Sync(ctx, conversation("二"), nil, nil)
			require.ErrorIs(t, err, ErrSessionConflict, "他人写入了非快照事件，冲突契约不变")
			require.Equal(t, conversation("一"), storedMessages(t, fs, "s"))
		})
	}
}

// 并发写入时有且仅有一个写入者成功，失败方不污染日志，序号保持连续。
func TestRecorderConcurrentWritesWithFailure(t *testing.T) {
	for backend, newStore := range backends(t) {
		t.Run(backend, func(t *testing.T) {
			ctx := context.Background()
			fs := &faultyStore{Store: newStore()}
			const writers = 8
			recorders := make([]*Recorder, writers)
			for i := range recorders {
				r, _, err := OpenRecorder(ctx, fs, "s")
				require.NoError(t, err)
				recorders[i] = r
			}
			fs.appendFails = 2

			errs := make([]error, writers)
			var wg sync.WaitGroup
			for i, r := range recorders {
				wg.Add(1)
				go func() {
					defer wg.Done()
					errs[i] = r.Sync(ctx, conversation("甲"), nil, nil)
				}()
			}
			wg.Wait()

			var ok int
			for _, err := range errs {
				switch {
				case err == nil:
					ok++
				case errors.Is(err, errInjected), errors.Is(err, ErrSessionConflict):
				default:
					require.NoError(t, err, "只允许注入失败或冲突")
				}
			}
			require.Equal(t, 1, ok, "同一位置只能有一个写入者胜出")

			events, err := fs.Read(ctx, "s", 0)
			require.NoError(t, err)
			require.Len(t, events, 1)
			require.EqualValues(t, 1, events[0].Seq)
			require.Equal(t, constants.SessionEventUserMessage, events[0].Type)

			for i, r := range recorders {
				if errs[i] == nil {
					continue
				}
				r, _, err = OpenRecorder(ctx, fs, "s")
				require.NoError(t, err)
				require.NoError(t, r.Sync(ctx, conversation("甲"), nil, nil), "失败方重开后同步是幂等的")
			}
			require.Equal(t, conversation("甲"), storedMessages(t, fs, "s"))
		})
	}
}
