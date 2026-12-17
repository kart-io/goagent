package taskspace_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/taskspace"
)

// 取消只约束“是否开始提交”：进入 SaveAll 之后提交与结果确认都脱离调用方 ctx，
// 保证结果要么确认已写入、要么确认未写入，不留下调用方无法判定的中间态。
func TestWriteCancellation(t *testing.T) {
	tests := []struct {
		name string
		// cancelAt 为 "before" 表示调用前已取消，"save" 表示在 SaveAll 入口取消。
		cancelAt string
		failAt   int
		commit   bool
		wantErr  bool
		// wantBody 是取消处理完后用新 ctx 读到的内容，空表示条目不存在。
		wantBody string
	}{
		{name: "调用前已取消不写入", cancelAt: "before", wantErr: true},
		{name: "提交期间取消仍完整提交", cancelAt: "save", wantBody: "v1"},
		{name: "提交期间取消且结果未知，重读确认已写入", cancelAt: "save", failAt: 1, commit: true, wantBody: "v1"},
		{name: "提交期间取消且提交失败，保持原状并返回原错误", cancelAt: "save", failAt: 1, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			store := newChecked(t)
			s := newSpace(t, store, taskspace.Config{})
			store.failAt, store.commit = tt.failAt, tt.commit

			ctx, cancel := context.WithCancel(taskCtx("cancel"))
			defer cancel()
			if tt.cancelAt == "before" {
				cancel()
			}
			var saveCtxErr, loadCtxErr []error
			store.onSave = func(c context.Context) {
				if tt.cancelAt == "save" {
					cancel()
				}
				saveCtxErr = append(saveCtxErr, c.Err())
			}
			store.onLoad = func(c context.Context) {
				if ctx.Err() != nil {
					loadCtxErr = append(loadCtxErr, c.Err())
				}
			}

			res, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: "v1"})
			if tt.wantErr {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, int64(1), res.Version)
			}
			for _, e := range saveCtxErr {
				require.NoError(t, e, "SaveAll 不得继承调用方的取消")
			}

			fresh := taskCtx("cancel")
			if tt.wantBody == "" {
				_, err := s.Read(fresh, taskspace.ClassNote, "k")
				require.Error(t, err)
				list, err := s.List(fresh, "", "")
				require.NoError(t, err)
				require.Empty(t, list, "未提交时清单也不能有条目")
				// 同一写入可以直接重试成功，不留残留状态。
				res, err := s.Write(fresh, taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: "v1"})
				require.NoError(t, err)
				require.Equal(t, int64(1), res.Version)
				return
			}
			e, err := s.Read(fresh, taskspace.ClassNote, "k")
			require.NoError(t, err)
			require.Equal(t, tt.wantBody, e.Body)
			require.Equal(t, int64(1), e.Version)
			list, err := s.List(fresh, "", "")
			require.NoError(t, err)
			require.Len(t, list, 1, "清单与条目必须一致")
			if tt.failAt > 0 {
				require.NotEmpty(t, loadCtxErr, "结果未知时必须重读确认")
				for _, e := range loadCtxErr {
					require.NoError(t, e, "重读确认不得继承调用方的取消")
				}
			}
		})
	}
}
