package tools

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
)

const emptySchema = `{"type":"object","properties":{},"additionalProperties":false}`

func TestDispatcherZeroConcurrencyAndTimeoutUnlimited(t *testing.T) {
	const parallel = 12
	var running, peak atomic.Int32
	release := make(chan struct{})
	var deadlines sync.Map
	tool := NewBaseTool("slow", "test", emptySchema, func(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		n := running.Add(1)
		for {
			p := peak.Load()
			if n <= p || peak.CompareAndSwap(p, n) {
				break
			}
		}
		_, has := ctx.Deadline()
		deadlines.Store(in.CallID, has)
		select {
		case <-release:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		running.Add(-1)
		return &interfaces.ToolOutput{Success: true, Result: "ok"}, nil
	})
	d := dispatcherWith(t, DispatchConfig{}, tool)
	var wg sync.WaitGroup
	errs := make(chan error, parallel)
	for i := range parallel {
		wg.Go(func() {
			_, err := d.Invoke(context.Background(), ToolRequest{Name: "slow", Input: &interfaces.ToolInput{CallID: fmt.Sprintf("c%d", i), Args: map[string]any{}}})
			errs <- err
		})
	}
	require.Eventually(t, func() bool { return running.Load() == parallel }, 5*time.Second, time.Millisecond, "旧默认并发 4 会卡住其余调用")
	// 超时为 0 时调用不得立即到期：等待一段时间后仍在运行。
	time.Sleep(50 * time.Millisecond)
	require.EqualValues(t, parallel, running.Load())
	close(release)
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
	require.EqualValues(t, parallel, peak.Load())
	deadlines.Range(func(_, has any) bool {
		require.False(t, has.(bool), "Timeout 为 0 时不应设置调用截止时间")
		return true
	})

	_, err := NewDispatcher(NewRegistry(), DispatchConfig{Timeout: -time.Second})
	require.Error(t, err)
	_, err = NewDispatcher(NewRegistry(), DispatchConfig{MaxConcurrency: -1})
	require.Error(t, err)
}

func TestTimeoutProviderZeroUsesDispatcherDefault(t *testing.T) {
	for _, tc := range []struct {
		name              string
		dispatch, perTool time.Duration
		want              time.Duration // 0 表示不应有截止时间
	}{
		{"工具返回 0 沿用 Dispatcher 超时", time.Hour, 0, time.Hour},
		{"工具返回正值覆盖", time.Hour, time.Minute, time.Minute},
		{"两者都为 0 时不限", 0, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var left time.Duration
			var has bool
			tool := &timeoutTool{BaseTool: NewBaseTool("t", "test", emptySchema, func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				var dl time.Time
				dl, has = ctx.Deadline()
				left = time.Until(dl)
				return &interfaces.ToolOutput{Success: true}, nil
			}), timeout: tc.perTool}
			d := dispatcherWith(t, DispatchConfig{Timeout: tc.dispatch}, tool)
			_, err := d.Invoke(context.Background(), ToolRequest{Name: "t", Input: &interfaces.ToolInput{Args: map[string]any{}}})
			require.NoError(t, err)
			require.Equal(t, tc.want > 0, has)
			if tc.want > 0 {
				require.InDelta(t, float64(tc.want), float64(left), float64(time.Second))
			}
		})
	}
}

func TestDispatchConfigDefaultMaxAttemptsStillThree(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "parent"), store)
	var calls atomic.Int32
	tool := NewBaseTool("flaky", "test", emptySchema, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		calls.Add(1)
		return nil, errors.New("boom")
	})
	d := dispatcherWith(t, DispatchConfig{
		MetadataOverrides: map[string]MetadataOverride{"flaky": {ReadOnly: true, Danger: interfaces.DangerLow}},
	}, tool)
	req := ToolRequest{Name: "flaky", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}
	for range 4 {
		_, err := d.Invoke(ctx, req)
		require.Error(t, err)
	}
	require.EqualValues(t, 3, calls.Load(), "持久化的默认尝试次数仍为 3")
}

func resumableConfig(attempts int) RunnableToolConfig[string, string] {
	return RunnableToolConfig[string, string]{
		Name: "child", Version: "v1", ArgsSchema: emptySchema, Resumable: true, MaxAttempts: attempts,
		Decode: func(map[string]any) (string, error) { return "", nil },
		Encode: func(s string) (any, error) { return s, nil },
	}
}

func TestRunnableToolZeroAttemptsDefaultsToThree(t *testing.T) {
	run := core.NewRunnableFunc(func(context.Context, string) (string, error) { return "ok", nil })
	for _, attempts := range []int{0, constants.DefaultResumableToolAttempts} {
		tool, err := NewRunnableTool(run, resumableConfig(attempts))
		require.NoError(t, err)
		policy := tool.(DurablePolicyProvider).DurableOperationPolicy()
		require.Equal(t, durable.OperationPolicy{MaxAttempts: 3, Resumable: true}, policy, "MaxAttempts=%d", attempts)
	}
	_, err := NewRunnableTool(run, resumableConfig(-1))
	require.Error(t, err)
}

func TestRunnableToolOneAttemptNoReentry(t *testing.T) {
	tool, err := NewRunnableTool(core.NewRunnableFunc(func(context.Context, string) (string, error) { return "ok", nil }), resumableConfig(1))
	require.NoError(t, err)
	require.Equal(t, durable.OperationPolicy{MaxAttempts: 1, Resumable: true}, tool.(DurablePolicyProvider).DurableOperationPolicy())
}

// crashStore 在 crashed 置位后拒绝写入，模拟进程在子流程中途退出：调用记录停在 pending。
type crashStore struct {
	durable.Store
	crashed atomic.Bool
}

