package errors

// Framework control signals are created only once; callers check identity with
// errors.Is and category with GetCode. Signals with the same code remain
// distinct objects; do not modify shared context or treat equal categories as
// equal identities.
var (
	// builder/contextpolicy。
	ErrResultScopeReleased = newSentinel(CodeScopeRemoved, "结果作用域已释放，拒绝读写")
	// builder。
	ErrAgentHandleDone = newSentinel(CodeInvalidInput, "agent handle is done")
	ErrModelRedirected = newSentinel(CodeLLMRequest, "model request redirected")
	ErrAgentWaiting    = newSentinel(CodeWaiting, "agent is waiting for host continuation")
	// ErrImageUnavailable is the signal behind builder.ErrImageUnavailable: an
	// image reference can never be resolved.
	ErrImageUnavailable = newSentinel(CodeNotFound, "图片不可用")
	// memory: the namespace bound by the host on resume differs from the one at
	// the start of the turn.
	ErrMemoryNamespaceChanged = newSentinel(CodeConflict, "长期记忆的命名空间与轮次开始时不同")
	// memory: when committing long-term memory, the store returned an error whose
	// outcome cannot be determined (such as a broken connection); the write may
	// already have taken effect. Retrying is safe.
	ErrMemoryCommitUnknown = newSentinel(CodeStoreConnection, "长期记忆的提交结果未知")
	// cache。
	ErrCacheMiss     = newSentinel(CodeNotFound, "cache miss")
	ErrCacheDisabled = newSentinel(CodeInvalidConfig, "cache is disabled")
	// core/budget。
	ErrModelBudgetExceeded = newSentinel(CodeBudgetExceeded, "root model request budget exceeded")
	// ErrPoolBudgetExceeded reports that a reservation would exceed the shared
	// budget pool (budget.Pool) the run is attached to.
	ErrPoolBudgetExceeded = newSentinel(CodeBudgetExceeded, "共享预算池额度已用完")
	// ErrBudgetFrozen reports that the shared budget pool is frozen and admits
	// no new reservation.
	ErrBudgetFrozen          = newSentinel(CodeBudgetFrozen, "共享预算池已冻结")
	ErrReservationExists     = newSentinel(CodeAlreadyExists, "model request reservation already exists")
	ErrTokenEstimateRequired = newSentinel(CodeInvalidInput, "token limit requires a host estimate")
	// core/durable。
	ErrInterruptNotDurable = newSentinel(CodeInvalidConfig, "暂停需要持久日志")
	ErrReplayOnly          = newSentinel(CodeReplayOnly, "只读重放需要已完成的持久记录")
	ErrOperationAttention  = newSentinel(CodeAttentionRequired, "durable operation needs host attention")
	// ErrOperationIntentChanged：同一操作 ID 的输入或尝试策略与已有记录不同，回放被拒绝。
	ErrOperationIntentChanged = newSentinel(CodeConflict, "operation intent or attempt policy changed")
	ErrWaitNotResumable       = newSentinel(CodeInvalidConfig, "等待只能由声明 Resumable 的持久操作承载")
	ErrApprovalRequired       = newSentinel(CodeApprovalRequired, "durable step requires approval")
	ErrLockUnavailable        = newSentinel(CodeLockUnavailable, "持久运行锁不可用")
	ErrLeaseLost              = newSentinel(CodeLeaseLost, "持久运行锁已失效，拒绝写入")
	ErrScopeRemoved           = newSentinel(CodeScopeRemoved, "持久作用域已删除，拒绝读写")
	// ErrEffectUnknown is returned (wrapped) by a durable operation's run
	// function when it cannot tell whether its effect took place, for example
	// when a connection drops after the request was sent. durable.Do records it
	// as failed with FailureKind "effect_unknown", treats it like a crash (an
	// interrupted record) and returns an *OperationError so the host decides
	// what happened.
	ErrEffectUnknown = newSentinel(CodeAttentionRequired, "durable operation effect is unknown")
	// core。
	ErrAgentAlreadyExists = newSentinel(CodeAlreadyExists, "agent already exists")
	ErrNotImplemented     = newSentinel(CodeNotImplemented, "method not implemented")
	ErrChainAlreadyExists = newSentinel(CodeAlreadyExists, "chain already exists")
	ErrToolAlreadyExists  = newSentinel(CodeAlreadyExists, "tool already exists")
	// core/middleware。
	ErrCircuitOpen = newSentinel(CodeCircuitOpen, "circuit breaker is open")
	// core/session。
	ErrSessionConflict = newSentinel(CodeConflict, "会话日志已被并发写入")
	ErrSessionNotFound = newSentinel(CodeNotFound, "会话不存在")
	ErrSessionExists   = newSentinel(CodeAlreadyExists, "会话已存在")
	// ErrSessionInvalidLog reports a session journal that violates session.Validate.
	ErrSessionInvalidLog = newSentinel(CodeInvalidInput, "会话日志结构无效")
	// evaluation。
	ErrEvaluationBudgetExceeded = newSentinel(CodeBudgetExceeded, "evaluation budget exhausted")
	// llm。
	// multiagent。
	ErrParallelRegistration = newSentinel(CodeInvalidConfig, "ParallelStep 只能经 AddStep 或 multiagent 构造器注册，不能直接执行")
	ErrInvalidRoute         = newSentinel(CodeRouterNoMatch, "路由决策无效")
	// workflow: the branch was canceled or never started because the parallel
	// node's outcome was already decided.
	ErrBranchCanceled = newSentinel(CodeContextCanceled, "并行结果已定，分支被取消")
	// parsers。
	ErrParseFailed    = newSentinel(CodeParserFailed, "failed to parse output")
	ErrInvalidFormat  = newSentinel(CodeParserFailed, "invalid output format")
	ErrMissingField   = newSentinel(CodeParserMissingField, "missing required field")
	ErrTypeConversion = newSentinel(CodeParserFailed, "type conversion failed")
	ErrNoParsers      = newSentinel(CodeInvalidConfig, "no parsers configured")
	// tools。
	ErrNestedExecutionLimit = newSentinel(CodeExecutionLimit, "nested runnable depth exceeded")
	ErrDispatcherReentry    = newSentinel(CodeInvalidConfig, "dispatcher reentry requires an independent child dispatcher")
	ErrDispatcherBusy       = newSentinel(CodeOverloaded, "Dispatcher 等待队列已满")
	ErrSubstituteUnknown    = newSentinel(CodeToolNotFound, "substitute tool is not registered")
	ErrToolWorkflowWaiting  = newSentinel(CodeWaiting, "tool workflow requires host continuation")
	ErrToolKeyNotFound      = newSentinel(CodeNotFound, "key not found")
	ErrToolValueNotFound    = newSentinel(CodeNotFound, "value not found")
	ErrStateAccessDenied    = newSentinel(CodeAccessDenied, "state access is disabled")
	ErrStoreAccessDenied    = newSentinel(CodeAccessDenied, "store access is disabled")
	// workflow。
	ErrApprovalMismatch  = newSentinel(CodeConflict, "approval does not match waiting node")
	ErrWorkflowMaxSteps  = newSentinel(CodeExecutionLimit, "workflow maximum steps exceeded")
	ErrInterruptAnswered = newSentinel(CodeConflict, "中断已回应")
	// workflow/refund。
	ErrRefundNotFound = newSentinel(CodeNotFound, "refund record not found")
)
