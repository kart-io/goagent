package builder

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

// TestAgentLifelongSessionBinding 验证 K-15：一个 ConfigurableAgent 实例终身绑定单一会话，切换会话直接报 KindConflict。
func TestAgentLifelongSessionBinding(t *testing.T) {
	t.Run("显式配置SessionID时首次与后续换会话均报错", func(t *testing.T) {
		model := mocks.NewScriptedClient(mocks.TextReply("r1", "ok1"), mocks.TextReply("r2", "ok2"))
		agent, err := Build(context.Background(), Spec{
			Client:   model,
			Identity: IdentityConfig{SessionID: "sess-a"},
			Context:  ContextConfig{SessionLog: session.NewMemoryStore()},
		})
		require.NoError(t, err)

		// 首次调用即传入不同会话应被拒绝，且不调用模型。
		_, err = agent.AsRunnable().Invoke(tools.WithSessionID(context.Background(), "sess-b"), "hi")
		require.Error(t, err)
		require.Equal(t, agentErrors.KindConflict, agentErrors.KindOf(err), "%v", err)
		require.Empty(t, model.Requests())

		// 默认 ctx 与同会话 ctx 均正常执行。
		out, err := agent.AsRunnable().Invoke(context.Background(), "hello")
		require.NoError(t, err)
		require.Equal(t, "ok1", out.Result)

		out, err = agent.AsRunnable().Invoke(tools.WithSessionID(context.Background(), "sess-a"), "again")
		require.NoError(t, err)
		require.Equal(t, "ok2", out.Result)

		// 再次切换会话仍拒绝。
		_, err = agent.AsRunnable().Invoke(tools.WithSessionID(context.Background(), "sess-b"), "switch")
		require.Error(t, err)
		require.Equal(t, agentErrors.KindConflict, agentErrors.KindOf(err), "%v", err)
		require.Len(t, model.Requests(), 2)
	})

	t.Run("未显式配置SessionID时首次执行锁定会话", func(t *testing.T) {
		model := mocks.NewScriptedClient(mocks.TextReply("r1", "ok1"), mocks.TextReply("r2", "ok2"))
		agent, err := Build(context.Background(), Spec{Client: model})
		require.NoError(t, err)

		out, err := agent.AsRunnable().Invoke(tools.WithSessionID(context.Background(), "first-sess"), "hi")
		require.NoError(t, err)
		require.Equal(t, "ok1", out.Result)

		out, err = agent.AsRunnable().Invoke(tools.WithSessionID(context.Background(), "first-sess"), "again")
		require.NoError(t, err)
		require.Equal(t, "ok2", out.Result)

		// 切到其他会话或退回未带会话的默认随机 ID 均拒绝。
		for _, ctx := range []context.Context{
			tools.WithSessionID(context.Background(), "second-sess"),
			context.Background(),
		} {
			_, err = agent.AsRunnable().Invoke(ctx, "switch")
			require.Error(t, err)
			require.Equal(t, agentErrors.KindConflict, agentErrors.KindOf(err), "%v", err)
		}
		require.Len(t, model.Requests(), 2)
	})

	t.Run("构建ctx绑定会话时终身锁定该会话", func(t *testing.T) {
		model := mocks.NewScriptedClient(mocks.TextReply("r1", "ok"))
		agent, err := Build(tools.WithSessionID(context.Background(), "ctx-sess"), Spec{Client: model})
		require.NoError(t, err)

		_, err = agent.AsRunnable().Invoke(tools.WithSessionID(context.Background(), "other-sess"), "hi")
		require.Error(t, err)
		require.Equal(t, agentErrors.KindConflict, agentErrors.KindOf(err), "%v", err)
		require.Empty(t, model.Requests())

		out, err := agent.AsRunnable().Invoke(context.Background(), "hi")
		require.NoError(t, err)
		require.Equal(t, "ok", out.Result)
	})
}

// TestAgentBusyFailsFastWithoutQueueing 验证 K-15：实例忙时各入口立即返回 KindConflict，不排队消耗超时。
func TestAgentBusyFailsFastWithoutQueueing(t *testing.T) {
	for _, entry := range []string{"invoke", "stream", "events", "handle"} {
		t.Run(entry, func(t *testing.T) {
			started := make(chan struct{})
			release := make(chan struct{})
			model := mocks.NewScriptedClient(
				mocks.ScriptedRule{Name: "block", Respond: func(ctx context.Context, _ *llm.CompletionRequest) (mocks.ScriptedReply, error) {
					close(started)
					select {
					case <-release:
						return mocks.ScriptedReply{Text: "first"}, nil
					case <-ctx.Done():
						return mocks.ScriptedReply{}, ctx.Err()
					}
				}},
				mocks.TextReply("next", "second"),
			)
			agent, err := Build(context.Background(), Spec{
				Client: model,
				Loop:   LoopConfig{Timeout: 5 * time.Second},
			})
			require.NoError(t, err)

			firstDone := make(chan error, 1)
			go func() {
				_, e := agent.AsRunnable().Invoke(context.Background(), "first")
				firstDone <- e
			}()
			<-started

			begin := time.Now()
			var busyErr error
			switch entry {
			case "invoke":
				_, busyErr = agent.AsRunnable().Invoke(context.Background(), "second")
			case "stream":
				ch, e := agent.AsRunnable().Stream(context.Background(), "second")
				busyErr = e
				if e == nil {
					for chunk := range ch {
						if chunk.Error != nil {
							busyErr = chunk.Error
						}
					}
				}
			case "events":
				ch, e := agent.ExecuteStream(context.Background(), "second")
				busyErr = e
				if e == nil {
					for ev := range ch {
						if ev.Error != nil {
							busyErr = ev.Error
						}
					}
				}
			case "handle":
				_, busyErr = agent.Start(context.Background(), "second").Wait(context.Background())
			}
			elapsed := time.Since(begin)
			require.Error(t, busyErr)
			require.Equal(t, agentErrors.KindConflict, agentErrors.KindOf(busyErr), "%v", busyErr)
			require.Less(t, elapsed, 500*time.Millisecond, "忙时必须立即报错，不能排队等待")

			close(release)
			require.NoError(t, <-firstDone)

			out, err := agent.AsRunnable().Invoke(context.Background(), "after")
			require.NoError(t, err)
			require.Equal(t, "second", out.Result)
		})
	}
}
