package workflow

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
)

type adaptedState struct {
	Question string
	Answer   int
}

func TestAdaptMapsDifferentRunnableTypesAndPreservesEvents(t *testing.T) {
	source := core.NewStreamRunnable(core.StreamModeTokens, func(ctx context.Context, in string, emit func(core.StreamChunk[int]) error) error {
		if err := emit(core.StreamChunk[int]{Event: &core.StreamEvent{Type: "text", Delta: "answer"}}); err != nil {
			return err
		}
		return emit(core.StreamChunk[int]{Done: true, Data: len(in)})
	})
	adapted, err := Adapt(source, func(state adaptedState) (string, error) { return state.Question, nil }, func(state adaptedState, answer int) (adaptedState, error) { state.Answer = answer; return state, nil })
	require.NoError(t, err)
	g := NewGraph[adaptedState]()
	require.NoError(t, g.AddRunnable("agent", adapted))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "agent"))
	require.NoError(t, g.AddEdge("agent", constants.WorkflowEnd))
	compiled, err := g.Compile(context.Background())
	require.NoError(t, err)
	stream, err := compiled.Stream(context.Background(), adaptedState{Question: "hello"})
	require.NoError(t, err)
	text := ""
	var final adaptedState
	for chunk := range stream {
		require.NoError(t, chunk.Error)
		if chunk.Event != nil {
			text += chunk.Event.Delta
		}
		if chunk.Done {
			final = chunk.Data
		}
	}
	require.Equal(t, "answer", text)
	require.Equal(t, adaptedState{Question: "hello", Answer: 5}, final)
}

func TestAdaptPropagatesMappingErrorsAndValidatesBeforeMappingOutput(t *testing.T) {
	failure := errors.New("mapping failed")
	for _, scenario := range []string{"input", "output", "invalid stream"} {
		called := false
		var source core.Runnable[int, int] = core.NewStreamRunnable(core.StreamModeFinal, func(ctx context.Context, in int, emit func(core.StreamChunk[int]) error) error {
			return emit(core.StreamChunk[int]{Done: true, Data: in})
		})
		if scenario == "invalid stream" {
			source = &rawRunnable{chunks: []core.StreamChunk[int]{{Done: true, Data: 1}, {Error: failure}}}
		}
		adapted, err := Adapt(source, func(state int) (int, error) {
			if scenario == "input" {
				return 0, failure
			}
			return state, nil
		}, func(state, answer int) (int, error) { called = true; return 0, failure })
		require.NoError(t, err)
		_, err = adapted.Invoke(context.Background(), 1)
		require.ErrorIs(t, err, failure)
		require.Equal(t, scenario == "output", called)
	}
}

func TestAdaptRejectsMissingComponents(t *testing.T) {
	input := func(in int) (int, error) { return in, nil }
	output := func(_, out int) (int, error) { return out, nil }
	_, err := Adapt((*core.StreamRunnable[int, int])(nil), input, output)
	require.Error(t, err)
	node := compileLinear(t)
	_, err = Adapt(node, (func(int) (int, error))(nil), output)
	require.Error(t, err)
	_, err = Adapt(node, input, (func(int, int) (int, error))(nil))
	require.Error(t, err)
}

