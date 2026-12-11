package contextpolicy

import (
	"context"
	"crypto/rand"
	"fmt"
	"strings"
	"testing"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// benchSession 写入 n 条中文加 UUID 的消息，再把前 3/4 改写为一条摘要，模拟压缩过的长会话。
func benchSession(b *testing.B, store session.Store, id string, n int) {
	b.Helper()
	ctx := context.Background()
	body := strings.Repeat("订单状态查询结果：用户反馈物流延迟，客服已登记并转交仓储部门处理。", 6)
	var last int64
	for i := 0; i < n; i += 50 {
		var batch []session.Event
		for j := i; j < min(i+50, n); j++ {
			e, err := session.NewEvent(constants.SessionEventUserMessage, session.MessageData{
				Message: llm.Message{Role: "user", Content: fmt.Sprintf("%s 请求 %s 第 %d 条", body, rand.Text(), j)},
			})
			if err != nil {
				b.Fatal(err)
			}
			batch = append(batch, e)
		}
		var err error
		if last, err = store.Append(ctx, id, last, batch...); err != nil {
			b.Fatal(err)
		}
	}
	rewrite, err := session.NewEvent(constants.SessionEventHistoryRewrite, session.RewriteData{
		Messages: []session.MessageData{{Message: llm.Message{Role: "user", Content: "摘要"}}},
	})
	if err != nil {
		b.Fatal(err)
	}
	rewrite.Surface = &session.Surface{Start: 1, End: int64(n * 3 / 4)}
	if _, err := store.Append(ctx, id, last, rewrite); err != nil {
		b.Fatal(err)
	}
}

func BenchmarkRecallHistory(b *testing.B) {
	for _, bc := range []struct {
		name  string
		cache int
	}{{"无缓存", 0}, {"增量缓存", constants.RecallHistoryCacheBytes}} {
		b.Run(bc.name, func(b *testing.B) {
			store, err := session.NewFileStore(b.TempDir())
			if err != nil {
				b.Fatal(err)
			}
			benchSession(b, store, "s", 2000)
			r, err := NewRecallToolConfig(store, RecallConfig{MaxLimit: 20, MaxRunes: 4000, CacheBytes: bc.cache})
			if err != nil {
				b.Fatal(err)
			}
			ctx := tools.WithSessionID(context.Background(), "s")
			in := &interfaces.ToolInput{Args: map[string]any{"query": "第 1"}}
			b.ReportAllocs()
			for b.Loop() {
				if _, err := r.Invoke(ctx, in); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
