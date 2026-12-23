package builder

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// concurrencyProbe 记录同时执行的调用数峰值；id 越小执行越久，使完成顺序与调用顺序相反。
type concurrencyProbe struct {
	mu            sync.Mutex
	active, peak  int
	calls         int
	siblingCancel bool
	startBarrier  chan struct{}
	barrierCalls  int
}

func (p *concurrencyProbe) invoke(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	id := in.Args["id"].(string)
	p.mu.Lock()
	p.calls++
	p.active++
	p.peak = max(p.peak, p.active)
	if p.startBarrier != nil && p.calls == p.barrierCalls {
		close(p.startBarrier)
	}
	p.mu.Unlock()
	defer func() {
		p.mu.Lock()
		p.active--
		p.mu.Unlock()
	}()
	if p.startBarrier != nil {
		select {
		case <-p.startBarrier:
		case <-ctx.Done():
			return nil, ctx.Err()
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
	}
	if id == "bad" {
		return nil, errors.New("执行失败")
	}
	var n int
	_, _ = fmt.Sscanf(id, "%d", &n)
	time.Sleep(time.Duration(60-n*10) * time.Millisecond)
	if ctx.Err() != nil {
		p.mu.Lock()
		p.siblingCancel = true
		p.mu.Unlock()
	}
	return &interfaces.ToolOutput{Success: true, Result: "probe:" + id}, nil
}

// concurrentBase 与 concurrentFunc 在内层元数据上追加可并发声明：Dispatcher 只转述内层工具的声明。
type concurrentBase struct{ *tools.BaseTool }

func (c concurrentBase) Descriptor() interfaces.ToolMetadata {
	meta := c.BaseTool.Descriptor()
	meta.ConcurrentSafe = true
	return meta
}

type concurrentFunc struct{ *tools.FunctionTool }

func (c concurrentFunc) Descriptor() interfaces.ToolMetadata {
	meta := c.FunctionTool.Descriptor()
	meta.ConcurrentSafe = true
	return meta
}

func probeTools(t *testing.T, probe *concurrencyProbe, maxConcurrency int) []interfaces.Tool {
	t.Helper()
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(concurrentBase{tools.NewBaseTool("probe", "probe", argSchema, probe.invoke)}))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MaxConcurrency: maxConcurrency, MetadataOverrides: map[string]tools.MetadataOverride{"probe": {ReadOnly: true, Danger: interfaces.DangerLow, ConcurrentSafe: true}}})
	require.NoError(t, err)
	return d.Tools()
}

func probeCalls(ids ...string) []llm.ToolCall {
	calls := make([]llm.ToolCall, len(ids))
	for i, id := range ids {
		calls[i] = nativeCall("c"+id, "probe", fmt.Sprintf(`{"id":%q}`, id))
	}
	return calls
}

// 默认顺序执行；n>=2 时峰值等于 min(n, MaxConcurrency)；工具消息与事件按调用顺序，与完成顺序无关。
func TestParallelToolCallsPeakAndOrder(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		limit, maxConcurrency int
		wantPeak              int
	}{
		{"默认顺序执行", 0, 5, 1},
		{"不另设上限受工具限流", math.MaxInt, 3, 3},
		{"不另设上限全部并发", math.MaxInt, 5, 5},
		{"上限更小", 2, 4, 2},
		{"关闭", 1, 4, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			probe := &concurrencyProbe{}
			model := nativeModel(
				[]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: probeCalls("0", "1", "2", "3", "4")}},
				[]*llm.StreamChunk{{Delta: "汇总"}, {Done: true, FinishReason: "stop"}},
			)
			agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: probeTools(t, probe, tc.maxConcurrency), Loop: LoopConfig{ParallelToolCalls: tc.limit, MaxIterations: 3}}))
			require.NoError(t, err)
			events, err := agent.ExecuteStream(context.Background(), "并发")
			require.NoError(t, err)
			var steps []string
			for e := range events {
				require.NoError(t, e.Error)
				if e.Type == "step" && e.Tool != "" {
					steps = append(steps, e.Step)
				}
			}
			require.Equal(t, tc.wantPeak, probe.peak)
			if tc.wantPeak > 1 {
				require.Equal(t, []string{"tool_start", "tool_start", "tool_start", "tool_start", "tool_start", "tool_end", "tool_end", "tool_end", "tool_end", "tool_end"}, steps)
			}
			messages := model.requests[1].Messages
			results := messages[len(messages)-5:]
			for i, m := range results {
				require.Equal(t, "tool", m.Role)
				require.Equal(t, fmt.Sprintf("c%d", i), m.ToolCallID)
				require.Equal(t, fmt.Sprintf("probe:%d", i), m.Content)
			}
		})
	}
}

