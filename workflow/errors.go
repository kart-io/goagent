package workflow

import agentErrors "github.com/kart-io/goagent/errors"

var (
	// ErrApprovalMismatch reports that an approval decision does not match the waiting node.
	ErrApprovalMismatch = agentErrors.New(agentErrors.KindConflict, "approval does not match waiting node")
	// ErrWorkflowMaxSteps reports that the graph exceeded its maximum step count.
	ErrWorkflowMaxSteps = agentErrors.New(agentErrors.KindRateLimited, "workflow maximum steps exceeded")
	// ErrInterruptAnswered reports that an interrupt wait has already been answered.
	ErrInterruptAnswered = agentErrors.New(agentErrors.KindConflict, "中断已回应")
	// ErrBranchCanceled reports that a parallel branch was canceled after the node outcome settled.
	ErrBranchCanceled = agentErrors.New(agentErrors.KindCanceled, "并行结果已定，分支被取消")
)
