// Advanced API 示例
// 展示 Builder API 的 Advanced 层级（30+ 个方法，覆盖 100% 使用场景）
//
// 本示例演示：
// 1. 带目标锚点状态的 Agent（UnifiedState）
// 2. 带中间件与模型调用缓存的 Agent（限流、日志、缓存）
// 3. 带对话记忆的会话管理 Agent（多轮对话 + SessionID）
// 4. 带元数据和遥测的 Agent（企业级监控）
// 5. 输出格式控制（结合企业级配置）
package main

import (
	"context"
	"fmt"
	"log"
	"os"
	"strings"
	"time"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/cache"
	"github.com/kart-io/goagent/core/middleware"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/providers"
	"github.com/kart-io/goagent/tools"
)

// exampleUserKey 是示例中携带用户 ID 的 ctx 键，实际应由认证中间件写入。
type exampleUserKey struct{}

func main() {
	fmt.Println("=== Builder API - Advanced 层级示例 ===")

	// 检查 API Key
	deepseekKey := os.Getenv("DEEPSEEK_API_KEY")
	kimiKey := os.Getenv("KIMI_API_KEY")

	if deepseekKey == "" && kimiKey == "" {
		fmt.Println("⚠️  警告：未设置 DEEPSEEK_API_KEY 或 KIMI_API_KEY 环境变量")
		fmt.Println("\n配置步骤：")
		fmt.Println("  1. 获取 API Key：")
		fmt.Println("     - DeepSeek: https://platform.deepseek.com/")
		fmt.Println("     - Kimi: https://platform.moonshot.cn/")
		fmt.Println("  2. 设置环境变量：")
		fmt.Println("     export DEEPSEEK_API_KEY=your-deepseek-key")
		fmt.Println("     或")
		fmt.Println("     export KIMI_API_KEY=your-kimi-key")
		return
	}

	// 优先使用 DeepSeek
	var apiKey string
	var providerName string
	if deepseekKey != "" {
		apiKey = deepseekKey
		providerName = "DeepSeek"
	} else {
		apiKey = kimiKey
		providerName = "Kimi"
	}

	fmt.Printf("使用 LLM 提供商: %s\n\n", providerName)

	// 示例 1: 带目标锚点状态的 Agent
	example1AgentWithGoalState(apiKey, providerName)

	// 示例 2: 带中间件的 Agent
	example2AgentWithMiddleware(apiKey, providerName)

	// 示例 3: 带会话管理的 Agent
	example3AgentWithSessionManagement(apiKey, providerName)

	// 示例 4: 完整的企业级配置
	example4EnterpriseAgent(apiKey, providerName)

	// 示例 5: 输出格式控制（结合企业级配置）
	example5OutputFormatEnterprise(apiKey, providerName)

	fmt.Println("\n✨ 所有示例完成！")
}

// createLLMClient 创建 LLM 客户端
func createLLMClient(apiKey, providerName string) (llm.Client, error) {
	if providerName == "DeepSeek" {
		return providers.NewDeepSeekWithOptions(
			llm.WithAPIKey(apiKey),
			llm.WithModel("deepseek-chat"),
			llm.WithTemperature(0.7),
			llm.WithMaxTokens(2000),
			llm.WithTimeout(60*time.Second),
		)
	}
	// Kimi
	return providers.NewKimiWithOptions(
		llm.WithAPIKey(apiKey),
		llm.WithModel("moonshot-v1-8k"),
		llm.WithTemperature(0.7),
		llm.WithMaxTokens(2000),
		llm.WithTimeout(60*time.Second),
	)
}

