package memeval

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/memory"
)

var firstDay = time.Date(2023, 5, 1, 9, 0, 0, 0, time.UTC)

func daySession(id string, day int, text string) Session {
	return Session{ID: id, Date: firstDay.AddDate(0, 0, day), Turns: []llm.Message{llm.UserMessage(text)}}
}

// cityExtractor 从对话中抽取用户所在的城市。
func cityExtractor() fakeModel {
	return fakeModel{reply: func(system, user string) string {
		if !strings.Contains(system, "抽取") {
			return `{"op":"add"}`
		}
		for _, city := range []string{"北京", "上海"} {
			if strings.Contains(user, city) {
				return `{"memories":[{"kind":"fact","content":"用户住在` + city + `","importance":0.9}]}`
			}
		}
		return `{"memories":[]}`
	}}
}

func memorySystem(t *testing.T, cfg memory.Config) *Memory {
	return &Memory{Label: "memory", Dir: t.TempDir(), Configure: func(s session.Store) memory.Config {
		cfg.Sessions = s
		return cfg
	}}
}

// 任务登记时因数据量达到上限被丢弃：报错，而不是一直等它完成。
func TestMemoryIngestFailsWhenJobIsDropped(t *testing.T) {
	noBackoff(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err := memorySystem(t, memory.Config{Model: cityExtractor(), MaxStateBytes: 1}).
		Ingest(ctx, Case{ID: "c", Sessions: []Session{daySession("s1", 0, "我住在北京")}})
	require.ErrorContains(t, err, "s1")
	require.NotErrorIs(t, err, context.DeadlineExceeded)
}

// 后台预算耗尽后任务保持待处理且不计次数：没有进展时报错。
func TestMemoryIngestFailsWhenBudgetIsExhausted(t *testing.T) {
	noBackoff(t)
	st, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	b, err := budget.NewDurable(budget.Config{RootKey: "r", Version: "1", MaxModelRequests: 1, MaxReservedTokens: 100000, TokenPolicyVersion: "1"}, st)
	require.NoError(t, err)
	sys := memorySystem(t, memory.Config{Model: cityExtractor(), Background: &memory.BackgroundConfig{
		Budget: b, MaxInputRunes: 10000, MaxOutputRunes: 1000, MaxOutputTokens: 32, MaxDerivationsPerPass: 1, EstimatorVersion: "1",
		EstimateChat: func(*llm.CompletionRequest) (int, error) { return 64, nil }, EstimateEmbedding: func(string) (int, error) { return 8, nil }, SingleRequestClients: true,
	}})
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, err = sys.Ingest(ctx, Case{ID: "c", Sessions: []Session{daySession("s1", 0, "我住在北京"), daySession("s2", 1, "今天天气不错")}})
	require.ErrorContains(t, err, "s2")
	require.NotErrorIs(t, err, context.DeadlineExceeded)
}

// 抽取完成之后的反思失败时重试反思；重试用尽才放弃整个 Case。每次反思含一次 JSON 修正，共两次调用。
func TestMemoryIngestRetriesMaintenance(t *testing.T) {
	noBackoff(t)
	for _, tt := range []struct {
		name     string
		failures int
		wantErr  bool
	}{{"重试后成功", 2, false}, {"重试用尽", 1000, true}} {
		t.Run(tt.name, func(t *testing.T) {
			calls, reflected := 0, false
			model := fakeModel{reply: func(system, _ string) string {
				if strings.Contains(system, "抽取") {
					return `{"memories":[{"kind":"episode","content":"用户去了北京","importance":0.9}]}`
				}
				if calls++; calls <= tt.failures {
					return "服务暂时不可用"
				}
				reflected = true
				return `{"insights":[{"content":"用户常出差","importance":0.5}]}`
			}}
			_, err := memorySystem(t, memory.Config{Model: model, ReflectionThreshold: 0.5}).
				Ingest(context.Background(), Case{ID: "c", Sessions: []Session{daySession("s1", 0, "我去了北京")}})
			if tt.wantErr {
				require.Error(t, err)
				require.Equal(t, 2*chatAttempts, calls)
				return
			}
			require.NoError(t, err)
			require.True(t, reflected, "反思须真正重做")
		})
	}
}

// 同一 Case 中会话 ID 重复时两段都抽取。
func TestMemoryIngestHandlesRepeatedSessionID(t *testing.T) {
	r, err := memorySystem(t, memory.Config{Model: cityExtractor()}).
		Ingest(context.Background(), Case{ID: "c", Sessions: []Session{daySession("s1", 0, "我住在北京"), daySession("s1", 1, "我搬到上海了")}})
	require.NoError(t, err)
	got, err := r.Context(context.Background(), Question{Text: "用户住在哪里"})
	require.NoError(t, err)
	require.Contains(t, got.Text, "上海")
}

// 预算只剩会话末尾的换行时，不把该会话算作依据。
func TestRecentSkipsBlankTail(t *testing.T) {
	last := daySession("s2", 1, "今天天气不错")
	full, err := recentCase{c: Case{Sessions: []Session{last}}, runes: 1000}.Context(context.Background(), Question{})
	require.NoError(t, err)
	got, err := recentCase{c: Case{Sessions: []Session{daySession("s1", 0, "我住在北京"), last}}, runes: len([]rune(full.Text)) + 2}.Context(context.Background(), Question{})
	require.NoError(t, err)
	require.Equal(t, []string{"s2"}, got.Sessions)
	require.Equal(t, full.Text, got.Text)
}
