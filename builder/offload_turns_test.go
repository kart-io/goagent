package builder

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

const offloadedText = "很长的查询证据"

func offloadSpec(m llm.ToolStreamClient, log session.Store, o *contextpolicy.Offload, result string) Spec {
	return allowBare(Spec{
		Client: m, Tools: []interfaces.Tool{NewMockTool("lookup", result), o},
		Identity: IdentityConfig{SessionID: "s", DurableScope: "offload-turns"}, Loop: LoopConfig{MaxIterations: 4},
		Context: ContextConfig{SessionLog: log, Offloads: []*contextpolicy.Offload{o}},
	})
}

func lookupUntilFinal() *nativeEventModel {
	return nativeModel(toolCalls(nativeCall("b", "lookup", "{}")), toolCalls(nativeCall("c", "lookup", "{}")), toolCalls(nativeCall("d", "lookup", "{}")), finalAnswer("完成"))
}

// 轮次结束后会话历史里是原文而不是引用：引用所在作用域随执行结束释放，下一轮读取与最后一次请求都不能依赖它。
func TestOffloadedResultsSurviveTurnEnd(t *testing.T) {
	ctx := context.Background()
	for name, second := range map[string]*nativeEventModel{
		"下一轮读取":      nativeModel(toolCalls(nativeCall("r", constants.ToolReadContextResult, `{"key":"r1"}`)), finalAnswer("完成")),
		"下一轮到最后一次请求": lookupUntilFinal(),
	} {
		t.Run(name, func(t *testing.T) {
			log := session.NewMemoryStore()
			o := newOffload(t, contextpolicy.OffloadConfig{Store: contextpolicy.NewMemoryStore(), MaxToolResultRunes: 3})
			first := nativeModel(toolCalls(nativeCall("a", "lookup", "{}")), finalAnswer("第一轮完成"))
			ag, err := Build(ctx, offloadSpec(first, log, o, offloadedText))
			require.NoError(t, err)
			_, err = ag.AsRunnable().Invoke(ctx, "第一问")
			require.NoError(t, err)
			require.False(t, requestContains(first, 1, offloadedText), "请求里是引用")
			derived, err := session.DeriveMessages(sessionEvents(t, log, "s"))
			require.NoError(t, err)
			require.Contains(t, derived[2].Content, offloadedText)
			require.Equal(t, llm.KindNone, derived[2].Kind)

			ag, err = Build(ctx, offloadSpec(second, log, o, "短"))
			require.NoError(t, err)
			_, err = ag.AsRunnable().Invoke(ctx, "第二问")
			require.NoError(t, err)
			require.False(t, requestContains(second, 0, offloadedText), "新一轮重新外置")
			require.True(t, requestContains(second, len(second.requests)-1, offloadedText))
		})
	}
}

// 没有会话日志时，Handle 的 Followup 沿用内存对话，同样得到原文。
func TestOffloadedResultsSurviveFollowup(t *testing.T) {
	ctx := context.Background()
	o := newOffload(t, contextpolicy.OffloadConfig{Store: contextpolicy.NewMemoryStore(), MaxToolResultRunes: 3})
	m := nativeModel(toolCalls(nativeCall("a", "lookup", "{}")), finalAnswer("第一轮完成"),
		toolCalls(nativeCall("r", constants.ToolReadContextResult, `{"key":"r1"}`)), finalAnswer("完成"))
	// 第一轮停在首次请求前，追加的消息必在本轮结束前入队；句柄结束后按约定拒收。
	started, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	spec := offloadSpec(m, nil, o, offloadedText)
	spec.Hooks.RequestHooks = []HookRule[RequestHook]{{Spec: testSpec("request", ""), Hook: func(context.Context, *ModelRequest) error {
		once.Do(func() {
			close(started)
			<-release
		})
		return nil
	}}}
	ag, err := Build(ctx, spec)
	require.NoError(t, err)
	h := ag.Start(ctx, "第一问")
	<-started
	require.NoError(t, h.Followup(ctx, "第二问"))
	close(release)
	_, err = h.Wait(ctx)
	require.NoError(t, err)
	require.True(t, requestContains(m, 3, offloadedText))
}

// 持久执行每轮一个执行键：第二轮不依赖第一轮的作用域；重放已完成的轮次得到同样的日志。
func TestOffloadedResultsSurviveDurableTurns(t *testing.T) {
	file, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	results, err := contextpolicy.NewDurableResultStore(file)
	require.NoError(t, err)
	log := session.NewMemoryStore()
	run := func(key string, m *nativeEventModel, result string) {
		t.Helper()
		o := newOffload(t, contextpolicy.OffloadConfig{Store: results, MaxToolResultRunes: 3})
		s := offloadSpec(m, log, o, result)
		s.Tools, s.ToolOverrides = dispatched(t, s.Tools...), nil
		ag, err := Build(context.Background(), s)
		require.NoError(t, err)
		_, err = ag.AsRunnable().Invoke(durable.WithJournal(durable.WithExecutionKey(context.Background(), key), file), key)
		require.NoError(t, err)
	}
	run("turn-1", nativeModel(toolCalls(nativeCall("a", "lookup", "{}")), finalAnswer("第一轮完成")), offloadedText)
	before := len(sessionEvents(t, log, "s"))
	run("turn-1", nativeModel(), offloadedText)
	require.Len(t, sessionEvents(t, log, "s"), before, "重放不重复记录")
	run("turn-2", lookupUntilFinal(), "短")
}
