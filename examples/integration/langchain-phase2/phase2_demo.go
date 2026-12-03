package main

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/cache"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/middleware"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/store/memory"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

func main() {
	fmt.Println("╔════════════════════════════════════════════════════════════╗")
	fmt.Println("║  LangChain-Inspired Phase 2: Middleware System            ║")
	fmt.Println("║  Demonstrating Request/Response Interceptors              ║")
	fmt.Println("╚════════════════════════════════════════════════════════════╝")
	fmt.Println()

	// 1. Basic Middleware Chain
	fmt.Println("1. Basic Middleware Chain")
	fmt.Println("-------------------------")
	basicMiddlewareDemo()

	// 2. Dynamic Prompt Middleware
	fmt.Println("\n2. Dynamic Prompt Middleware")
	fmt.Println("----------------------------")
	dynamicPromptDemo()

	// 3. Tool Filter (builder.WithToolFilter)
	fmt.Println("\n3. Tool Filter (builder.WithToolFilter)")
	fmt.Println("---------------------------------------")
	toolSelectorDemo()

	// 4. Rate Limiter Middleware
	fmt.Println("\n4. Rate Limiter Middleware")
	fmt.Println("--------------------------")
	rateLimiterDemo()

	// 5. Complete Agent with Middleware Stack
	fmt.Println("\n5. Complete Agent with Middleware Stack")
	fmt.Println("----------------------------------------")
	completeAgentDemo()

	fmt.Println("\n╔════════════════════════════════════════════════════════════╗")
	fmt.Println("║  All Middleware Examples Completed Successfully! 🎉        ║")
	fmt.Println("╚════════════════════════════════════════════════════════════╝")
}

// basicMiddlewareDemo demonstrates basic middleware chain execution
func basicMiddlewareDemo() {
	// Create main handler (simulates LLM call)
	handler := func(ctx context.Context, req *middleware.MiddlewareRequest) (*middleware.MiddlewareResponse, error) {
		fmt.Printf("  [Handler] Processing: %v\n", req.Input)
		time.Sleep(100 * time.Millisecond) // Simulate processing

		return &middleware.MiddlewareResponse{
			Output:   fmt.Sprintf("Processed: %v", req.Input),
			State:    req.State,
			Metadata: req.Metadata,
		}, nil
	}

	// Create middleware chain
	chain := middleware.NewMiddlewareChain(handler)

	// Add logging middleware
	chain.Use(middleware.NewLoggingMiddleware(func(msg string) {
		fmt.Printf("  [LOG] %s\n", msg)
	}))

	// Add timing middleware
	chain.Use(middleware.NewTimingMiddleware())

	// Execute request
	state := core.NewAgentState()
	state.Set("user", "Alice")

	request := &middleware.MiddlewareRequest{
		Input:     "What is Kubernetes?",
		State:     state,
		Metadata:  make(map[string]interface{}),
		Timestamp: time.Now(),
	}

	fmt.Println("  Request:")
	resp, err := chain.Execute(context.Background(), request)
	if err != nil {
		fmt.Printf("  Error: %v\n", err)
		return
	}
	fmt.Printf("  Response: %v\n", resp.Output)
	fmt.Printf("  Duration: %v\n", resp.Duration)

	// 响应缓存已移出中间件链：模型调用缓存通过 builder.WithModelCache 启用
	mc := exampleModelCache()
	fmt.Printf("\n  模型调用缓存配置示例：TTL=%v，标签密钥 %d 字节\n", mc.TTL, len(mc.TagKey))
}

// exampleUserKey 是示例中携带用户 ID 的 ctx 键，实际应由认证中间件写入。
type exampleUserKey struct{}

// exampleModelCache 返回可传给 builder.WithModelCache 的示例配置。
func exampleModelCache() builder.ModelCache {
	return builder.ModelCache{
		Cache: cache.NewSimpleCache(5 * time.Minute),
		TTL:   5 * time.Minute,
		// 取不到用户 ID 时不缓存，避免不同用户互相命中
		Scope: func(ctx context.Context) (string, bool) {
			id, ok := ctx.Value(exampleUserKey{}).(string)
			return id, ok && id != ""
		},
		// 示例密钥；生产环境应从密钥管理系统读取，不得写进代码
		TagKey: []byte("example-tag-key-32-bytes-long!!!"),
	}
}

// dynamicPromptDemo demonstrates dynamic prompt modification
func dynamicPromptDemo() {
	// Create prompt modifier function
	promptModifier := func(req *middleware.MiddlewareRequest) string {
		if req.State != nil {
			if role, ok := req.State.Get("role"); ok {
				original := fmt.Sprintf("%v", req.Input)
				return fmt.Sprintf("You are a %s assistant. %s", role, original)
			}
		}
		return fmt.Sprintf("%v", req.Input)
	}

	// Create dynamic prompt middleware
	dynamicPrompt := middleware.NewDynamicPromptMiddleware(promptModifier)

	// Create handler that echoes the modified prompt
	handler := func(ctx context.Context, req *middleware.MiddlewareRequest) (*middleware.MiddlewareResponse, error) {
		return &middleware.MiddlewareResponse{
			Output: fmt.Sprintf("Received prompt: %v", req.Input),
		}, nil
	}

	chain := middleware.NewMiddlewareChain(handler)
	chain.Use(dynamicPrompt)

	// Test with different roles
	for _, role := range []string{"technical", "creative", "analytical"} {
		state := core.NewAgentState()
		state.Set("role", role)
		state.Set("user_name", "Bob")

		request := &middleware.MiddlewareRequest{
			Input: "Explain cloud computing",
			State: state,
		}

		resp, _ := chain.Execute(context.Background(), request)
		fmt.Printf("  Role: %s\n", role)
		fmt.Printf("  %v\n\n", resp.Output)
	}
}

