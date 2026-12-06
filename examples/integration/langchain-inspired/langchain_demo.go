package main

import (
	"context"
	"fmt"
	"log"
	"time"

	"github.com/kart-io/goagent/cache"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/parsers"
)

// 示例 1: 使用 Runnable 接口和管道模式
func exampleRunnable() {
	fmt.Println("=== Example 1: Runnable Interface with Pipe ===")
	fmt.Println()

	// 创建一个简单的 Runnable 函数：文本转大写
	uppercaseRunnable := core.NewRunnableFunc(
		func(ctx context.Context, input string) (string, error) {
			return fmt.Sprintf("UPPERCASE: %s", input), nil
		},
	)

	// 使用 Pipe 连接两个 Runnable (类似 LangChain 的 LCEL)
	// 注意：由于 Go 泛型限制，Pipe 返回类型为 Runnable[string, any]
	pipeline := uppercaseRunnable.Pipe(core.NewRunnableFunc(
		func(ctx context.Context, input string) (any, error) {
			return fmt.Sprintf("PREFIX -> %s", input), nil
		},
	))

	// 执行
	result, err := pipeline.Invoke(context.Background(), "hello world")
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("Input: hello world\n")
	fmt.Printf("Output: %s\n\n", result)
}

// 示例 2: 使用 core/observe 监控执行过程
func exampleObserve() {
	fmt.Println("=== Example 2: core/observe for Monitoring ===")
	fmt.Println()

	var calls int64
	var totalLatency time.Duration
	observer := observe.ObserverFunc(func(_ context.Context, e observe.Event) {
		fmt.Printf("[observe] type=%s path=%s duration=%v\n", e.Type, e.Path, e.Duration)
		if e.Type == "llm_end" {
			calls++
			totalLatency += e.Duration
		}
	})

	processRunnable := core.NewRunnableFunc(
		func(ctx context.Context, input string) (string, error) {
			ctx, end := observe.Start(ctx, observe.Event{Type: "llm", Path: "gpt-4"})
			defer func() { end(nil, false) }()
			time.Sleep(100 * time.Millisecond) // 模拟延迟
			return fmt.Sprintf("Processed: %s", input), nil
		},
	)

	// 执行
	ctx := observe.WithObserver(context.Background(), observer)
	result, _ := processRunnable.Invoke(ctx, "analyze system logs")
	fmt.Printf("\nResult: %s\n\n", result)

	// 查看收集的指标
	fmt.Printf("Metrics Collected:\n")
	fmt.Printf("- Total Calls: %d\n", calls)
	fmt.Printf("- Total Latency: %v\n\n", totalLatency)
}

// 示例 3: 使用 Output Parsers 解析结构化输出
func exampleOutputParsers() {
	fmt.Println("=== Example 3: Output Parsers for Structured Data ===")
	fmt.Println()

	// 定义输出结构
	type AnalysisResult struct {
		RootCause   string   `json:"root_cause" description:"The identified root cause"`
		Confidence  float64  `json:"confidence" description:"Confidence score 0-1"`
		Suggestions []string `json:"suggestions" description:"List of suggestions"`
	}

	// 创建 JSON 输出解析器
	parser := parsers.NewJSONOutputParser[AnalysisResult](false)

	// 模拟 LLM 返回的 JSON 输出（带 markdown 代码块）
	llmOutput := `
Based on the analysis, here are my findings:

` + "```json" + `
{
  "root_cause": "Database connection pool exhausted",
  "confidence": 0.95,
  "suggestions": [
    "Increase connection pool size",
    "Implement connection timeout",
    "Add connection retry logic"
  ]
}
` + "```" + `

These recommendations should resolve the issue.
`

	// 解析输出
	result, err := parser.Parse(context.Background(), llmOutput)
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("Parsed Result:\n")
	fmt.Printf("- Root Cause: %s\n", result.RootCause)
	fmt.Printf("- Confidence: %.2f\n", result.Confidence)
	fmt.Printf("- Suggestions:\n")
	for _, suggestion := range result.Suggestions {
		fmt.Printf("  * %s\n", suggestion)
	}
	fmt.Println()

	// 获取格式化指令（用于 prompt）
	fmt.Printf("Format Instructions:\n%s\n\n", parser.GetFormatInstructions())
}

