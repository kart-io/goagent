package management_test

import (
	"context"
	"fmt"
	"io/fs"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	mg "github.com/kart-io/goagent/management"
)

// cursorStore 记录事务内对 attempts 的分页游标。
type cursorStore struct {
	mg.Store
	mu      sync.Mutex
	cursors []string
}

type cursorTx struct {
	mg.Tx
	s *cursorStore
}

func (s *cursorStore) WithinTx(ctx context.Context, fn func(mg.Tx) error) error {
	return s.Store.WithinTx(ctx, func(tx mg.Tx) error { return fn(cursorTx{Tx: tx, s: s}) })
}

func (tx cursorTx) List(ctx context.Context, kind string, sel mg.Selection) ([]mg.Document, error) {
	if kind == "attempts" && sel.Query.Cursor != "" {
		tx.s.mu.Lock()
		tx.s.cursors = append(tx.s.cursors, sel.Query.Cursor)
		tx.s.mu.Unlock()
	}
	return tx.Tx.List(ctx, kind, sel)
}

func TestBuildRetryAttemptCursorUsesUTC(t *testing.T) {
	ctx := context.Background()
	var blocked atomic.Bool
	runtime := &retryRuntime{}
	factory := &retryFactory{
		check: func() error {
			if blocked.Load() {
				return fs.ErrNotExist
			}
			return nil
		},
		build: func(context.Context, mg.Resources) (mg.Binding, error) { return mg.Binding{Runtime: runtime}, nil },
	}
	recorder := &cursorStore{}
	f, se := retryFixture(t, factory, "", func(cfg *mg.Config) {
		recorder.Store = cfg.Store
		cfg.Store = recorder
	})
	f.StartWorker(t)
	retryReady(t, f, se.ID)
	blocked.Store(true)
	task := offlineExecutionSubmit(t, f, se, "task")
	// 历史 Attempt 带非 UTC 时区，游标仍须按 Store 契约写成 UTC。
	created := time.Now().Add(-time.Hour).In(time.FixedZone("UTC+8", 8*3600))
	err := f.Store.WithinTx(ctx, func(tx mg.Tx) error {
		for i := range 201 {
			at := mg.Attempt{Meta: mg.Meta{ID: fmt.Sprintf("old-%03d", i), TenantID: f.Actor.TenantID, Revision: 1, CreatedAt: created}, TaskID: task.ID, Number: i + 1, Outcome: "blocked", FinishedAt: &created}
			raw, err := json.Marshal(at)
			if err != nil {
				return err
			}
			if err = tx.Insert(ctx, mg.Document{Kind: "attempts", TenantID: at.TenantID, ID: at.ID, Revision: at.Revision, CreatedAt: at.CreatedAt, Data: raw}); err != nil {
				return err
			}
		}
		return nil
	})
	require.NoError(t, err, "准备跨页历史 Attempt 失败")
	blocked.Store(false)
	offlineExecutionWaitTask(t, f, task.ID, mg.Succeeded)
	recorder.mu.Lock()
	defer recorder.mu.Unlock()
	require.NotEmpty(t, recorder.cursors, "跨页读取必须带游标")
	for _, c := range recorder.cursors {
		at, id, err := mg.ParseCursor(c)
		require.NoError(t, err)
		require.Equal(t, mg.FormatCursor(at, id), c, "游标须使用 FormatCursor 的 UTC 形式")
	}
}
