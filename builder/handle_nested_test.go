package builder

import (
	"context"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// 工具内运行的子 Agent 继承父 Agent 的 ctx，但父 Handle 的输入属于父 Agent，子 Agent 不能领取。
func TestNestedAgentDoesNotClaimParentHandleInputs(t *testing.T) {
	entered, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	childModel := newScriptModel(answer("child answer"), answer("stolen wake"))
	child, err := Build(context.Background(), allowBare(Spec{Client: childModel, Tools: []interfaces.Tool{plainTool()}, Loop: LoopConfig{MaxIterations: 2}, Hooks: HooksConfig{RequestHooks: []HookRule[RequestHook]{{Spec: testSpec("request", ""), Hook: func(context.Context, *ModelRequest) error {
		once.Do(func() {
			close(entered)
			<-release
		})
		return nil
	}}}}}))
	require.NoError(t, err)
	delegate := tools.NewBaseTool("delegate", "test", `{"type":"object"}`, func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		out, err := child.AsRunnable().Invoke(ctx, "child task")
		if err != nil {
			return nil, err
		}
		return &interfaces.ToolOutput{Success: true, Result: out.Result}, nil
	})
	parentModel := newScriptModel(callTool("call-1", "delegate"), answer("parent answer"))
	parent, err := Build(context.Background(), allowBare(Spec{Client: parentModel, Tools: []interfaces.Tool{delegate}, Loop: LoopConfig{MaxIterations: 4}}))
	require.NoError(t, err)
	h := parent.Start(context.Background(), "parent task")
	<-entered
	require.NoError(t, h.Steer(context.Background(), "for the parent"))
	close(release)
	require.Equal(t, "parent answer", waitAnswer(t, h).Result)
	require.NotContains(t, requestText(childModel.request(0)), "for the parent")
	require.Equal(t, 1, childModel.count())
	require.Contains(t, requestText(parentModel.request(1)), "for the parent")
}

// 第二轮的工具里运行的子 Agent 不能继承父 Agent 上一轮的对话。
func TestNestedAgentDoesNotInheritParentFollowupHistory(t *testing.T) {
	childModel := newScriptModel(answer("child answer"))
	child, err := Build(context.Background(), allowBare(Spec{Client: childModel, Tools: []interfaces.Tool{plainTool()}, Loop: LoopConfig{MaxIterations: 2}}))
	require.NoError(t, err)
	delegate := tools.NewBaseTool("delegate", "test", `{"type":"object"}`, func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		out, err := child.AsRunnable().Invoke(ctx, "child task")
		if err != nil {
			return nil, err
		}
		return &interfaces.ToolOutput{Success: true, Result: out.Result}, nil
	})
	parentModel := newScriptModel(answer("secret from first turn"), callTool("call-1", "delegate"), answer("second turn done"))
	started, release := make(chan struct{}), make(chan struct{})
	parent, err := Build(context.Background(), allowBare(Spec{Client: parentModel, Tools: []interfaces.Tool{delegate}, Loop: LoopConfig{MaxIterations: 4}, Hooks: HooksConfig{TurnStopping: []HookRule[TurnStoppingHook]{{Spec: testSpec("stopping", ""), Hook: func() func(context.Context, *Stopping) (string, error) {
		var once sync.Once
		return func(context.Context, *Stopping) (string, error) {
			once.Do(func() {
				close(started)
				<-release
			})
			return "", nil
		}
	}()}}}}))
	require.NoError(t, err)
	h := parent.Start(context.Background(), "first")
	<-started
	require.NoError(t, h.Followup(context.Background(), "second"))
	close(release)
	require.Equal(t, "second turn done", waitAnswer(t, h).Result)
	require.NotContains(t, requestText(childModel.request(0)), "secret from first turn")
}
