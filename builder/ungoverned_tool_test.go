package builder

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/budget"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
	toolmw "github.com/kart-io/goagent/tools/middleware"
)

// testClockView 只向 execscope 提供时钟。
type testClockView struct{ clock interfaces.Clock }

func (v testClockView) Clock() interfaces.Clock { return v.clock }

// ungovernedFixture 记录每个工具的执行次数；now 是注入的业务时钟（Unix 秒）。
type ungovernedFixture struct {
	runs map[string]*atomic.Int32
	now  atomic.Int64
}

func (f *ungovernedFixture) tool(name string, meta interfaces.ToolMetadata, out *interfaces.ToolOutput) interfaces.Tool {
	counter := &atomic.Int32{}
	f.runs[name] = counter
	return tools.NewBaseTool(name, name, `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		counter.Add(1)
		if name == "tick" {
			f.now.Add(100)
		}
		if out != nil {
			return out, nil
		}
		return &interfaces.ToolOutput{Success: true, Result: name}, nil
	}).WithMetadata(meta)
}

func (f *ungovernedFixture) count(name string) int32 {
	if c, ok := f.runs[name]; ok {
		return c.Load()
	}
	return 0
}

// passThrough 是不改变行为的工具中间件；middleware.Wrap 不带中间件时原样返回工具，测试包装须至少给一个。
func passThrough(_ interfaces.Tool, next toolmw.ToolInvoker) toolmw.ToolInvoker { return next }

func bareToolTurn(names ...string) []*llm.StreamChunk {
	calls := make([]llm.ToolCall, len(names))
	for i, name := range names {
		calls[i] = nativeCall("c-"+name, name, `{}`)
	}
	return []*llm.StreamChunk{{Done: true, FinishReason: "tool_calls", ToolCalls: calls}}
}

func bareAnswerTurn() []*llm.StreamChunk {
	return []*llm.StreamChunk{{Delta: "完成"}, {Done: true, FinishReason: "stop"}}
}

func confirmed(o tools.MetadataOverride, names ...string) map[string]tools.MetadataOverride {
	m := make(map[string]tools.MetadataOverride, len(names))
	for _, name := range names {
		m[name] = o
	}
	return m
}

// 裸工具（未经 Dispatcher）在调用时的治理行为。
func TestUngovernedToolCallTimeChecks(t *testing.T) {
	untrustedLabels := &interfaces.ToolOutput{Success: true, Result: "page", Labels: map[string]string{"trust": "untrusted", "source": "web"}}
	failedUntrusted := &interfaces.ToolOutput{Success: false, Result: "page", Labels: map[string]string{"trust": "untrusted"}}
	untrusted := interfaces.ToolMetadata{UntrustedOutput: true}
	read := tools.MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow}
	untrustedRead := tools.MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow, UntrustedOutput: true}
	tests := []struct {
		name string
		// bare 是直接交给 Agent 的工具；dispatched 是经 Dispatcher 的工具名，wrapDispatched 时再套一层 middleware.Wrap。
		bare           func(f *ungovernedFixture) []interfaces.Tool
		dispatched     []string
		dispatchedMeta interfaces.ToolMetadata
		wrapDispatched bool
		taint          []string
		// expiresAfter > 0 时绑定 AuthorityScope，期限为起始时间加该秒数。
		expiresAfter int64
		loop         LoopConfig
		// overrides 是宿主对裸工具的确认；装配只接受经确认只读的裸工具。
		overrides map[string]tools.MetadataOverride
		turns     [][]*llm.StreamChunk
		wantRuns  map[string]int32
		wantTaint []string
		denied    bool
	}{
		{
			name:      "不可信输出留下污点",
			overrides: confirmed(untrustedRead, "fetch"),
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("fetch", untrusted, nil)}
			},
			turns:     [][]*llm.StreamChunk{bareToolTurn("fetch"), bareAnswerTurn()},
			wantRuns:  map[string]int32{"fetch": 1},
			wantTaint: []string{"tool:fetch"},
		},
		{
			name:      "结果标签留下污点",
			overrides: confirmed(read, "fetch"),
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("fetch", interfaces.ToolMetadata{}, untrustedLabels)}
			},
			turns:     [][]*llm.StreamChunk{bareToolTurn("fetch"), bareAnswerTurn()},
			wantRuns:  map[string]int32{"fetch": 1},
			wantTaint: []string{"source:web", "tool:fetch"},
		},
		{
			name:      "不可信非成功结果同样留下污点",
			overrides: confirmed(untrustedRead, "fetch"),
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("fetch", untrusted, failedUntrusted)}
			},
			turns:     [][]*llm.StreamChunk{bareToolTurn("fetch"), bareAnswerTurn()},
			wantRuns:  map[string]int32{"fetch": 1},
			wantTaint: []string{"tool:fetch"},
		},
		{
			name:      "污点后只读裸工具照常执行",
			overrides: confirmed(read, "read"),
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("read", interfaces.ToolMetadata{ReadOnly: true}, nil)}
			},
			taint:     []string{"source:mail"},
			turns:     [][]*llm.StreamChunk{bareToolTurn("read"), bareAnswerTurn()},
			wantRuns:  map[string]int32{"read": 1},
			wantTaint: []string{"source:mail"},
		},
		{
			name:      "裸工具污点让 Dispatcher 写工具进入审批",
			overrides: confirmed(untrustedRead, "fetch"),
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("fetch", untrusted, nil)}
			},
			dispatched: []string{"write"},
			turns:      [][]*llm.StreamChunk{bareToolTurn("fetch"), bareToolTurn("write"), bareAnswerTurn()},
			wantRuns:   map[string]int32{"fetch": 1},
			wantTaint:  []string{"tool:fetch"},
		},
		{
			name:           "包装过的 Dispatcher 工具不重复检查也不重复扣预算",
			bare:           func(*ungovernedFixture) []interfaces.Tool { return nil },
			dispatched:     []string{"fetch"},
			dispatchedMeta: untrusted,
			wrapDispatched: true,
			turns:          [][]*llm.StreamChunk{bareToolTurn("fetch"), bareAnswerTurn()},
			wantRuns:       map[string]int32{"fetch": 1},
			wantTaint:      []string{"tool:fetch"},
		},
		{
			name:      "交给模型后作用域过期",
			overrides: confirmed(read, "tick", "run"),
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("tick", interfaces.ToolMetadata{}, nil), f.tool("run", interfaces.ToolMetadata{}, nil)}
			},
			expiresAfter: 50,
			turns:        [][]*llm.StreamChunk{bareToolTurn("tick", "run"), bareAnswerTurn()},
			wantRuns:     map[string]int32{"tick": 1},
			denied:       true,
		},
		{
			name: "多个只读不可信裸工具并发",
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				fetch := interfaces.ToolMetadata{ReadOnly: true, UntrustedOutput: true}
				return []interfaces.Tool{f.tool("a", fetch, nil), f.tool("b", fetch, nil), f.tool("c", fetch, nil)}
			},
			loop:      LoopConfig{ParallelToolCalls: 3},
			overrides: confirmed(tools.MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow, UntrustedOutput: true, ConcurrentSafe: true}, "a", "b", "c"),
			turns:     [][]*llm.StreamChunk{bareToolTurn("a", "b", "c"), bareAnswerTurn()},
			wantRuns:  map[string]int32{"a": 1, "b": 1, "c": 1},
			wantTaint: []string{"tool:a", "tool:b", "tool:c"},
		},
		{
			name:      "无作用域无污点",
			overrides: confirmed(read, "run"),
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("run", interfaces.ToolMetadata{}, nil)}
			},
			turns:    [][]*llm.StreamChunk{bareToolTurn("run"), bareAnswerTurn()},
			wantRuns: map[string]int32{"run": 1},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := &ungovernedFixture{runs: map[string]*atomic.Int32{}}
			f.now.Store(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Unix())
			all := tt.bare(f)
			if len(tt.dispatched) > 0 {
				reg := tools.NewRegistry()
				for _, name := range tt.dispatched {
					require.NoError(t, reg.Register(f.tool(name, tt.dispatchedMeta, nil)))
				}
				d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
				require.NoError(t, err)
				for _, dt := range d.Tools() {
					if tt.wrapDispatched {
						dt = toolmw.Wrap(dt, passThrough)
					}
					all = append(all, dt)
				}
			}
			ctx := execscope.With(context.Background(), testClockView{clock: interfaces.ClockFunc(func() time.Time { return time.Unix(f.now.Load(), 0) })})
			controller, err := budget.New(budget.Config{RootKey: "root", Version: "v1", MaxModelRequests: 10, MaxToolCalls: 10})
			require.NoError(t, err)
			ctx = budget.WithController(ctx, controller)
			if tt.expiresAfter > 0 {
				var err error
				ctx, err = interfaces.BindAuthority(ctx, interfaces.Principal{Subject: "host"}, interfaces.AuthorityScope{ExpiresAtUnix: f.now.Load() + tt.expiresAfter})
				require.NoError(t, err)
			}
			loop := tt.loop
			loop.MaxIterations = 5
			model := nativeModel(tt.turns...)
			agent, err := Build(ctx, Spec{Client: model, Tools: all, ToolOverrides: tt.overrides, Loop: loop})
			require.NoError(t, err)
			agent.GetState().AddTaint(tt.taint...)
			_, err = agent.AsRunnable().Invoke(ctx, "go")
			if tt.denied {
				require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), "期望 PermissionDenied，实际 %v", err)
			} else {
				require.NoError(t, err)
			}
			var runs int32
			for name := range f.runs {
				require.Equal(t, tt.wantRuns[name], f.count(name), "工具 %s 的执行次数", name)
				runs += tt.wantRuns[name]
			}
			// 每次执行恰好扣一次工具额度：被拒的调用不扣，Dispatcher 工具不因包装被裸路径再扣一次。
			snap, err := controller.Snapshot(ctx)
			require.NoError(t, err)
			require.Equal(t, int(runs), snap.ReservedToolCalls)
			taint := agent.GetState().TaintedBy()
			slices.Sort(taint)
			require.Equal(t, tt.wantTaint, taint)
		})
	}
}

// 绕过模型可见列表直接调用时，作用域白名单仍生效。
func TestUngovernedToolScopeCheckedAtCall(t *testing.T) {
	f := &ungovernedFixture{runs: map[string]*atomic.Int32{}}
	agent, err := Build(context.Background(), Spec{Client: nativeModel(bareAnswerTurn()), Tools: []interfaces.Tool{f.tool("run", interfaces.ToolMetadata{}, nil)}, ToolOverrides: confirmed(tools.MetadataOverride{ReadOnly: true, Danger: interfaces.DangerHigh}, "run")})
	require.NoError(t, err)
	tests := []struct {
		name     string
		scope    *interfaces.AuthorityScope
		wantRuns int32
		denied   bool
	}{
		{name: "白名单不含该工具", scope: &interfaces.AuthorityScope{AllowedTools: []string{"other"}}, denied: true},
		{name: "黑名单含该工具", scope: &interfaces.AuthorityScope{DeniedTools: []string{"run"}}, denied: true},
		{name: "风险等级超限", scope: &interfaces.AuthorityScope{MaxRiskLevel: interfaces.DangerLow}, denied: true},
		{name: "作用域允许", scope: &interfaces.AuthorityScope{AllowedTools: []string{"run"}}, wantRuns: 1},
		{name: "未绑定作用域", wantRuns: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f.runs["run"].Store(0)
			ctx := context.Background()
			if tt.scope != nil {
				ctx, err = interfaces.BindAuthority(ctx, interfaces.Principal{Subject: "host"}, *tt.scope)
				require.NoError(t, err)
			}
			_, err := agent.callTool(ctx, ToolCall{ID: "c1", Name: "run", Input: map[string]any{}})
			if tt.denied {
				require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), "期望 PermissionDenied，实际 %v", err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tt.wantRuns, f.count("run"))
		})
	}
}

func TestIsDispatchedTool(t *testing.T) {
	reg := tools.NewRegistry()
	require.NoError(t, reg.Register(tools.NewBaseTool("d", "d", `{"type":"object"}`, nil)))
	d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
	require.NoError(t, err)
	dispatched := d.Tools()[0]
	bare := tools.NewBaseTool("b", "b", `{"type":"object"}`, nil)
	tests := []struct {
		name string
		tool interfaces.Tool
		want bool
	}{
		{name: "裸工具", tool: bare, want: false},
		{name: "Dispatcher 工具", tool: dispatched, want: true},
		{name: "包装的 Dispatcher 工具", tool: toolmw.Wrap(toolmw.Wrap(dispatched, passThrough), passThrough), want: true},
		{name: "包装的裸工具", tool: toolmw.Wrap(bare, passThrough), want: false},
		{name: "外部包装器包住 Dispatcher 工具", tool: foreignWrapper{dispatched}, want: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.Equal(t, tt.want, isDispatchedTool(tt.tool))
		})
	}
}

// foreignWrapper 模拟框架不认识的包装器：它可以在 Invoke 里绕过内层工具。
type foreignWrapper struct{ interfaces.Tool }

func (w foreignWrapper) Unwrap() interfaces.Tool { return w.Tool }
