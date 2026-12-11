package refund_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/workflow/refund"
)

// A transactional test store copies state and commits only on success.
// Cross-process serialization is tested against the example's SQLite adapter.
type memoryStore struct {
	tx        memoryTx
	commitErr error
}
type memoryTx struct {
	order          refund.Order
	req            refund.Request
	actor, receipt string
	total          int64
}

func (s *memoryStore) Transaction(_ context.Context, f func(refund.Transaction) error) error {
	next := s.tx
	if err := f(&next); err != nil {
		return err
	}
	if s.commitErr != nil {
		return s.commitErr
	}
	s.tx = next
	return nil
}
func (t *memoryTx) Order(context.Context, string) (refund.Order, error) { return t.order, nil }
func (t *memoryTx) Request(_ context.Context, id string) (refund.Request, string, error) {
	if t.req.RequestID != id {
		return refund.Request{}, "", refund.ErrRefundNotFound
	}
	return t.req, t.actor, nil
}

func (t *memoryTx) Receipt(context.Context, string) (string, error) {
	if t.receipt == "" {
		return "", refund.ErrRefundNotFound
	}
	return t.receipt, nil
}
func (t *memoryTx) TotalRefunded(context.Context, string) (int64, error)    { return t.total, nil }
func (t *memoryTx) InsertRequest(_ context.Context, r refund.Request) error { t.req = r; return nil }

func (t *memoryTx) Approve(_ context.Context, _, actor string, _ time.Time) error {
	t.actor = actor
	return nil
}

func (t *memoryTx) InsertRefund(_ context.Context, _ string, r refund.Request, receipt string) error {
	t.receipt = receipt
	t.total += r.AmountCents
	return nil
}

func TestServiceRevocationCommitFailureAndRecovery(t *testing.T) {
	ctx := context.Background()
	now := time.Now().UTC()
	allowed := true
	db := &memoryStore{tx: memoryTx{order: refund.Order{PaidCents: 1000, Currency: "CNY", Version: 1, DeliveryDays: 2}}}
	svc := &refund.Service{
		Store: db, Now: func() time.Time { return now },
		Authorizer: refund.AuthorizeFunc(func(_ context.Context, actor string, r refund.Request) error {
			if !allowed || actor != "verified-user" || r.OrderID != "tenant-A/order-1" {
				return errors.New("permission denied")
			}
			return nil
		}), Policy: func(context.Context, refund.Request, refund.Order) error { return nil },
		Issuer: func(_ context.Context, key string, r refund.Request) (string, error) {
			return "receipt/" + r.RequestID + "/" + key, nil
		},
	}
	req := refund.Request{RequestID: "tenant-A/refund-1", OrderID: "tenant-A/order-1", AmountCents: 500, PaidCents: 1000, Currency: "CNY", OrderVersion: 1, DeliveryDays: 2, ValidUntil: now.Add(time.Minute).Format(time.RFC3339Nano)}
	registered, err := svc.Register(ctx, req)
	require.NoError(t, err)
	require.Equal(t, req, registered)
	// Retrying registration never refreshes reviewed facts or expiry.
	renewed := req
	renewed.ValidUntil = now.Add(time.Hour).Format(time.RFC3339Nano)
	registered, err = svc.Register(ctx, renewed)
	require.NoError(t, err)
	require.Equal(t, req, registered)
	require.NoError(t, svc.Approve(ctx, req, "verified-user"))
	allowed = false
	receipt, err := svc.Refund(ctx, "execution-1", req)
	require.ErrorContains(t, err, "permission denied")
	require.Empty(t, receipt)
	require.Zero(t, db.tx.total)
	allowed = true
	db.commitErr = errors.New("commit unavailable")
	receipt, err = svc.Refund(ctx, "execution-1", req)
	require.ErrorContains(t, err, "commit unavailable")
	require.Empty(t, receipt)
	require.Zero(t, db.tx.total)
	db.commitErr = nil
	receipt, err = svc.Refund(ctx, "execution-1", req)
	require.NoError(t, err)
	require.Equal(t, "receipt/tenant-A/refund-1/execution-1", receipt, "回执由宿主签发")
	allowed = false
	now = now.Add(time.Hour)
	db.tx.order.Version++
	retry, err := svc.Refund(ctx, "different-execution", req)
	require.NoError(t, err)
	require.Equal(t, receipt, retry)
	require.EqualValues(t, 500, db.tx.total)
	altered := req
	altered.AmountCents++
	_, err = svc.Refund(ctx, "execution-3", altered)
	require.ErrorContains(t, err, "different refund")
}

