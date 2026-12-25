package builder

import (
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

// validateLoopCapabilities 在初始化或访问宿主资源前拒绝会被执行模式忽略的配置。
// 零工具纯对话与有工具循环共用同一执行路径；只有依赖 ToolStreamClient 类型签名的扩展点要求原生工具流客户端。
func (b *specBuilder) validateLoopCapabilities() error {
	if _, ok := b.llmClient.(llm.ToolStreamClient); ok {
		return nil
	}
	if len(b.config.RequestHooks) > 0 {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "RequestHook需要ToolStreamClient")
	}
	return nil
}