func (s *crashStore) Save(ctx context.Context, id string, snap *durable.Snapshot) error {
	if s.crashed.Load() {
		return errors.New("进程已退出")
	}
	return s.Store.Save(ctx, id, snap)
}

// 升级前写入的日志记录的是默认 3 次；不传 MaxAttempts 的新工具必须仍能续跑这些调用。
func TestRunnableToolDefaultReplaysJournalRecordedUnderOldDefault(t *testing.T) {
	inner, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	store := &crashStore{Store: inner}
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "parent"), store)
	req := ToolRequest{Name: "child", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}

	old, err := NewRunnableTool(core.NewRunnableFunc(func(context.Context, string) (string, error) {
		store.crashed.Store(true)
		return "lost", nil
	}), resumableConfig(constants.DefaultResumableToolAttempts))
	require.NoError(t, err)
	_, err = dispatcherWith(t, DispatchConfig{}, old).Invoke(ctx, req)
	require.ErrorContains(t, err, "进程已退出")
	store.crashed.Store(false)

	for _, tc := range []struct {
		name     string
		attempts int
		conflict bool
	}{
		{"改成 1 次会被日志拒绝", 1, true},
		{"默认值沿用日志中的 3 次", 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tool, err := NewRunnableTool(core.NewRunnableFunc(func(context.Context, string) (string, error) { return "ok", nil }), resumableConfig(tc.attempts))
			require.NoError(t, err)
			out, err := dispatcherWith(t, DispatchConfig{}, tool).Invoke(ctx, req)
			if tc.conflict {
				require.ErrorContains(t, err, "attempt policy changed")
				return
			}
			require.NoError(t, err)
			require.Equal(t, "ok", out.Result)
		})
	}
}

func TestRunnableDepthAntiAbuseCap(t *testing.T) {
	depthOf := func(maxDepth, nest int) error {
		ctx := context.Background()
		var err error
		for range nest {
			if ctx, err = enterRunnable(ctx, maxDepth, false); err != nil {
				return err
			}
		}
		return nil
	}
	require.NoError(t, depthOf(0, constants.DefaultRunnableToolMaxDepth))
	require.Error(t, depthOf(constants.DefaultRunnableToolMaxDepth, constants.DefaultRunnableToolMaxDepth+1), "0 仍是默认深度 8")
	require.NoError(t, depthOf(UnlimitedRunnableDepth, 50))
	_, err := NewRunnableTool(core.NewRunnableFunc(func(context.Context, string) (string, error) { return "", nil }), RunnableToolConfig[string, string]{
		Name: "x", Version: "v1", ArgsSchema: emptySchema, MaxDepth: -2,
		Decode: func(map[string]any) (string, error) { return "", nil },
		Encode: func(s string) (any, error) { return s, nil },
	})
	require.Error(t, err)
}

func TestApprovalTimeoutZeroWaitsForContext(t *testing.T) {
	var hasDeadline atomic.Bool
	p := &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "pre-0"}, Hook: decide(PreAsk, "")}}, Approver: ApproverFunc(func(ctx context.Context, _ ApprovalRequest) (ApprovalResult, error) {
		_, has := ctx.Deadline()
		hasDeadline.Store(has)
		return ApprovalResult{Outcome: ApprovalAllowedOnce}, nil
	})}
	f := newPipelineFixture(t, p, DispatchConfig{})
	out, err := f.call(context.Background(), "ls")
	require.NoError(t, err)
	require.Equal(t, "ran ls", out.Result)
	require.False(t, hasDeadline.Load(), "旧默认 10 分钟")

	_, err = NewDispatcher(NewRegistry(), DispatchConfig{Pipeline: &Pipeline{ApprovalTimeout: -time.Second}})
	require.Error(t, err)
}

// 替代调用执行的是目标工具，超时取目标工具的声明：与直接调用一致，被替换工具的超时不转移。
func TestSubstituteRunsWithItsOwnTimeout(t *testing.T) {
	for _, tc := range []struct {
		name             string
		original, target time.Duration
		want             time.Duration
	}{
		{"目标声明超时", 0, time.Minute, time.Minute},
		{"目标超时更长", time.Second, time.Hour, time.Hour},
		{"目标超时更短", time.Hour, time.Minute, time.Minute},
		{"目标不限时", time.Second, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg := NewRegistry()
			var remaining time.Duration
			for _, tool := range []struct {
				name    string
				timeout time.Duration
			}{{"查询实时天气", tc.original}, {"查询缓存天气", tc.target}} {
				require.NoError(t, reg.Register(NewBaseTool(tool.name, "查询城市天气", `{"type":"object"}`, func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
					if deadline, ok := ctx.Deadline(); ok {
						remaining = time.Until(deadline)
					}
					return &interfaces.ToolOutput{Success: true, Result: "上海，晴"}, nil
				}).WithMetadata(interfaces.ToolMetadata{Timeout: tool.timeout})))
			}
			d, err := NewDispatcher(reg, DispatchConfig{Pipeline: &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "改用缓存"}, Hook: func(_ context.Context, c *Call) (PreDecision, error) {
				if c.Tool == "查询实时天气" {
					return PreDecision{Kind: PreSubstitute, Substitute: &Substitution{Tool: "查询缓存天气", Args: map[string]any{}}}, nil
				}
				return PreDecision{}, nil
			}}}}})
			require.NoError(t, err)
			_, err = d.Invoke(context.Background(), ToolRequest{Name: "查询实时天气", Input: &interfaces.ToolInput{Args: map[string]any{}}})
			require.NoError(t, err)
			require.InDelta(t, tc.want.Seconds(), remaining.Seconds(), 10)
			require.LessOrEqual(t, remaining, tc.want)
		})
	}
}