// 示例 4: 使用 Caching 优化性能
func exampleCaching() {
	fmt.Println("=== Example 4: Caching for Performance ===")
	fmt.Println()

	// 创建内存缓存（使用 SimpleCache）
	cacheInstance := cache.NewSimpleCache(5 * time.Minute)

	// 创建缓存键生成器
	keyGen := cache.NewCacheKeyGenerator("llm")

	// 模拟 LLM 调用（耗时操作）
	expensiveLLMCall := func(ctx context.Context, prompt string) string {
		// 生成缓存键
		key := keyGen.GenerateKeySimple(prompt)

		// 检查缓存
		if cached, err := cacheInstance.Get(ctx, key); err == nil {
			fmt.Printf("🚀 Cache HIT for prompt: %s\n", prompt)
			return cached.(string)
		}

		fmt.Printf("💤 Cache MISS for prompt: %s\n", prompt)

		// 模拟 LLM 调用延迟
		time.Sleep(500 * time.Millisecond)
		result := fmt.Sprintf("LLM Response for: %s", prompt)

		// 缓存结果
		_ = cacheInstance.Set(ctx, key, result, 0)

		return result
	}

	// 第一次调用（缓存未命中）
	start := time.Now()
	result1 := expensiveLLMCall(context.Background(), "What is Kubernetes?")
	fmt.Printf("First call took: %v\n", time.Since(start))
	fmt.Printf("Result: %s\n\n", result1)

	// 第二次调用相同问题（缓存命中）
	start = time.Now()
	result2 := expensiveLLMCall(context.Background(), "What is Kubernetes?")
	fmt.Printf("Second call took: %v\n", time.Since(start))
	fmt.Printf("Result: %s\n\n", result2)

	// 显示缓存统计
	stats := cacheInstance.GetStats()
	fmt.Printf("Cache Stats:\n")
	fmt.Printf("- Hits: %d\n", stats.Hits)
	fmt.Printf("- Misses: %d\n", stats.Misses)
	fmt.Printf("- Hit Rate: %.2f%%\n", stats.HitRate*100)
	fmt.Printf("- Size: %d/%d\n\n", stats.Size, stats.MaxSize)
}

