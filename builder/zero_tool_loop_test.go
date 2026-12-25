package builder

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
)

// TestZeroToolCompactionAndRecovery 验证零工具 Agent 支持上下文压缩与超长恢复，涵盖工具流客户端与普通客户端。
func TestZeroToolCompactionAndRecovery(t *testing.T) {
	for _, plainClient := range []bool{false, true} {
		name := "ToolStreamClient"
		if plainClient {
			name = "PlainClient"
		}
		t.Run(name+"/跨轮压缩", func(t *testing.T) {
			ctx := context.Background()
			log := session.NewMemoryStore()
			c, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{
				MaxTokens:  60,
				KeepTokens: 20,
				Estimate:   func(m llm.Message) int { return len([]rune(m.Content)) },
			})
			require.NoError(t, err)
			model := mocks.NewScriptedClient(
				mocks.TextReply("第一答", strings.Repeat("答", 30)),
				mocks.TextReply("第二答", "第二轮回答"),
			)
			var client llm.Client = model
			if plainClient {
				client = plainSessionClient{model}
			}
			agent, err := Build(ctx, Spec{
				Client:     client,
				Compaction: c,
				Identity:   IdentityConfig{SessionID: "s-zero-compact"},
				Context:    ContextConfig{SessionLog: log},
			})
			require.NoError(t, err)

			_, err = agent.AsRunnable().Invoke(ctx, "秘密编号是 42，"+strings.Repeat("补", 30))
			require.NoError(t, err)
			out, err := agent.AsRunnable().Invoke(ctx, "第二个问题")
			require.NoError(t, err)
			require.Equal(t, "第二轮回答", out.Result)

			second := model.Requests()[1].Messages
			require.True(t, slicesContainSummary(second), "第二轮请求应含摘要")
			for _, m := range second {
				require.NotContains(t, m.Content, "秘密编号", "被压缩的原文不应再发给模型")
			}
		})

		t.Run(name+"/超长报错压缩重试", func(t *testing.T) {
			ctx := context.Background()
			c, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{
				MaxTokens:  1000,
				KeepTokens: 100,
				Estimate:   func(m llm.Message) int { return len([]rune(m.Content)) },
			})
			require.NoError(t, err)
			tooLarge := &llm.ProviderError{StatusCode: 413, Err: errors.New("request_too_large")}
			model := mocks.NewScriptedClient(
				mocks.TextReply("第一答", "第一答"),
				mocks.ScriptedRule{Name: "超长", Respond: func(context.Context, *llm.CompletionRequest) (mocks.ScriptedReply, error) {
					return mocks.ScriptedReply{}, tooLarge
				}},
				mocks.TextReply("压缩后", "压缩后回答"),
			)
			var client llm.Client = model
			if plainClient {
				client = plainSessionClient{model}
			}
			agent, err := Build(ctx, Spec{
				Client:     client,
				Compaction: c,
				Identity:   IdentityConfig{SessionID: "s-zero-recover"},
				Loop:       LoopConfig{MaxRequestRecoveries: 1},
				Context:    ContextConfig{SessionLog: session.NewMemoryStore()},
			})
			require.NoError(t, err)

			_, err = agent.AsRunnable().Invoke(ctx, "第一问")
			require.NoError(t, err)
			out, err := agent.AsRunnable().Invoke(ctx, "第二问")
			require.NoError(t, err)
			require.Equal(t, "压缩后回答", out.Result)
			require.Len(t, model.Requests(), 3)
			require.True(t, slicesContainSummary(model.Requests()[2].Messages), "重试请求应已压缩")
		})
	}
}

