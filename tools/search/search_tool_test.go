// Package search 提供搜索工具的测试
// 本文件测试 SearchTool 搜索工具的功能
package search

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
)

// TestNewSearchTool 测试创建搜索工具
func TestNewSearchTool(t *testing.T) {
	engine := NewMockSearchEngine()
	tool := NewSearchTool(engine)

	if tool.Name() != "search" {
		t.Errorf("Expected name 'search', got: %s", tool.Name())
	}

	if tool.Description() == "" {
		t.Error("Expected non-empty description")
	}

	if tool.ArgsSchema() == "" {
		t.Error("Expected non-empty args schema")
	}

	// 输出不可信，但搜索本身只读：读过网页后仍能继续检索，不触发污点审批。
	if meta := interfaces.DescribeTool(tool); !meta.ReadOnly || !meta.UntrustedOutput {
		t.Errorf("Expected read-only tool with untrusted output, got: %+v", meta)
	}
}

// TestSearchTool_Run_Success 测试成功执行搜索
func TestSearchTool_Run_Success(t *testing.T) {
	engine := NewMockSearchEngine()
	engine.AddResponse("golang", []SearchResult{
		{
			Title:   "Go Programming",
			URL:     "https://golang.org",
			Snippet: "The Go programming language",
			Source:  "golang.org",
			Score:   1.0,
		},
	})

	tool := NewSearchTool(engine)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{
			"query":       "golang",
			"max_results": float64(5),
		},
	}

	output, err := tool.Invoke(ctx, input)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if !output.Success {
		t.Error("Expected successful output")
	}

	results, ok := output.Result.([]SearchResult)
	if !ok {
		t.Error("Expected result to be []SearchResult")
	}

	if len(results) == 0 {
		t.Error("Expected at least one result")
	}
}

// TestSearchTool_Run_EmptyQuery 测试空查询字符串的错误处理
func TestSearchTool_Run_EmptyQuery(t *testing.T) {
	engine := NewMockSearchEngine()
	tool := NewSearchTool(engine)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{
			"query": "",
		},
	}

	output, err := tool.Invoke(ctx, input)
	if err == nil {
		t.Error("Expected error for empty query")
	}

	if output.Success {
		t.Error("Expected unsuccessful output for empty query")
	}
}

// TestSearchTool_Run_NoQuery 测试缺少查询参数的错误处理
func TestSearchTool_Run_NoQuery(t *testing.T) {
	engine := NewMockSearchEngine()
	tool := NewSearchTool(engine)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{},
	}

	output, err := tool.Invoke(ctx, input)
	if err == nil {
		t.Error("Expected error when query is missing")
	}

	if output.Success {
		t.Error("Expected unsuccessful output")
	}
}

// TestMockSearchEngine_Search 测试模拟搜索引擎的搜索功能
func TestMockSearchEngine_Search(t *testing.T) {
	engine := NewMockSearchEngine()

	results, err := engine.Search(context.Background(), "test query", 5)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if len(results) == 0 {
		t.Error("Expected at least one result")
	}

	// Check default results
	if results[0].Title == "" {
		t.Error("Expected result to have a title")
	}
	if results[0].URL == "" {
		t.Error("Expected result to have a URL")
	}
}

// TestMockSearchEngine_AddResponse 测试添加自定义搜索响应
func TestMockSearchEngine_AddResponse(t *testing.T) {
	engine := NewMockSearchEngine()
	customResults := []SearchResult{
		{
			Title:       "Custom Result",
			URL:         "https://example.com",
			Snippet:     "Custom snippet",
			Source:      "example.com",
			PublishDate: time.Now(),
			Score:       0.9,
		},
	}

	engine.AddResponse("custom query", customResults)
	results, err := engine.Search(context.Background(), "custom query", 10)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if len(results) != 1 {
		t.Errorf("Expected 1 result, got: %d", len(results))
	}

	if results[0].Title != "Custom Result" {
		t.Errorf("Expected custom result title, got: %s", results[0].Title)
	}
}

