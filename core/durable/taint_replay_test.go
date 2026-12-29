package durable_test

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/internal/execscope"
)

func taintBase(t *testing.T) (*durable.FileStore, context.Context) {
	t.Helper()
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	return store, durable.WithJournal(durable.WithExecutionKey(context.Background(), "退款运行"), store)
}

func taintDo(ctx context.Context, policy durable.OperationPolicy, label string, runErr error) (*durable.OperationRecord, error) {
	return durable.Do(ctx, "读取工单", json.RawMessage(`{}`), policy, func(ctx context.Context) (json.RawMessage, error) {
		if label != "" {
			execscope.RecordTaint(ctx, label)
		}
		return json.RawMessage(`"已读取"`), runErr
	})
}

// 回放与首次执行对外层的影响一致：recorder 与 UnifiedState 都得到来源。
func TestDoReplayRestoresTaint(t *testing.T) {
	_, base := taintBase(t)
	first, rec := execscope.WithIsolatedTaintRecorder(base)
	_, err := taintDo(first, durable.OperationPolicy{}, "source:网页", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"source:网页"}, rec.Labels())

	u := state.NewUnifiedState(state.GoalAnchor{})
	replay, rec := execscope.WithIsolatedTaintRecorder(state.WithUnifiedState(base, u))
	record, err := taintDo(replay, durable.OperationPolicy{}, "不应再执行", nil)
	require.NoError(t, err)
	require.True(t, record.Replayed)
	require.Equal(t, []string{"source:网页"}, rec.Labels())
	require.Equal(t, []string{"source:网页"}, u.TaintedBy())
}

// 失败的尝试读过的来源不因重试成功而消失。
func TestDoRetryKeepsEarlierTaint(t *testing.T) {
	_, base := taintBase(t)
	policy := durable.OperationPolicy{MaxAttempts: 2, RetryFailed: true}
	_, err := taintDo(base, policy, "source:网页", errors.New("解析失败"))
	require.Error(t, err)
	record, err := taintDo(base, policy, "source:邮件", nil)
	require.NoError(t, err)
	require.Equal(t, []string{"source:网页", "source:邮件"}, record.Taints)
}

// 没读过不可信内容的操作：记录里没有 taints 字段，外层既有来源也不写进本操作，回放后仍无来源。
func TestDoCleanOperationStaysClean(t *testing.T) {
	_, base := taintBase(t)
	outer, _ := execscope.WithIsolatedTaintRecorder(base)
	execscope.RecordTaint(outer, "source:外层")
	record, err := taintDo(outer, durable.OperationPolicy{}, "", nil)
	require.NoError(t, err)
	raw, err := json.Marshal(record)
	require.NoError(t, err)
	require.NotContains(t, string(raw), "taints")

	replay, rec := execscope.WithIsolatedTaintRecorder(base)
	record, err = taintDo(replay, durable.OperationPolicy{}, "", nil)
	require.NoError(t, err)
	require.True(t, record.Replayed)
	require.Empty(t, rec.Labels())
}
