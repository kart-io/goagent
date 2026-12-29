package builder

import (
	"context"
	"slices"
	"time"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/budget"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

type persistTimeoutKey struct{}

// persistTimeoutFrom 返回本次执行的落盘时限；子 Agent 自己的 beginExecution 会覆盖它。
func persistTimeoutFrom(ctx context.Context) time.Duration {
	if d, ok := ctx.Value(persistTimeoutKey{}).(time.Duration); ok && d > 0 {
		return d
	}
	return constants.DefaultInboxWriteTimeout
}

// sessionSource 记录 boundSession 的来历，决定成员经委派执行时用自己的会话还是委派生成的默认会话。
type sessionSource uint8

const (
	// sessionDefault：未声明会话，取自首次执行或委派生成的默认值。
	sessionDefault sessionSource = iota
	// sessionInherited：取自构建 ctx 中宿主绑定的会话。
	sessionInherited
	// sessionDeclared：Identity.SessionID 显式声明。
	sessionDeclared
)

// delegatedSession 返回经委派执行时应使用的会话：成员自己声明或绑定的会话优先。
// 用委派方的 ctx 构建的成员只是恰好继承了委派方的会话，不算声明，改用默认会话。
func (a *ConfigurableAgent) delegatedSession(ctx context.Context) string {
	switch {
	case a.sessionFrom == sessionInherited && slices.Contains(execscope.ParentSessions(ctx), a.boundSession):
		a.boundSession, a.sessionFrom = "", sessionDefault
	case a.sessionFrom != sessionDefault:
		return a.boundSession
	}
	return a.sessionLogID(ctx)
}

// beginExecution protects a whole session turn, including middleware and
// hooks. A ConfigurableAgent instance is bound to a single session for life
// and rejects concurrent calls immediately instead of queueing.
func (a *ConfigurableAgent) beginExecution(ctx context.Context) (context.Context, func(), error) {
	var cancel context.CancelFunc
	if a.config.Timeout > 0 {
		ctx, cancel = context.WithTimeout(ctx, a.config.Timeout)
	} else {
		ctx, cancel = context.WithCancel(ctx)
	}
	ctx = context.WithValue(ctx, persistTimeoutKey{}, a.config.persistTimeout())
	if controller, ok := budget.FromContext(ctx); ok {
		parentCancel := cancel
		var rootCancel context.CancelFunc
		ctx, rootCancel = budget.Bind(ctx, controller)
		cancel = func() { rootCancel(); parentCancel() }
	}
	if err := ctx.Err(); err != nil {
		cancel()
		return ctx, nil, err
	}
	if err := a.checkBounded(ctx); err != nil {
		cancel()
		return ctx, nil, err
	}
	select {
	case a.executionGate <- struct{}{}:
		if err := ctx.Err(); err != nil {
			<-a.executionGate
			cancel()
			return ctx, nil, err
		}
	default:
		cancel()
		return ctx, nil, agentErrors.Newf(agentErrors.KindConflict, "Agent 实例正在执行中，不能并发复用（并发请创建独立实例）")
	}
	sessionID := a.sessionLogID(ctx)
	if execscope.SessionPending(ctx) {
		sessionID = a.delegatedSession(ctx)
	}
	if a.boundSession == "" {
		a.boundSession = sessionID
	} else if a.boundSession != sessionID {
		<-a.executionGate
		cancel()
		return ctx, nil, agentErrors.Newf(agentErrors.KindConflict, "Agent 实例已绑定会话 %q，不能切换到会话 %q（跨会话请创建独立实例）", a.boundSession, sessionID)
	}
	return execscope.ClaimSession(ctx, sessionID), func() { cancel(); <-a.executionGate }, nil
}

// checkBounded 要求无任何上限的回合显式声明：限额由调用方配置，三者皆缺时模型反复调用工具不会被任何机制终止。
// 无工具的回合只发一次模型请求，不在此列。
func (a *ConfigurableAgent) checkBounded(ctx context.Context) error {
	if len(a.tools) == 0 || a.config.Unbounded || a.config.MaxIterations > 0 {
		return nil
	}
	if _, ok := ctx.Deadline(); ok {
		return nil
	}
	if c, ok := budget.FromContext(ctx); ok && c.Bounded() {
		return nil
	}
	return agentErrors.Newf(agentErrors.KindInvalidConfig, "Agent 回合没有任何上限：请设置 MaxIterations 或 Timeout，让 ctx 带截止时间或设了限额的预算，或显式设置 LoopConfig.Unbounded")
}