// TestMockSearchEngine_MaxResults 测试最大结果数限制
func TestMockSearchEngine_MaxResults(t *testing.T) {
	engine := NewMockSearchEngine()
	results := make([]SearchResult, 10)
	for i := 0; i < 10; i++ {
		results[i] = SearchResult{
			Title: "Result",
			URL:   "https://example.com",
		}
	}

	engine.AddResponse("test", results)

	// Request only 5 results
	searchResults, err := engine.Search(context.Background(), "test", 5)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if len(searchResults) != 5 {
		t.Errorf("Expected 5 results, got: %d", len(searchResults))
	}
}

// TestMockSearchEngine_CaseInsensitive 测试大小写不敏感搜索
func TestMockSearchEngine_CaseInsensitive(t *testing.T) {
	engine := NewMockSearchEngine()
	customResults := []SearchResult{
		{Title: "Test Result", URL: "https://test.com"},
	}

	engine.AddResponse("Test Query", customResults)

	// Search with different case
	results, err := engine.Search(context.Background(), "test query", 5)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if len(results) != 1 {
		t.Errorf("Expected 1 result, got: %d", len(results))
	}
}

// TestAggregatedSearchEngine_New 测试创建聚合搜索引擎
func TestAggregatedSearchEngine_New(t *testing.T) {
	engine1 := NewMockSearchEngine()
	engine2 := NewMockSearchEngine()

	aggregated := NewAggregatedSearchEngine(engine1, engine2)

	if aggregated == nil {
		t.Error("Expected non-nil aggregated engine")
	}

	if len(aggregated.engines) != 2 {
		t.Errorf("Expected 2 engines, got: %d", len(aggregated.engines))
	}
}

// TestAggregatedSearchEngine_Search 测试聚合搜索引擎的搜索功能
func TestAggregatedSearchEngine_Search(t *testing.T) {
	engine1 := NewMockSearchEngine()
	engine1.AddResponse("test", []SearchResult{
		{Title: "Result 1", URL: "https://example1.com", Score: 0.9},
	})

	engine2 := NewMockSearchEngine()
	engine2.AddResponse("test", []SearchResult{
		{Title: "Result 2", URL: "https://example2.com", Score: 0.8},
	})

	aggregated := NewAggregatedSearchEngine(engine1, engine2)

	results, err := aggregated.Search(context.Background(), "test", 10)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if len(results) != 2 {
		t.Errorf("Expected 2 results, got: %d", len(results))
	}
}

// TestAggregatedSearchEngine_NoEngines 测试没有配置搜索引擎时的错误处理
func TestAggregatedSearchEngine_NoEngines(t *testing.T) {
	aggregated := NewAggregatedSearchEngine()

	_, err := aggregated.Search(context.Background(), "test", 5)
	if err == nil {
		t.Error("Expected error when no engines configured")
	}
}

// TestAggregatedSearchEngine_Deduplication 测试搜索结果去重功能
func TestAggregatedSearchEngine_Deduplication(t *testing.T) {
	engine1 := NewMockSearchEngine()
	engine1.AddResponse("test", []SearchResult{
		{Title: "Result", URL: "https://example.com", Score: 0.9},
	})

	engine2 := NewMockSearchEngine()
	engine2.AddResponse("test", []SearchResult{
		{Title: "Result", URL: "https://example.com", Score: 0.8},
	})

	aggregated := NewAggregatedSearchEngine(engine1, engine2)

	results, err := aggregated.Search(context.Background(), "test", 10)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if len(results) != 1 {
		t.Errorf("Expected 1 deduplicated result, got: %d", len(results))
	}
}

// TestAggregatedSearchEngine_MaxResults 测试聚合搜索引擎的最大结果数限制
func TestAggregatedSearchEngine_MaxResults(t *testing.T) {
	engine1 := NewMockSearchEngine()
	engine1.AddResponse("test", []SearchResult{
		{Title: "R1", URL: "https://ex1.com", Score: 0.9},
		{Title: "R2", URL: "https://ex2.com", Score: 0.8},
		{Title: "R3", URL: "https://ex3.com", Score: 0.7},
	})

	aggregated := NewAggregatedSearchEngine(engine1)

	results, err := aggregated.Search(context.Background(), "test", 2)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if len(results) != 2 {
		t.Errorf("Expected 2 results (limited by max_results), got: %d", len(results))
	}
}

