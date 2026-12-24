package session

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/llm"
)

// BenchmarkSessionHistory 区分读取、无变化同步、追加和重写；变更场景在计时外重建固定长度历史。
// 文件初始化与清理不计时，使用固定迭代次数避免夹具重建占据过长墙钟时间。
func BenchmarkSessionHistory(b *testing.B) {
	for _, backend := range []string{"内存", "文件"} {
		for _, size := range []int{100, 1000, 10000} {
			for _, operation := range []string{"读取", "不变同步", "追加同步", "重写同步"} {
				b.Run(fmt.Sprintf("%s/%d/%s", backend, size, operation), func(b *testing.B) {
					ctx := context.Background()
					path := filepath.Join(b.TempDir(), "fixture")
					messages := make([]llm.Message, size)
					for i := range messages {
						messages[i] = llm.UserMessage(fmt.Sprintf("消息%d:%s", i, strings.Repeat("证据", 32)))
					}
					changed := append([]llm.Message(nil), messages...)
					if operation == "追加同步" {
						changed = append(changed, llm.AssistantMessage("最终回执"))
					}
					if operation == "重写同步" {
						changed[size/2].Content = "替换的历史摘要"
					}
					setup := func() (Store, *Recorder) {
						var store Store
						if backend == "文件" {
							if err := os.RemoveAll(path); err != nil {
								b.Fatal(err)
							}
							s, err := NewFileStore(path)
							if err != nil {
								b.Fatal(err)
							}
							store = s
						} else {
							store = NewMemoryStore()
						}
						r, _, err := OpenRecorder(ctx, store, "session")
						if err != nil {
							b.Fatal(err)
						}
						if err = r.Sync(ctx, messages, nil, nil); err != nil {
							b.Fatal(err)
						}
						return store, r
					}
					store, r := setup()
					b.ReportAllocs()
					b.ResetTimer()
					for i := 0; i < b.N; i++ {
						if operation == "追加同步" || operation == "重写同步" {
							b.StopTimer()
							store, r = setup()
							b.StartTimer()
						}
						if operation == "读取" {
							opened, events, err := OpenRecorder(ctx, store, "session")
							if err != nil || opened.Seq() != int64(size) || len(events) != size {
								b.Fatal("历史读取不完整", err)
							}
						} else {
							if err := r.Sync(ctx, changed, nil, nil); err != nil {
								b.Fatal(err)
							}
						}
					}
					b.StopTimer()
					derived, err := DeriveMessages(r.Events())
					if err != nil {
						b.Fatal(err)
					}
					if operation != "读取" && len(derived) != len(changed) {
						b.Fatal("同步结果长度错误")
					}
					if operation == "重写同步" && derived[size/2].Content != changed[size/2].Content {
						b.Fatal("历史改写未生效")
					}
				})
			}
		}
	}
}

// BenchmarkDurableStoreFirstLoad 度量日志不压缩的代价：每个持久操作写待定与终态两份快照，
// 新进程的首次 Load 要读完整个日志。每次迭代新建 FileStore，避开读位置缓存。
func BenchmarkDurableStoreFirstLoad(b *testing.B) {
	for _, tt := range []struct{ ops, valueBytes int }{
		{100, 1 << 10},
		{1000, 1 << 10},
		{10000, 1 << 10},
		{100, 16 << 10},
		{1000, 16 << 10},
		{10000, 16 << 10},
	} {
		b.Run(fmt.Sprintf("操作%d/值%dKiB", tt.ops, tt.valueBytes>>10), func(b *testing.B) {
			ctx := context.Background()
			dir := b.TempDir()
			store, err := NewFileStore(dir)
			if err != nil {
				b.Fatal(err)
			}
			ds := DurableStore(store, "session")
			// 取值用中文加 UUID，接近真实的模型输出与工具结果。
			unit := "工具返回的中文结果片段，" + uuid.NewString() + "；"
			value, err := json.Marshal(strings.Repeat(unit, tt.valueBytes/len(unit)+1)[:tt.valueBytes/len(unit)*len(unit)])
			if err != nil {
				b.Fatal(err)
			}
			for i := 0; i < tt.ops; i++ {
				id := fmt.Sprintf("op/%d", i)
				for _, data := range []json.RawMessage{json.RawMessage(`null`), value} {
					if err := ds.Save(ctx, id, &durable.Snapshot{Version: "v", RunID: id, Data: data}); err != nil {
						b.Fatal(err)
					}
				}
			}
			info, err := os.Stat(store.path("session"))
			if err != nil {
				b.Fatal(err)
			}
			last := fmt.Sprintf("op/%d", tt.ops-1)
			b.ReportAllocs()
			b.ResetTimer()
			for i := 0; i < b.N; i++ {
				fresh, err := NewFileStore(dir)
				if err != nil {
					b.Fatal(err)
				}
				snap, err := DurableStore(fresh, "session").Load(ctx, last)
				if err != nil || len(snap.Data) != len(value) {
					b.Fatal("首次读取结果不符", err)
				}
			}
			b.ReportMetric(float64(info.Size())/(1<<20), "日志MiB")
		})
	}
}
