package memory

import agentErrors "github.com/kart-io/goagent/errors"

var (
	// ErrMemoryNamespaceChanged reports that the host-bound memory namespace changed on resume.
	ErrMemoryNamespaceChanged = agentErrors.New(agentErrors.KindConflict, "长期记忆的命名空间与轮次开始时不同")
	// ErrMemoryCommitUnknown reports that committing long-term memory returned an uncertain outcome.
	ErrMemoryCommitUnknown = agentErrors.New(agentErrors.KindUnavailable, "长期记忆的提交结果未知")
)
