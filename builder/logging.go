package builder

import (
	"context"

	"github.com/kart-io/goagent/core/observe"
)

// bindLogger 在本次执行的 ctx 上追加日志观察者；外层（如 execution.Scope 或外层 Agent）已绑定时不重复，避免事件记两遍。
func (a *ConfigurableAgent) bindLogger(ctx context.Context) context.Context {
	return observe.AddLogObserver(ctx, a.config.Logger)
}
