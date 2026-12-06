package builder

import (
	"fmt"
	"time"

	"github.com/kart-io/goagent/core/middleware"
	agentErrors "github.com/kart-io/goagent/errors"
)

// 预设配置函数
// 本文件包含 Spec 的常用场景预设配置函数

// ConfigureForRAG adds common RAG (retrieval-augmented generation) components to spec.
func ConfigureForRAG(spec Spec) Spec {
	spec.Middleware = append(spec.Middleware, middleware.NewTimingMiddleware())
	spec.Config.MaxTokens = 3000
	spec.Config.Temperature = 0.3
	spec.Config.TemperatureSet = true
	return spec
}

// ConfigureForChatbot adds common chatbot components to spec.
func ConfigureForChatbot(spec Spec) Spec {
	spec.Middleware = append(spec.Middleware,
		middleware.NewRateLimiterMiddleware(20, time.Minute),
		middleware.NewValidationMiddleware(
			func(req *middleware.MiddlewareRequest) error {
				if len(fmt.Sprintf("%v", req.Input)) > 1000 {
					return agentErrors.Newf(agentErrors.KindInvalidInput, "%s: %s: %s", "chatbot", "message", "message too long")
				}
				return nil
			},
		),
	)
	spec.Config.Temperature = 0.8
	spec.Config.TemperatureSet = true
	return spec
}

// ConfigureForAnalysis adds components for data analysis tasks to spec.
func ConfigureForAnalysis(spec Spec) Spec {
	spec.Middleware = append(spec.Middleware,
		middleware.NewTimingMiddleware(),
		middleware.NewTransformMiddleware(
			nil,
			func(output interface{}) (interface{}, error) {
				return map[string]interface{}{
					"analysis": output,
					// wallclock: TransformMiddleware 回调不接收 context。
					"timestamp": time.Now(),
				}, nil
			},
		),
	)
	spec.Config.Temperature = 0.1
	spec.Config.TemperatureSet = true
	spec.Config.MaxIterations = 20
	return spec
}
