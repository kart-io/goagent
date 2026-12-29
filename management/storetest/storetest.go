// Package storetest provides conformance checks shared by the implementations
// of management's storage ports (Store, HistoryReader, ReconciliationStore),
// so every backend honours the same contracts.
package storetest

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	mg "github.com/kart-io/goagent/management"
)

// RunListConformance checks the List contract documented on management.Reader:
// Limit 0 returns every row without a Store-imposed cap, a positive Limit is
// honoured exactly, rows are ordered by CreatedAt then ID, the cursor is
// exclusive, negative limits are rejected, and filters combine with paging.
// It also checks that the Agent, Session, Task and time filters and the
// Visibility are applied, and that a restricted query without a tenant is
// refused with ErrManagementForbidden, both on the Store and inside a Tx.
// newStore must return an empty Store for each call.
func RunListConformance(t *testing.T, newStore func(t *testing.T) mg.Store) {
	const tenant = "storetest-tenant"
	// More rows than any former default page (201) or scan cap would return.
	const rows = 450
	base := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	seed := func(t *testing.T) mg.Store {
		t.Helper()
		st := newStore(t)
		ctx := context.Background()
		require.NoError(t, st.WithinTx(ctx, func(tx mg.Tx) error {
			for i := 0; i < rows; i++ {
				// Pairs share a CreatedAt so the ID tie-break is exercised.
				created := base.Add(time.Duration(i/2) * time.Millisecond)
				state := "pending"
				if i%3 == 0 {
					state = "done"
				}
				id := fmt.Sprintf("row-%04d", rows-i)
				raw, err := json.Marshal(mg.Delivery{Meta: mg.Meta{ID: id, TenantID: tenant, Revision: 1, CreatedAt: created}, Kind: "storetest", ResourceID: "r", State: state})
				if err != nil {
					return err
				}
				if err = tx.Insert(ctx, mg.Document{Kind: "outbox", TenantID: tenant, ID: id, Revision: 1, CreatedAt: created, Data: raw}); err != nil {
					return err
				}
			}
			return nil
		}))
		return st
	}
	list := func(t *testing.T, st mg.Store, q mg.Query) ([]mg.Document, error) {
		t.Helper()
		return st.List(context.Background(), "outbox", mg.Selection{TenantID: tenant, Query: q, Visibility: mg.Visibility{All: true}})
	}
	ordered := func(t *testing.T, docs []mg.Document) {
		t.Helper()
		for i := 1; i < len(docs); i++ {
			a, b := docs[i-1], docs[i]
			require.True(t, a.CreatedAt.Before(b.CreatedAt) || a.CreatedAt.Equal(b.CreatedAt) && a.ID < b.ID, "rows must be ordered by CreatedAt then ID: %s before %s", a.ID, b.ID)
		}
	}
	cursor := func(d mg.Document) string { return mg.FormatCursor(d.CreatedAt, d.ID) }

	t.Run("zero limit returns every row", func(t *testing.T) {
		docs, err := list(t, seed(t), mg.Query{})
		require.NoError(t, err)
		require.Len(t, docs, rows)
		ordered(t, docs)
	})
	t.Run("positive limit is exact", func(t *testing.T) {
		st := seed(t)
		for _, limit := range []int{1, 7, rows, rows + 1} {
			docs, err := list(t, st, mg.Query{Limit: limit})
			require.NoError(t, err)
			require.Len(t, docs, min(limit, rows))
		}
	})
	t.Run("negative limit is invalid", func(t *testing.T) {
		_, err := list(t, seed(t), mg.Query{Limit: -1})
		require.ErrorIs(t, err, mg.ErrManagementInvalid)
	})
	t.Run("cursor pages are exclusive and complete", func(t *testing.T) {
		st := seed(t)
		whole, err := list(t, st, mg.Query{})
		require.NoError(t, err)
		var paged []mg.Document
		q := mg.Query{Limit: 64}
		for {
			docs, err := list(t, st, q)
			require.NoError(t, err)
			paged = append(paged, docs...)
			if len(docs) < q.Limit {
				break
			}
			q.Cursor = cursor(docs[len(docs)-1])
		}
		require.Equal(t, ids(whole), ids(paged))
	})
	t.Run("malformed cursor is invalid", func(t *testing.T) {
		st := seed(t)
		for _, c := range []string{"no-separator", "not-a-time|row-0001"} {
			_, err := list(t, st, mg.Query{Cursor: c})
			require.ErrorIs(t, err, mg.ErrManagementInvalid, c)
		}
	})
	t.Run("filters combine with paging", func(t *testing.T) {
		st := seed(t)
		whole, err := list(t, st, mg.Query{Statuses: []string{"pending"}})
		require.NoError(t, err)
		require.Len(t, whole, rows-rows/3)
		first, err := list(t, st, mg.Query{Statuses: []string{"pending"}, Limit: 10})
		require.NoError(t, err)
		rest, err := list(t, st, mg.Query{Statuses: []string{"pending"}, Cursor: cursor(first[len(first)-1])})
		require.NoError(t, err)
		require.Equal(t, ids(whole), append(ids(first), ids(rest)...))
	})
	t.Run("filters and visibility restrict rows", func(t *testing.T) { runSelection(t, newStore(t), tenant, base) })
}

