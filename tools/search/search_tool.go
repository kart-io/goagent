package search

import (
	"context"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"

	shared "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/tools/toolargs"
)

// SearchTool 搜索工具
//
// 提供模拟搜索功能（实际项目中应集成真实搜索 API）
type SearchTool struct {
	*tools.BaseTool
	searchEngine SearchEngine
}

// SearchEngine 搜索引擎接口
type SearchEngine interface {
	Search(ctx context.Context, query string, maxResults int) ([]SearchResult, error)
}

// SearchResult 搜索结果
type SearchResult struct {
	Title       string    `json:"title"`
	URL         string    `json:"url"`
	Snippet     string    `json:"snippet"`
	Source      string    `json:"source"`
	PublishDate time.Time `json:"publish_date"`
	Score       float64   `json:"score,omitzero"`
}

// NewSearchTool 创建搜索工具
func NewSearchTool(engine SearchEngine) *SearchTool {
	tool := &SearchTool{
		searchEngine: engine,
	}

	tool.BaseTool = tools.NewBaseTool(
		shared.ToolSearch,
		shared.DescSearch,
		`{
			"type": "object",
			"properties": {
				"query": {
					"type": "string",
					"description": "Search query string"
				},
				"max_results": {
					"type": "integer",
					"description": "Maximum number of results to return (default: 5)",
					"default": 5
				}
			},
			"required": ["query"]
		}`,
		tool.run,
	)
	// 搜索结果来自外部站点，标为不可信，之后的非只读调用需要审批；搜索本身只读，连续检索不受污点影响。
	tool.WithMetadata(interfaces.ToolMetadata{ReadOnly: true, UntrustedOutput: true})
	return tool
}

// run 执行搜索
func (s *SearchTool) run(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	resp := tools.NewToolErrorResponse(s.Name()).WithOperation("run")

	query, ok := input.Args["query"].(string)
	if !ok || query == "" {
		return resp.ValidationError("query is required and must be a non-empty string", "field", "query")
	}

	maxResults := 5
	if mr, ok := toolargs.Float64(input.Args["max_results"]); ok {
		maxResults = int(mr)
	}

	// 执行搜索
	results, err := s.searchEngine.Search(ctx, query, maxResults)
	if err != nil {
		return resp.ExecutionError("search failed", nil, err)
	}

	return resp.Success(results, map[string]interface{}{
		"query":        query,
		"result_count": len(results),
		"max_results":  maxResults,
	})
}

// MockSearchEngine 模拟搜索引擎
//
// 用于测试和演示
type MockSearchEngine struct {
	responses map[string][]SearchResult
}

// NewMockSearchEngine 创建模拟搜索引擎
func NewMockSearchEngine() *MockSearchEngine {
	return &MockSearchEngine{
		responses: make(map[string][]SearchResult),
	}
}

// AddResponse 添加模拟响应
func (m *MockSearchEngine) AddResponse(query string, results []SearchResult) {
	m.responses[strings.ToLower(query)] = results
}

// Search 执行模拟搜索
func (m *MockSearchEngine) Search(ctx context.Context, query string, maxResults int) ([]SearchResult, error) {
	query = strings.ToLower(query)

	// 检查是否有预设响应
	if results, ok := m.responses[query]; ok {
		if len(results) > maxResults {
			return results[:maxResults], nil
		}
		return results, nil
	}

	// 返回通用模拟结果
	return []SearchResult{
		{
			Title:       fmt.Sprintf("Result for '%s' - Article 1", query),
			URL:         fmt.Sprintf("https://example.com/article1?q=%s", url.QueryEscape(query)),
			Snippet:     fmt.Sprintf("This is a mock search result for query: %s. This article provides detailed information...", query),
			Source:      "example.com",
			PublishDate: time.Now().AddDate(0, -1, 0),
			Score:       0.95,
		},
		{
			Title:       fmt.Sprintf("Result for '%s' - Article 2", query),
			URL:         fmt.Sprintf("https://example.org/article2?q=%s", url.QueryEscape(query)),
			Snippet:     fmt.Sprintf("Another relevant result about %s with comprehensive coverage...", query),
			Source:      "example.org",
			PublishDate: time.Now().AddDate(0, -2, 0),
			Score:       0.87,
		},
	}, nil
}

// GoogleSearchEngine Google 搜索引擎适配器
//
// 实际项目中应集成 Google Custom Search API
type GoogleSearchEngine struct {
	apiKey string
	cx     string // Custom Search Engine ID
}

// NewGoogleSearchEngine 创建 Google 搜索引擎
func NewGoogleSearchEngine(apiKey, cx string) *GoogleSearchEngine {
	return &GoogleSearchEngine{
		apiKey: apiKey,
		cx:     cx,
	}
}