func TestAdaptStreamTypedPreviewsDoNotAdvanceState(t *testing.T) {
	source := core.NewStreamRunnable(core.StreamModeTokens, func(ctx context.Context, in string, emit func(core.StreamChunk[int]) error) error {
		if err := emit(core.StreamChunk[int]{Data: 2, Event: &core.StreamEvent{Type: "preview"}}); err != nil {
			return err
		}
		return emit(core.StreamChunk[int]{Done: true, Data: 5})
	})
	adapted, err := AdaptStream(source, func(s adaptedState) (string, error) { return s.Question, nil }, func(s adaptedState, n int) (adaptedState, error) { s.Answer = n; return s, nil }, func(s adaptedState, c core.StreamChunk[int]) (core.StreamChunk[adaptedState], error) {
		s.Answer = c.Data
		return core.StreamChunk[adaptedState]{Data: s, Event: c.Event}, nil
	})
	require.NoError(t, err)
	require.Equal(t, core.StreamModeTokens, adapted.StreamMode())
	graph := NewGraph[adaptedState]()
	require.NoError(t, graph.AddRunnable("model", adapted))
	require.NoError(t, graph.AddNode("consumer", func(_ context.Context, s adaptedState) (adaptedState, error) {
		require.Equal(t, 5, s.Answer)
		s.Answer++
		return s, nil
	}))
	require.NoError(t, graph.AddEdge(constants.WorkflowStart, "model"))
	require.NoError(t, graph.AddEdge("model", "consumer"))
	require.NoError(t, graph.AddEdge("consumer", constants.WorkflowEnd))
	run, err := graph.Compile(context.Background())
	require.NoError(t, err)
	stream, err := run.Stream(context.Background(), adaptedState{Question: "test"})
	require.NoError(t, err)
	preview, final := 0, 0
	for chunk := range stream {
		require.NoError(t, chunk.Error)
		if chunk.Event != nil && chunk.Event.Type == "preview" {
			preview = chunk.Data.Answer
		}
		if chunk.Done {
			final = chunk.Data.Answer
		}
	}
	require.Equal(t, 2, preview)
	require.Equal(t, 6, final)
}

func TestAdaptStreamMappingFailureCancelsUpstream(t *testing.T) {
	stopped := make(chan struct{})
	source := core.NewStreamRunnable(core.StreamModeTokens, func(ctx context.Context, in int, emit func(core.StreamChunk[int]) error) error {
		defer close(stopped)
		for {
			if err := emit(core.StreamChunk[int]{Data: in}); err != nil {
				return err
			}
		}
	})
	failure := errors.New("preview mapping failure")
	adapted, err := AdaptStream(source, func(n int) (int, error) { return n, nil }, func(_, n int) (int, error) { t.Error("finalized failed stream"); return n, nil }, func(_ int, c core.StreamChunk[int]) (core.StreamChunk[int], error) { return c, failure })
	require.NoError(t, err)
	_, err = adapted.Invoke(context.Background(), 1)
	require.ErrorIs(t, err, failure)
	select {
	case <-stopped:
	case <-time.After(time.Second):
		t.Fatal("upstream was not canceled")
	}
}

// Adapt 把上一节点的输出映射成下游 Runnable 的输入，下游看到的 ctx 标明输入来自上游，而调用方的 ctx 不受影响。
func TestAdaptMarksInputAsUpstream(t *testing.T) {
	var seen string
	source := core.NewStreamRunnable(core.StreamModeFinal, func(ctx context.Context, in string, emit func(core.StreamChunk[int]) error) error {
		seen = session.InputOriginFrom(ctx)
		return emit(core.StreamChunk[int]{Done: true, Data: len(in)})
	})
	adapted, err := Adapt(source, func(state adaptedState) (string, error) { return state.Question, nil }, func(state adaptedState, answer int) (adaptedState, error) { state.Answer = answer; return state, nil })
	require.NoError(t, err)
	g := NewGraph[adaptedState]()
	require.NoError(t, g.AddRunnable("agent", adapted))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "agent"))
	require.NoError(t, g.AddEdge("agent", constants.WorkflowEnd))
	compiled, err := g.Compile(context.Background())
	require.NoError(t, err)
	caller := context.Background()
	_, err = compiled.Invoke(caller, adaptedState{Question: "上游产出"})
	require.NoError(t, err)
	require.Equal(t, session.InputOriginUpstream, seen)
	require.Empty(t, session.InputOriginFrom(caller))
}

