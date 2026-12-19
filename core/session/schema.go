package session

import (
	"fmt"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
)

// schemaVersion 是当前读写的会话日志格式版本，格式不兼容变化时递增。
const schemaVersion = 1

// schemaData 是 session/schema 的数据。
type schemaData struct {
	Version int `json:"version"`
}

// NewSchemaEvent returns the session/schema event for the current schema
// version. Write it in the same Append as the session's first turn/start.
func NewSchemaEvent() (Event, error) {
	return NewEvent(constants.SessionEventSchema, schemaData{Version: schemaVersion})
}

// CheckSchema checks the raw events of a session (as returned by
// OpenRecorder, not Active or Derive output) against the current schema
// version. A journal with a session/schema event must carry exactly the
// current version; one without it passes only when it has no turn/start, i.e.
// it is a new session. Anything else returns ErrSessionSchema. Event position
// is irrelevant, since management/session and boundary/snapshot may precede it.
func CheckSchema(events []Event) error {
	hasTurn, hasSchema := false, false
	for _, ev := range events {
		switch ev.Type {
		case constants.SessionEventSchema:
			var d schemaData
			if err := json.Unmarshal(ev.Data, &d); err != nil {
				return fmt.Errorf("%w：事件 %d 无法解析：%v", ErrSessionSchema, ev.Seq, err)
			}
			if d.Version != schemaVersion {
				return fmt.Errorf("%w：日志版本 %d，当前版本 %d", ErrSessionSchema, d.Version, schemaVersion)
			}
			hasSchema = true
		case constants.SessionEventTurnStart:
			hasTurn = true
		}
	}
	if hasTurn && !hasSchema {
		return fmt.Errorf("%w：日志含轮次但没有版本记录，属于旧格式", ErrSessionSchema)
	}
	return nil
}

// schema 返回 session/schema 数据不合法的原因。
func (*validator) schema(ev Event) string {
	var d schemaData
	if err := json.Unmarshal(ev.Data, &d); err != nil {
		return err.Error()
	}
	if d.Version < 1 {
		return fmt.Sprintf("版本 %d 不是正整数", d.Version)
	}
	return ""
}