// 示例 1: 带目标锚点状态的 Agent
//
// 使用的方法：
// - Simple API: WithSystemPrompt, WithTools
// - Advanced API: WithState（UnifiedState 承载目标锚点与机械状态），WithMetadata（业务上下文）
func example1AgentWithGoalState(apiKey, providerName string) {
	fmt.Println("--- 示例 1: 带目标锚点状态的 Agent ---")

	// 创建 LLM 客户端
	llmClient, err := createLLMClient(apiKey, providerName)
	if err != nil {
		log.Fatalf("创建 %s 客户端失败: %v", providerName, err)
	}

	// 目标锚点由宿主提供；工具结果写入的机械状态单元随状态保存
	goalState := state.NewUnifiedState(state.GoalAnchor{
		GoalID:          "vip-request-001",
		Objective:       "处理 VIP 用户的计算请求",
		HardConstraints: []string{"只使用 calculator 工具计算"},
	})

	// 创建工具
	calculator := createCalculatorTool()

	agent, err := builder.Build(context.Background(), builder.Spec{Client: llmClient, SystemPrompt: "你是一个企业级助手", State: goalState, Tools: []interfaces.Tool{calculator}, Metadata: map[string]any{"user_id": "user-123", "tenant_id": "tenant-001"}, Loop: builder.LoopConfig{MaxIterations: 10, Timeout: 5 * time.Minute}})
	if err != nil {
		log.Fatalf("创建 Agent 失败: %v", err)
	}

	// 执行 Agent
	result, err := agent.AsRunnable().Invoke(context.Background(), "帮我处理 VIP 用户请求：计算 100 + 200")
	if err != nil {
		log.Printf("执行失败: %v", err)
	} else {
		fmt.Printf("结果: %v\n", result.Result)
		fmt.Printf("目标: %s\n", goalState.Anchor().Objective)
		fmt.Printf("机械状态单元数: %d\n", len(goalState.Mechanical.Snapshot()))
	}

	fmt.Println()
}

// 示例 2: 带中间件与模型调用缓存的 Agent
//
// 使用的方法：
// - Simple API: WithSystemPrompt, WithTools
// - Advanced API: WithMiddleware, WithModelCache
func example2AgentWithMiddleware(apiKey, providerName string) {
	fmt.Println("--- 示例 2: 带中间件与模型调用缓存的 Agent ---")

	// 创建 LLM 客户端
	llmClient, err := createLLMClient(apiKey, providerName)
	if err != nil {
		log.Fatalf("创建 %s 客户端失败: %v", providerName, err)
	}

	// 创建工具
	calculator := createCalculatorTool()

	// 中间件包裹每次 Execute 调用，提供日志、限流等横切能力；模型调用缓存按隔离身份命中
	fmt.Println("注册中间件: 日志、限流（每分钟 10 次）；模型调用缓存（TTL 5 分钟）")

	// 配置 Agent
	agent, err := builder.Build(context.Background(), builder.Spec{Client: llmClient, SystemPrompt: "你是一个高性能助手", Tools: []interfaces.Tool{calculator}, Middleware: []middleware.Middleware{middleware.NewLoggingMiddleware(func(msg string) { fmt.Println("  " + msg) }), middleware.NewRateLimiterMiddleware(10, time.Minute)}, Loop: builder.LoopConfig{MaxIterations: 10, Timeout: 5 * time.Minute}, Model: builder.ModelConfig{ModelCache: &builder.ModelCache{
		Cache: cache.NewSimpleCache(5 * time.Minute),
		TTL:   5 * time.Minute,

		Scope: func(ctx context.Context) (string, bool) {
			id, ok := ctx.Value(exampleUserKey{}).(string)
			return id, ok && id != ""
		},

		TagKey: []byte("example-tag-key-32-bytes-long!!!"),
	}}})
	if err != nil {
		log.Fatalf("创建 Agent 失败: %v", err)
	}

	// 使用 Agent 执行任务
	result, err := agent.AsRunnable().Invoke(context.WithValue(context.Background(), exampleUserKey{}, "demo-user"), "计算 10 + 20")

	if err != nil {
		log.Printf("执行失败: %v", err)
	} else {
		fmt.Printf("结果: %v\n", result.Result)
	}

	fmt.Println()
}

