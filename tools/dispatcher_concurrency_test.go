package tools_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	httptool "github.com/kart-io/goagent/tools/http"
	"github.com/kart-io/goagent/tools/shell"
)

type declaredTool struct {
	*dispatchTestTool
	concurrent bool
}

func (t *declaredTool) Descriptor() interfaces.ToolMetadata {
	return interfaces.ToolMetadata{ConcurrentSafe: t.concurrent}
}

// 可并发只认宿主确认：内层工具自报不足以让 Dispatcher 声明可并发。
func TestDispatchedToolConcurrencyNeedsConfirmation(t *testing.T) {
	declared := &declaredTool{dispatchTestTool: &dispatchTestTool{name: "tool", schema: `{"type":"object"}`, run: func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true}, nil
	}}, concurrent: true}
	for _, tc := range []struct {
		name      string
		overrides map[string]tools.MetadataOverride
		want      bool
	}{
		{"宿主确认可并发", concurrentOverrides("tool"), true},
		{"仅工具自报", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			wrapped := newTestDispatcher(t, declared, tools.DispatchConfig{MetadataOverrides: tc.overrides}).Tools()
			require.Len(t, wrapped, 1)
			require.Equal(t, tc.want, interfaces.DescribeTool(wrapped[0]).ConcurrentSafe)
		})
	}
}

func concurrentOverrides(names ...string) map[string]tools.MetadataOverride {
	overrides := map[string]tools.MetadataOverride{}
	for _, name := range names {
		overrides[name] = tools.MetadataOverride{ReadOnly: true, ConcurrentSafe: true, Danger: interfaces.DangerLow}
	}
	return overrides
}

// RunnableTool 的可并发同样由 Dispatcher 的元数据覆盖确认。
func TestRunnableToolConcurrencyNeedsConfirmation(t *testing.T) {
	run := core.NewRunnableFunc(func(_ context.Context, in string) (string, error) { return in, nil })
	for _, confirmed := range []bool{true, false} {
		tool, err := tools.NewRunnableTool(run, tools.RunnableToolConfig[string, string]{
			Name: "sub", ArgsSchema: `{"type":"object"}`, Version: "v1", ConcurrentCalls: true,
			Decode: func(map[string]any) (string, error) { return "x", nil },
			Encode: func(s string) (any, error) { return s, nil },
		})
		require.NoError(t, err)
		var cfg tools.DispatchConfig
		if confirmed {
			cfg.MetadataOverrides = concurrentOverrides("sub")
		}
		wrapped := newTestDispatcher(t, tool, cfg).Tools()
		require.Equal(t, confirmed, interfaces.DescribeTool(wrapped[0]).ConcurrentSafe)
	}
}

type interval struct{ start, end time.Time }

type intervalRecorder struct {
	mu   sync.Mutex
	seen map[string]interval
}

func (r *intervalRecorder) tool(name string, concurrent *bool) interfaces.Tool {
	inner := &dispatchTestTool{name: name, schema: `{"type":"object"}`, run: func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		start := time.Now()
		time.Sleep(50 * time.Millisecond)
		r.mu.Lock()
		r.seen[name] = interval{start, time.Now()}
		r.mu.Unlock()
		return &interfaces.ToolOutput{Success: true, Result: name}, nil
	}}
	if concurrent == nil {
		return inner
	}
	return &declaredTool{dispatchTestTool: inner, concurrent: *concurrent}
}

func overlaps(a, b interval) bool { return a.start.Before(b.end) && b.start.Before(a.end) }

// 一轮中只要有未声明并发的工具，整轮串行；只有声明可并发的读工具时才重叠执行。
func TestParallelRoundWithUndeclaredToolRunsSerially(t *testing.T) {
	yes := true
	for _, tc := range []struct {
		name       string
		undeclared bool
	}{
		{"含未声明工具", true},
		{"只有读工具", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := &intervalRecorder{seen: map[string]interval{}}
			registry := tools.NewRegistry()
			require.NoError(t, registry.Register(rec.tool("read_a", &yes)))
			require.NoError(t, registry.Register(rec.tool("read_b", &yes)))
			calls := []string{"read_a", "read_b"}
			if tc.undeclared {
				require.NoError(t, registry.Register(rec.tool("write", nil)))
				calls = append(calls, "write")
			}
			d, err := tools.NewDispatcher(registry, tools.DispatchConfig{MetadataOverrides: concurrentOverrides("read_a", "read_b")})
			require.NoError(t, err)
			round := mocks.ToolCallReply("并发轮次")
			for _, name := range calls {
				round.Reply.ToolCalls = append(round.Reply.ToolCalls, mocks.ToolCall("call-"+name, name, `{}`))
			}
			model := mocks.NewScriptedClient(round, mocks.TextReply("结束", "完成"))
			agent, err := builder.Build(context.Background(), builder.Spec{Client: model, Tools: d.Tools(), Loop: builder.LoopConfig{ParallelToolCalls: 4, MaxIterations: 3}})
			require.NoError(t, err)
			_, err = agent.AsRunnable().Invoke(context.Background(), "开始")
			require.NoError(t, err)
			require.Len(t, rec.seen, len(calls))
			if tc.undeclared {
				for i, a := range calls {
					for _, b := range calls[i+1:] {
						require.False(t, overlaps(rec.seen[a], rec.seen[b]), "%s 与 %s 不能重叠", a, b)
					}
				}
				return
			}
			require.True(t, overlaps(rec.seen["read_a"], rec.seen["read_b"]), "两个读工具应并发执行")
		})
	}
}

// 有副作用的内置工具声明只执行一次：崩溃后不自动重跑，交给宿主核对。
func TestShellAndHTTPPostDeclareSingleAttempt(t *testing.T) {
	sh := shell.NewShellTool([]string{"echo"}, 0)
	p, ok := any(sh).(tools.DurablePolicyProvider)
	require.True(t, ok)
	require.Equal(t, 1, p.DurableOperationPolicy().MaxAttempts)
	require.False(t, p.DurableOperationPolicy().RetryInterrupted)

	api := httptool.NewAPITool("", 0, nil)
	cp, ok := any(api).(tools.DurableCallPolicyProvider)
	require.True(t, ok)
	for _, tc := range []struct {
		method string
		single bool
	}{
		{"", false},
		{"GET", false},
		{"get", false},
		{"HEAD", false},
		{"POST", true},
		{"PUT", true},
		{"DELETE", true},
		{"PATCH", true},
	} {
		args := map[string]any{"url": "https://example.com"}
		if tc.method != "" {
			args["method"] = tc.method
		}
		policy, declared := cp.DurableCallPolicy(args)
		require.Equal(t, tc.single, declared, tc.method)
		if tc.single {
			require.Equal(t, 1, policy.MaxAttempts, tc.method)
			require.False(t, policy.RetryInterrupted, tc.method)
		}
	}
}