// 示例 5: 综合应用 - LangChain 风格的 RAG Pipeline
func exampleRAGPipeline() {
	fmt.Println("=== Example 5: LangChain-style RAG Pipeline ===")
	fmt.Println()

	// 定义结构化输出
	type RAGResponse struct {
		Answer     string   `json:"answer"`
		Sources    []string `json:"sources"`
		Confidence float64  `json:"confidence"`
	}

	// 创建组件（使用 SimpleCache）
	cacheInstance := cache.NewSimpleCache(5 * time.Minute)
	parser := parsers.NewJSONOutputParser[RAGResponse](false)
	observer := observe.ObserverFunc(func(_ context.Context, e observe.Event) {
		fmt.Printf("[observe] type=%s path=%s duration=%v\n", e.Type, e.Path, e.Duration)
	})

	// Step 1: 检索相关文档 (Retrieval)
	retrievalStep := core.NewRunnableFunc(
		func(ctx context.Context, query string) ([]string, error) {
			_, end := observe.Start(ctx, observe.Event{Type: "tool", Path: "VectorStoreRetriever"})
			defer func() { end(nil, false) }()
			// 模拟从向量数据库检索
			docs := []string{
				"Kubernetes is a container orchestration platform",
				"K8s provides automated deployment and scaling",
				"Pods are the smallest deployable units in Kubernetes",
			}
			return docs, nil
		},
	)

	// Step 2: 生成 Prompt (Augment)
	promptStep := core.NewRunnableFunc(
		func(ctx context.Context, input []string) (string, error) {
			query := "What is Kubernetes?" // 简化示例
			docs := input
			prompt := fmt.Sprintf(
				"Context:\n%s\n\nQuestion: %s\n\n%s",
				fmt.Sprintf("%v", docs),
				query,
				parser.GetFormatInstructions(),
			)
			return prompt, nil
		},
	)

	// Step 3: 调用 LLM (Generate)
	llmStep := core.NewRunnableFunc(
		func(ctx context.Context, prompt string) (string, error) {
			ctx, end := observe.Start(ctx, observe.Event{Type: "llm", Path: "gpt-4"})
			defer func() { end(nil, false) }()

			// 检查缓存
			keyGen := cache.NewCacheKeyGenerator("rag")
			key := keyGen.GenerateKeySimple(prompt)

			if cached, err := cacheInstance.Get(ctx, key); err == nil {
				observe.MarkCached(ctx)
				return cached.(string), nil
			}

			// 模拟 LLM 调用
			time.Sleep(200 * time.Millisecond)
			response := `
` + "```json" + `
{
  "answer": "Kubernetes is a container orchestration platform that provides automated deployment, scaling, and management of containerized applications.",
  "sources": ["doc1", "doc2"],
  "confidence": 0.92
}
` + "```" + `
`
			_ = cacheInstance.Set(ctx, key, response, 0)
			return response, nil
		},
	)

	// Step 4: 解析输出
	parseStep := core.NewRunnableFunc(
		func(ctx context.Context, llmOutput string) (RAGResponse, error) {
			return parser.Parse(ctx, llmOutput)
		},
	)

	// 构建 RAG 管道 (类似 LangChain 的 LCEL)
	// 注意：由于 Go 泛型限制，需要将中间步骤的返回类型调整为 any
	ragPipeline := retrievalStep.
		Pipe(core.NewRunnableFunc(func(ctx context.Context, input []string) (any, error) {
			return promptStep.Invoke(ctx, input)
		})).
		Pipe(core.NewRunnableFunc(func(ctx context.Context, input any) (any, error) {
			return llmStep.Invoke(ctx, input.(string))
		})).
		Pipe(core.NewRunnableFunc(func(ctx context.Context, input any) (any, error) {
			return parseStep.Invoke(ctx, input.(string))
		}))

	// 执行 RAG 查询
	fmt.Println("Executing RAG Pipeline...")
	fmt.Println()
	result, err := ragPipeline.Invoke(observe.WithObserver(context.Background(), observer), "What is Kubernetes?")
	if err != nil {
		log.Fatal(err)
	}

	fmt.Printf("\n✅ RAG Pipeline Result:\n")
	ragResp := result.(RAGResponse)
	fmt.Printf("Answer: %s\n", ragResp.Answer)
	fmt.Printf("Sources: %v\n", ragResp.Sources)
	fmt.Printf("Confidence: %.2f\n\n", ragResp.Confidence)
}

// 示例 6: 批处理和并发执行
func exampleBatchProcessing() {
	fmt.Println("=== Example 6: Batch Processing ===")
	fmt.Println()

	// 创建处理 Runnable
	processor := core.NewRunnableFunc(
		func(ctx context.Context, input string) (string, error) {
			// 模拟处理延迟
			time.Sleep(100 * time.Millisecond)
			return fmt.Sprintf("Processed: %s", input), nil
		},
	)

	// 批量输入
	inputs := []string{
		"task 1",
		"task 2",
		"task 3",
		"task 4",
		"task 5",
	}

	// 批量执行（并发处理）
	fmt.Printf("Processing %d tasks in batch...\n", len(inputs))
	start := time.Now()

	results, err := processor.Batch(context.Background(), inputs)
	if err != nil {
		log.Fatal(err)
	}

	duration := time.Since(start)
	fmt.Printf("Completed in: %v\n", duration)
	fmt.Printf("Results:\n")
	for i, result := range results {
		fmt.Printf("  %d. %s\n", i+1, result)
	}
	fmt.Println()
}

func main() {
	fmt.Println("╔═══════════════════════════════════════════════════════════╗")
	fmt.Println("║  LangChain-Inspired pkg/agent Examples                   ║")
	fmt.Println("║  Demonstrating Runnable, Observe, Parsers, and Cache     ║")
	fmt.Println("╚═══════════════════════════════════════════════════════════╝")
	fmt.Println()

	// 运行所有示例
	exampleRunnable()
	exampleObserve()
	exampleOutputParsers()
	exampleCaching()
	exampleRAGPipeline()
	exampleBatchProcessing()

	fmt.Println("╔═══════════════════════════════════════════════════════════╗")
	fmt.Println("║  All Examples Completed Successfully! 🎉                  ║")
	fmt.Println("╚═══════════════════════════════════════════════════════════╝")
}