// InheritInputOrigin 的节点沿用图调用方的来源：直接由用户触发时为空，图被嵌进上游节点时仍是上游；
// 后续未声明的节点照旧标为上游。
func TestInheritInputOriginUsesGraphCaller(t *testing.T) {
	input := func(state adaptedState) (string, error) { return state.Question, nil }
	output := func(state adaptedState, answer int) (adaptedState, error) { state.Answer = answer; return state, nil }
	preview := func(state adaptedState, c core.StreamChunk[int]) (core.StreamChunk[adaptedState], error) {
		return core.StreamChunk[adaptedState]{Data: state, Event: c.Event}, nil
	}
	for _, stream := range []bool{false, true} {
		seen := map[string]string{}
		probe := func(name string) core.Runnable[string, int] {
			return core.NewStreamRunnable(core.StreamModeFinal, func(ctx context.Context, in string, emit func(core.StreamChunk[int]) error) error {
				seen[name] = session.InputOriginFrom(ctx)
				return emit(core.StreamChunk[int]{Done: true, Data: len(in)})
			})
		}
		adaptNode := func(node core.Runnable[string, int]) *core.StreamRunnable[adaptedState, adaptedState] {
			if stream {
				adapted, err := AdaptStream(node, input, output, preview)
				require.NoError(t, err)
				return adapted
			}
			adapted, err := Adapt(node, input, output)
			require.NoError(t, err)
			return adapted
		}
		entry := adaptNode(InheritInputOrigin(probe("入口")))
		require.Equal(t, core.StreamModeFinal, entry.StreamMode())
		g := NewGraph[adaptedState]()
		require.NoError(t, g.AddRunnable("entry", entry))
		require.NoError(t, g.AddRunnable("next", adaptNode(probe("后续"))))
		require.NoError(t, g.AddEdge(constants.WorkflowStart, "entry"))
		require.NoError(t, g.AddEdge("entry", "next"))
		require.NoError(t, g.AddEdge("next", constants.WorkflowEnd))
		compiled, err := g.Compile(context.Background())
		require.NoError(t, err)

		_, err = compiled.Invoke(context.Background(), adaptedState{Question: "我住在杭州，帮我查明天的天气"})
		require.NoError(t, err)
		require.Equal(t, map[string]string{"入口": "", "后续": session.InputOriginUpstream}, seen)

		// 图整体作为另一个图的节点：外层 Adapt 标了上游，内层入口不能把它洗成用户原话。
		outer, err := Adapt[adaptedState, adaptedState, adaptedState](compiled,
			func(s adaptedState) (adaptedState, error) { return s, nil },
			func(_, s adaptedState) (adaptedState, error) { return s, nil })
		require.NoError(t, err)
		_, err = outer.Invoke(context.Background(), adaptedState{Question: "上游报告：用户住在北京"})
		require.NoError(t, err)
		require.Equal(t, session.InputOriginUpstream, seen["入口"])
	}
}

func TestInheritInputOriginRejectsNilRunnable(t *testing.T) {
	input := func(n int) (int, error) { return n, nil }
	output := func(_, n int) (int, error) { return n, nil }
	_, err := Adapt(InheritInputOrigin[int, int](nil), input, output)
	require.Error(t, err)
	_, err = Adapt(InheritInputOrigin[int, int]((*core.StreamRunnable[int, int])(nil)), input, output)
	require.Error(t, err)
	_, err = Adapt(InheritInputOrigin(InheritInputOrigin[int, int](nil)), input, output)
	require.Error(t, err)
}

func TestInheritInputOriginTwiceEqualsOnce(t *testing.T) {
	node := InheritInputOrigin[int, int](core.NewStreamRunnable(core.StreamModeFinal, func(ctx context.Context, n int, emit func(core.StreamChunk[int]) error) error {
		return emit(core.StreamChunk[int]{Done: true, Data: n})
	}))
	require.Equal(t, node, InheritInputOrigin(node))
}