// 一个调用失败不取消其他调用：其他调用跑完并记为已完成，全部结束后才返回错误。
func TestParallelToolCallFailureDoesNotCancelSiblings(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx := durable.WithJournal(durable.WithExecutionKey(context.Background(), "node"), store)
	probe := &concurrencyProbe{}
	model := nativeModel([]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: probeCalls("1", "bad", "2")}})
	agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: probeTools(t, probe, 4), Identity: IdentityConfig{DurableScope: "parallel"}, Loop: LoopConfig{ParallelToolCalls: 4, MaxIterations: 3}}))
	require.NoError(t, err)
	_, err = agent.AsRunnable().Invoke(ctx, "并发")
	require.ErrorContains(t, err, "执行失败")
	probe.mu.Lock()
	require.Equal(t, 3, probe.calls)
	require.Zero(t, probe.active, "返回前全部调用已结束")
	require.False(t, probe.siblingCancel)
	probe.mu.Unlock()
	scoped := durable.WithExecutionKey(ctx, durable.ChildKey("node", "agent/parallel"))
	for id, want := range map[string]string{"c1": "completed", "c2": "completed", "cbad": "failed"} {
		record, err := durable.InspectOperation(scoped, "tool/turn/0/call/"+id)
		require.NoError(t, err)
		require.Equal(t, want, record.Status, id)
		if want == "failed" {
			require.Equal(t, "execution", record.FailureKind)
		}
	}
}

// 持久模式并发执行后，第二次运行全部回放，不再请求模型或执行工具。
func TestParallelToolCallsReplay(t *testing.T) {
	store, err := durable.NewFileStore(t.TempDir())
	require.NoError(t, err)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx = durable.WithJournal(durable.WithExecutionKey(ctx, "node"), store)
	// 所有工具入场后再完成，峰值由事件同步保证，不依赖日志写入速度或人工休眠。
	probe := &concurrencyProbe{startBarrier: make(chan struct{}), barrierCalls: 3}
	business := probeTools(t, probe, 4)
	model := nativeModel(
		[]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: probeCalls("0", "1", "2")}},
		[]*llm.StreamChunk{{Delta: "汇总"}, {Done: true, FinishReason: "stop"}},
	)
	for range 2 {
		agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: business, Identity: IdentityConfig{DurableScope: "parallel"}, Loop: LoopConfig{ParallelToolCalls: 4, MaxIterations: 3}}))
		require.NoError(t, err)
		out, err := agent.AsRunnable().Invoke(ctx, "并发")
		require.NoError(t, err)
		require.Equal(t, "汇总", out.Result)
	}
	require.Len(t, model.requests, 2)
	require.Equal(t, 3, probe.calls)
	require.Equal(t, 3, probe.peak)
}

func TestParallelProbeBarrierCancellation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	probe := &concurrencyProbe{startBarrier: make(chan struct{}), barrierCalls: 2}
	out, err := probe.invoke(ctx, &interfaces.ToolInput{Args: map[string]interface{}{"id": "0"}})
	require.ErrorIs(t, err, context.Canceled)
	require.Nil(t, out)
	require.Equal(t, 1, probe.calls)
	require.Zero(t, probe.active, "取消后释放工具的在场计数")
}

// 含未声明并发能力的工具时，整轮按顺序执行。
func TestParallelToolCallsFallBackToSequential(t *testing.T) {
	t.Run("普通工具", func(t *testing.T) {
		probe := &concurrencyProbe{}
		calls := append(probeCalls("0", "1"), nativeCall("p", "plain", "{}"))
		model := nativeModel(
			[]*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: calls}},
			[]*llm.StreamChunk{{Delta: "汇总"}, {Done: true, FinishReason: "stop"}},
		)
		agent, err := Build(context.Background(), allowBare(Spec{Client: model, Tools: append(probeTools(t, probe, 4), NewMockTool("plain", "结果")), Loop: LoopConfig{ParallelToolCalls: 4, MaxIterations: 3}}))
		require.NoError(t, err)
		_, err = agent.AsRunnable().Invoke(context.Background(), "并发")
		require.NoError(t, err)
		require.Equal(t, 1, probe.peak)
	})
}
