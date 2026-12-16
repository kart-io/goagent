package builder

import (
	"context"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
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

// 裸工具（未经 Dispatcher）在调用时的治理行为。
func TestUngovernedToolCallTimeChecks(t *testing.T) {
	untrustedLabels := &interfaces.ToolOutput{Success: true, Result: "page", Labels: map[string]string{"trust": "untrusted", "source": "web"}}
	failedUntrusted := &interfaces.ToolOutput{Success: false, Result: "page", Labels: map[string]string{"trust": "untrusted"}}
	tests := []struct {
		name string
		// bare 是直接交给 Agent 的工具；dispatched 是经 Dispatcher 的工具名。
		bare       func(f *ungovernedFixture) []interfaces.Tool
		dispatched []string
		taint      []string
		// expiresAfter > 0 时绑定 AuthorityScope，期限为起始时间加该秒数。
		expiresAfter int64
		turns        [][]*llm.StreamChunk
		wantRuns     map[string]int32
		wantTaint    []string
		denied       bool
	}{
		{
			name: "不可信输出留下污点",
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("fetch", interfaces.ToolMetadata{UntrustedOutput: true}, nil)}
			},
			turns:     [][]*llm.StreamChunk{bareToolTurn("fetch"), bareAnswerTurn()},
			wantRuns:  map[string]int32{"fetch": 1},
			wantTaint: nil,
		},
		{
			name: "结果标签留下污点",
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("fetch", interfaces.ToolMetadata{}, untrustedLabels)}
			},
			turns:     [][]*llm.StreamChunk{bareToolTurn("fetch"), bareAnswerTurn()},
			wantRuns:  map[string]int32{"fetch": 1},
			wantTaint: nil,
		},
		{
			name: "失败结果不留污点",
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("fetch", interfaces.ToolMetadata{UntrustedOutput: true}, failedUntrusted)}
			},
			turns:    [][]*llm.StreamChunk{bareToolTurn("fetch"), bareAnswerTurn()},
			wantRuns: map[string]int32{"fetch": 1},
		},
		{
			name: "污点后非只读裸工具",
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("run", interfaces.ToolMetadata{}, nil)}
			},
			taint:     []string{"source:mail"},
			turns:     [][]*llm.StreamChunk{bareToolTurn("run"), bareAnswerTurn()},
			wantRuns:  map[string]int32{"run": 1},
			wantTaint: []string{"source:mail"},
		},
		{
			name: "污点后只读裸工具",
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("read", interfaces.ToolMetadata{ReadOnly: true}, nil)}
			},
			taint:     []string{"source:mail"},
			turns:     [][]*llm.StreamChunk{bareToolTurn("read"), bareAnswerTurn()},
			wantRuns:  map[string]int32{"read": 1},
			wantTaint: []string{"source:mail"},
		},
		{
			name: "污点后远端工具自报只读",
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("remote", interfaces.ToolMetadata{ReadOnly: true, Remote: true}, nil)}
			},
			taint:     []string{"source:mail"},
			turns:     [][]*llm.StreamChunk{bareToolTurn("remote"), bareAnswerTurn()},
			wantRuns:  map[string]int32{"remote": 1},
			wantTaint: []string{"source:mail"},
		},
		{
			name: "裸工具污点传给 Dispatcher 写工具",
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("fetch", interfaces.ToolMetadata{UntrustedOutput: true}, nil)}
			},
			dispatched: []string{"write"},
			turns:      [][]*llm.StreamChunk{bareToolTurn("fetch"), bareToolTurn("write"), bareAnswerTurn()},
			wantRuns:   map[string]int32{"fetch": 1, "write": 1},
		},
		{
			name: "交给模型后作用域过期",
			bare: func(f *ungovernedFixture) []interfaces.Tool {
				return []interfaces.Tool{f.tool("tick", interfaces.ToolMetadata{}, nil), f.tool("run", interfaces.ToolMetadata{}, nil)}
			},
			expiresAfter: 50,
			turns:        [][]*llm.StreamChunk{bareToolTurn("tick", "run"), bareAnswerTurn()},
			wantRuns:     map[string]int32{"tick": 1, "run": 1},
		},
		{
			name: "无作用域无污点",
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
					require.NoError(t, reg.Register(f.tool(name, interfaces.ToolMetadata{}, nil)))
				}
				d, err := tools.NewDispatcher(reg, tools.DispatchConfig{})
				require.NoError(t, err)
				all = append(all, d.Tools()...)
			}
			ctx := execscope.With(context.Background(), testClockView{clock: interfaces.ClockFunc(func() time.Time { return time.Unix(f.now.Load(), 0) })})
			if tt.expiresAfter > 0 {
				var err error
				ctx, err = interfaces.BindAuthority(ctx, interfaces.Principal{Subject: "host"}, interfaces.AuthorityScope{ExpiresAtUnix: f.now.Load() + tt.expiresAfter})
				require.NoError(t, err)
			}
			agent, err := Build(ctx, Spec{Client: nativeModel(tt.turns...), Tools: all, Loop: LoopConfig{MaxIterations: 5}})
			require.NoError(t, err)
			agent.GetState().AddTaint(tt.taint...)
			_, err = agent.AsRunnable().Invoke(ctx, "go")
			if tt.denied {
				require.True(t, agentErrors.IsKind(err, agentErrors.KindPermissionDenied), "期望 PermissionDenied，实际 %v", err)
			} else {
				require.NoError(t, err)
			}
			for name := range f.runs {
				require.Equal(t, tt.wantRuns[name], f.count(name), "工具 %s 的执行次数", name)
			}
			require.Equal(t, tt.wantTaint, agent.GetState().TaintedBy())
		})
	}
}