// Search 执行 Google 搜索
// 注意：当前返回模拟结果，生产环境需集成 Google Custom Search API
func (g *GoogleSearchEngine) Search(ctx context.Context, query string, maxResults int) ([]SearchResult, error) {
	// 模拟实现：生产环境请使用 Google Custom Search JSON API
	return []SearchResult{
		{
			Title:   "Google Search Result",
			URL:     "https://www.google.com/search?q=" + url.QueryEscape(query),
			Snippet: "This would be a real Google search result",
			Source:  "google.com",
			Score:   1.0,
		},
	}, nil
}

// DuckDuckGoSearchEngine DuckDuckGo 搜索引擎适配器
type DuckDuckGoSearchEngine struct{}

// NewDuckDuckGoSearchEngine 创建 DuckDuckGo 搜索引擎
func NewDuckDuckGoSearchEngine() *DuckDuckGoSearchEngine {
	return &DuckDuckGoSearchEngine{}
}

// Search 执行 DuckDuckGo 搜索
// 注意：当前返回模拟结果，生产环境需集成 DuckDuckGo Instant Answer API
func (d *DuckDuckGoSearchEngine) Search(ctx context.Context, query string, maxResults int) ([]SearchResult, error) {
	// 模拟实现：生产环境请使用 DuckDuckGo API
	return []SearchResult{
		{
			Title:   "DuckDuckGo Search Result",
			URL:     "https://duckduckgo.com/?q=" + url.QueryEscape(query),
			Snippet: "This would be a real DuckDuckGo search result",
			Source:  "duckduckgo.com",
			Score:   1.0,
		},
	}, nil
}

// AggregatedSearchEngine 聚合搜索引擎
//
// 从多个搜索引擎聚合结果
type AggregatedSearchEngine struct {
	engines       []SearchEngine
	engineTimeout time.Duration // 单个引擎超时时间
}

// NewAggregatedSearchEngine 创建聚合搜索引擎
//
// 使用默认超时时间（5秒）
func NewAggregatedSearchEngine(engines ...SearchEngine) *AggregatedSearchEngine {
	return &AggregatedSearchEngine{
		engines:       engines,
		engineTimeout: 5 * time.Second,
	}
}

// NewAggregatedSearchEngineWithTimeout 创建带自定义超时的聚合搜索引擎
func NewAggregatedSearchEngineWithTimeout(timeout time.Duration, engines ...SearchEngine) *AggregatedSearchEngine {
	return &AggregatedSearchEngine{
		engines:       engines,
		engineTimeout: timeout,
	}
}

// Search 执行聚合搜索
func (a *AggregatedSearchEngine) Search(ctx context.Context, query string, maxResults int) ([]SearchResult, error) {
	if len(a.engines) == 0 {
		return nil, agentErrors.New(agentErrors.CodeToolValidation, "no search engines configured").
			WithComponent("search_tool").
			WithOperation("aggregated_search")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	resultsChan := make(chan []SearchResult, len(a.engines))
	errorsChan := make(chan error, len(a.engines))

	// 并发查询所有搜索引擎
	for _, engine := range a.engines {
		go func(e SearchEngine) {
			// 为每个引擎创建独立超时
			engineCtx, cancel := context.WithTimeout(ctx, a.engineTimeout)
			defer cancel()

			var results []SearchResult
			var err error
			defer func() {
				if err != nil {
					errorsChan <- err
					return
				}
				resultsChan <- results
			}()
			// 搜索引擎是宿主代码，panic 作为该引擎的错误
			defer core.RecoverPanic(engineCtx, "search_tool", "search", &err)
			results, err = e.Search(engineCtx, query, maxResults)
		}(engine)
	}

	// 收集结果
	var allResults []SearchResult
	var errors []error

	for i := 0; i < len(a.engines); i++ {
		select {
		case results := <-resultsChan:
			allResults = append(allResults, results...)
		case err := <-errorsChan:
			errors = append(errors, err)
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	// 结果与取消同时就绪时 select 随机选中结果，已取消的请求不应返回结果
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	// 如果所有引擎都失败，返回错误
	if len(allResults) == 0 && len(errors) > 0 {
		return nil, agentErrors.New(agentErrors.CodeToolExecution, "all search engines failed").
			WithComponent("search_tool").
			WithOperation("aggregated_search").
			WithContext("error_count", len(errors)).
			WithContext("errors", errors)
	}

	// 去重和排序
	allResults = deduplicateResults(allResults)
	allResults = sortResultsByScore(allResults)

	// 限制结果数量
	if len(allResults) > maxResults {
		allResults = allResults[:maxResults]
	}

	return allResults, nil
}

// deduplicateResults 去除重复结果
func deduplicateResults(results []SearchResult) []SearchResult {
	seen := make(map[string]bool)
	unique := make([]SearchResult, 0, len(results))

	for _, result := range results {
		if !seen[result.URL] {
			seen[result.URL] = true
			unique = append(unique, result)
		}
	}

	return unique
}

// sortResultsByScore sorts results by score in descending order using efficient sort.Slice
func sortResultsByScore(results []SearchResult) []SearchResult {
	sort.Slice(results, func(i, j int) bool {
		return results[i].Score > results[j].Score
	})
	return results
}