// TestZeroToolLoopExtensionPoints 验证零工具 Agent 可使用 PreStep、ResponseHook、TurnStopping、PromptSections、PromptContexts 与 RequestHook。
func TestZeroToolLoopExtensionPoints(t *testing.T) {
	for _, plainClient := range []bool{false, true} {
		name := "ToolStreamClient"
		if plainClient {
			name = "PlainClient"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			model := mocks.NewScriptedClient(
				mocks.TextReply("草稿", "草稿"),
				mocks.TextReply("定稿", "定稿"),
			)
			var client llm.Client = model
			if plainClient {
				client = plainSessionClient{model}
			}
			var preCalls, respCalls, reqCalls int
			spec := Spec{
				Client: client,
				Loop:   LoopConfig{MaxIterations: 2},
				Context: ContextConfig{
					PromptSections: []PromptSection{{Text: func(PromptScope) string { return "固定段落" }}},
					PromptContexts: []PromptContext{{Text: func(PromptScope) string { return "动态上下文" }}},
				},
				Hooks: HooksConfig{
					PreStep: []HookRule[PreStepHook]{{
						Spec: testSpec("pre", ""),
						Hook: func(_ context.Context, _ *Step) (PreStepResult, error) {
							preCalls++
							return PreStepResult{}, nil
						},
					}},
					ResponseHooks: []HookRule[ResponseHook]{{
						Spec: testSpec("resp", ""),
						Hook: func(_ context.Context, _ *ModelResponse) error {
							respCalls++
							return nil
						},
					}},
					TurnStopping: []HookRule[TurnStoppingHook]{{
						Spec: testSpec("stop", ""),
						Hook: func(_ context.Context, s *Stopping) (string, error) {
							if s.Blocked == 0 {
								return "请补充完善", nil
							}
							return "", nil
						},
					}},
				},
			}
			if !plainClient {
				spec.Hooks.RequestHooks = []HookRule[RequestHook]{{
					Spec: testSpec("req", ""),
					Hook: func(_ context.Context, _ *ModelRequest) error {
						reqCalls++
						return nil
					},
				}}
			}
			agent, err := Build(ctx, spec)
			require.NoError(t, err)
			out, err := agent.AsRunnable().Invoke(ctx, "请写一段说明")
			require.NoError(t, err)
			require.Equal(t, "定稿", out.Result)
			require.Equal(t, 2, preCalls)
			require.Equal(t, 2, respCalls)
			if !plainClient {
				require.Equal(t, 2, reqCalls)
			}
			firstMsgs := model.Requests()[0].Messages
			require.Equal(t, "system", firstMsgs[0].Role)
			require.Contains(t, firstMsgs[0].Content, "固定段落")
			require.Contains(t, firstMsgs[len(firstMsgs)-1].Content, "动态上下文")
		})
	}
}

// TestZeroToolHandleLifecycle 验证零工具 Agent 可通过 Start/StartWithEvents 运行并接受 Followup 与 Steer。
func TestZeroToolHandleLifecycle(t *testing.T) {
	for _, plainClient := range []bool{false, true} {
		name := "ToolStreamClient"
		if plainClient {
			name = "PlainClient"
		}
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			started := make(chan struct{})
			release := make(chan struct{})
			model := mocks.NewScriptedClient(
				mocks.ScriptedRule{Name: "第一轮", Respond: func(context.Context, *llm.CompletionRequest) (mocks.ScriptedReply, error) {
					close(started)
					<-release
					return mocks.ScriptedReply{Text: "初稿"}, nil
				}},
				mocks.TextReply("纠偏后", "修订版"),
				mocks.TextReply("续问", "后续回答"),
			)
			var client llm.Client = model
			if plainClient {
				client = plainSessionClient{model}
			}
			agent, err := Build(ctx, Spec{Client: client})
			require.NoError(t, err)

			var steps []string
			h := agent.StartWithEvents(ctx, "写草稿", func(ev AgentEvent) {
				if ev.Type == "step" {
					steps = append(steps, ev.Step)
				}
			})
			select {
			case <-started:
			case <-h.done:
				_, err := h.Wait(ctx)
				require.NoError(t, err)
				t.Fatal("句柄在模型开始前结束")
			}
			require.NoError(t, h.Steer(ctx, "顺便加上例子"))
			require.NoError(t, h.Followup(ctx, "再来一段总结"))
			close(release)

			out, err := h.Wait(ctx)
			require.NoError(t, err)
			require.Equal(t, "后续回答", out.Result)
			require.Len(t, model.Requests(), 3)
			require.Contains(t, steps, "model_start")
		})
	}
}
