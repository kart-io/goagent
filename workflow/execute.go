package workflow

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
)

func entryTaint(ctx context.Context) []string {
	var stateTaint []string
	if u, ok := state.UnifiedStateFrom(ctx); ok {
		stateTaint = u.TaintedBy()
	}
	return execscope.MergeTaint(stateTaint, execscope.CurrentTaint(ctx))
}

func (g *compiled[T]) run(ctx context.Context, state T, emit func(core.StreamChunk[T]) error) (graphErr error) {
	observed := observe.Enabled(ctx)
	ctx, finish := observe.Start(ctx, observe.Event{Type: "graph", Path: "graph"})
	defer func() {
		if v := recover(); v != nil {
			finish(agentErrors.NewPanicError("图执行", v), false)
			panic(v)
		}
		finish(graphErr, false)
	}()
	taint := entryTaint(ctx)
	// 任何返回路径（含节点失败、路由失败、步数上限与 panic）都把累计污点交回外层。
	var rec *execscope.TaintRecorder
	defer func() {
		if rec != nil {
			taint = execscope.MergeTaint(taint, rec.Labels())
		}
		execscope.RecordTaint(ctx, taint...)
	}()
	origin := execscope.GraphInputOrigin(ctx)
	name := g.entry
	for step := 0; step < g.config.MaxSteps; step++ {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := emit(core.StreamChunk[T]{Event: &core.StreamEvent{Type: "node_start", Step: name}}); err != nil {
			return err
		}
		forward := func(chunk core.StreamChunk[T]) error {
			if chunk.Event != nil {
				event := *chunk.Event
				event.Step = name
				if chunk.Event.Step != "" {
					event.Step += "/" + chunk.Event.Step
				}
				chunk.Event = &event
			}
			return emit(chunk)
		}
		var stepCtx context.Context
		stepCtx, rec = execscope.WithIsolatedTaintRecorder(execscope.WithInheritedTaint(execscope.WithGraphStep(ctx, origin, step > 0), taint))
		var next T
		var err error
		if !observed {
			next, err = g.nodes[name](stepCtx, state, forward)
		} else {
			nodeCtx, endNode := observe.Start(stepCtx, observe.Event{Type: "node", Path: name})
			next, err = func() (next T, nodeErr error) {
				defer func() {
					if v := recover(); v != nil {
						endNode(agentErrors.NewPanicError(fmt.Sprintf("节点 %q", name), v), false)
						panic(v)
					}
					endNode(nodeErr, false)
				}()
				return g.nodes[name](nodeCtx, state, forward)
			}()
		}
		if err != nil {
			return fmt.Errorf("node %q: %w", name, err)
		}
		taint = execscope.MergeTaint(taint, rec.Labels())
		state = next
		if err := emit(core.StreamChunk[T]{Event: &core.StreamEvent{Type: "node_end", Step: name}}); err != nil {
			return err
		}
		target := g.edges[name]
		if branch, ok := g.branches[name]; ok {
			target, err = branch.choose(execscope.WithInheritedTaint(ctx, taint), state)
			if err != nil {
				return fmt.Errorf("branch %q: %w", name, err)
			}
			if !branch.targets[target] {
				return agentErrors.Newf(agentErrors.KindInternal, "branch %q selected undeclared destination %q", name, target)
			}
		}
		if target == constants.WorkflowEnd {
			return emit(core.StreamChunk[T]{Done: true, Data: state})
		}
		name = target
	}
	return fmt.Errorf("%w: limit %d", ErrWorkflowMaxSteps, g.config.MaxSteps)
}

// Node finalization is local: drain until close to detect late errors and
// duplicate final chunks before scheduling downstream work. A clean final chunk
// is returned even if ctx has ended; the caller decides how to handle that.
func consumeNode[I, O any](ctx context.Context, node core.Runnable[I, O], state I, emit func(core.StreamChunk[O]) error) (result O, err error) {
	nodeCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	chunks, err := node.Stream(nodeCtx, state)
	if err != nil {
		return result, err
	}
	if chunks == nil {
		return result, agentErrors.Newf(agentErrors.KindInternal, "node returned a nil stream")
	}
	// 节点在独立 goroutine 中运行，退出前必须等它结束，否则清理和副作用会发生在图返回之后。
	// 因此节点须响应取消并关闭流；忽略取消的节点会阻塞图，直到它自行结束。
	defer func() {
		cancel()
		for range chunks { // 丢弃取消后的剩余数据块
		}
	}()
	finished := false
	// 取消后节点可能已经完成、副作用已生效：取尽剩余块，只有不多不少一个最终块且无错误时才返回结果。
	drain := func(cause error) (O, error) {
		for chunk := range chunks {
			if chunk.Error != nil || finished {
				return result, cause
			}
			if chunk.Done {
				result, finished = chunk.Data, true
			}
		}
		if finished && ctx.Err() != nil {
			return result, nil
		}
		return result, cause
	}
	for {
		select {
		case <-nodeCtx.Done():
			return drain(nodeCtx.Err())
		case chunk, ok := <-chunks:
			if !ok {
				if !finished {
					if err := nodeCtx.Err(); err != nil {
						return result, err
					}
					return result, io.ErrUnexpectedEOF
				}
				return result, nil
			}
			if chunk.Error != nil {
				return result, chunk.Error
			}
			if finished {
				return result, agentErrors.Newf(agentErrors.KindInternal, "node emitted data after its final chunk")
			}
			if chunk.Done {
				result = chunk.Data
				finished = true
				continue
			}
			if err := emit(chunk); err != nil {
				// emit 使用外层 ctx，它先于 nodeCtx 标记取消，所以按错误类型判断，不看 nodeCtx。
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					cancel()
					return drain(err)
				}
				return result, err
			}
		}
	}
}