// 示例 3: 带对话记忆的会话管理 Agent
//
// 使用的方法：
// - Simple API: WithSystemPrompt, WithTools
// - Core API: WithSessionLog
// - Advanced API: WithSessionID
//
// 本示例演示如何结合对话记忆和会话管理实现有状态的多轮对话。
// Agent 会记住之前的对话内容，对话历史按会话 ID 保存在记忆管理器中。
func example3AgentWithSessionManagement(apiKey, providerName string) {
	fmt.Println("--- 示例 3: 带对话记忆的会话管理 Agent ---")

	// 创建 LLM 客户端
	llmClient, err := createLLMClient(apiKey, providerName)
	if err != nil {
		log.Fatalf("创建 %s 客户端失败: %v", providerName, err)
	}

	// 会话日志保存多轮对话；生产环境用 session.NewFileStore 或数据库实现
	sessions := session.NewMemoryStore()
	// 对话超过阈值时把较早的消息压缩成摘要，原文仍在会话日志中
	compaction, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{MaxTokens: 8000, Model: llmClient})
	if err != nil {
		log.Fatalf("创建压缩组件失败: %v", err)
	}

	// 创建工具
	calculator := createCalculatorTool()

	// 生成唯一会话 ID
	sessionID := fmt.Sprintf("session-%d", time.Now().Unix())

	// 配置带对话记忆和会话管理的 Agent
	agent, err := builder.Build(context.Background(), builder.Spec{Client: llmClient, SystemPrompt: "你是一个有记忆的助手，请记住用户告诉你的所有信息。", Compaction: compaction, Tools: []interfaces.Tool{calculator}, Identity: builder.IdentityConfig{SessionID: sessionID}, Loop: builder.LoopConfig{MaxIterations: 10, Timeout: 5 * time.Minute, MaxRequestRecoveries: 3}, Context: builder.ContextConfig{SessionLog: sessions}})
	if err != nil {
		log.Fatalf("创建 Agent 失败: %v", err)
	}

	// 模拟多次会话交互
	fmt.Printf("会话 ID: %s\n", sessionID)
	ctx := context.Background()

	// 第一次交互：告诉 Agent 用户信息
	fmt.Println("\n第一次交互:")
	fmt.Println("用户: 我的用户 ID 是 12345，我是一名软件工程师")
	result1, _ := agent.AsRunnable().Invoke(ctx, "我的用户 ID 是 12345，我是一名软件工程师")
	fmt.Printf("Agent: %v\n", result1.Result)

	// 第二次交互：测试 Agent 是否记住了用户信息
	fmt.Println("\n第二次交互:")
	fmt.Println("用户: 你还记得我的用户 ID 吗？我的职业是什么？")
	result2, _ := agent.AsRunnable().Invoke(ctx, "你还记得我的用户 ID 吗？我的职业是什么？")
	fmt.Printf("Agent: %v\n", result2.Result)

	// 第三次交互：进行计算任务
	fmt.Println("\n第三次交互:")
	fmt.Println("用户: 帮我计算 100 + 200")
	result3, _ := agent.AsRunnable().Invoke(ctx, "帮我计算 100 + 200")
	fmt.Printf("Agent: %v\n", result3.Result)

	// 查看保存的对话历史
	fmt.Println("\n=== 对话历史记录 ===")
	events, _ := sessions.Read(ctx, sessionID, 0)
	history, _ := session.DeriveMessages(events)
	for i, conv := range history {
		role := map[string]string{"user": "用户", "assistant": "助手", "tool": "工具"}[conv.Role]
		content := conv.Content
		if len(content) > 60 {
			content = content[:60] + "..."
		}
		fmt.Printf("%d. [%s] %s\n", i+1, role, content)
	}

	fmt.Println()
}