// runSelection lists three rows that differ in every filterable field. The
// parent IDs are stored on outbox rows, which reference no other table.
func runSelection(t *testing.T, st mg.Store, tenant string, base time.Time) {
	ctx := context.Background()
	require.NoError(t, st.WithinTx(ctx, func(tx mg.Tx) error {
		for i, row := range []struct{ id, parent string }{{"row-1", "1"}, {"row-2", "2"}, {"row-3", "3"}} {
			created := base.Add(time.Duration(i) * time.Minute)
			raw, err := json.Marshal(struct {
				mg.Delivery
				AgentID   string `json:"agent_id"`
				SessionID string `json:"session_id"`
				TaskID    string `json:"task_id"`
			}{mg.Delivery{Meta: mg.Meta{ID: row.id, TenantID: tenant, Revision: 1, CreatedAt: created}, Kind: "storetest", ResourceID: "r", State: "pending"}, "agent-" + row.parent, "session-" + row.parent, "task-" + row.parent})
			if err != nil {
				return err
			}
			if err = tx.Insert(ctx, mg.Document{Kind: "outbox", TenantID: tenant, ID: row.id, Revision: 1, CreatedAt: created, Data: raw}); err != nil {
				return err
			}
		}
		return nil
	}))
	all := mg.Visibility{All: true}
	at := func(i int) time.Time { return base.Add(time.Duration(i) * time.Minute) }
	cases := []struct {
		name string
		sel  mg.Selection
		want []string
	}{
		{"unfiltered", mg.Selection{TenantID: tenant, Visibility: all}, []string{"row-1", "row-2", "row-3"}},
		{"agent", mg.Selection{TenantID: tenant, Query: mg.Query{AgentID: "agent-2"}, Visibility: all}, []string{"row-2"}},
		{"session", mg.Selection{TenantID: tenant, Query: mg.Query{SessionID: "session-2"}, Visibility: all}, []string{"row-2"}},
		{"task", mg.Selection{TenantID: tenant, Query: mg.Query{TaskID: "task-2"}, Visibility: all}, []string{"row-2"}},
		{"created from is inclusive", mg.Selection{TenantID: tenant, Query: mg.Query{CreatedFrom: at(1)}, Visibility: all}, []string{"row-2", "row-3"}},
		{"created to is inclusive", mg.Selection{TenantID: tenant, Query: mg.Query{CreatedTo: at(1)}, Visibility: all}, []string{"row-1", "row-2"}},
		{"empty visibility", mg.Selection{TenantID: tenant}, []string{}},
		{"visible resource", mg.Selection{TenantID: tenant, Visibility: mg.Visibility{ResourceIDs: []string{"row-1"}}}, []string{"row-1"}},
		{"visible agent", mg.Selection{TenantID: tenant, Visibility: mg.Visibility{AgentIDs: []string{"agent-2"}}}, []string{"row-2"}},
		{"visible session", mg.Selection{TenantID: tenant, Visibility: mg.Visibility{SessionIDs: []string{"session-3"}}}, []string{"row-3"}},
		{"visibility is a union", mg.Selection{TenantID: tenant, Visibility: mg.Visibility{ResourceIDs: []string{"row-1"}, AgentIDs: []string{"agent-2"}}}, []string{"row-1", "row-2"}},
		{"visibility narrows filters", mg.Selection{TenantID: tenant, Query: mg.Query{AgentID: "agent-2"}, Visibility: mg.Visibility{ResourceIDs: []string{"row-1"}}}, []string{}},
	}
	check := func(t *testing.T, r mg.Reader) {
		t.Helper()
		for _, c := range cases {
			docs, err := r.List(ctx, "outbox", c.sel)
			require.NoError(t, err, c.name)
			require.Equal(t, c.want, ids(docs), c.name)
		}
	}
	check(t, st)
	require.NoError(t, st.WithinTx(ctx, func(tx mg.Tx) error { check(t, tx); return nil }))
	// A refused statement may abort a database transaction, so each gets its own.
	restricted := mg.Selection{Visibility: mg.Visibility{ResourceIDs: []string{"row-1"}}}
	_, err := st.List(ctx, "outbox", restricted)
	require.ErrorIs(t, err, mg.ErrManagementForbidden)
	require.ErrorIs(t, st.WithinTx(ctx, func(tx mg.Tx) error {
		_, err := tx.List(ctx, "outbox", restricted)
		return err
	}), mg.ErrManagementForbidden)
}

