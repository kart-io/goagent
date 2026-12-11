package management

import "testing"

// 会话事件日志按会话 ID 全局寻址：任一输入不同（含租户）或段边界不同，会话 ID 都必须不同。
func TestContextSessionIDSeparatesEveryInput(t *testing.T) {
	base := contextSessionID("t1", "alice", "agent-1", "ctx")
	for name, id := range map[string]string{
		"租户":        contextSessionID("t2", "alice", "agent-1", "ctx"),
		"主体":        contextSessionID("t1", "bob", "agent-1", "ctx"),
		"agent":     contextSessionID("t1", "alice", "agent-2", "ctx"),
		"contextId": contextSessionID("t1", "alice", "agent-1", "ctx2"),
		"租户与主体边界":   contextSessionID("t1a", "lice", "agent-1", "ctx"),
	} {
		if id == base {
			t.Errorf("%s 不同时会话 ID 相同", name)
		}
	}
	if contextSessionID("t1", "alice", "agent-1", "ctx") != base {
		t.Error("同一输入的会话 ID 必须确定")
	}
}
