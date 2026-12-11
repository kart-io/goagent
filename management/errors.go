package management

import agentErrors "github.com/kart-io/goagent/errors"

var (
	ErrManagementNotFound         = agentErrors.New(agentErrors.KindNotFound, "资源不存在")
	ErrManagementConflict         = agentErrors.New(agentErrors.KindConflict, "资源状态或幂等内容冲突")
	ErrManagementInvalid          = agentErrors.New(agentErrors.KindInvalidInput, "请求参数无效")
	ErrManagementUnauthenticated  = agentErrors.New(agentErrors.KindPermissionDenied, "需要可信身份")
	ErrManagementForbidden        = agentErrors.New(agentErrors.KindPermissionDenied, "没有操作权限")
	ErrManagementUnsupported      = agentErrors.New(agentErrors.KindInternal, "不支持所需能力")
	ErrManagementUnavailable      = agentErrors.New(agentErrors.KindUnavailable, "依赖暂不可用")
	ErrManagementApprovalRequired = agentErrors.New(agentErrors.KindRejected, "审批等待必须通过审批决定处理")
	ErrManagementBusy             = agentErrors.New(agentErrors.KindUnavailable, "容量已满")
	ErrManagementActorBusy        = agentErrors.New(agentErrors.KindUnavailable, "该调用者的未完成任务已达上限")
	ErrManagementOwner            = agentErrors.New(agentErrors.KindConflict, "执行宿主已被占用")
	ErrManagementAgentDisabled    = agentErrors.New(agentErrors.KindRejected, "Agent已停用，命令等待重新启用")
	ErrManagementUsageMissing     = agentErrors.New(agentErrors.KindNotFound, "该运行尚无持久用量证据")
)
