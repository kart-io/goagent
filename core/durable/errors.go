package durable

import agentErrors "github.com/kart-io/goagent/errors"

var (
	// ErrInterruptNotDurable reports that pausing requires a durable journal.
	ErrInterruptNotDurable = agentErrors.New(agentErrors.KindInvalidConfig, "暂停需要持久日志")
	// ErrReplayOnly reports that replay-only mode requires an existing completed record.
	ErrReplayOnly = agentErrors.New(agentErrors.KindInvalidConfig, "只读重放需要已完成的持久记录")
	// ErrOperationAttention reports that a durable operation requires host reconciliation.
	ErrOperationAttention = agentErrors.New(agentErrors.KindInternal, "durable operation needs host attention")
	// ErrOperationIntentChanged reports that an operation's input or policy differs from the recorded intent.
	ErrOperationIntentChanged = agentErrors.New(agentErrors.KindConflict, "operation intent or attempt policy changed")
	// ErrWaitNotResumable reports that a wait must run inside a Resumable durable operation.
	ErrWaitNotResumable = agentErrors.New(agentErrors.KindInvalidConfig, "等待只能由声明 Resumable 的持久操作承载")
	// ErrApprovalRequired reports that a durable step is paused awaiting host approval.
	ErrApprovalRequired = agentErrors.New(agentErrors.KindRejected, "durable step requires approval")
	// ErrLockUnavailable reports that the durable execution lock cannot be acquired.
	ErrLockUnavailable = agentErrors.New(agentErrors.KindUnavailable, "持久运行锁不可用")
	// ErrLeaseLost reports that the lease fencing token is no longer held.
	ErrLeaseLost = agentErrors.New(agentErrors.KindConflict, "持久运行锁已失效，拒绝写入")
	// ErrScopeRemoved reports that the durable scope has been deleted.
	ErrScopeRemoved = agentErrors.New(agentErrors.KindConflict, "持久作用域已删除，拒绝读写")
	// ErrEffectUnknown reports that a side effect's outcome could not be determined.
	ErrEffectUnknown = agentErrors.New(agentErrors.KindInternal, "durable operation effect is unknown")
	// ErrCommitIncomplete reports that a file store write took effect but a
	// later step failed, such as syncing the directory or applying the batch.
	// Later reads observe the write, but a power loss may still undo it. Read
	// the current state again instead of treating the write as not made.
	ErrCommitIncomplete = agentErrors.New(agentErrors.KindInternal, "写入已生效，但后续步骤失败")
	// ErrJournalUnavailable reports that Do could not read or write an
	// operation's journal record, so whether the operation took effect may be
	// unrecorded. Callers must stop and resume through the journal instead of
	// issuing the work again under a new key. An enclosing operation stays
	// pending and re-enters on resume.
	ErrJournalUnavailable = agentErrors.New(agentErrors.KindUnavailable, "durable operation journal is unavailable")
)
