package builder

import (
	"context"
	"io"

	"github.com/kart-io/goagent/core"
	agentErrors "github.com/kart-io/goagent/errors"
)

// AsRunnable adapts the Builder to the standard generic execution contract.
// Invoke collects the final result of ExecuteStream, so tools, retrieval,
// middleware, and usage follow the same path. It requires a StreamClient;
// buffered models can declare their actual streaming capability. The state and
// memory of one Builder belong to one session, so a call made while the agent
// is busy fails immediately with errors.KindConflict. Completion joins the
// event producer, including cancellation evidence and cleanup, before releasing
// its resources.
func (a *ConfigurableAgent) AsRunnable() *core.StreamRunnable[any, *AgentOutput] {
	mode := core.StreamModeTokens
	if capability, ok := a.llmClient.(core.StreamCapability); ok {
		mode = capability.StreamMode()
		if mode == core.StreamModeFinal {
			mode = core.StreamModeSteps
		}
	}
	r := core.NewStreamRunnable(mode, func(ctx context.Context, input any, emit func(core.StreamChunk[*AgentOutput]) error) error {
		callerCtx := ctx
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		var result streamResult
		events, err := a.executeStream(detachHandle(ctx), input, &result)
		if err != nil {
			return err
		}
		// The adapter owns this producer. Cancel when a consumer abandons it
		// and join it before returning: even after cancellation it may still
		// be persisting evidence or cleaning up tools using the caller's store.
		join := func() {
			cancel()
			for range events {
			}
		}
		defer join()
		// canceled 在取消后等执行收尾并读取权威结果：已经完成的执行仍提交输出，终态事件此时可能发不出来。
		canceled := func(cause error) error {
			join()
			if result.err != nil {
				return result.err
			}
			if result.output == nil {
				return cause
			}
			return emit(core.StreamChunk[*AgentOutput]{Data: result.output, Done: true, Event: &core.StreamEvent{Type: "done"}})
		}
		for {
			select {
			case <-ctx.Done():
				return canceled(ctx.Err())
			case event, ok := <-events:
				if !ok {
					if err := ctx.Err(); err != nil {
						return canceled(err)
					}
					return io.ErrUnexpectedEOF
				}
				if event.Error != nil {
					return event.Error
				}
				if event.Type == "error" {
					return agentErrors.Newf(agentErrors.KindInternal, "执行失败：%s", event.Message)
				}
				chunk := core.StreamChunk[*AgentOutput]{
					Data: event.Output, Done: event.Type == "done",
					Event: &core.StreamEvent{Type: event.Type, Delta: event.Delta, Step: event.Step, Tool: event.Tool, Sources: event.Sources, Usage: event.Usage},
				}
				if chunk.Done && chunk.Data == nil {
					return agentErrors.Newf(agentErrors.KindInternal, "最终事件缺少输出")
				}
				if err := emit(chunk); err != nil {
					// emit 看的是 callerCtx，它先于派生的 ctx 标记取消。
					if callerCtx.Err() != nil {
						return canceled(err)
					}
					return err
				}
				if chunk.Done {
					return nil
				}
			}
		}
	})
	if len(a.config.OutputValidators) > 0 {
		return r.WithFinalValidator(a.validateOutput)
	}
	return r
}
