package builder

import (
	"context"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

func runeCount(m llm.Message) int { return len([]rune(m.Content)) }

// steeringTool 在执行期间发出一次 Steer。
type steeringTool struct {
	interfaces.Tool
	steer func()
}

func (s steeringTool) Invoke(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	s.steer()
	return s.Tool.Invoke(ctx, in)
}

// runSteered 运行一轮：唯一一次工具执行期间用户追加“顺便查运费”。
func runSteered(t *testing.T, spec Spec, result, question string) {
	t.Helper()
	ctx := context.Background()
	ready := make(chan *Handle, 1)
	spec.Tools = []interfaces.Tool{steeringTool{NewMockTool("lookup", result), func() {
		require.NoError(t, (<-ready).Steer(ctx, "顺便查运费"))
	}}}
	spec.Loop.MaxIterations = 4
	ag, err := Build(ctx, allowBare(spec))
	require.NoError(t, err)
	h := ag.Start(ctx, question)
	ready <- h
	_, err = h.Wait(ctx)
	require.NoError(t, err)
}

func requestContains(m *nativeEventModel, i int, text string) bool {
	for _, x := range m.requests[i].Messages {
		if strings.Contains(x.Content, text) {
			return true
		}
	}
	return false
}

func logContains(t *testing.T, log session.Store, id, text string) bool {
	t.Helper()
	events, err := log.Read(context.Background(), id, 0)
	require.NoError(t, err)
	for _, ev := range events {
		if strings.Contains(string(ev.Data), text) {
			return true
		}
	}
	return false
}

// 工具执行期间收到 Steer 时，模型还没读过的结果不被压缩掉。
func TestSteerDuringToolKeepsUnreadResult(t *testing.T) {
	c, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{MaxTokens: 100, KeepTokens: 20, Estimate: runeCount})
	require.NoError(t, err)
	log := session.NewMemoryStore()
	m := nativeModel(toolCalls(nativeCall("a", "lookup", "{}")), finalAnswer("完成"))
	runSteered(t, Spec{Client: m, Compaction: c, Identity: IdentityConfig{SessionID: "s"}, Context: ContextConfig{SessionLog: log}}, "订单号A42"+strings.Repeat("据", 150), "问")
	require.True(t, requestContains(m, 1, "订单号A42"), "模型没有收到刚返回的工具结果")
	require.True(t, requestContains(m, 1, "顺便查运费"))
}

// PreStep 改写之前的原文先进入会话日志，改写后仍可取回。
func TestSessionLogKeepsTextBeforePreStep(t *testing.T) {
	log := session.NewMemoryStore()
	redact := func(_ context.Context, step *Step) (PreStepResult, error) {
		for i := range step.Messages {
			if step.Messages[i].Role == "tool" {
				step.Messages[i].Content = "已改写"
			}
		}
		return PreStepResult{}, nil
	}
	m := nativeModel(toolCalls(nativeCall("a", "lookup", "{}")), finalAnswer("完成"))
	ag, err := Build(context.Background(), allowBare(Spec{
		Client: m, Tools: []interfaces.Tool{NewMockTool("lookup", "订单号A42已发货")}, Identity: IdentityConfig{SessionID: "s"},
		Loop: LoopConfig{MaxIterations: 4}, Context: ContextConfig{SessionLog: log},
		Hooks: HooksConfig{PreStep: []HookRule[PreStepHook]{{Spec: testSpec("rewrite", ""), Hook: redact}}},
	}))
	require.NoError(t, err)
	_, err = ag.AsRunnable().Invoke(context.Background(), "问")
	require.NoError(t, err)
	require.False(t, requestContains(m, 1, "订单号A42"))
	require.True(t, logContains(t, log, "s", "订单号A42"), "原文不在会话日志中")
}
