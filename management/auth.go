package management

import (
	"context"

	"github.com/kart-io/goagent/codec/json"
)

// resourceRef 统一详情、列表与写操作的父子关系，自身资源也携带所属范围。
// 挂在会话下的资源取所属会话的 owner；owners 非空时按会话 ID 复用已读到的 owner。
func resourceRef(ctx context.Context, r Reader, kind, tenant, id string, data json.RawMessage, owners map[string]string) (ResourceRef, error) {
	ref := ResourceRef{Type: kind, TenantID: tenant, ID: id}
	if len(data) > 0 {
		var relation struct {
			AgentID   string `json:"agent_id"`
			SessionID string `json:"session_id"`
			Owner     string `json:"owner"`
		}
		if err := json.Unmarshal(data, &relation); err != nil {
			return ref, err
		}
		ref.AgentID = relation.AgentID
		ref.SessionID = relation.SessionID
		if kind == "sessions" {
			ref.Owner = relation.Owner
		}
	}
	switch {
	case kind == "agents":
		ref.AgentID = id
	case kind == "sessions":
		ref.SessionID = id
	case ref.SessionID != "":
		owner, err := sessionOwner(ctx, r, tenant, ref.SessionID, owners)
		if err != nil {
			return ref, err
		}
		ref.Owner = owner
	}
	return ref, nil
}

func sessionOwner(ctx context.Context, r Reader, tenant, sessionID string, owners map[string]string) (string, error) {
	if owner, ok := owners[sessionID]; ok {
		return owner, nil
	}
	se, err := read[Session](ctx, r, "sessions", tenant, sessionID)
	if err != nil {
		return "", err
	}
	if owners != nil {
		owners[sessionID] = se.Owner
	}
	return se.Owner, nil
}
