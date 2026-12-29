package taskspace_test

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/taskspace"
	agentErrors "github.com/kart-io/goagent/errors"
)

// 宿主写入的系统条目不占 MaxEntries，普通条目仍受上限约束。
func TestMaxEntriesIgnoresSystemEntries(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{MaxEntries: 1})
	ctx := taskCtx("quota")
	_, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassPlan, Key: "订单组/" + taskspace.KeyApproved, Body: "计划", System: true})
	require.NoError(t, err)
	_, err = s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "进度", Body: "第一条"})
	require.NoError(t, err)
	_, err = s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "结论", Body: "第二条"})
	require.Equal(t, agentErrors.KindRejected, agentErrors.KindOf(err))
}

func TestCheckKeyRejectsC1ControlCharacters(t *testing.T) {
	for _, key := range []string{"进度\u0085", "进度\u009b31m"} {
		require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(taskspace.CheckKey(key)), "%q", key)
	}
}

// 非法 UTF-8 的 WriteKey 存成 JSON 后会改变，登记了也认不出重试。
func TestWriteKeyMustBeUTF8(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{})
	ctx := taskCtx("重试")
	_, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "进度", Body: "第一条", WriteKey: "call-\xff"})
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
	_, _, err = s.Recall(ctx, taskspace.ClassNote, "进度", "call-\xff")
	require.Equal(t, agentErrors.KindInvalidInput, agentErrors.KindOf(err))
}