// 示例 4: 完整的企业级配置
//
// 综合使用 Simple, Core, Advanced 所有层级的方法
func example4EnterpriseAgent(apiKey, providerName string) {
	fmt.Println("--- 示例 4: 完整的企业级配置 ---")

	// 创建 LLM 客户端
	llmClient, err := createLLMClient(apiKey, providerName)
	if err != nil {
		log.Fatalf("创建 %s 客户端失败: %v", providerName, err)
	}

	// 创建工具
	calculator := createCalculatorTool()

	// 创建企业级只读观测器
	metricsObserver := &enterpriseObserver{}

	// 完整的企业级配置
	agent, err := builder.Build(context.Background(), builder.Spec{Client: llmClient, SystemPrompt: "你是一个企业级智能助手，为组织提供专业服务", Tools: []interfaces.Tool{calculator}, Metadata: map[string]any{"tenant_id": "tenant-001", "region": "us-west-2", "environment": "production", "org_id": "org-001"}, Identity: builder.IdentityConfig{Verbose: false, SessionID: "enterprise-session-001"}, Loop: builder.LoopConfig{MaxIterations: 30, Timeout: 10 * time.Minute}, Model: builder.ModelConfig{Temperature: 0.5, TemperatureSet: true, MaxTokens: 5000}})
	if err != nil {
		log.Fatalf("创建企业级 Agent 失败: %v", err)
	}

	// 执行企业级任务
	ctx := observe.WithObserver(context.Background(), metricsObserver)
	fmt.Println("执行企业级任务...")

	result, err := agent.AsRunnable().Invoke(ctx, "分析销售数据：计算 1000 乘以 1.2")
	if err != nil {
		log.Printf("执行失败: %v", err)
	} else {
		fmt.Printf("任务结果: %v\n", result.Result)
	}

	// 打印企业级指标
	fmt.Println("\n企业级指标:")
	fmt.Printf("- 总请求数: %d\n", metricsObserver.requestCount)
	fmt.Printf("- 平均延迟: %v\n", metricsObserver.avgLatency)
	fmt.Printf("- 错误率: %.2f%%\n", metricsObserver.errorRate*100)
	fmt.Printf("- 组织 ID: %v\n", "org-001")

	fmt.Println()
}

// createCalculatorTool 创建计算器工具（使用 FunctionToolBuilder）
func createCalculatorTool() interfaces.Tool {
	tool, err := tools.NewFunctionToolBuilder("calculator").
		WithDescription("执行数学计算，支持基本的加减乘除运算。输入格式：'15 * 8'").
		WithArgsSchema(`{
			"type": "object",
			"properties": {
				"expression": {
					"type": "string",
					"description": "要计算的数学表达式，如 '15 * 8' 或 '123 + 456'"
				}
			},
			"required": ["expression"]
		}`).
		WithFunction(func(ctx context.Context, args map[string]interface{}) (interface{}, error) {
			expression, ok := args["expression"].(string)
			if !ok {
				return nil, fmt.Errorf("需要提供 expression 参数")
			}

			// 简化的计算器实现
			parts := strings.Fields(expression)
			if len(parts) == 3 {
				var num1, num2 float64
				var op string
				if _, err := fmt.Sscanf(parts[0], "%f", &num1); err != nil {
					return nil, fmt.Errorf("无效的第一个数字: %w", err)
				}
				op = parts[1]
				if _, err := fmt.Sscanf(parts[2], "%f", &num2); err != nil {
					return nil, fmt.Errorf("无效的第二个数字: %w", err)
				}

				var result float64
				switch op {
				case "+", "加":
					result = num1 + num2
				case "-", "减":
					result = num1 - num2
				case "*", "乘", "×":
					result = num1 * num2
				case "/", "除", "÷":
					if num2 == 0 {
						return nil, fmt.Errorf("除数不能为零")
					}
					result = num1 / num2
				default:
					return nil, fmt.Errorf("不支持的运算符: %s", op)
				}

				return map[string]interface{}{
					"expression": expression,
					"result":     result,
				}, nil
			}

			return nil, fmt.Errorf("无效的表达式格式")
		}).
		Build()
	if err != nil {
		panic(fmt.Sprintf("创建计算器工具失败: %v", err))
	}
	return tool
}

// enterpriseObserver 企业级只读观测实现
type enterpriseObserver struct {
	requestCount int
	errorCount   int
	avgLatency   time.Duration
	errorRate    float64
}

func (e *enterpriseObserver) Observe(_ context.Context, ev observe.Event) {
	switch ev.Type {
	case "model_start":
		e.requestCount++
	case "model_end":
		e.avgLatency = (e.avgLatency + ev.Duration) / 2
	case "model_error":
		e.errorCount++
		if e.requestCount > 0 {
			e.errorRate = float64(e.errorCount) / float64(e.requestCount)
		}
	}
}

