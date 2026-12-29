package management

import (
	"context"
	"time"

	"github.com/kart-io/goagent/codec/json"
)

// Document 隔离存储与业务实体；Kind 只能取 Kinds 列出的固定表名。
type Document struct {
	Kind, TenantID, ID string
	Revision           int64
	CreatedAt          time.Time
	Data               json.RawMessage
}

var Kinds = []string{"agents", "versions", "sessions", "tasks", "attempts", "approvals", "commands", "idempotency", "audit", "outbox", "workers"}

type Selection struct {
	TenantID   string
	Query      Query
	Visibility Visibility
}

// Reader reads management documents.
//
// List returns rows ordered by CreatedAt then ID, starting after
// Query.Cursor ("<RFC3339Nano CreatedAt>|<ID>") when set. Query.Limit 0 means
// no limit: the Store returns every matching row and the caller pages with
// the cursor. A Store must not impose its own cap or default page size;
// negative limits are invalid. Query filters and Visibility both apply;
// CreatedFrom and CreatedTo are inclusive, and a restricted Visibility without
// a TenantID is ErrManagementForbidden. Get of a missing row returns
// ErrManagementNotFound. management/storetest checks this contract.
type Reader interface {
	Get(context.Context, string, string, string) (Document, error)
	List(context.Context, string, Selection) ([]Document, error)
}

// Tx adds writes to Reader. CAS and Delete fail with ErrManagementConflict
// unless the row exists with the expected revision; Insert fails with it when
// the row already exists.
type Tx interface {
	Reader
	Insert(context.Context, Document) error
	CAS(context.Context, Document, int64) error
	Delete(context.Context, string, string, string, int64) error
}
type Store interface {
	Reader
	WithinTx(context.Context, func(Tx) error) error
}
