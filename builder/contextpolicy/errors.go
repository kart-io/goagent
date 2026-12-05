package contextpolicy

import agentErrors "github.com/kart-io/goagent/errors"

// ErrResultScopeReleased reports that the result offload scope has been released.
var ErrResultScopeReleased = agentErrors.New(agentErrors.KindConflict, "结果作用域已释放，拒绝读写")
