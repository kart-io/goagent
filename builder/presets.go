package builder

import (
	"fmt"
	"slices"
	"time"

	"github.com/kart-io/goagent/core/middleware"
	agentErrors "github.com/kart-io/goagent/errors"
)

// 预设配置函数
// 本文件包含 Spec 的常用场景预设配置函数

// ConfigureForRAG adds common RAG (retrieval-augmented generation) components to spec.
func ConfigureForRAG(spec Spec) Spec {
	spec.Middleware = append(slices.Clone(spec.Middleware), middleware.NewTimingMiddleware())
	spec.Model.MaxTokens = 3000
	spec.Model.Temperature = 0.3
	spec.Model.TemperatureSet = true
	return spec
}

// ConfigureForChatbot adds common chatbot components to spec.
func ConfigureForChatbot(spec Spec) Spec {
	spec.Middleware = append(slices.Clone(spec.Middleware),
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
	spec.Model.Temperature = 0.8
	spec.Model.TemperatureSet = true
	return spec
}

// ConfigureForAnalysis adds components for data analysis tasks to spec.
func ConfigureForAnalysis(spec Spec) Spec {
	spec.Middleware = append(slices.Clone(spec.Middleware),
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
	spec.Model.Temperature = 0.1
	spec.Model.TemperatureSet = true
	spec.Loop.MaxIterations = 20
	return spec
}