// RunInsertConformance checks the Insert contract that get-or-create paths
// such as Service.ContextSession rely on: of concurrent transactions inserting
// the same (Kind, TenantID, ID), exactly one commits and every other fails with
// ErrManagementConflict, discarding its other writes; the same ID under another
// tenant does not collide. It also checks the revision rules every later write
// relies on: CAS and Delete fail with ErrManagementConflict unless the stored
// revision is the expected one, and Get of a missing row returns
// ErrManagementNotFound. newStore must return an empty Store for each call.
func RunInsertConformance(t *testing.T, newStore func(t *testing.T) mg.Store) {
	const tenant = "storetest-insert"
	ctx := context.Background()
	doc := func(t *testing.T, tenantID, id string) mg.Document {
		t.Helper()
		created := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
		raw, err := json.Marshal(mg.Delivery{Meta: mg.Meta{ID: id, TenantID: tenantID, Revision: 1, CreatedAt: created}, Kind: "storetest", ResourceID: "r", State: "pending"})
		require.NoError(t, err)
		return mg.Document{Kind: "outbox", TenantID: tenantID, ID: id, Revision: 1, CreatedAt: created, Data: raw}
	}
	count := func(t *testing.T, st mg.Store, tenantID string) int {
		t.Helper()
		docs, err := st.List(ctx, "outbox", mg.Selection{TenantID: tenantID, Visibility: mg.Visibility{All: true}})
		require.NoError(t, err)
		return len(docs)
	}

	t.Run("concurrent duplicate inserts have one winner", func(t *testing.T) {
		st := newStore(t)
		const n = 16
		errs := make([]error, n)
		var wg sync.WaitGroup
		shared := doc(t, tenant, "shared")
		start := make(chan struct{})
		for i := range n {
			// A side write proves the losing transaction rolls back as a whole.
			side := doc(t, tenant, fmt.Sprintf("side-%02d", i))
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = st.WithinTx(ctx, func(tx mg.Tx) error {
					if err := tx.Insert(ctx, side); err != nil {
						return err
					}
					return tx.Insert(ctx, shared)
				})
			}()
		}
		close(start)
		wg.Wait()
		winners := 0
		for _, err := range errs {
			if err == nil {
				winners++
				continue
			}
			require.ErrorIs(t, err, mg.ErrManagementConflict)
		}
		require.Equal(t, 1, winners)
		require.Equal(t, 2, count(t, st, tenant), "only the winner's rows may remain")
	})
	t.Run("sequential duplicate insert conflicts", func(t *testing.T) {
		st := newStore(t)
		insert := func(d mg.Document) error {
			return st.WithinTx(ctx, func(tx mg.Tx) error { return tx.Insert(ctx, d) })
		}
		require.NoError(t, insert(doc(t, tenant, "once")))
		require.ErrorIs(t, insert(doc(t, tenant, "once")), mg.ErrManagementConflict)
		require.NoError(t, insert(doc(t, tenant+"-other", "once")), "the same ID in another tenant is a different row")
		require.Equal(t, 1, count(t, st, tenant))
		require.Equal(t, 1, count(t, st, tenant+"-other"))
	})
	t.Run("writes compare the expected revision", func(t *testing.T) {
		st := newStore(t)
		cas := func(d mg.Document, expected int64) error {
			return st.WithinTx(ctx, func(tx mg.Tx) error { return tx.CAS(ctx, d, expected) })
		}
		remove := func(tenantID, id string, expected int64) error {
			return st.WithinTx(ctx, func(tx mg.Tx) error { return tx.Delete(ctx, "outbox", tenantID, id, expected) })
		}
		revision := func(want int64) {
			t.Helper()
			d, err := st.Get(ctx, "outbox", tenant, "row")
			require.NoError(t, err)
			require.Equal(t, want, d.Revision)
			var stored mg.Delivery
			require.NoError(t, json.Unmarshal(d.Data, &stored))
			require.Equal(t, want, stored.Revision, "the data must match the revision")
		}
		first := doc(t, tenant, "row")
		require.NoError(t, st.WithinTx(ctx, func(tx mg.Tx) error { return tx.Insert(ctx, first) }))
		next := func(rev int64) mg.Document {
			t.Helper()
			var v mg.Delivery
			require.NoError(t, json.Unmarshal(first.Data, &v))
			v.Revision = rev
			raw, err := json.Marshal(v)
			require.NoError(t, err)
			d := first
			d.Revision, d.Data = rev, raw
			return d
		}
		require.NoError(t, cas(next(2), 1))
		revision(2)
		require.ErrorIs(t, cas(next(3), 1), mg.ErrManagementConflict, "a stale CAS must not overwrite the newer row")
		revision(2)
		require.ErrorIs(t, remove(tenant, "row", 1), mg.ErrManagementConflict, "a stale Delete must not remove the newer row")
		revision(2)
		require.ErrorIs(t, remove(tenant+"-other", "row", 2), mg.ErrManagementConflict, "Delete is scoped to the tenant")
		revision(2)
		require.NoError(t, remove(tenant, "row", 2))
		_, err := st.Get(ctx, "outbox", tenant, "row")
		require.ErrorIs(t, err, mg.ErrManagementNotFound)
		require.ErrorIs(t, st.WithinTx(ctx, func(tx mg.Tx) error {
			_, err := tx.Get(ctx, "outbox", tenant, "row")
			return err
		}), mg.ErrManagementNotFound)
		require.ErrorIs(t, cas(next(3), 2), mg.ErrManagementConflict, "CAS must not recreate a deleted row")
		require.ErrorIs(t, remove(tenant, "row", 2), mg.ErrManagementConflict)
	})
}

func ids(docs []mg.Document) []string {
	out := make([]string, len(docs))
	for i, d := range docs {
		out[i] = d.ID
	}
	return out
}
