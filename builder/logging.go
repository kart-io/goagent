package builder

import (
	"context"

	"github.com/kart-io/goagent/core/logging"
	"github.com/kart-io/goagent/core/observe"
)

type loggerBoundKey struct{}

// bindLogger 在本次执行的 ctx 上追加日志观察者；外层已绑定时不重复，避免嵌套 Agent 的事件记两遍。
func (a *ConfigurableAgent) bindLogger(ctx context.Context) context.Context {
	if a.config.Logger == nil || ctx.Value(loggerBoundKey{}) != nil {
		return ctx
	}
	ctx = observe.AddObserver(ctx, observe.NewLogObserver(a.config.Logger))
	return context.WithValue(ctx, loggerBoundKey{}, true)
}

// verboseLog 让 Identity.Verbose 的请求/响应日志写入 Builder 的 Logger。
func verboseLog(l logging.Logger) func(string) {
	l = logging.OrDefault(l)
	return func(msg string) { l.InfoContext(context.Background(), msg) }
}
