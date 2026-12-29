package search

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/url"
	"slices"
	"sort"
	"strings"
	"sync"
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
	resp := tools.NewToolErrorResponse(s.Name())

	if s.searchEngine == nil {
		return resp.ExecutionError("search engine is not configured", nil, agentErrors.New(agentErrors.KindInvalidInput, "search engine is nil"))
	}

	query, ok := input.Args["query"].(string)
	if !ok || strings.TrimSpace(query) == "" {
		return resp.ValidationError("query is required and must be a non-empty string", "field", "query")
	}

	maxResults := 5
	if raw, exists := input.Args["max_results"]; exists && raw != nil {
		mr, ok := toolargs.Float64(raw)
		if !ok || math.IsNaN(mr) || math.IsInf(mr, 0) || mr < 1 || mr != math.Trunc(mr) {
			return resp.ValidationError("max_results must be a positive integer", "field", "max_results")
		}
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
	mu        sync.RWMutex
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
	m.mu.Lock()
	defer m.mu.Unlock()
	m.responses[strings.ToLower(query)] = results
}

// Search 执行模拟搜索
func (m *MockSearchEngine) Search(ctx context.Context, query string, maxResults int) ([]SearchResult, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxResults <= 0 {
		return []SearchResult{}, nil
	}

	query = strings.ToLower(query)

	// 检查是否有预设响应
	m.mu.RLock()
	results, ok := m.responses[query]
	m.mu.RUnlock()
	if ok {
		if len(results) > maxResults {
			return results[:maxResults], nil
		}
		return results, nil
	}

	// 返回通用模拟结果
	defaults := []SearchResult{
		{
			Title:   fmt.Sprintf("Result for '%s' - Article 1", query),
			URL:     fmt.Sprintf("https://example.com/article1?q=%s", url.QueryEscape(query)),
			Snippet: fmt.Sprintf("This is a mock search result for query: %s. This article provides detailed information...", query),
			Source:  "example.com",
			// wallclock: 默认模拟搜索结果的相对发布日期。
			PublishDate: time.Now().AddDate(0, -1, 0),
			Score:       0.95,
		},
		{
			Title:   fmt.Sprintf("Result for '%s' - Article 2", query),
			URL:     fmt.Sprintf("https://example.org/article2?q=%s", url.QueryEscape(query)),
			Snippet: fmt.Sprintf("Another relevant result about %s with comprehensive coverage...", query),
			Source:  "example.org",
			// wallclock: 默认模拟搜索结果的相对发布日期。
			PublishDate: time.Now().AddDate(0, -2, 0),
			Score:       0.87,
		},
	}
	if len(defaults) > maxResults {
		return defaults[:maxResults], nil
	}
	return defaults, nil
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
// 使用默认超时时间（5秒）；会自动忽略 nil 引擎。
func NewAggregatedSearchEngine(engines ...SearchEngine) *AggregatedSearchEngine {
	return NewAggregatedSearchEngineWithTimeout(5*time.Second, engines...)
}

// NewAggregatedSearchEngineWithTimeout 创建带自定义超时的聚合搜索引擎
//
// 当 timeout <= 0 时回退至默认 5 秒；会自动忽略 nil 引擎。
func NewAggregatedSearchEngineWithTimeout(timeout time.Duration, engines ...SearchEngine) *AggregatedSearchEngine {
	if timeout <= 0 {
		timeout = 5 * time.Second
	}
	filtered := make([]SearchEngine, 0, len(engines))
	for _, e := range engines {
		if e != nil {
			filtered = append(filtered, e)
		}
	}
	return &AggregatedSearchEngine{
		engines:       filtered,
		engineTimeout: timeout,
	}
}

// Search 执行聚合搜索
func (a *AggregatedSearchEngine) Search(ctx context.Context, query string, maxResults int) ([]SearchResult, error) {
	if len(a.engines) == 0 {
		return nil, agentErrors.New(agentErrors.KindInvalidInput, "no search engines configured")
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if maxResults <= 0 {
		return []SearchResult{}, nil
	}

	type engineResult struct {
		index   int
		results []SearchResult
		err     error
	}
	done := make(chan engineResult, len(a.engines))

	// 并发查询所有搜索引擎
	for i, engine := range a.engines {
		go func(i int, e SearchEngine) {
			// 为每个引擎创建独立超时
			engineCtx, cancel := context.WithTimeout(ctx, a.engineTimeout)
			defer cancel()

			var results []SearchResult
			var err error
			defer func() { done <- engineResult{i, results, err} }()
			// 搜索引擎是宿主代码，panic 作为该引擎的错误
			defer core.RecoverPanic(engineCtx, "search_tool", "search", &err)
			results, err = e.Search(engineCtx, query, maxResults)
		}(i, engine)
	}

	// 按引擎配置顺序放置结果，不受各引擎返回先后影响
	byEngine := make([][]SearchResult, len(a.engines))
	var failures []error

	for range a.engines {
		select {
		case r := <-done:
			if r.err != nil {
				failures = append(failures, r.err)
			} else {
				byEngine[r.index] = r.results
			}
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	// 结果与取消同时就绪时 select 随机选中结果，已取消的请求不应返回结果
	if err := ctx.Err(); err != nil {
		return nil, err
	}

	allResults := slices.Concat(byEngine...)

	// 如果所有引擎都失败，返回错误
	if len(failures) == len(a.engines) {
		return nil, agentErrors.Wrap(errors.Join(failures...), agentErrors.KindInternal, "all search engines failed")
	}

	// 先按分数降序排序再去重，确保相同 URL 保留更高分结果；同分时保持引擎配置与返回顺序
	allResults = sortResultsByScore(allResults)
	allResults = deduplicateResults(allResults)

	// 限制结果数量
	if len(allResults) > maxResults {
		allResults = allResults[:maxResults]
	}

	return allResults, nil
}

// deduplicateResults 按 URL 去除重复结果
func deduplicateResults(results []SearchResult) []SearchResult {
	seen := make(map[string]bool)
	unique := make([]SearchResult, 0, len(results))

	for _, result := range results {
		// 没有 URL 的结果（如内部文档）无从判重，全部保留
		if result.URL == "" || !seen[result.URL] {
			seen[result.URL] = true
			unique = append(unique, result)
		}
	}

	return unique
}

// sortResultsByScore sorts results by score in descending order, keeping the
// original order of equal scores
func sortResultsByScore(results []SearchResult) []SearchResult {
	sort.SliceStable(results, func(i, j int) bool {
		return results[i].Score > results[j].Score
	})
	return results
}