func TestServiceFailsClosed(t *testing.T) {
	ctx := context.Background()
	svc := &refund.Service{}
	_, _, err := svc.Existing(ctx, refund.Request{RequestID: "r", OrderID: "o", AmountCents: 1})
	require.ErrorContains(t, err, "required")
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	_, _, err = svc.Existing(canceled, refund.Request{RequestID: "r", OrderID: "o", AmountCents: 1})
	require.ErrorIs(t, err, context.Canceled)
}

func hookFixture(hook func(context.Context, refund.Transaction, refund.Request) error) (*memoryStore, *refund.Service, refund.Request) {
	now := time.Now().UTC()
	db := &memoryStore{tx: memoryTx{order: refund.Order{PaidCents: 1000, Currency: "CNY", Version: 1, DeliveryDays: 2}}}
	svc := &refund.Service{
		Store: db, Now: func() time.Time { return now }, OnRegister: hook,
		Authorizer: refund.AuthorizeFunc(func(context.Context, string, refund.Request) error { return nil }),
		Policy:     func(context.Context, refund.Request, refund.Order) error { return nil },
		Issuer:     func(context.Context, string, refund.Request) (string, error) { return "receipt-1", nil },
	}
	req := refund.Request{RequestID: "tenant-A/refund-1", OrderID: "tenant-A/order-1", AmountCents: 500, PaidCents: 1000, Currency: "CNY", OrderVersion: 1, DeliveryDays: 2, ValidUntil: now.Add(time.Minute).Format(time.RFC3339Nano)}
	return db, svc, req
}

func TestServiceOnRegisterRunsOnceInsideTransaction(t *testing.T) {
	ctx := context.Background()
	var seen []refund.Request
	db, svc, req := hookFixture(func(ctx context.Context, tx refund.Transaction, r refund.Request) error {
		stored, _, err := tx.Request(ctx, r.RequestID)
		require.NoError(t, err, "钩子在 InsertRequest 之后、同一事务内调用")
		require.Equal(t, r, stored)
		seen = append(seen, r)
		return nil
	})
	_, err := svc.Register(ctx, req)
	require.NoError(t, err)
	_, err = svc.Register(ctx, req)
	require.NoError(t, err)
	require.Equal(t, []refund.Request{req}, seen, "新插入调用一次，重复登记不调用")
	require.Equal(t, req, db.tx.req)
}

func TestServiceOnRegisterErrorRollsBack(t *testing.T) {
	ctx := context.Background()
	hookErr := errors.New("判定写入失败")
	db, svc, req := hookFixture(func(context.Context, refund.Transaction, refund.Request) error { return hookErr })
	_, err := svc.Register(ctx, req)
	require.ErrorIs(t, err, hookErr)
	require.Empty(t, db.tx.req.RequestID, "钩子出错时整个事务回滚，没有申请记录")
	_, found, err := svc.Existing(ctx, req)
	require.NoError(t, err)
	require.False(t, found)
}

func TestServiceWithoutOnRegisterUnchanged(t *testing.T) {
	db, svc, req := hookFixture(nil)
	registered, err := svc.Register(context.Background(), req)
	require.NoError(t, err)
	require.Equal(t, req, registered)
	require.Equal(t, req, db.tx.req)
}

