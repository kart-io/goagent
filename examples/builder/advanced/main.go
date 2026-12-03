// Advanced API 示例
// 展示 Builder API 的 Advanced 层级（30+ 个方法，覆盖 100% 使用场景）
//
// 本示例演示：
// 1. 带自定义状态的 Agent（泛型）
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
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/middleware"
	"github.com/kart-io/goagent/core/session"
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

	// 示例 1: 带自定义状态的 Agent
	example1AgentWithCustomState(apiKey, providerName)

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

// CustomState 自定义状态类型
// 在标准 AgentState 基础上扩展业务字段
type CustomState struct {
	*core.AgentState
	UserProfile     map[string]interface{} // 用户画像
	BusinessContext map[string]string      // 业务上下文
	RequestCount    int                    // 请求计数
}

// 示例 1: 带自定义状态的 Agent
//
// 使用的方法：
// - Simple API: WithSystemPrompt, WithTools
// - Advanced API: WithState (泛型)
func example1AgentWithCustomState(apiKey, providerName string) {
	fmt.Println("--- 示例 1: 带自定义状态的 Agent ---")

	// 创建 LLM 客户端
	llmClient, err := createLLMClient(apiKey, providerName)
	if err != nil {
		log.Fatalf("创建 %s 客户端失败: %v", providerName, err)
	}

	// 创建自定义状态实例
	customState := &CustomState{
		AgentState: core.NewAgentState(),
		UserProfile: map[string]interface{}{
			"user_id":   "user-123",
			"user_name": "张三",
			"vip_level": 3,
		},
		BusinessContext: map[string]string{
			"tenant_id": "tenant-001",
			"region":    "cn-beijing",
		},
		RequestCount: 0,
	}

	// 创建工具
	calculator := createCalculatorTool()

	// 使用泛型 AgentBuilder 配置自定义状态
	agent, err := builder.NewAgentBuilder[*CustomState](llmClient).WithMaxIterations(10).WithTimeout(5 * time.Minute).
		// Simple API
		WithSystemPrompt("你是一个企业级助手").
		WithTools(calculator).

		// Advanced API - 自定义状态
		WithState(customState).
		Build()
	if err != nil {
		log.Fatalf("创建 Agent 失败: %v", err)
	}

	// 执行 Agent
	result, err := agent.AsRunnable().Invoke(context.Background(), "帮我处理 VIP 用户请求：计算 100 + 200")
	if err != nil {
		log.Printf("执行失败: %v", err)
	} else {
		fmt.Printf("结果: %v\n", result.Result)
		fmt.Printf("用户信息: %v\n", customState.UserProfile)
		fmt.Printf("请求次数: %d\n", customState.RequestCount+1)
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
	agent, err := builder.NewSimpleBuilder(llmClient).WithMaxIterations(10).WithTimeout(5*time.Minute).
		// Simple API
		WithSystemPrompt("你是一个高性能助手").
		WithTools(calculator).

		// Advanced API - 中间件
		WithMiddleware(
			middleware.NewLoggingMiddleware(func(msg string) { fmt.Println("  " + msg) }),
			middleware.NewRateLimiterMiddleware(10, time.Minute),
		).
		WithModelCache(builder.ModelCache{
			// 条目有效期取下面的 TTL；NewSimpleCache 的参数只是未指定 TTL 时的默认值，并决定后台清理周期（其一半）
			Cache: cache.NewSimpleCache(5 * time.Minute),
			TTL:   5 * time.Minute,
			// 取不到用户 ID 时不缓存，避免不同用户互相命中
			Scope: func(ctx context.Context) (string, bool) {
				id, ok := ctx.Value(exampleUserKey{}).(string)
				return id, ok && id != ""
			},
			// 示例密钥；生产环境应从密钥管理系统读取，不得写进代码
			TagKey: []byte("example-tag-key-32-bytes-long!!!"),
		}).
		Build()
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
	agent, err := builder.NewSimpleBuilder(llmClient).WithMaxIterations(10).WithTimeout(5 * time.Minute).
		// Simple API
		WithSystemPrompt("你是一个有记忆的助手，请记住用户告诉你的所有信息。").
		WithTools(calculator).

		// Core API - 对话记忆
		WithSessionLog(sessions).    // 历史来自会话日志
		WithCompaction(compaction).  // 超长时压缩较早的消息
		WithMaxRequestRecoveries(3). // 请求超出上下文时允许压缩后重试

		// Advanced API - 会话管理
		WithSessionID(sessionID). // 设置会话 ID

		Build()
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

	// 创建自定义状态
	customState := &CustomState{
		AgentState: core.NewAgentState(),
		UserProfile: map[string]interface{}{
			"org_id":    "org-001",
			"user_role": "admin",
		},
		BusinessContext: map[string]string{
			"environment": "production",
			"data_center": "us-west-2",
		},
	}

	// 创建工具
	calculator := createCalculatorTool()

	// 创建回调
	metricsCallback := &enterpriseCallbackImpl{
		BaseCallback: core.NewBaseCallback(),
	}

	// 完整的企业级配置
	agent, err := builder.NewAgentBuilder[*CustomState](llmClient).WithMaxIterations(10).WithTimeout(5*time.Minute).
		// ========== Simple API ==========
		WithSystemPrompt("你是一个企业级智能助手，为组织提供专业服务").
		WithTools(calculator).
		WithMaxIterations(30). // 允许更多推理步骤
		WithTemperature(0.5).  // 平衡创造性和精确性

		// ========== Core API ==========
		WithTimeout(10*time.Minute).    // 更长的超时时间
		WithMaxTokens(5000).            // 更多 token 预算
		WithCallbacks(metricsCallback). // 监控指标
		WithVerbose(false).             // 生产环境关闭详细日志

		// ========== Advanced API ==========
		WithState(customState).                    // 自定义状态
		WithSessionID("enterprise-session-001").   // 会话管理
		WithMetadata("tenant_id", "tenant-001").   // 租户信息
		WithMetadata("region", "us-west-2").       // 区域信息
		WithMetadata("environment", "production"). // 环境标识

		Build()
	if err != nil {
		log.Fatalf("创建企业级 Agent 失败: %v", err)
	}

	// 执行企业级任务
	ctx := context.Background()
	fmt.Println("执行企业级任务...")

	result, err := agent.AsRunnable().Invoke(ctx, "分析销售数据：计算 1000 乘以 1.2")
	if err != nil {
		log.Printf("执行失败: %v", err)
	} else {
		fmt.Printf("任务结果: %v\n", result.Result)
	}

	// 打印企业级指标
	fmt.Println("\n企业级指标:")
	fmt.Printf("- 总请求数: %d\n", metricsCallback.requestCount)
	fmt.Printf("- 平均延迟: %v\n", metricsCallback.avgLatency)
	fmt.Printf("- 错误率: %.2f%%\n", metricsCallback.errorRate*100)
	fmt.Printf("- 组织 ID: %v\n", customState.UserProfile["org_id"])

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

// enterpriseCallbackImpl 企业级回调实现
type enterpriseCallbackImpl struct {
	*core.BaseCallback
	requestCount int
	avgLatency   time.Duration
	errorRate    float64
	startTime    time.Time
}

func (e *enterpriseCallbackImpl) OnLLMStart(ctx context.Context, prompts []string, model string) error {
	e.requestCount++
	e.startTime = time.Now()
	return nil
}

func (e *enterpriseCallbackImpl) OnLLMEnd(ctx context.Context, output string, tokenUsage int) error {
	latency := time.Since(e.startTime)
	e.avgLatency = (e.avgLatency + latency) / 2
	return nil
}

func (e *enterpriseCallbackImpl) OnError(ctx context.Context, err error) error {
	if e.requestCount > 0 {
		e.errorRate = float64(1) / float64(e.requestCount)
	}
	return nil
}

// 示例 5: 输出格式控制（结合企业级配置）
//
// 使用的方法：
// - Simple API: WithSystemPrompt, WithOutputFormat, WithCustomOutputFormat
// - Core API: WithTimeout, WithMaxTokens, WithCallbacks
// - Advanced API: WithState (泛型), WithMetadata, WithSessionID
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

	// 5.1 JSON 格式 + 自定义状态（适合数据处理管道）
	fmt.Println("\n5.1 JSON 格式 + 自定义状态:")

	// 创建自定义状态用于跟踪处理信息
	customState := &CustomState{
		AgentState: core.NewAgentState(),
		UserProfile: map[string]interface{}{
			"data_type": "order",
			"version":   "v1",
		},
		BusinessContext: map[string]string{
			"pipeline": "data-extraction",
		},
	}

	agent1, err := builder.NewAgentBuilder[*CustomState](llmClient).WithMaxIterations(10).WithTimeout(5*time.Minute).
		WithSystemPrompt("你是一个数据提取助手，专门从文本中提取结构化数据").
		WithOutputFormat(builder.OutputFormatJSON).
		// Advanced API
		WithState(customState).
		WithMetadata("output_schema", "order").
		WithSessionID("data-pipeline-001").
		Build()
	if err != nil {
		log.Printf("创建 Agent 失败: %v", err)
	} else {
		result, _ := agent1.AsRunnable().Invoke(ctx, "从以下文本提取订单信息：客户张三在2024年1月15日下单购买了iPhone 15，数量2台，总价15999元")
		fmt.Printf("输出: %v\n", result.Result)
		fmt.Printf("状态元数据: %v\n", customState.BusinessContext)
	}

	// 5.2 自定义格式 + 监控回调（适合生产环境）
	fmt.Println("\n5.2 自定义格式 + 监控回调:")

	// 创建监控回调
	monitorCallback := &enterpriseCallbackImpl{
		BaseCallback: core.NewBaseCallback(),
	}

	agent2, err := builder.NewSimpleBuilder(llmClient).WithMaxIterations(10).WithTimeout(5*time.Minute).
		WithSystemPrompt("你是一个报告生成助手").
		WithCustomOutputFormat("请按以下企业报告格式回复：\n=== 报告标题 ===\n【摘要】\n【详细分析】\n【结论与建议】\n【风险提示】").
		// Core API
		WithCallbacks(monitorCallback).
		WithTimeout(2*time.Minute).
		WithMaxTokens(3000).
		// Advanced API
		WithMetadata("report_type", "analysis").
		WithMetadata("department", "engineering").
		Build()
	if err != nil {
		log.Printf("创建 Agent 失败: %v", err)
	} else {
		result, _ := agent2.AsRunnable().Invoke(ctx, "分析 Go 语言在微服务架构中的应用现状")
		fmt.Printf("输出:\n%v\n", result.Result)
		fmt.Printf("监控指标 - 请求数: %d, 平均延迟: %v\n", monitorCallback.requestCount, monitorCallback.avgLatency)
	}

	// 5.3 多格式支持 + 完整企业配置
	fmt.Println("\n5.3 多格式支持演示（Markdown 格式 + 企业配置）:")

	agent3, err := builder.NewSimpleBuilder(llmClient).WithMaxIterations(10).WithTimeout(5*time.Minute).
		WithSystemPrompt("你是一个技术文档助手").
		WithOutputFormat(builder.OutputFormatMarkdown).
		// Core API
		WithTimeout(90*time.Second).
		WithMaxTokens(2000).
		// Advanced API
		WithSessionID("doc-gen-001").
		WithMetadata("doc_type", "technical").
		WithMetadata("format", "markdown").
		Build()
	if err != nil {
		log.Printf("创建 Agent 失败: %v", err)
	} else {
		result, _ := agent3.AsRunnable().Invoke(ctx, "写一个简短的 Go HTTP 服务器示例，包含路由和错误处理")
		fmt.Printf("输出:\n%v\n", result.Result)
	}

	fmt.Println()
}