// 示例 5: 输出格式控制（结合企业级配置）
//
// 使用的方法：
// - Simple API: WithSystemPrompt, WithOutputFormat, WithCustomOutputFormat
// - Core API: WithTimeout, WithMaxTokens, WithCallbacks
// - Advanced API: WithMetadata, WithSessionID
//
// 本示例展示如何将输出格式控制与 Advanced 层级的企业级功能结合使用
func example5OutputFormatEnterprise(apiKey, providerName string) {
	fmt.Println("--- 示例 5: 输出格式控制（结合企业级配置）---")

	// 创建 LLM 客户端
	llmClient, err := createLLMClient(apiKey, providerName)
	if err != nil {
		log.Fatalf("创建 %s 客户端失败: %v", providerName, err)
	}

	ctx := context.Background()

	// 5.1 JSON 格式 + 元数据（适合数据处理管道）
	fmt.Println("\n5.1 JSON 格式 + 元数据:")

	agent1, err := builder.Build(context.Background(), builder.Spec{Client: llmClient, SystemPrompt: "你是一个数据提取助手，专门从文本中提取结构化数据", Metadata: map[string]any{"pipeline": "data-extraction", "output_schema": "order"}, Identity: builder.IdentityConfig{SessionID: "data-pipeline-001"}, Loop: builder.LoopConfig{MaxIterations: 10, Timeout: 5 * time.Minute}, Output: builder.OutputConfig{OutputFormat: builder.OutputFormatJSON}})
	if err != nil {
		log.Printf("创建 Agent 失败: %v", err)
	} else {
		result, _ := agent1.AsRunnable().Invoke(ctx, "从以下文本提取订单信息：客户张三在2024年1月15日下单购买了iPhone 15，数量2台，总价15999元")
		fmt.Printf("输出: %v\n", result.Result)
	}

	// 5.2 自定义格式 + 观测器（适合生产环境）
	fmt.Println("\n5.2 自定义格式 + 观测器:")

	// 创建观测器
	monitorObserver := &enterpriseObserver{}

	agent2, err := builder.Build(context.Background(), builder.Spec{Client: llmClient, SystemPrompt: "你是一个报告生成助手", Metadata: map[string]any{"report_type": "analysis", "department": "engineering"}, Loop: builder.LoopConfig{MaxIterations: 10, Timeout: 2 * time.Minute}, Model: builder.ModelConfig{MaxTokens: 3000}, Output: builder.OutputConfig{OutputFormat: builder.OutputFormatCustom, CustomOutputPrompt: "请按以下企业报告格式回复：\n=== 报告标题 ===\n【摘要】\n【详细分析】\n【结论与建议】\n【风险提示】"}})
	if err != nil {
		log.Printf("创建 Agent 失败: %v", err)
	} else {
		result, _ := agent2.AsRunnable().Invoke(observe.WithObserver(ctx, monitorObserver), "分析 Go 语言在微服务架构中的应用现状")
		fmt.Printf("输出:\n%v\n", result.Result)
		fmt.Printf("监控指标 - 请求数: %d, 平均延迟: %v\n", monitorObserver.requestCount, monitorObserver.avgLatency)
	}

	// 5.3 多格式支持 + 完整企业配置
	fmt.Println("\n5.3 多格式支持演示（Markdown 格式 + 企业配置）:")

	agent3, err := builder.Build(context.Background(), builder.Spec{Client: llmClient, SystemPrompt: "你是一个技术文档助手", Metadata: map[string]any{"doc_type": "technical", "format": "markdown"}, Identity: builder.IdentityConfig{SessionID: "doc-gen-001"}, Loop: builder.LoopConfig{MaxIterations: 10, Timeout: 90 * time.Second}, Model: builder.ModelConfig{MaxTokens: 2000}, Output: builder.OutputConfig{OutputFormat: builder.OutputFormatMarkdown}})
	if err != nil {
		log.Printf("创建 Agent 失败: %v", err)
	} else {
		result, _ := agent3.AsRunnable().Invoke(ctx, "写一个简短的 Go HTTP 服务器示例，包含路由和错误处理")
		fmt.Printf("输出:\n%v\n", result.Result)
	}

	fmt.Println()
}