// toolSelectorDemo narrows the tools offered to the model with builder.WithToolFilter.
func toolSelectorDemo() {
	keywords := map[string][]string{
		"calculator":  {"calculate", "+"},
		"search":      {"search", "tutorials"},
		"file_reader": {"read", "file"},
		"translator":  {"translate", "spanish"},
	}
	byKeyword := func(_ context.Context, s *builder.ToolSelection) (builder.ToolFilterResult, error) {
		question := strings.ToLower(s.Messages[len(s.Messages)-1].Content)
		keep := []string{}
		for _, t := range s.Tools {
			if slices.ContainsFunc(keywords[t.Name()], func(k string) bool { return strings.Contains(question, k) }) {
				keep = append(keep, t.Name())
			}
		}
		return builder.ToolFilterResult{Keep: keep, Reason: "keyword match"}, nil
	}

	queries := []string{
		"Calculate 2 + 2",
		"Search for Python tutorials",
		"Read the config file",
		"Translate this to Spanish",
	}
	for _, query := range queries {
		model := &offeredTools{ScriptedClient: mocks.NewScriptedClient(mocks.TextReply("answer", "done"))}
		agent, err := builder.NewSimpleBuilder(model).
			WithTools(demoTool("calculator"), demoTool("search"), demoTool("file_reader"), demoTool("translator")).
			WithMaxIterations(2).
			WithToolFilter(tools.HookSpec{Name: "keyword", Version: "v1"}, byKeyword).
			Build()
		if err == nil {
			_, err = agent.AsRunnable().Invoke(context.Background(), query)
		}
		if err != nil {
			fmt.Printf("  Query: %s\n  Error: %v\n\n", query, err)
			continue
		}
		fmt.Printf("  Query: %s\n", query)
		fmt.Printf("  Tools offered to the model: %v\n\n", model.names)
	}
}

// offeredTools records the tools offered to the model on the last request.
type offeredTools struct {
	*mocks.ScriptedClient
	names []string
}

func (m *offeredTools) CompleteToolsStream(ctx context.Context, req *llm.CompletionRequest, ts []interfaces.Tool) (<-chan *llm.StreamChunk, error) {
	m.names = m.names[:0]
	for _, t := range ts {
		m.names = append(m.names, t.Name())
	}
	return m.ScriptedClient.CompleteToolsStream(ctx, req, ts)
}

func demoTool(name string) interfaces.Tool {
	return tools.NewBaseTool(name, name+" demo tool", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: name}, nil
	})
}

// rateLimiterDemo demonstrates rate limiting
func rateLimiterDemo() {
	// Create rate limiter (3 requests per 5 seconds)
	rateLimiter := middleware.NewRateLimiterMiddleware(3, 5*time.Second)

	// Simple handler
	handler := func(ctx context.Context, req *middleware.MiddlewareRequest) (*middleware.MiddlewareResponse, error) {
		return &middleware.MiddlewareResponse{
			Output: fmt.Sprintf("Request %v processed", req.Input),
		}, nil
	}

	chain := middleware.NewMiddlewareChain(handler)
	chain.Use(rateLimiter)

	// Simulate multiple requests
	state := core.NewAgentState()
	state.Set("user_id", "user123")

	for i := 1; i <= 5; i++ {
		request := &middleware.MiddlewareRequest{
			Input:    fmt.Sprintf("Request %d", i),
			State:    state,
			Metadata: make(map[string]interface{}),
		}

		resp, err := chain.Execute(context.Background(), request)
		if err != nil {
			fmt.Printf("  Request %d: BLOCKED - %v\n", i, err)
		} else {
			remaining := request.Metadata["rate_limit_remaining"]
			fmt.Printf("  Request %d: SUCCESS - %v (remaining: %v)\n", i, resp.Output, remaining)
		}
	}
}