func TestServiceRequiresIssuer(t *testing.T) {
	_, svc, req := hookFixture(nil)
	svc.Issuer = nil
	_, err := svc.Register(context.Background(), req)
	require.True(t, agentErrors.IsKind(err, agentErrors.KindInvalidConfig), "缺少 Issuer 应返回 KindInvalidConfig：%v", err)
}

func TestServiceIssuerNotCalledWhenChecksFail(t *testing.T) {
	denied := errors.New("拒绝")
	tests := []struct {
		name    string
		approve bool
		mutate  func(*refund.Service, *memoryStore)
	}{
		{"未审批", false, func(*refund.Service, *memoryStore) {}},
		{"授权被撤销", true, func(svc *refund.Service, _ *memoryStore) {
			svc.Authorizer = refund.AuthorizeFunc(func(context.Context, string, refund.Request) error { return denied })
		}},
		{"策略拒绝", true, func(svc *refund.Service, _ *memoryStore) {
			svc.Policy = func(context.Context, refund.Request, refund.Order) error { return denied }
		}},
		{"审批过期", true, func(svc *refund.Service, _ *memoryStore) {
			later := time.Now().Add(time.Hour)
			svc.Now = func() time.Time { return later }
		}},
		{"订单已变更", true, func(_ *refund.Service, db *memoryStore) { db.tx.order.Version++ }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db, svc, req := hookFixture(nil)
			_, err := svc.Register(ctx, req)
			require.NoError(t, err)
			if tc.approve {
				require.NoError(t, svc.Approve(ctx, req, "verified-user"))
			}
			calls := 0
			svc.Issuer = func(context.Context, string, refund.Request) (string, error) {
				calls++
				return "receipt-1", nil
			}
			tc.mutate(svc, db)
			_, err = svc.Refund(ctx, "execution-1", req)
			require.Error(t, err)
			require.Zero(t, calls, "检查未通过时不签发回执")
		})
	}
}

func TestServiceIssuerFailureRollsBack(t *testing.T) {
	issueErr := errors.New("回执号段耗尽")
	tests := []struct {
		name    string
		issue   func(context.Context, string, refund.Request) (string, error)
		wantErr error
		wantMsg string
	}{
		{"签发出错", func(context.Context, string, refund.Request) (string, error) { return "", issueErr }, issueErr, ""},
		{"签发空回执", func(context.Context, string, refund.Request) (string, error) { return "", nil }, nil, "empty receipt"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			db, svc, req := hookFixture(nil)
			_, err := svc.Register(ctx, req)
			require.NoError(t, err)
			require.NoError(t, svc.Approve(ctx, req, "verified-user"))
			svc.Issuer = tc.issue
			receipt, err := svc.Refund(ctx, "execution-1", req)
			if tc.wantErr != nil {
				require.ErrorIs(t, err, tc.wantErr)
			} else {
				require.ErrorContains(t, err, tc.wantMsg)
			}
			require.Empty(t, receipt)
			require.Empty(t, db.tx.receipt, "签发失败时不写入退款效果")
			require.Zero(t, db.tx.total)
		})
	}
}

func TestServiceIssuerNotCalledForCommittedReceipt(t *testing.T) {
	ctx := context.Background()
	_, svc, req := hookFixture(nil)
	_, err := svc.Register(ctx, req)
	require.NoError(t, err)
	require.NoError(t, svc.Approve(ctx, req, "verified-user"))
	calls := 0
	svc.Issuer = func(context.Context, string, refund.Request) (string, error) {
		calls++
		return "receipt-1", nil
	}
	first, err := svc.Refund(ctx, "execution-1", req)
	require.NoError(t, err)
	again, err := svc.Refund(ctx, "execution-2", req)
	require.NoError(t, err)
	require.Equal(t, first, again)
	require.Equal(t, 1, calls, "已提交回执直接返回，不再签发")
}
