package durable

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
)

// reentryStore 在武装后模拟重入期间的中断：首次写入（pending）成功，随后取消调用方或让写入失败。
type reentryStore struct {
	Store
	armed  bool
	cancel context.CancelFunc
	saves  int
}

func (s *reentryStore) Save(ctx context.Context, id string, snap *Snapshot) error {
	if !s.armed {
		return s.Store.Save(ctx, id, snap)
	}
	s.saves++
	if s.cancel == nil && s.saves > 1 {
		return errors.New("进程崩溃，终态未落盘")
	}
	err := s.Store.Save(ctx, id, snap)
	if s.cancel != nil {
		s.cancel()
	}
	return err
}

// 声明 Resumable 的外层在重入期间再次中断后仍能重入，宿主对内层的核对结论不会丢失；
// 未声明的外层可能已越过内层执行了自己的副作用，仍按普通中断交给宿主。
func TestInterruptedNestedReentry(t *testing.T) {
	for _, mode := range []string{"崩溃", "取消"} {
		for _, resumable := range []bool{true, false} {
			name := mode + "/未声明可续跑"
			if resumable {
				name = mode + "/声明可续跑"
			}
			t.Run(name, func(t *testing.T) {
				files, err := NewFileStore(t.TempDir())
				require.NoError(t, err)
				store := &reentryStore{Store: files}
				root := WithJournal(WithExecutionKey(context.Background(), "退款-42"), store)
				effects := 0
				outer := func(ctx context.Context, inner OperationPolicy) (*OperationRecord, error) {
					return Do(ctx, "退款流程", json.RawMessage(`{}`), OperationPolicy{Resumable: resumable}, func(ctx context.Context) (json.RawMessage, error) {
						if err := ctx.Err(); err != nil {
							return nil, err
						}
						rec, err := Do(ctx, "打款", json.RawMessage(`{}`), inner, func(context.Context) (json.RawMessage, error) {
							effects++
							return nil, ErrEffectUnknown
						})
						if err != nil {
							return nil, err
						}
						return rec.Value, nil
					})
				}
				_, err = outer(root, OperationPolicy{})
				require.ErrorIs(t, err, ErrOperationAttention)

				ctx, cancel := context.WithCancel(root)
				defer cancel()
				store.armed = true
				if mode == "取消" {
					store.cancel = cancel
				}
				_, err = outer(ctx, OperationPolicy{})
				require.Error(t, err)
				store.armed = false

				receipt := OperationPolicy{Reconcile: func(context.Context) (json.RawMessage, bool, error) {
					return json.RawMessage(`"已到账"`), true, nil
				}}
				rec, err := outer(root, receipt)
				if resumable {
					require.NoError(t, err)
					require.JSONEq(t, `"已到账"`, string(rec.Value))
					require.Equal(t, 1, rec.Attempts)
				} else {
					var opErr *OperationError
					require.ErrorAs(t, err, &opErr)
					require.Equal(t, "退款流程", opErr.ID)
				}
				require.Equal(t, 1, effects)
			})
		}
	}
}
