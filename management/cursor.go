package management

import (
	"strings"
	"time"
)

// FormatCursor builds the Query.Cursor that resumes a List after the row
// created at createdAt with the given ID: "<RFC3339Nano CreatedAt>|<ID>".
func FormatCursor(createdAt time.Time, id string) string {
	return createdAt.UTC().Format(time.RFC3339Nano) + "|" + id
}

// ParseCursor splits a Query.Cursor built by FormatCursor. A malformed cursor
// returns ErrManagementInvalid.
func ParseCursor(cursor string) (createdAt time.Time, id string, err error) {
	at, id, ok := strings.Cut(cursor, "|")
	if !ok {
		return time.Time{}, "", ErrManagementInvalid
	}
	if createdAt, err = time.Parse(time.RFC3339Nano, at); err != nil {
		return time.Time{}, "", ErrManagementInvalid
	}
	return createdAt, id, nil
}
