package builder

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

func TestBuiltAgentKeepsItsConfigurationAndSession(t *testing.T) {
	ctx := context.Background()
	model := newScriptModel(answer("原会话回答"), answer("新会话回答"))
	log := session.NewMemoryStore()
	spec := allowBare(Spec{
		Client:   model,
		Tools:    []interfaces.Tool{plainTool()},
		Metadata: map[string]any{"owner": "original"}, Identity: IdentityConfig{SessionID: "original"}, Model: ModelConfig{MaxTokens: 10}, Context: ContextConfig{SessionLog: log},
	})
	spec.Loop.Unbounded = true
	original, err := Build(ctx, spec)
	require.NoError(t, err)

	spec.Identity.SessionID = "next"
	spec.Model.MaxTokens = 20
	spec.Metadata["owner"] = "next"
	next, err := Build(ctx, spec)
	require.NoError(t, err)
	out, err := original.AsRunnable().Invoke(ctx, "原会话输入")
	require.NoError(t, err)
	require.Equal(t, 10, model.request(0).MaxTokens, "后续构建配置不能追溯修改已有 Agent")
	require.Equal(t, "original", out.Metadata["owner"])
	require.Equal(t, "original", original.GetMetrics()["session_id"])
	require.Len(t, sessionMessages(t, log, "original"), 2, "会话日志应使用构建时的会话身份")
	_, err = log.Read(ctx, "next", 0)
	require.ErrorIs(t, err, session.ErrSessionNotFound, "尚未执行的会话没有日志")

	out, err = next.AsRunnable().Invoke(ctx, "新会话输入")
	require.NoError(t, err)
	require.Equal(t, 20, model.request(1).MaxTokens)
	require.Equal(t, "next", out.Metadata["owner"])
	require.Len(t, sessionMessages(t, log, "next"), 2)
}

// sessionMessages 返回会话日志推导出的对话（不含 system）。
func sessionMessages(t *testing.T, log session.Store, id string) []llm.Message {
	t.Helper()
	events, err := log.Read(context.Background(), id, 0)
	require.NoError(t, err)
	messages, err := session.DeriveMessages(events)
	require.NoError(t, err)
	return messages
}

func TestBuiltAgentDoesNotAcquireLaterBuilderHooks(t *testing.T) {
	model := newScriptModel(answer("正常回答"))
	spec := allowBare(Spec{Client: model, Tools: []interfaces.Tool{plainTool()}})
	spec.Loop.Unbounded = true
	agent, err := Build(context.Background(), spec)
	require.NoError(t, err)
	later := errors.New("后续构建专用钩子")
	spec.Hooks.RequestHooks = append(spec.Hooks.RequestHooks, HookRule[RequestHook]{
		Spec: testSpec("request", ""),
		Hook: func(context.Context, *ModelRequest) error { return later },
	})
	out, err := agent.AsRunnable().Invoke(context.Background(), "原配置输入")
	require.NoError(t, err, "已构建 Agent 不应获取后加的钩子")
	require.Equal(t, "正常回答", out.Result)

	next, err := Build(context.Background(), spec)
	require.NoError(t, err)
	_, err = next.AsRunnable().Invoke(context.Background(), "新配置输入")
	require.ErrorIs(t, err, later)
}

// Build 之后修改 Spec 指向的模型缓存与轮次迁移配置，不影响已有 Agent。
func TestBuildSnapshotsPointerConfigs(t *testing.T) {
	first, second := newCountingCache(), newCountingCache()
	migration := &TurnMigrationPolicy{PriorIntents: []func(TurnIntent) TurnIntent{func(i TurnIntent) TurnIntent { return i }}}
	spec := Spec{
		Client:   newCacheModel("dep", textTurn("答案")),
		Identity: IdentityConfig{SessionID: "s", TurnMigration: migration},
		Loop:     LoopConfig{MaxIterations: 2},
		Model:    ModelConfig{ModelCache: &ModelCache{Cache: first, TTL: time.Hour, Scope: scopeOf("租户甲"), TagKey: testTagKey}},
	}
	a, err := Build(context.Background(), spec)
	require.NoError(t, err)

	spec.Model.ModelCache.Cache, spec.Model.ModelCache.Scope = second, scopeOf("租户乙")
	migration.AllowPromptWording, migration.PriorIntents[0] = true, nil
	_, err = a.AsRunnable().Invoke(context.Background(), "问题")
	require.NoError(t, err)
	require.Zero(t, second.sets.Load(), "已有 Agent 仍写入构建时的缓存")
	require.NotZero(t, first.sets.Load())
	require.False(t, a.config.TurnMigration.AllowPromptWording)
	require.NotNil(t, a.config.TurnMigration.PriorIntents[0])
}