// TestDeduplicateResults 测试搜索结果去重辅助函数
func TestDeduplicateResults(t *testing.T) {
	results := []SearchResult{
		{URL: "https://example.com/1"},
		{URL: "https://example.com/2"},
		{URL: "https://example.com/1"}, // Duplicate
		{URL: "https://example.com/3"},
	}

	unique := deduplicateResults(results)

	if len(unique) != 3 {
		t.Errorf("Expected 3 unique results, got: %d", len(unique))
	}
}

// TestSortResultsByScore 测试按分数排序搜索结果
func TestSortResultsByScore(t *testing.T) {
	results := []SearchResult{
		{URL: "a", Score: 0.5},
		{URL: "b", Score: 0.9},
		{URL: "c", Score: 0.7},
	}

	sorted := sortResultsByScore(results)

	if sorted[0].Score != 0.9 {
		t.Errorf("Expected highest score first, got: %f", sorted[0].Score)
	}

	if sorted[2].Score != 0.5 {
		t.Errorf("Expected lowest score last, got: %f", sorted[2].Score)
	}
}

// TestAggregatedSearchEngine_ContextCancellation 测试上下文取消时的处理
func TestAggregatedSearchEngine_ContextCancellation(t *testing.T) {
	engine := NewMockSearchEngine()
	aggregated := NewAggregatedSearchEngine(engine)

	ctx, cancel := context.WithCancel(context.Background())
	cancel() // Cancel immediately

	_, err := aggregated.Search(ctx, "test", 5)
	if err == nil {
		t.Error("Expected error due to context cancellation")
	}
}

// TestSearchTool_Metadata 测试搜索工具的元数据
func TestSearchTool_Metadata(t *testing.T) {
	engine := NewMockSearchEngine()
	tool := NewSearchTool(engine)
	ctx := context.Background()

	input := &interfaces.ToolInput{
		Args: map[string]interface{}{
			"query":       "test",
			"max_results": float64(10),
		},
	}

	output, err := tool.Invoke(ctx, input)
	if err != nil {
		t.Errorf("Expected no error, got: %v", err)
	}

	if output.Metadata == nil {
		t.Error("Expected metadata to be present")
	}

	if output.Metadata["query"] != "test" {
		t.Error("Expected query in metadata")
	}

	if output.Metadata["max_results"] != 10 {
		t.Error("Expected max_results in metadata")
	}
}

func TestSearchTool_NilEngine(t *testing.T) {
	tool := NewSearchTool(nil)
	output, err := tool.Invoke(context.Background(), &interfaces.ToolInput{
		Args: map[string]interface{}{"query": "golang"},
	})
	if err == nil {
		t.Fatal("Expected error when search engine is nil")
	}
	if output == nil || output.Success {
		t.Fatalf("Expected unsuccessful output, got %+v", output)
	}
}

func TestSearchTool_InvalidMaxResults(t *testing.T) {
	tool := NewSearchTool(NewMockSearchEngine())
	cases := []struct {
		name string
		val  interface{}
	}{
		{name: "zero", val: float64(0)},
		{name: "negative", val: float64(-3)},
		{name: "fraction", val: 2.5},
		{name: "string", val: "5"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			output, err := tool.Invoke(context.Background(), &interfaces.ToolInput{
				Args: map[string]interface{}{
					"query":       "golang",
					"max_results": tc.val,
				},
			})
			if err == nil {
				t.Fatalf("Expected validation error for max_results=%v", tc.val)
			}
			if output == nil || output.Success {
				t.Fatalf("Expected unsuccessful output, got %+v", output)
			}
		})
	}
}

func TestSearchTool_WhitespaceQuery(t *testing.T) {
	tool := NewSearchTool(NewMockSearchEngine())
	output, err := tool.Invoke(context.Background(), &interfaces.ToolInput{
		Args: map[string]interface{}{"query": "   \t\n "},
	})
	if err == nil {
		t.Fatal("Expected validation error for whitespace-only query")
	}
	if output == nil || output.Success {
		t.Fatalf("Expected unsuccessful output, got %+v", output)
	}
}

func TestMockSearchEngine_BoundsAndDefaults(t *testing.T) {
	engine := NewMockSearchEngine()

	// maxResults <= 0 返回空切片且不 panic
	for _, n := range []int{0, -1} {
		results, err := engine.Search(context.Background(), "anything", n)
		if err != nil {
			t.Fatalf("Unexpected error for maxResults=%d: %v", n, err)
		}
		if len(results) != 0 {
			t.Fatalf("Expected 0 results for maxResults=%d, got %d", n, len(results))
		}
	}

	// 默认结果也受 maxResults 截断
	results, err := engine.Search(context.Background(), "unmatched", 1)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if len(results) != 1 {
		t.Fatalf("Expected 1 default result, got %d", len(results))
	}
}

