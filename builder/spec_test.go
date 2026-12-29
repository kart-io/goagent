package builder

import (
	"context"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

func TestBuildSpecCollectsAllValidationProblems(t *testing.T) {
	t.Parallel()

	_, err := Build(context.Background(), Spec{
		Client: nil,
		State:  &state.UnifiedState{}, // 缺少 Mechanical
		Retrieval: RetrievalConfig{
			MaxDocuments: -1,
		}, Loop: LoopConfig{MaxIterations: -2},
	})
	require.Error(t, err)
	msg := err.Error()
	require.True(t, strings.Contains(msg, "LLM client is required"), "应包含客户端缺失错误: %s", msg)
	require.True(t, strings.Contains(msg, "retrieval limits must not be negative"), "应包含检索上限错误: %s", msg)
	require.True(t, strings.Contains(msg, "state must be created with state.NewUnifiedState"), "应包含状态初始化错误: %s", msg)
}

type fixedClockScope struct{ clock interfaces.Clock }

func (s fixedClockScope) Clock() interfaces.Clock { return s.clock }

func TestBuildGeneratesDistinctSessionIDsUnderFixedClock(t *testing.T) {
	t.Parallel()

	frozen := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	ctx := execscope.With(context.Background(), fixedClockScope{clock: interfaces.ClockFunc(func() time.Time { return frozen })})
	seen := map[string]bool{}
	for range 3 {
		agent, err := Build(ctx, Spec{Client: NewMockLLMClient()})
		require.NoError(t, err)
		id, ok := strings.CutPrefix(agent.config.SessionID, "session-")
		require.True(t, ok, "默认 SessionID 应以 session- 开头: %s", agent.config.SessionID)
		_, err = uuid.Parse(id)
		require.NoError(t, err)
		require.False(t, seen[agent.config.SessionID], "固定时钟下生成了重复的 SessionID: %s", agent.config.SessionID)
		seen[agent.config.SessionID] = true
	}
}

func TestBuildRejectsInvalidSpecValues(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		spec Spec
		want string
	}{
		{"nil 工具", Spec{Tools: []interfaces.Tool{nil}}, "工具不能为 nil"},
		{"typed-nil 工具", Spec{Tools: []interfaces.Tool{(*stubTool)(nil)}}, "工具不能为 nil"},
		{"空工具名", Spec{Tools: []interfaces.Tool{stubTool{name: " "}}}, "工具名不能为空"},
		{"重复工具名", Spec{Tools: []interfaces.Tool{stubTool{name: "a"}, stubTool{name: "a"}}}, `工具名 "a" 重复`},
		{"负并行数", Spec{Loop: LoopConfig{ParallelToolCalls: -1}}, "parallel_tool_calls: must not be negative"},
		{"负空答重问", Spec{Loop: LoopConfig{EmptyAnswerRetries: -1}}, "empty_answer_retries: must not be negative"},
		{"负 MaxTokens", Spec{Model: ModelConfig{MaxTokens: -1}}, "max_tokens: must not be negative"},
		{"温度过高", Spec{Model: ModelConfig{Temperature: 9, TemperatureSet: true}}, "temperature: must be within [0, 2]"},
		{"温度为负", Spec{Model: ModelConfig{Temperature: -0.1, TemperatureSet: true}}, "temperature: must be within [0, 2]"},
		{"温度为 NaN", Spec{Model: ModelConfig{Temperature: math.NaN(), TemperatureSet: true}}, "temperature: must be within [0, 2]"},
		{"温度为 +Inf", Spec{Model: ModelConfig{Temperature: math.Inf(1), TemperatureSet: true}}, "temperature: must be within [0, 2]"},
		{"未知输出格式", Spec{Output: OutputConfig{OutputFormat: "xml"}}, `未知输出格式 "xml"`},
		{"自定义格式缺提示词", Spec{Output: OutputConfig{OutputFormat: OutputFormatCustom}}, "OutputFormatCustom 需要非空的 CustomOutputPrompt"},
		{"自定义格式提示词全空白", Spec{Output: OutputConfig{OutputFormat: OutputFormatCustom, CustomOutputPrompt: " \n\t"}}, "OutputFormatCustom 需要非空的 CustomOutputPrompt"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := tc.spec
			spec.Client = newScriptModel()
			_, err := Build(context.Background(), spec)
			require.Error(t, err)
			require.Contains(t, err.Error(), tc.want)
		})
	}
}

func TestBuildReportsAllLimitViolationsAtOnce(t *testing.T) {
	t.Parallel()

	_, err := Build(context.Background(), Spec{
		Client: newScriptModel(),
		Loop:   LoopConfig{MaxIterations: -1, ParallelToolCalls: -1},
		Model:  ModelConfig{MaxTokens: -1},
	})
	require.Error(t, err)
	for _, want := range []string{"max_iterations", "parallel_tool_calls", "max_tokens"} {
		require.Contains(t, err.Error(), want)
	}
}

func TestBuildAcceptsBoundarySpecValues(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		spec Spec
	}{
		{"温度 0", Spec{Model: ModelConfig{Temperature: 0, TemperatureSet: true}}},
		{"温度 2", Spec{Model: ModelConfig{Temperature: 2, TemperatureSet: true}}},
		{"未设置温度时忽略其值", Spec{Model: ModelConfig{Temperature: 9}}},
		{"自定义格式带提示词", Spec{Output: OutputConfig{OutputFormat: OutputFormatCustom, CustomOutputPrompt: "用 YAML"}}},
		{"各已知格式", Spec{Output: OutputConfig{OutputFormat: OutputFormatJSON}}},
		{"不同名工具", allowBare(Spec{Tools: []interfaces.Tool{stubTool{name: "a"}, stubTool{name: "b"}}})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			spec := tc.spec
			spec.Client = newScriptModel()
			_, err := Build(context.Background(), spec)
			require.NoError(t, err)
		})
	}
}

// valueStore 是含切片字段的值类型会话存储，不能用 == 比较。
type valueStore struct {
	session.Store
	tags []string
}

type sessionLogView struct{ log session.Store }

func (v sessionLogView) SessionLog() session.Store { return v.log }

// Spec 与执行作用域都给出会话存储时：同一指针可用，不同的报冲突，不可比较的值类型报配置错误而不是 panic。
func TestBuildComparesSessionLogWithScope(t *testing.T) {
	log := session.NewMemoryStore()
	value := valueStore{Store: log, tags: []string{"订单"}}
	for name, tc := range map[string]struct {
		scope, spec session.Store
		want        string
	}{
		"同一指针":    {log, log, ""},
		"不同存储":    {log, session.NewMemoryStore(), "冲突"},
		"不可比较的值":  {value, value, "不可比较"},
		"只由作用域提供": {value, nil, ""},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := execscope.With(context.Background(), sessionLogView{tc.scope})
			require.NotPanics(t, func() {
				_, err := Build(ctx, Spec{Client: newScriptModel(), Identity: IdentityConfig{SessionID: "s"}, Context: ContextConfig{SessionLog: tc.spec}})
				if tc.want == "" {
					require.NoError(t, err)
					return
				}
				require.ErrorContains(t, err, tc.want)
			})
		})
	}
}
