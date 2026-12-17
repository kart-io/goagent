package search

import (
	"context"
	"sync"
	"testing"

	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/testing/panictest"
)

type engineFunc func(ctx context.Context, query string, maxResults int) ([]SearchResult, error)

func (f engineFunc) Search(ctx context.Context, query string, maxResults int) ([]SearchResult, error) {
	return f(ctx, query, maxResults)
}

// 聚合搜索在 goroutine 中查询各引擎：某个引擎 panic 时进程不得退出，记为该引擎失败（ctx 上的 PanicHook 收到 panic），其他引擎的结果照常返回。
func TestAggregatedSearchEnginePanicDoesNotKillProcess(t *testing.T) {
	panictest.Run(t, func(t *testing.T) {
		var mu sync.Mutex
		var values []any
		ctx := core.WithPanicHook(context.Background(), func(_ context.Context, r core.PanicReport) {
			mu.Lock()
			defer mu.Unlock()
			values = append(values, r.Value)
		})
		ok := engineFunc(func(context.Context, string, int) ([]SearchResult, error) {
			return []SearchResult{{Title: "ok", URL: "https://example.com", Score: 1}}, nil
		})
		boom := engineFunc(func(context.Context, string, int) ([]SearchResult, error) { panic("search boom") })
		results, err := NewAggregatedSearchEngine(ok, boom).Search(ctx, "q", 5)
		if err != nil || len(results) != 1 || results[0].Title != "ok" {
			t.Fatalf("其他引擎的结果应照常返回：%v %+v", err, results)
		}
		mu.Lock()
		defer mu.Unlock()
		if len(values) != 1 || values[0] != "search boom" {
			t.Fatalf("PanicHook 未收到 panic：%+v", values)
		}
	})
}
