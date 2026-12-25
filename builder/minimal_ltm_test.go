package builder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/cache"
	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
)

// minimalLTM 是除 *memory.Memory 外的第二个最小 interfaces.LongTermMemory 实现：
// 不实现可选的 interfaces.MemoryCacheErasure，用于验证 K-06 拆接口后新后端可直接接入 Builder。
type minimalLTM struct {
	mu       sync.Mutex
	ns       []string
	entries  map[string]string
	enqueued []interfaces.MemoryTurnJob
}

var _ interfaces.LongTermMemory = (*minimalLTM)(nil)

func newMinimalLTM(ns ...string) *minimalLTM {
	return &minimalLTM{ns: slices.Clone(ns), entries: map[string]string{}}
}

func (*minimalLTM) RecallPrefix() string { return "[minimal-memory]\n" }

func (m *minimalLTM) NamespaceFrom(context.Context) []string { return slices.Clone(m.ns) }

func (m *minimalLTM) BindTurn(ctx context.Context, stored []byte) (context.Context, []byte, [][]string, error) {
	if len(stored) > 0 {
		return ctx, stored, [][]string{slices.Clone(m.ns)}, nil
	}
	raw, err := json.Marshal(m.ns)
	return ctx, raw, [][]string{slices.Clone(m.ns)}, err
}

func (m *minimalLTM) EnqueueTurn(_ context.Context, job interfaces.MemoryTurnJob) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.enqueued = append(m.enqueued, job)
	return nil
}

func (m *minimalLTM) SnapshotRecall(_ context.Context, query string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var ids []string
	for id, text := range m.entries {
		if query == "" || strings.Contains(text, query) || strings.Contains(query, id) {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return json.Marshal(ids)
}

func (m *minimalLTM) HydrateRecall(_ context.Context, snapshot, refs []byte) (string, []byte, string, error) {
	src := snapshot
	if len(refs) > 0 {
		src = refs
	}
	var ids []string
	if len(src) > 0 {
		if err := json.Unmarshal(src, &ids); err != nil {
			return "", nil, "", err
		}
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	var adopted []string
	var lines []string
	for _, id := range ids {
		if text, ok := m.entries[id]; ok {
			adopted = append(adopted, id)
			lines = append(lines, "- "+text)
		}
	}
	if len(adopted) == 0 {
		if len(refs) > 0 && len(ids) > 0 {
			sum := sha256.Sum256(refs)
			return "", refs, hex.EncodeToString(sum[:8]), nil
		}
		return "", []byte("[]"), "", nil
	}
	adoptedRaw, err := json.Marshal(adopted)
	if err != nil {
		return "", nil, "", err
	}
	sum := sha256.Sum256(adoptedRaw)
	return m.RecallPrefix() + strings.Join(lines, "\n"), adoptedRaw, hex.EncodeToString(sum[:8]), nil
}

// K-06：第二个最小 LongTermMemory 实现（无 MemoryCacheErasure）能完整接入 Builder、持久重放与 ModelCache。
func TestK06SecondMinimalLongTermMemoryImplementation(t *testing.T) {
	ltm := newMinimalLTM("tenant-1", "alice")
	ltm.entries["coffee"] = "用户喜欢浅烘手冲咖啡"

	// 编译期确认 minimalLTM 未实现 MemoryCacheErasure。
	_, hasCacheErasure := any(ltm).(interfaces.MemoryCacheErasure)
	require.False(t, hasCacheErasure)

	model := mocks.NewScriptedClient(mocks.TextReply("推荐", "推荐埃塞俄比亚浅烘豆"))

	sessions := session.NewMemoryStore()
	journal, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)

	agent, err := Build(context.Background(), Spec{
		Client:   model,
		Identity: IdentityConfig{SessionID: "s-min", DurableScope: "min-ltm"},
		Context: ContextConfig{
			SessionLog:     sessions,
			LongTermMemory: ltm,
		},
	})
	require.NoError(t, err)

	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "run-min-1"), journal)
	out, err := agent.AsRunnable().Invoke(ctx, "coffee")
	require.NoError(t, err)
	require.Equal(t, "推荐埃塞俄比亚浅烘豆", out.Result)
	reqs := model.Requests()
	require.Len(t, reqs, 1)
	require.True(t, slices.ContainsFunc(reqs[0].Messages, func(m llm.Message) bool {
		return strings.Contains(m.Content, "用户喜欢浅烘手冲咖啡")
	}), "最小实现应成功注入召回内容")
	require.Len(t, ltm.enqueued, 1, "轮次结束应登记抽取任务")

	tagKey := []byte("0123456789abcdef0123456789abcdef")
	// ModelCache 校验：EraseRequired 要求实现 MemoryCacheErasure，未实现时 Build 失败关闭；EraseOff 允许构建。
	_, err = Build(context.Background(), Spec{
		Client:   model,
		Identity: IdentityConfig{SessionID: "s-mc-req"},
		Model: ModelConfig{
			ModelCache: &ModelCache{
				Cache:  cache.NewSimpleCache(time.Minute),
				TTL:    time.Minute,
				TagKey: tagKey,
				Erase:  EraseRequired,
			},
		},
		Context: ContextConfig{
			SessionLog:     sessions,
			LongTermMemory: ltm,
		},
	})
	require.Error(t, err)
	require.ErrorContains(t, err, "MemoryCacheErasure")

	_, err = Build(context.Background(), Spec{
		Client:   model,
		Identity: IdentityConfig{SessionID: "s-mc-off"},
		Model: ModelConfig{
			ModelCache: &ModelCache{
				Cache: cache.NewSimpleCache(time.Minute),
				TTL:   time.Minute,
				Erase: EraseOff,
			},
		},
		Context: ContextConfig{
			SessionLog:     sessions,
			LongTermMemory: ltm,
		},
	})
	require.NoError(t, err)
}
