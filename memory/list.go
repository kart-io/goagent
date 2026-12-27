package memory

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"slices"
	"strings"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
)

// ListOptions selects and pages the records List returns.
type ListOptions struct {
	// Kinds keeps only these kinds; empty keeps all.
	Kinds []Kind
	// IncludeInvalid also returns superseded, forgotten and otherwise invalidated records.
	IncludeInvalid bool
	// Cursor is the Page.Next of the previous page; empty starts from the newest record.
	Cursor string
	// Limit is the page size: constants.DefaultMemoryListLimit when not positive, capped at constants.MaxMemoryListLimit.
	Limit int
}

// Page is one page of List. Next is empty on the last page.
type Page struct {
	Records []Record
	Next    string
}

// listSortVersion 随排序规则变化而加一，使旧游标失效。
const listSortVersion = 1

// listCursor 是游标的明文：绑定命名空间、作用域与过滤条件，并记下上一页最后一条记录的排序键。
type listCursor struct {
	Sort    int       `json:"v"`
	NS      string    `json:"ns"`
	Scope   string    `json:"sc"`
	Filter  string    `json:"f"`
	Created time.Time `json:"c"`
	ID      string    `json:"id"`
}

// List returns one page of the current namespace's records, newest first (CreatedAt, then ID, descending). Each page is
// read from a single snapshot, so it is internally consistent; across pages consistency is weak: records written
// meanwhile may not appear and records physically deleted between pages vanish, but a record is never returned twice.
// A cursor used in another namespace, with other filters, or after Purge returns KindInvalidInput.
func (m *Memory) List(ctx context.Context, opts ListOptions) (Page, error) {
	ns, err := requireNamespace(ctx)
	if err != nil {
		return Page{}, err
	}
	for _, k := range opts.Kinds {
		if !slices.Contains(kinds, k) {
			return Page{}, agentErrors.Newf(agentErrors.KindInvalidInput, "未知的记录类型 %q", k)
		}
	}
	limit := opts.Limit
	if limit <= 0 {
		limit = constants.DefaultMemoryListLimit
	}
	limit = min(limit, constants.MaxMemoryListLimit)
	scope, s, err := m.read(ctx, ns)
	if err != nil {
		return Page{}, err
	}
	cur := listCursor{Sort: listSortVersion, NS: digest(strings.Join(ns, "\x00")), Scope: scope, Filter: listFilter(opts)}
	var after *listCursor
	if opts.Cursor != "" {
		c, err := decodeListCursor(opts.Cursor)
		if err != nil || c.Sort != cur.Sort || c.NS != cur.NS || c.Scope != cur.Scope || c.Filter != cur.Filter {
			return Page{}, agentErrors.Newf(agentErrors.KindInvalidInput, "游标无效：不属于当前命名空间、过滤条件或作用域")
		}
		after = &c
	}
	var rows []Record
	for _, r := range s.Records {
		if (!opts.IncludeInvalid && !r.Valid()) || (len(opts.Kinds) > 0 && !slices.Contains(opts.Kinds, r.Kind)) {
			continue
		}
		if after != nil && !listBefore(r, after.Created, after.ID) {
			continue
		}
		rows = append(rows, r)
	}
	slices.SortFunc(rows, func(a, b Record) int {
		if c := b.CreatedAt.Compare(a.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
	var page Page
	if len(rows) > limit {
		rows = rows[:limit]
		last := rows[limit-1]
		cur.Created, cur.ID = last.CreatedAt, last.ID
		page.Next, err = encodeListCursor(cur)
		if err != nil {
			return Page{}, err
		}
	}
	page.Records = make([]Record, len(rows))
	for i, r := range rows {
		page.Records[i] = recordKind.clone(r)
	}
	return page, nil
}

// listBefore 报告 r 在降序排列中排在 (created, id) 之后。
func listBefore(r Record, created time.Time, id string) bool {
	if c := r.CreatedAt.Compare(created); c != 0 {
		return c < 0
	}
	return r.ID < id
}

func listFilter(o ListOptions) string {
	ks := make([]string, len(o.Kinds))
	for i, k := range o.Kinds {
		ks[i] = string(k)
	}
	slices.Sort(ks)
	ks = slices.Compact(ks)
	inv := "0"
	if o.IncludeInvalid {
		inv = "1"
	}
	return digest(inv + "|" + strings.Join(ks, ","))
}

func digest(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:8])
}

func encodeListCursor(c listCursor) (string, error) {
	b, err := json.Marshal(c)
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(b), nil
}

func decodeListCursor(s string) (listCursor, error) {
	var c listCursor
	b, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return c, err
	}
	return c, json.Unmarshal(b, &c)
}
