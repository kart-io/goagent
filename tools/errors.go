package tools

import agentErrors "github.com/kart-io/goagent/errors"

var (
	// ErrNestedExecutionLimit reports that nested runnable depth exceeded the limit.
	ErrNestedExecutionLimit = agentErrors.New(agentErrors.KindRateLimited, "nested runnable depth exceeded")
	// ErrDispatcherReentry reports that reentering a dispatcher requires an independent child dispatcher.
	ErrDispatcherReentry = agentErrors.New(agentErrors.KindInvalidConfig, "dispatcher reentry requires an independent child dispatcher")
	// ErrDispatcherBusy reports that the dispatcher admission queue is full.
	ErrDispatcherBusy = agentErrors.New(agentErrors.KindUnavailable, "Dispatcher 等待队列已满")
	// ErrSubstituteUnknown reports that a substitute tool is not registered.
	ErrSubstituteUnknown = agentErrors.New(agentErrors.KindNotFound, "substitute tool is not registered")
	// ErrToolWorkflowWaiting reports that a tool workflow paused awaiting host continuation.
	ErrToolWorkflowWaiting = agentErrors.New(agentErrors.KindRejected, "tool workflow requires host continuation")
)