func TestAggregatedSearchEngine_NilEnginesAndBounds(t *testing.T) {
	// 全部为 nil 引擎时等同无引擎
	emptyAgg := NewAggregatedSearchEngine(nil, nil)
	if _, err := emptyAgg.Search(context.Background(), "test", 5); err == nil {
		t.Fatal("Expected error when all engines are nil")
	}

	// 混入 nil 引擎时过滤并正常工作；timeout <= 0 回退默认值
	e1 := NewMockSearchEngine()
	e1.AddResponse("test", []SearchResult{
		{Title: "Low", URL: "https://dup.example.com", Score: 0.4},
	})
	e2 := NewMockSearchEngine()
	e2.AddResponse("test", []SearchResult{
		{Title: "High", URL: "https://dup.example.com", Score: 0.95},
	})

	agg := NewAggregatedSearchEngineWithTimeout(0, nil, e1, nil, e2)
	if agg.engineTimeout <= 0 {
		t.Fatalf("Expected positive fallback timeout, got %v", agg.engineTimeout)
	}

	// maxResults <= 0 返回空切片且不 panic
	emptyRes, err := agg.Search(context.Background(), "test", 0)
	if err != nil {
		t.Fatalf("Unexpected error for maxResults=0: %v", err)
	}
	if len(emptyRes) != 0 {
		t.Fatalf("Expected 0 results for maxResults=0, got %d", len(emptyRes))
	}

	// 相同 URL 应保留更高分结果
	res, err := agg.Search(context.Background(), "test", 5)
	if err != nil {
		t.Fatalf("Unexpected error: %v", err)
	}
	if len(res) != 1 || res[0].Score != 0.95 || res[0].Title != "High" {
		t.Fatalf("Expected highest-score deduplicated result, got %+v", res)
	}
}

type listEngine struct {
	results []SearchResult
	delay   time.Duration
	err     error
}

func (e listEngine) Search(context.Context, string, int) ([]SearchResult, error) {
	time.Sleep(e.delay)
	return e.results, e.err
}

// 多数搜索服务不给分数，返回顺序就是相关性排序，打乱后截断会丢掉最相关的结果。
func TestAggregatedSearchKeepsEngineOrderOnTies(t *testing.T) {
	list := func(site string, n int) (out []SearchResult) {
		for i := range n {
			out = append(out, SearchResult{Title: fmt.Sprintf("%s第%d条", site, i), URL: fmt.Sprintf("https://%s/%d", site, i)})
		}
		return out
	}
	first, second := list("a", 20), list("b", 20)
	engine := NewAggregatedSearchEngine(listEngine{results: first, delay: 20 * time.Millisecond}, listEngine{results: second})
	got, err := engine.Search(context.Background(), "退货政策", 30)
	require.NoError(t, err)
	require.Equal(t, append(first, second[:10]...), got)
}

// 有引擎正常返回 0 条时是“没有结果”；全部失败时须能从错误中看出原因。
func TestAggregatedSearchPartialFailure(t *testing.T) {
	down, limited := errors.New("服务不可用"), errors.New("配额用尽")
	got, err := NewAggregatedSearchEngine(listEngine{}, listEngine{err: down}).Search(context.Background(), "退货政策", 5)
	require.NoError(t, err)
	require.Empty(t, got)

	_, err = NewAggregatedSearchEngine(listEngine{err: down}, listEngine{err: limited}).Search(context.Background(), "退货政策", 5)
	require.ErrorIs(t, err, down)
	require.ErrorIs(t, err, limited)
	require.ErrorContains(t, err, "all search engines failed")
}

func TestAggregatedSearchKeepsResultsWithoutURL(t *testing.T) {
	docs := []SearchResult{{Title: "退货政策"}, {Title: "换货流程"}}
	got, err := NewAggregatedSearchEngine(listEngine{results: docs}).Search(context.Background(), "退货", 5)
	require.NoError(t, err)
	require.Equal(t, docs, got)
}
