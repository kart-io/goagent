package taskspace_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/taskspace"
)

// takenOverStore 模拟随时可能被接管的租约：Lock 不排他，SaveAll 落盘时才短暂持锁。
// 首次 SaveAll 先运行 before，再按 commit 决定是否落盘，最后返回 err。
type takenOverStore struct {
	durable.Store
	before func()
	commit bool
	err    error
	lose   context.CancelCauseFunc // 最近一次 Lock 的结束函数，模拟续约发现失锁
}

func (s *takenOverStore) Lock(ctx context.Context, _ string) (context.Context, func() error, error) {
	ctx, s.lose = context.WithCancelCause(ctx)
	return ctx, func() error { return nil }, nil
}

func (s *takenOverStore) SaveAll(ctx context.Context, writes ...durable.Write) error {
	before := s.before
	s.before = nil
	if before != nil {
		before()
		if !s.commit {
			return s.err
		}
	}
	for _, w := range writes {
		lockCtx, unlock, err := s.Store.Lock(ctx, w.ID)
		if err != nil {
			return err
		}
		ctx = lockCtx
		defer func() { _ = unlock() }()
	}
	if err := s.Store.SaveAll(ctx, writes...); err != nil {
		return err
	}
	if before != nil {
		return s.err
	}
	return nil
}

func (s *takenOverStore) Scope(string) durable.Store { return s }

func (s *takenOverStore) RemoveScope(context.Context, string) error { return nil }

func (s *takenOverStore) PruneRemoved(context.Context, time.Duration) error { return nil }

// 保存出错后的重读只认自己的写入：别人写入相同内容时，两个 ExpectVersion=0 不能都成功。
func TestFailedSaveIsNotCreditedWithAnotherWritersContent(t *testing.T) {
	unknown := errors.New("连接中断")
	for _, c := range []struct {
		name      string
		err       error
		writeKey  string
		otherWins bool // 对方抢先写入相同内容；否则本次写入实际已落盘
		leaseLost bool // 租约在保存期间丢失，但保存返回的错误不含失锁
	}{
		{"失锁且无写入键", durable.ErrLeaseLost, "", true, false},
		{"失锁且有写入键", durable.ErrLeaseLost, "call-甲", true, false},
		{"结果未知且对方写入", unknown, "call-甲", true, false},
		{"结果未知但已落盘", unknown, "call-甲", false, false},
		{"结果未知已落盘且无写入键", unknown, "", false, false},
		{"结果未知且租约已丢失", unknown, "", true, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			fs, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			st := &takenOverStore{Store: fs, err: c.err, commit: !c.otherWins}
			s := newSpace(t, st, taskspace.Config{})
			ctx := taskCtx("订单排查")
			put := func(key string) taskspace.Put {
				return taskspace.Put{Class: taskspace.ClassNote, Key: "认领/订单库", Body: "已认领", ExpectVersion: ver(0), WriteKey: key}
			}
			st.before = func() {
				if c.leaseLost {
					st.lose(durable.ErrLeaseLost)
				}
				if c.otherWins {
					_, err := s.Write(ctx, put("call-乙"))
					require.NoError(t, err)
				}
			}
			res, err := s.Write(ctx, put(c.writeKey))
			if c.otherWins {
				require.ErrorIs(t, err, c.err)
				return
			}
			require.NoError(t, err)
			require.EqualValues(t, 1, res.Version)
		})
	}
}
