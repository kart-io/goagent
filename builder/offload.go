package builder

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"slices"

	"github.com/google/uuid"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

// validateOffloads 要求每个结果卸载的读取工具恰好注册一次。
func (b *specBuilder) validateOffloads(toolset []interfaces.Tool) error {
	if len(b.config.Offloads) == 0 {
		return nil
	}
	if len(b.config.Offloads) > 1 {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "同一 Agent 只能装一个 Offload：读取工具名 %q 唯一", constants.ToolReadContextResult)
	}
	if b.config.Offloads[0] == nil {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "Spec.Context.Offloads 不能包含 nil")
	}
	readers := 0
	for _, tool := range toolset {
		if !isNilValue(tool) && tool.Name() == constants.ToolReadContextResult {
			readers++
		}
	}
	if readers != 1 {
		return agentErrors.Newf(agentErrors.KindInvalidConfig, "Spec.Context.Offloads 需要把 Offload 作为读取工具 %q 注册一次（持久运行经 Dispatcher）", constants.ToolReadContextResult)
	}
	return nil
}

// tempScopeKey 记下 Builder 为非持久执行生成的临时结果作用域，用来与宿主负责释放的作用域区分。
type tempScopeKey struct{}

// offloadScope 补齐结果作用域，返回的 release 在执行结束时释放本次生成的临时作用域；无需释放时为 nil。
// 外层 Agent 的临时作用域不沿用，否则嵌套执行的证据会互相冲突，且子 Agent 用另一个 Offload 时无人释放。
// 宿主指定的作用域与持久执行键都由宿主释放，嵌套执行沿用，宿主释放一次即可清掉全部证据。
func (a *ConfigurableAgent) offloadScope(ctx context.Context) (context.Context, func(context.Context) error) {
	if len(a.config.Offloads) == 0 {
		return ctx, nil
	}
	if scope := contextpolicy.ResultScope(ctx); scope != "" {
		if temp, _ := ctx.Value(tempScopeKey{}).(string); temp != scope {
			return ctx, nil
		}
	}
	if key := durable.ExecutionKey(ctx); key != "" && durable.HasJournal(ctx) {
		return contextpolicy.WithResultScope(ctx, key), nil
	}
	scope := uuid.NewString()
	ctx = context.WithValue(contextpolicy.WithResultScope(ctx, scope), tempScopeKey{}, scope)
	return ctx, func(ctx context.Context) error {
		// 不受执行取消影响，回收在超时或取消后同样进行。
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), a.config.persistTimeout())
		defer cancel()
		var errs []error
		for _, o := range a.config.Offloads {
			errs = append(errs, o.Release(ctx))
		}
		return errors.Join(errs...)
	}
}

// trackOffloads 用本步的对话重建引用表：持久运行恢复时 PreStep 的结果被回放，Reduce 没有执行。
func (a *ConfigurableAgent) trackOffloads(ctx context.Context, messages []llm.Message) {
	for _, o := range a.config.Offloads {
		o.Track(ctx, messages)
	}
}

// keepOriginals 记下 PreStep 把 before 中哪些工具结果换成了引用。只比对内存中的消息、不读结果存储，持久恢复时结果相同。
// 在 Offload 之前被其他 PreStep 改过正文的结果与 before 不一致，不记录，引用原样留在历史中。
func (s *toolLoopState) keepOriginals(before []llm.Message) {
	if len(before) == 0 {
		return
	}
	for _, m := range s.messages {
		sum, ok := contextpolicy.ReferenceSHA256(m)
		if !ok || s.originals[sum] != "" {
			continue
		}
		for _, b := range before {
			if b.Role != constants.RoleTool || b.Kind != llm.KindNone || b.ToolCallID != m.ToolCallID {
				continue
			}
			if hash := sha256.Sum256([]byte(b.Content)); hex.EncodeToString(hash[:]) == sum {
				if s.originals == nil {
					s.originals = map[string]string{}
				}
				s.originals[sum] = b.Content
				break
			}
		}
	}
}

// restoreOriginals 把对话中的引用换回本轮记下的原文。
func (s *toolLoopState) restoreOriginals() {
	if len(s.originals) == 0 {
		return
	}
	s.messages = slices.Clone(s.messages)
	for i, m := range s.messages {
		if sum, ok := contextpolicy.ReferenceSHA256(m); ok && s.originals[sum] != "" {
			s.messages[i].Content, s.messages[i].Kind = s.originals[sum], llm.KindNone
		}
	}
}