// completeAgentDemo demonstrates a complete agent with full middleware stack
func completeAgentDemo() {
	fmt.Println("  Building AI Agent with Complete Middleware Stack...")
	fmt.Println()

	store := memory.New()
	ctx := context.Background()

	// Create agent state
	state := core.NewAgentState()
	state.Set("session_id", "agent-session-001")
	state.Set("user_name", "Charlie")
	state.Set("user_role", "developer")
	state.Set("conversation_count", 0)

	// Main agent handler (simulates LLM with context)
	agentHandler := func(ctx context.Context, req *middleware.MiddlewareRequest) (*middleware.MiddlewareResponse, error) {
		// Increment conversation count
		if req.State != nil {
			count, _ := req.State.Get("conversation_count")
			if c, ok := count.(int); ok {
				req.State.Set("conversation_count", c+1)
			}
		}

		output := fmt.Sprintf("Processing '%v'", req.Input)

		// Store in long-term memory
		err := store.Put(ctx, []string{"conversations", "agent-session-001"},
			fmt.Sprintf("turn-%d", time.Now().Unix()),
			map[string]interface{}{
				"input":  req.Input,
				"output": output,
			})
		if err != nil {
			fmt.Printf("    Error: %v\n", err)
			return nil, err
		}
		return &middleware.MiddlewareResponse{
			Output:   output,
			State:    req.State,
			Metadata: req.Metadata,
		}, nil
	}

	// Build middleware stack
	chain := middleware.NewMiddlewareChain(agentHandler)

	// 1. Authentication middleware
	authMiddleware := middleware.NewAuthenticationMiddleware(func(ctx context.Context, req *middleware.MiddlewareRequest) (bool, error) {
		// Check if user is authenticated
		if req.State != nil {
			if userName, ok := req.State.Get("user_name"); ok && userName != "" {
				return true, nil
			}
		}
		return false, nil
	})

	// 2. Validation middleware
	validationMiddleware := middleware.NewValidationMiddleware(
		func(req *middleware.MiddlewareRequest) error {
			// Validate input is not empty
			if req.Input == nil || fmt.Sprintf("%v", req.Input) == "" {
				return fmt.Errorf("input cannot be empty")
			}
			return nil
		},
		func(req *middleware.MiddlewareRequest) error {
			// Validate input length
			if len(fmt.Sprintf("%v", req.Input)) > 1000 {
				return fmt.Errorf("input too long (max 1000 characters)")
			}
			return nil
		},
	)

	// 3. Dynamic prompt middleware
	dynamicPrompt := middleware.NewDynamicPromptMiddleware(func(req *middleware.MiddlewareRequest) string {
		if req.State != nil {
			if role, ok := req.State.Get("user_role"); ok {
				return fmt.Sprintf("[Role: %v] %v", role, req.Input)
			}
		}
		return fmt.Sprintf("%v", req.Input)
	})

	// 4. Transform middleware (uppercase for demonstration)
	transformMiddleware := middleware.NewTransformMiddleware(
		func(input interface{}) (interface{}, error) {
			// Transform input to uppercase
			return strings.ToUpper(fmt.Sprintf("%v", input)), nil
		},
		func(output interface{}) (interface{}, error) {
			// Add timestamp to output
			return fmt.Sprintf("%v [%s]", output, time.Now().Format("15:04:05")), nil
		},
	)

	// 5. Rate limiter
	rateLimiter := middleware.NewRateLimiterMiddleware(10, 1*time.Minute)

	// 6. Circuit breaker
	circuitBreaker := middleware.NewCircuitBreakerMiddleware(3, 30*time.Second)

	// 7. Logging
	logger := middleware.NewLoggingMiddleware(func(msg string) {
		fmt.Printf("    [LOG] %s\n", msg)
	})

	// 8. Timing
	timing := middleware.NewTimingMiddleware()

	// Add all middleware to chain (order matters!)
	chain.Use(
		logger,               // Log all requests/responses
		timing,               // Track timing
		authMiddleware,       // Check authentication first
		rateLimiter,          // Apply rate limits
		circuitBreaker,       // Circuit breaker protection
		validationMiddleware, // Validate input
		dynamicPrompt,        // Modify prompt
		transformMiddleware,  // Transform input/output
	)

	// Execute agent requests
	fmt.Println("  Executing Agent Requests:")
	fmt.Println()

	requests := []string{
		"Write a Python function",
		"Query the user database",
		"Search for documentation",
	}

	for i, input := range requests {
		fmt.Printf("  Request %d: %s\n", i+1, input)

		request := &middleware.MiddlewareRequest{
			Input:     input,
			State:     state,
			Metadata:  make(map[string]interface{}),
			Timestamp: time.Now(),
		}

		resp, err := chain.Execute(ctx, request)
		if err != nil {
			fmt.Printf("    Error: %v\n", err)
			continue
		}

		fmt.Printf("    Output: %v\n", resp.Output)
		fmt.Printf("    Duration: %v\n", resp.Duration)

		fmt.Println()
		time.Sleep(100 * time.Millisecond) // Small delay between requests
	}

	// Show final statistics
	fmt.Println("  Final Statistics:")
	count, _ := state.Get("conversation_count")
	fmt.Printf("    - Conversation turns: %v\n", count)

	// Get average latency from timing middleware
	avgLatency := timing.GetAverageLatency()
	fmt.Printf("    - Average latency: %v\n", avgLatency)

	// Check stored conversations
	keys, _ := store.List(ctx, []string{"conversations", "agent-session-001"})
	fmt.Printf("    - Stored conversations: %d\n", len(keys))
}
