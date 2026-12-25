package builder

import (
	"context"
	"sync/atomic"
	"testing"

	shared2 "github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/llm"
)

// throughputModel 是不保留对话的离线终态源，只测单实例串行复用与独立会话并发吞吐，不模拟网络延迟。
type throughputModel struct{ calls atomic.Int64 }

func (*throughputModel) Provider() shared2.Provider { return shared2.ProviderCustom }
func (m *throughputModel) CompleteStream(ctx context.Context, _ *llm.CompletionRequest) (<-chan *llm.StreamChunk, error) {
	m.calls.Add(1)
	ch := make(chan *llm.StreamChunk, 1)
	ch <- &llm.StreamChunk{Done: true, FinishReason: "stop", Content: "回执"}
	close(ch)
	return ch, nil
}

// BenchmarkAgentSessions 对比单 Agent 实例串行执行与多独立会话并发执行的吞吐。
// K-15 约束单个 Agent 实例禁止并发复用（忙时快速返回 KindConflict），因此单实例路径串行执行，并发流量使用独立实例。
func BenchmarkAgentSessions(b *testing.B) {
	factory := func(b *testing.B, model *throughputModel) *ConfigurableAgent {
		a, err := Build(context.Background(), Spec{Client: model})
		if err != nil {
			b.Fatal(err)
		}
		return a
	}

	b.Run("单实例串行", func(b *testing.B) {
		model := &throughputModel{}
		r := factory(b, model).AsRunnable()
		var completed int64
		b.ReportAllocs()
		b.ResetTimer()
		for i := 0; i < b.N; i++ {
			out, err := r.Invoke(context.Background(), "核验")
			if err != nil || out.Result != "回执" {
				b.Fatal("执行失败", err)
			}
			completed++
		}
		b.StopTimer()
		if completed != int64(b.N) || model.calls.Load() != int64(b.N) {
			b.Fatal("执行次数不符")
		}
	})

	b.Run("独立会话", func(b *testing.B) {
		model := &throughputModel{}
		var completed atomic.Int64
		b.ReportAllocs()
		b.ResetTimer()
		b.RunParallel(func(pb *testing.PB) {
			r := factory(b, model).AsRunnable()
			for pb.Next() {
				out, err := r.Invoke(context.Background(), "核验")
				if err != nil || out.Result != "回执" {
					b.Error("执行失败", err)
					return
				}
				completed.Add(1)
			}
		})
		b.StopTimer()
		if completed.Load() != int64(b.N) || model.calls.Load() != int64(b.N) {
			b.Fatal("执行次数不符")
		}
	})
}

var _ llm.Client = (*throughputModel)(nil)
