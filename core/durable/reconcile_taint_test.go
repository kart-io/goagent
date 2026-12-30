package durable

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/internal/execscope"
)

// exitingStore 在 down 之后拒绝写入，相当于执行体返回后、最终保存前进程退出。
type exitingStore struct {
	Store
	down bool
}

func (s *exitingStore) Save(ctx context.Context, key string, sn *Snapshot) error {
	if s.down {
		return errors.New("进程已退出")
	}
	return s.Store.Save(ctx, key, sn)
}

// 执行期间读到的不可信来源在最终保存前就已落盘：进程退出后由 Reconcile 找回的结果仍带着它们。
func TestReconciledResultKeepsTaint(t *testing.T) {
	files, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	store := &exitingStore{Store: files}
	run := func(st Store) (*OperationRecord, []string, error) {
		ctx, rec := execscope.WithTaintRecorder(WithExecutionKey(WithJournal(context.Background(), st), "每日简报"))
		out, err := Do(ctx, "汇总", json.RawMessage(`{}`), OperationPolicy{Reconcile: func(context.Context) (json.RawMessage, bool, error) {
			return json.RawMessage(`"网页摘要"`), true, nil
		}}, func(ctx context.Context) (json.RawMessage, error) {
			execscope.RecordTaint(ctx, "source:网页")
			execscope.RecordTaint(ctx, "source:网页", "source:邮件")
			store.down = true
			return json.RawMessage(`"网页摘要"`), nil
		})
		return out, rec.Labels(), err
	}
	_, _, err = run(store)
	require.ErrorIs(t, err, ErrJournalUnavailable)

	record, taints, err := run(files)
	require.NoError(t, err)
	require.True(t, record.Reconciled)
	require.Equal(t, []string{"source:网页", "source:邮件"}, record.Taints)
	require.Equal(t, record.Taints, taints)
}

// 执行体结束后仍在运行的 goroutine 记录来源时，不能再改写已完成的记录。
func TestLateTaintKeepsCompletedRecord(t *testing.T) {
	files, err := NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := WithExecutionKey(WithJournal(context.Background(), files), "每日简报")
	var leaked context.Context
	_, err = Do(ctx, "汇总", json.RawMessage(`{}`), OperationPolicy{}, func(ctx context.Context) (json.RawMessage, error) {
		leaked = ctx
		return json.RawMessage(`"完成"`), nil
	})
	require.NoError(t, err)
	before, err := InspectOperation(ctx, "汇总")
	require.NoError(t, err)
	require.Equal(t, StatusCompleted, before.Status)
	execscope.RecordTaint(leaked, "source:网页")
	after, err := InspectOperation(ctx, "汇总")
	require.NoError(t, err)
	require.Equal(t, before, after)
}
