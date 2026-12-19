package session

import agentErrors "github.com/kart-io/goagent/errors"

var (
	// ErrSessionConflict reports a concurrent append conflict on the session log.
	ErrSessionConflict = agentErrors.New(agentErrors.KindConflict, "会话日志已被并发写入")
	// ErrSessionNotFound reports that the requested session does not exist.
	ErrSessionNotFound = agentErrors.New(agentErrors.KindNotFound, "会话不存在")
	// ErrSessionExists reports that a session with the same ID already exists.
	ErrSessionExists = agentErrors.New(agentErrors.KindAlreadyExists, "会话已存在")
	// ErrSessionInvalidLog reports a session journal that violates session.Validate.
	ErrSessionInvalidLog = agentErrors.New(agentErrors.KindInvalidInput, "会话日志结构无效")
	// ErrSessionSchema reports a session journal whose schema version is missing
	// or differs from the one this build reads and writes.
	ErrSessionSchema = agentErrors.New(agentErrors.KindInvalidInput, "会话日志格式版本不受支持")
)
