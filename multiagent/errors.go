package multiagent

import agentErrors "github.com/kart-io/goagent/errors"

var (
	// ErrParallelRegistration reports that ParallelStep must be registered via AddStep or a multiagent constructor.
	ErrParallelRegistration = agentErrors.New(agentErrors.KindInvalidConfig, "ParallelStep 只能经 AddStep 或 multiagent 构造器注册，不能直接执行")
	// ErrInvalidRoute reports that a supervisor router produced an invalid route decision.
	ErrInvalidRoute = agentErrors.New(agentErrors.KindNotFound, "路由决策无效")
)