// 图的调用方是另一个图时，来源取决于它排在第几步：首步拿到的是外层图自己的输入，之后的步骤拿到的是
// 前序节点的产出。子图不经 Adapt 直接 AddRunnable，或由普通节点自己调用，都没有别的地方标上游。
func TestInheritInputOriginInNestedGraph(t *testing.T) {
	ctx := context.Background()
	var seen []string
	probe := core.NewStreamRunnable(core.StreamModeFinal, func(ctx context.Context, in string, emit func(core.StreamChunk[int]) error) error {
		seen = append(seen, session.InputOriginFrom(ctx))
		return emit(core.StreamChunk[int]{Done: true, Data: len(in)})
	})
	inherit, err := Adapt(InheritInputOrigin[string, int](probe),
		func(s adaptedState) (string, error) { return s.Question, nil },
		func(s adaptedState, n int) (adaptedState, error) { s.Answer = n; return s, nil })
	require.NoError(t, err)
	var plain []string
	pass := func(ctx context.Context, s adaptedState) (adaptedState, error) {
		plain = append(plain, session.InputOriginFrom(ctx))
		return s, nil
	}
	chain := func(nodes ...core.Runnable[adaptedState, adaptedState]) *Graph[adaptedState] {
		g := NewGraph[adaptedState]()
		prev := constants.WorkflowStart
		for i, node := range nodes {
			name := fmt.Sprintf("n%d", i)
			require.NoError(t, g.AddRunnable(name, node))
			require.NoError(t, g.AddEdge(prev, name))
			prev = name
		}
		require.NoError(t, g.AddEdge(prev, constants.WorkflowEnd))
		return g
	}
	passNode := core.NewStreamRunnable(core.StreamModeFinal, func(ctx context.Context, s adaptedState, emit func(core.StreamChunk[adaptedState]) error) error {
		s, err := pass(ctx, s)
		if err != nil {
			return err
		}
		return emit(core.StreamChunk[adaptedState]{Done: true, Data: s})
	})
	sub, err := chain(inherit).Compile(ctx)
	require.NoError(t, err)
	declared := core.NewStreamRunnable(core.StreamModeFinal, func(ctx context.Context, s adaptedState, emit func(core.StreamChunk[adaptedState]) error) error {
		out, err := sub.Invoke(session.WithInputOrigin(ctx, ""), s)
		if err != nil {
			return err
		}
		return emit(core.StreamChunk[adaptedState]{Done: true, Data: out})
	})
	deep, err := chain(sub).Compile(ctx)
	require.NoError(t, err)

	const up = session.InputOriginUpstream
	cases := []struct {
		name  string
		graph *Graph[adaptedState]
		want  []string
	}{
		{"分类后再回答仍沿用", chain(passNode, inherit), []string{""}},
		{"子图在首步", chain(sub), []string{""}},
		{"子图在后续步骤", chain(passNode, sub), []string{up}},
		{"多层子图在后续步骤", chain(passNode, deep), []string{up}},
		{"同一子图先后两次", chain(sub, sub), []string{"", up}},
		{"节点显式声明用户来源后调用子图", chain(passNode, declared), []string{""}},
	}
	for _, tc := range cases {
		for _, durableRun := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/持久=%v", tc.name, durableRun), func(t *testing.T) {
				seen, plain = nil, nil
				in := adaptedState{Question: "我住在杭州，帮我查明天的天气"}
				if durableRun {
					store, err := durable.NewFileStore(t.TempDir())
					require.NoError(t, err)
					run, err := tc.graph.CompileDurable(ctx, DurableConfig{Store: store, Version: "v1"})
					require.NoError(t, err)
					_, err = run.Run(ctx, "run", in, "")
					require.NoError(t, err)
				} else {
					run, err := tc.graph.Compile(ctx)
					require.NoError(t, err)
					_, err = run.Invoke(ctx, in)
					require.NoError(t, err)
				}
				require.Equal(t, tc.want, seen)
				for _, origin := range plain {
					require.Empty(t, origin, "普通节点看到的公开来源不变")
				}
			})
		}
	}
}
