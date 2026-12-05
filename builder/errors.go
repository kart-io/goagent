package builder

import agentErrors "github.com/kart-io/goagent/errors"

var (
	// ErrAgentHandleDone reports that the agent handle has already completed.
	ErrAgentHandleDone = agentErrors.New(agentErrors.KindInvalidInput, "agent handle is done")
	// ErrModelRedirected reports that a model request was redirected by a hook or handle.
	ErrModelRedirected = agentErrors.New(agentErrors.KindInternal, "model request redirected")
	// ErrAgentWaiting reports that the agent paused awaiting host continuation.
	ErrAgentWaiting = agentErrors.New(agentErrors.KindRejected, "agent is waiting for host continuation")
	// ErrImageUnavailable reports that an image reference cannot be resolved.
	ErrImageUnavailable = agentErrors.New(agentErrors.KindNotFound, "图片不可用")
)
