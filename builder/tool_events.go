package builder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"slices"
	"strings"
	"sync"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/logging"
	"github.com/kart-io/goagent/core/middleware"
	"github.com/kart-io/goagent/core/usage"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/tools/toolargs"
)

// maxFailureRunes 限制 MaxIterations 报错附带的工具失败文本长度。
const maxFailureRunes = 500

// emptyAnswerPrompt 是空回答后追加的固定重问消息；固定文本保证持久恢复时意图不变。
const emptyAnswerPrompt = "上一轮没有输出，请直接给出最终回答或调用工具。"

// isEmptyAnswer 判断模型正常结束却既无正文也无工具调用。
func isEmptyAnswer(turn *llm.StreamChunk) bool {
	return turn.FinishReason == constants.FinishReasonStop && len(turn.ToolCalls) == 0 && strings.TrimSpace(turn.Content) == ""
}

// streamMessages 组装进入历史的消息：系统指令、历史与用户原话；检索证据只进请求，不在这里。
func (a *ConfigurableAgent) streamMessages(ctx context.Context, input string, images []llm.ImagePart) ([]llm.Message, error) {
	system := a.buildSystemPromptContent()
	if a.retriever != nil {
		system += "\n" + retrievalInstruction
	}
	messages := []llm.Message{}
	if system != "" {
		messages = append(messages, llm.SystemMessage(system))
	}
	// 历史来自会话日志，或 Handle 的 Followup 轮次续接的上一轮对话。
	if history, ok := ctx.Value(historyKey{}).([]llm.Message); ok {
		messages = append(messages, history...)
	}
	user := llm.UserMessage(input)
	user.Images = images
	return append(messages, user), nil
}

type toolLoopState struct {
	agent    *ConfigurableAgent
	request  *middleware.MiddlewareRequest
	input    string
	messages []llm.Message
	// evidence 是本轮检索证据消息，每步请求追加在召回之后，不进入历史。
	evidence     []llm.Message
	metadata     map[string]interface{}
	emit         func(AgentEvent) error
	box          *inbox
	slog         *sessionTurn
	usage        *interfaces.TokenUsage
	reports      int
	lastFailure  string
	attempts     []ToolAttempt
	emptyRetries int
	cachedRounds int
	usageLost    bool // 有回合的消耗未计入 usage
	inputs       int
	recall       json.RawMessage
	// originals 是本轮被 Offload 换成引用的工具结果原文，以 SHA256 为键。
	originals map[string]string
	// question 是开启本轮的用户输入，请求预算据此保留整轮消息；没有时为零值。
	question llm.Message
}

// finish 结束本轮：记下对话供 Handle 的 Followup 续接。引用只在本轮的结果作用域内可读，记录前换回原文。
func (s *toolLoopState) finish(ctx context.Context, answer string, final llm.Message) (*middleware.MiddlewareResponse, error) {
	s.restoreOriginals()
	if err := s.slog.end(ctx, append(slices.Clone(s.messages), final), answer, s.usage); err != nil {
		return nil, fmt.Errorf("会话日志: %w", err)
	}
	if s.box != nil {
		transcript := slices.Clone(s.messages)
		if len(transcript) > 0 && transcript[0].Role == constants.RoleSystem {
			transcript = transcript[1:]
		}
		s.box.record(append(transcript, final))
	}
	return s.agent.finishEvents(ctx, s.request, s.input, answer, s.usage, s.metadata, s.emit)
}

func (s *toolLoopState) exhausted(rounds int) error {
	return &LoopExhaustedError{Code: agentErrors.KindRateLimited, Rounds: rounds, LastFailure: s.lastFailure, Attempts: slices.Clone(s.attempts)}
}

// recordUnrun 记下本轮模型请求但不会执行的调用。
func (s *toolLoopState) recordUnrun(round int, calls []llm.ToolCall, code agentErrors.Kind) {
	for _, tc := range calls {
		s.attempts = append(s.attempts, ToolAttempt{Round: round, Tool: tc.Function.Name, Args: attemptArgs(tc.Function.Arguments), Code: code})
	}
}

func (s *toolLoopState) drainInbox(ctx context.Context, round int) error {
	if s.box == nil {
		return nil
	}
	items, err := journaled(ctx, fmt.Sprintf("loop/inbox/%d", round), func(context.Context) ([]inboxItem, error) { return s.box.drain(), nil })
	if err != nil {
		return err
	}
	var seqs []uint64
	for _, item := range items {
		s.messages = append(s.messages, llm.UserMessage(item.Text))
		if item.Seq != 0 {
			seqs = append(seqs, item.Seq)
		}
	}
	s.inputs += len(items)
	// 领取记录落盘后才确认；回放时同样确认，崩溃在两者之间的输入不会被再次领取。
	if err := s.box.ack(seqs); err != nil {
		return fmt.Errorf("确认收件箱输入: %w", err)
	}
	return nil
}

func (s *toolLoopState) selectTools(ctx context.Context, round int, final bool) ([]interfaces.Tool, error) {
	// Layer 1 授权与过滤器只收窄本次模型可见工具；每次调用仍由 Dispatcher 的 Layer 2 复核。
	selected, err := s.agent.filterTools(ctx, round, final, s.messages)
	if err != nil {
		return nil, err
	}
	if !final {
		return selected, nil
	}
	if len(s.agent.tools) == 0 {
		return nil, nil
	}
	var directOnly []interfaces.Tool
	for _, tool := range selected {
		if slices.Contains(s.agent.config.ReturnDirectTools, tool.Name()) {
			directOnly = append(directOnly, tool)
		}
	}
	s.metadata["final_answer_only"] = len(directOnly) == 0
	return directOnly, nil
}

func (s *toolLoopState) handleFinalAnswer(ctx context.Context, round int, turn *llm.StreamChunk, turnCached bool) (*middleware.MiddlewareResponse, bool, error) {
	if turn.FinishReason == constants.FinishReasonToolCalls || strings.TrimSpace(turn.Content) == "" {
		return nil, false, agentErrors.Newf(agentErrors.KindInternal, "模型未返回最终答案或完整工具调用")
	}
	s.metadata["answer_usage_reported"] = answerUsageReported(turn, turnCached)
	final := llm.Message{Role: constants.RoleAssistant, Content: turn.Content, ReasoningContent: turn.ReasoningContent, ProviderState: turn.ProviderState}
	// 收件箱中的 Steer 唤醒续跑，下一步领取；否则询问 TurnStopping。TurnStopping 续跑后至少还要有一步带工具，
	// 模型才能按反馈修改；额度不足时不询问，按原答复结束并标记 turn_stopping_skipped。
	wake := false
	var err error
	if s.box != nil && !s.agent.config.reachedIterations(round+1) {
		if wake, err = journaled(ctx, fmt.Sprintf("loop/wake/%d", round), func(context.Context) (bool, error) { return s.box.wakes(), nil }); err != nil {
			return nil, false, err
		}
	}
	next := ""
	if !wake && len(s.agent.config.TurnStopping) > 0 {
		// 有工具时续跑后至少保留一步带工具与一步最终回答；零工具时只需保留一步修订回答。
		reserve := 1
		if len(s.agent.tools) > 0 {
			reserve = 2
		}
		if s.agent.config.reachedIterations(round + reserve) {
			s.metadata["turn_stopping_skipped"] = true
		} else if next, err = s.agent.runTurnStopping(ctx, &Stopping{
			Step: round, Answer: turn.Content,
			Continued: metadataInt(s.metadata, "continued_turns"), Blocked: metadataInt(s.metadata, "stopping_continued"),
		}); err != nil {
			return nil, false, err
		}
	}
	if wake || next != "" {
		s.messages = append(s.messages, final)
		if next != "" {
			s.messages = append(s.messages, llm.UserMessage(next))
			s.metadata["stopping_continued"] = metadataInt(s.metadata, "stopping_continued") + 1
		}
		s.metadata["continued_turns"] = metadataInt(s.metadata, "continued_turns") + 1
		return nil, false, nil
	}
	resp, err := s.finish(ctx, turn.Content, final)
	return resp, true, err
}

func (s *toolLoopState) prepareToolCalls(ctx context.Context, round int, turn *llm.StreamChunk, offered []interfaces.Tool) ([]ToolCall, map[int]string, map[int]agentErrors.Kind, error) {
	calls := make([]ToolCall, len(turn.ToolCalls))
	ids := map[string]bool{}
	// invalid 记录交还模型的无效调用，这些调用不执行；invalidCode 是它们在 Attempts 中的错误码。
	invalid := map[int]string{}
	invalidCode := map[int]agentErrors.Kind{}
	for i, tc := range turn.ToolCalls {
		if tc.ID == "" || ids[tc.ID] || tc.Function.Name == "" {
			return nil, nil, nil, agentErrors.Newf(agentErrors.KindInternal, "工具调用 ID 或名称无效")
		}
		ids[tc.ID] = true
		calls[i] = ToolCall{Name: tc.Function.Name}
		if !slices.ContainsFunc(offered, func(t interfaces.Tool) bool { return t.Name() == tc.Function.Name }) {
			if !s.agent.config.ToolErrorFeedback {
				return nil, nil, nil, agentErrors.Newf(agentErrors.KindInternal, "model requested unoffered tool %q", tc.Function.Name)
			}
			invalid[i] = unofferedToolMessage(tc.Function.Name, offered)
			invalidCode[i] = agentErrors.KindNotFound
			continue
		}
		if durable.HasJournal(ctx) {
			calls[i].ID = fmt.Sprintf("turn/%d/call/%s", round, tc.ID)
		}
		// 从解析起只有一份参数：校验、授权、审批与执行看到同一个值，大整数不经 float64 舍入。
		args, ok := toolargs.Parse(tc.Function.Arguments)
		calls[i].Input = args
		if !ok {
			if !s.agent.config.ToolErrorFeedback {
				return nil, nil, nil, agentErrors.Newf(agentErrors.KindInternal, "工具 %s 的参数必须为 JSON 对象", tc.Function.Name)
			}
			invalid[i] = fmt.Sprintf("工具 %s 的参数必须为 JSON 对象，请修正后重新调用", tc.Function.Name)
			invalidCode[i] = agentErrors.KindInvalidInput
		}
	}
	return calls, invalid, invalidCode, nil
}

func (s *toolLoopState) recordLastFailure(output *interfaces.ToolOutput, text string) {
	s.lastFailure = ""
	if output.Success {
		return
	}
	lastFailure := text
	if message, ok := rejectedMessage(output); ok {
		lastFailure = message
	} else if m, ok := output.Result.(map[string]any); ok {
		if message, ok := m["message"].(string); ok {
			lastFailure = message
		}
	}
	s.lastFailure = truncateRunes(lastFailure, maxFailureRunes)
}

func (s *toolLoopState) executeToolBatch(ctx context.Context, round int, turn *llm.StreamChunk, offered []interfaces.Tool) (*middleware.MiddlewareResponse, bool, error) {
	direct := len(turn.ToolCalls) == 1 && slices.Contains(s.agent.config.ReturnDirectTools, turn.ToolCalls[0].Function.Name)
	// 直接返回无需下一次模型请求；其余路径预留最终答案额度。
	if !direct && s.agent.config.reachedIterations(round+1) {
		s.recordUnrun(round, turn.ToolCalls, agentErrors.KindRateLimited)
		return nil, false, s.exhausted(round + 1)
	}
	calls, invalid, invalidCode, err := s.prepareToolCalls(ctx, round, turn, offered)
	if err != nil {
		return nil, false, err
	}
	s.messages = append(s.messages, llm.Message{Role: constants.RoleAssistant, Content: turn.Content, ReasoningContent: turn.ReasoningContent, ToolCalls: turn.ToolCalls, ProviderState: turn.ProviderState})
	invoke := func(ctx context.Context, call ToolCall) (*interfaces.ToolOutput, error) {
		return s.agent.invokeToolCall(ctx, call)
	}
	// 并发时 tool_start 在派发前按序发出，tool_end 在全部结束后按序发出，事件顺序与执行时序无关；
	// Dispatcher 的结果回调同样推迟到全部结束后按序触发。
	parallel := len(invalid) == 0 && s.agent.concurrentCalls(calls)
	var results []toolCallResult
	if parallel {
		if err := ctx.Err(); err != nil {
			return nil, false, err
		}
		for _, call := range calls {
			if err := s.emit(AgentEvent{Type: "step", Step: "tool_start", Tool: call.Name}); err != nil {
				return nil, false, err
			}
		}
		results = invokeConcurrently(ctx, calls, s.agent.config.ParallelToolCalls, invoke)
		for i := range results {
			if out, ok := s.agent.errorFeedback(ctx, results[i].err); ok {
				results[i] = toolCallResult{output: out, code: agentErrors.KindOf(results[i].err)}
			}
		}
		if err := parallelFailure(results); err != nil {
			reportFailedTool(ctx, calls[failedCall(results)].Name)
			return nil, false, err
		}
	}
	for i, call := range calls {
		var output *interfaces.ToolOutput
		var callErr error
		// fed 是被 ToolErrorFeedback 转为结果的原始错误码。
		var fed agentErrors.Kind
		if parallel {
			output, callErr, fed = results[i].output, results[i].err, results[i].code
		} else {
			if err := ctx.Err(); err != nil {
				return nil, false, err
			}
			if err := s.emit(AgentEvent{Type: "step", Step: "tool_start", Tool: call.Name}); err != nil {
				return nil, false, err
			}
			if message, bad := invalid[i]; bad {
				output = rejectedOutput(message)
			} else if output, callErr = invoke(ctx, call); callErr != nil {
				if out, ok := s.agent.errorFeedback(ctx, callErr); ok {
					output, callErr, fed = out, nil, agentErrors.KindOf(callErr)
				}
			}
		}
		if waits := durable.Waits(callErr); waits != nil {
			return nil, false, &WaitingError{Waits: waits}
		}
		if callErr != nil {
			return nil, false, callErr
		}
		if output == nil {
			return nil, false, agentErrors.Newf(agentErrors.KindInternal, "tool returned nil output")
		}
		// 参数错误与业务拒绝按普通工具结果交给模型，其他失败不能成为答案。
		if direct && !output.Success {
			if !isArgumentErrorResult(output) && !isRejectedResult(output) {
				return nil, false, agentErrors.Newf(agentErrors.KindInternal, "直接返回工具 %s 未成功完成", call.Name)
			}
		}
		text, isText := output.Result.(string)
		if !isText {
			if text, err = toolResultText(output.Result); err != nil {
				if _, ok := s.agent.errorFeedback(ctx, err); !ok {
					return nil, false, err
				}
				// 工具已经执行，必须告诉模型，避免它当作没有执行而重复调用。
				rejected := tools.Rejected(unencodableResultMessage, nil)
				rejected.AdditionalContext = output.AdditionalContext
				output, fed = rejected, agentErrors.KindOf(err)
				if text, err = toolResultText(output.Result); err != nil {
					return nil, false, err
				}
			}
		}
		s.attempts = append(s.attempts, ToolAttempt{Round: round, Tool: call.Name, Args: attemptArgs(turn.ToolCalls[i].Function.Arguments), Code: attemptCode(output, invalidCode[i], fed)})
		s.recordLastFailure(output, text)
		// 字符串已是工具正文，不再包一层 JSON 引号或转义。
		content := text
		// 附加上下文与工具结果同属一条 tool 消息、同等信任，offload 时一起落盘。
		if len(output.AdditionalContext) > 0 {
			content += "\n\n" + additionalContextMessage(output.AdditionalContext)
			s.agent.taintContext(ctx, ContextSourceToolContext)
		}
		s.messages = append(s.messages, llm.Message{Role: "tool", Content: content, ToolCallID: turn.ToolCalls[i].ID})
		s.slog.toolResult(turn.ToolCalls[i].ID, call.Name, output.Success)
		if err := s.emit(AgentEvent{Type: "step", Step: "tool_end", Tool: call.Name}); err != nil {
			return nil, false, err
		}
		if direct && !output.Success {
			if s.agent.config.reachedIterations(round + 1) {
				return nil, false, s.exhausted(round + 1)
			}
			break
		}
		if direct {
			answer := text
			if output.Result == nil || (!isText && text == "null") || strings.TrimSpace(answer) == "" {
				return nil, false, agentErrors.Newf(agentErrors.KindInternal, "直接返回工具 %s 返回空答案", call.Name)
			}
			s.metadata["answer_source"] = "tool"
			s.metadata["return_direct_tool"] = call.Name
			s.metadata["answer_usage_reported"] = false
			if err := s.emit(AgentEvent{Type: "text", Delta: answer}); err != nil {
				return nil, false, err
			}
			resp, err := s.finish(ctx, answer, llm.Message{Role: constants.RoleAssistant, Content: answer})
			return resp, true, err
		}
	}
	return nil, false, nil
}

// runToolEvents 统一执行零工具对话与工具循环，MaxIterations 包含最终答案请求。
func (a *ConfigurableAgent) runToolEvents(ctx context.Context, request *middleware.MiddlewareRequest, input string, client llm.Client, messages, evidence []llm.Message, metadata map[string]interface{}, emit func(AgentEvent) error) (response *middleware.MiddlewareResponse, err error) {
	// 会话级审批授权按会话隔离；宿主已声明会话时沿用宿主的值。
	if tools.SessionIDFrom(ctx) == "" && a.config.SessionID != "" {
		ctx = tools.WithSessionID(ctx, a.config.SessionID)
	}
	ctx, release := a.offloadScope(ctx)
	if release != nil {
		defer func() {
			e := release(ctx)
			switch {
			case e == nil:
			case err != nil:
				err = errors.Join(err, e)
			default:
				// 本轮已经完成并记入会话日志，清理失败不能把答案变成错误，否则宿主会重跑已完成的一轮。
				logging.OrDefault(a.config.Logger).WarnContext(ctx, "释放外置结果的临时作用域失败", "error", e)
			}
		}()
	}
	// 反复失败直至额度耗尽时，把最近一次工具失败与全部调用带进报错，便于定位与交接。
	// 持久恢复时调用结果来自日志，attempts 随回放重建，不另外落盘。
	loop := &toolLoopState{
		agent:    a,
		request:  request,
		input:    input,
		messages: messages,
		evidence: evidence,
		metadata: metadata,
		emit:     emit,
		box:      inboxFrom(ctx),
		slog:     sessionTurnFrom(ctx),
		usage:    &interfaces.TokenUsage{},
		// inputs 是尚未交给 PreStep 的用户输入条数，起始为轮次输入。
		inputs: 1,
	}
	if n := len(messages); n > 0 && messages[n-1].Role == constants.RoleUser {
		loop.question = messages[n-1]
	}
	if len(a.config.PromptSections) > 0 {
		sections, err := journaled(ctx, "loop/sections", func(context.Context) (string, error) {
			return a.sectionText(PromptScope{SessionID: tools.SessionIDFrom(ctx)}), nil
		})
		if err != nil {
			return nil, err
		}
		loop.messages = withSections(loop.messages, sections)
	}
	if err := loop.slog.begin(ctx, loop.messages, a.tools); err != nil {
		return nil, fmt.Errorf("会话日志: %w", err)
	}
	round := 0
	for ; !a.config.reachedIterations(round); round++ {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := loop.drainInbox(ctx, round); err != nil {
			return nil, err
		}
		if err := emit(AgentEvent{Type: "step", Step: "model_start"}); err != nil {
			return nil, err
		}
		// 设置了 MaxIterations 时，已有结果的最后一轮只能回答或使用显式配置的终态工具。
		// 首轮及尚有更多额度时保留完整工具集，支持连续查询。
		final := round > 0 && a.config.MaxIterations > 0 && round+1 == a.config.MaxIterations
		selectedTools, err := loop.selectTools(ctx, round, final)
		if err != nil {
			return nil, err
		}
		if round == 0 {
			if loop.recall, err = a.snapshotRecall(ctx, loop.messages, loop.inputs); err != nil {
				return nil, err
			}
		}
		// 先记原文再让 PreStep 改写：否则刚返回的工具结果可能只以摘要或引用的形式进入日志，无法取回。
		if err := loop.slog.sync(ctx, loop.messages); err != nil {
			return nil, fmt.Errorf("会话日志: %w", err)
		}
		// PreStep 可以就地改写消息，先留下改写前的一份供查找被外置的原文。
		var original []llm.Message
		if len(a.config.Offloads) > 0 {
			original = slices.Clone(loop.messages)
		}
		pre, err := a.runPreStep(ctx, round, loop.inputs, final, loop.messages)
		if err != nil {
			return nil, err
		}
		loop.messages = pre.Messages
		loop.keepOriginals(original)
		a.trackOffloads(ctx, loop.messages)
		loop.inputs = 0
		if pre.Result.Halt {
			metadata["answer_source"] = "pre_step"
			return loop.finish(ctx, pre.Result.Answer, llm.Message{Role: "assistant", Content: pre.Result.Answer})
		}
		if pre.Result.Stop != "" {
			return nil, &LoopExhaustedError{Code: agentErrors.KindRejected, Rounds: round + 1, Hook: pre.Hook, Reason: pre.Result.Stop, LastFailure: loop.lastFailure, Attempts: slices.Clone(loop.attempts)}
		}
		if err := loop.slog.sync(ctx, loop.messages); err != nil {
			return nil, fmt.Errorf("会话日志: %w", err)
		}
		// 重问需要下一轮额度，最后一轮的空回答按原方式报错。
		allowEmpty := loop.emptyRetries < a.config.EmptyAnswerRetries && !a.config.reachedIterations(round+1)
		before, counted := modelCacheCounts(ctx)
		turnCtx, usageLost := withUsageLost(ctx)
		turn, redirected, recovered, err := a.requestTurn(turnCtx, loop.box, round, client, loop.messages, loop.question, selectedTools, final, allowEmpty, loop.recall, loop.evidence, emit)
		if err != nil {
			return nil, err
		}
		loop.usageLost = loop.usageLost || usageLost.Load()
		after, _ := modelCacheCounts(ctx)
		turnCached := counted && after.cachedSince(before)
		if turnCached {
			loop.cachedRounds++
		}
		loop.messages = recovered
		if redirected != nil {
			// 保留已流出的文本，追加纠正后重新请求；重新请求占用一次额度。
			if redirected.partial != "" {
				loop.messages = append(loop.messages, llm.Message{Role: "assistant", Content: redirected.partial})
			}
			for _, msg := range redirected.messages {
				loop.messages = append(loop.messages, llm.UserMessage(msg))
			}
			loop.inputs += len(redirected.messages)
			if a.config.reachedIterations(round + 1) {
				return nil, loop.exhausted(round + 1)
			}
			continue
		}
		if turn.Usage != nil {
			copy := turn.Usage.Tokens()
			loop.usage.Add(&copy)
			loop.reports++
		}
		// 完全来自缓存的回合不是真实调用：不计入 model_calls，usage_complete 按真实调用数比较。
		modelCalls := round + 1 - loop.cachedRounds
		if counted {
			metadata["model_cache_hits"] = after.hits
		}
		metadata["model_calls"] = modelCalls
		metadata["usage_reports"] = loop.reports
		metadata["usage_complete"] = loop.reports == modelCalls && !loop.usageLost
		if len(selectedTools) == 0 && len(turn.ToolCalls) > 0 && (final || !a.config.ToolErrorFeedback) {
			if loop.lastFailure != "" {
				loop.recordUnrun(round, turn.ToolCalls, agentErrors.KindNotFound)
				return nil, fmt.Errorf("最终回答回合未提供工具，模型仍返回工具调用；%w", loop.exhausted(round+1))
			}
			return nil, agentErrors.Newf(agentErrors.KindInternal, "最终回答回合未提供工具，模型仍返回工具调用")
		}
		if allowEmpty && isEmptyAnswer(turn) {
			// 不追加空 assistant 消息：部分提供方拒绝空内容。
			loop.emptyRetries++
			metadata["empty_answer_retries"] = loop.emptyRetries
			loop.messages = append(loop.messages, llm.UserMessage(emptyAnswerPrompt))
			continue
		}
		if err := a.checkResponse(ctx, round, final, turn, true); err != nil {
			return nil, err
		}
		if len(turn.ToolCalls) == 0 {
			resp, done, err := loop.handleFinalAnswer(ctx, round, turn, turnCached)
			if err != nil || done {
				return resp, err
			}
			continue
		}
		resp, done, err := loop.executeToolBatch(ctx, round, turn, selectedTools)
		if err != nil || done {
			return resp, err
		}
	}
	return nil, loop.exhausted(round)
}

type toolCallResult struct {
	output *interfaces.ToolOutput
	err    error
	// code 是被 ToolErrorFeedback 转为 output 的原始错误码。
	code agentErrors.Kind
}

// concurrentCalls 判断本轮调用能否并发：显式开启并发、多个调用且每个工具都声明支持并发调用。
func (a *ConfigurableAgent) concurrentCalls(calls []ToolCall) bool {
	if len(calls) < 2 || a.config.ParallelToolCalls < 2 {
		return false
	}
	for _, call := range calls {
		i := slices.IndexFunc(a.tools, func(t interfaces.Tool) bool { return t.Name() == call.Name })
		if i < 0 {
			return false
		}
		safe := a.toolOverrides[call.Name].ConcurrentSafe
		if isDispatchedTool(a.tools[i]) {
			safe = interfaces.DescribeTool(a.tools[i]).ConcurrentSafe
		}
		if !safe {
			return false
		}
	}
	return true
}

// invokeConcurrently 按下标收集结果，并在全部调用结束后返回。不取消兄弟调用：
// 持久工具被取消会记为失败，且组合工具只允许一次尝试，恢复时需要宿主处理。
// 全部结束后按调用顺序触发推迟的结果回调，回调顺序与执行先后无关，首次执行与恢复回放一致；
// 执行失败的调用没有回调，其余调用的回调照常触发，与它们已写入的日志保持一致。
func invokeConcurrently(ctx context.Context, calls []ToolCall, limit int, invoke func(context.Context, ToolCall) (*interfaces.ToolOutput, error)) []toolCallResult {
	if limit > len(calls) {
		limit = len(calls)
	}
	results := make([]toolCallResult, len(calls))
	delivers := make([]func() error, len(calls))
	slots := make(chan struct{}, limit)
	var wg sync.WaitGroup
	for i, call := range calls {
		callCtx, deliver := tools.DeferResults(ctx)
		delivers[i] = deliver
		wg.Add(1)
		slots <- struct{}{}
		go func() {
			defer wg.Done()
			defer func() { <-slots }()
			defer recoverPanic(callCtx, fmt.Sprintf("工具 %q", call.Name), &results[i].err)
			output, err := invoke(callCtx, call)
			results[i] = toolCallResult{output: output, err: err}
		}()
	}
	wg.Wait()
	for i, deliver := range delivers {
		if results[i].err != nil {
			continue
		}
		if err := deliver(); err != nil {
			results[i] = toolCallResult{err: err}
		}
	}
	return results
}

// isArgumentErrorResult 位于包级，避免被循环内的 tools 变量遮蔽。
// errorFeedback 在开启 ToolErrorFeedback 时把可恢复的工具 error 转为交给模型的结果。
// 持久运行不转换：失败结果不入日志，恢复时工具会重新执行，模型看到的历史将与日志不一致。
func (a *ConfigurableAgent) errorFeedback(ctx context.Context, err error) (*interfaces.ToolOutput, bool) {
	if err == nil || !a.config.ToolErrorFeedback || durable.HasJournal(ctx) || ctx.Err() != nil {
		return nil, false
	}
	var panicErr *agentErrors.PanicError
	var stopErr *tools.StopError
	if durable.Waits(err) != nil || budget.IsBudgetStop(err) || errors.As(err, &panicErr) || errors.As(err, &stopErr) {
		return nil, false
	}
	return tools.Rejected(feedbackMessage(err), nil), true
}

const unencodableResultMessage = "工具已执行，但返回值无法编码为 JSON，因此没有结果可用。不要为取得结果而重复调用有副作用的工具"

// feedbackMessage 只给模型 Kind、可重试提示与公开文本，不含 err.Error() 原文。
func feedbackMessage(err error) string {
	kind := agentErrors.KindOf(err)
	head := "工具执行失败（" + string(kind)
	if agentErrors.IsRetryable(err) {
		head += "，可重试"
	}
	head += "）"
	if msg := agentErrors.PublicMessage(err); msg != string(kind) {
		head += "：" + msg
	}
	return head
}

// unofferedToolMessage 告诉模型本轮可用的工具，便于它改用正确的名称。
func unofferedToolMessage(name string, offered []interfaces.Tool) string {
	names := make([]string, len(offered))
	for i, t := range offered {
		names[i] = t.Name()
	}
	if len(names) == 0 {
		return fmt.Sprintf("工具 %q 不存在，本轮不能调用工具，请直接回答", name)
	}
	return fmt.Sprintf("工具 %q 不存在，可用工具：%s", name, strings.Join(names, ", "))
}

func isArgumentErrorResult(out *interfaces.ToolOutput) bool {
	_, ok := tools.ArgumentErrorResult(out)
	return ok
}

func isRejectedResult(out *interfaces.ToolOutput) bool {
	_, ok := tools.RejectedResult(out)
	return ok
}

func rejectedOutput(message string) *interfaces.ToolOutput { return tools.Rejected(message, nil) }

// rejectedMessage 同样位于包级，避免被循环内的 tools 变量遮蔽。
func rejectedMessage(out *interfaces.ToolOutput) (string, bool) { return tools.RejectedResult(out) }

// toolResultText 不做 HTML 转义，模型与直接答案看到的是原始 <>&；键按序输出，回放时文本一致。
// 类型化 nil 的 map、切片编码为 null（v2 默认为 {}、[]），据此识别空结果。
func toolResultText(result any) (string, error) {
	b, err := json.Marshal(result, json.NoEscapeHTML)
	return string(b), err
}

func readToolTurn(ctx context.Context, stream <-chan *llm.StreamChunk, emit func(AgentEvent) error) (*llm.StreamChunk, error) {
	if stream == nil {
		return nil, agentErrors.Newf(agentErrors.KindInternal, "模型返回空流")
	}
	var content strings.Builder
	var result llm.StreamChunk
	partial := func() *llm.StreamChunk {
		copy := result
		if content.Len() > 0 {
			copy.Content = content.String()
		}
		return &copy
	}
	for {
		select {
		case <-ctx.Done():
			return partial(), ctx.Err()
		case chunk, ok := <-stream:
			if !ok {
				// ctx 结束后提供方可以不发终态直接关闭流，这时报告 ctx 的错误而不是连接中断。
				if err := ctx.Err(); err != nil {
					return partial(), err
				}
				return partial(), io.ErrUnexpectedEOF
			}
			if chunk == nil {
				continue
			}
			usage := result.Usage
			responseModel := result.ResponseModel
			result = *chunk
			if result.ResponseModel == "" {
				result.ResponseModel = responseModel
			}
			if chunk.Usage != nil {
				usage = mergeTurnUsage(usage, chunk.Usage)
			}
			result.Usage = usage
			if chunk.Delta != "" {
				content.WriteString(chunk.Delta)
				if err := emit(AgentEvent{Type: "text", Delta: chunk.Delta}); err != nil {
					return partial(), err
				}
			}
			if chunk.Error != nil {
				return partial(), chunk.Error
			}
			if chunk.Done {
				switch chunk.FinishReason {
				case constants.FinishReasonContentFilter:
					return partial(), agentErrors.Newf(agentErrors.KindRejected, "模型输出被内容策略拦截：%s", chunk.FinishReason)
				case constants.FinishReasonLength, constants.FinishReasonInsufficientResource, constants.FinishReasonAborted:
					return partial(), agentErrors.Newf(agentErrors.KindInternal, "模型输出未完整结束：%s", chunk.FinishReason)
				}
				return partial(), nil
			}
		}
	}
}

// Usage frames are cumulative evidence, not deltas. Later known fields replace
// prior values; missing fields must not erase already received evidence.
func mergeTurnUsage(previous, next *llm.Usage) *llm.Usage {
	copy := *next
	fields := next.Fields()
	if previous != nil {
		if fields&usage.Prompt == 0 {
			copy.PromptTokens = previous.PromptTokens
		}
		if fields&usage.Completion == 0 {
			copy.CompletionTokens = previous.CompletionTokens
		}
		if fields&usage.Total == 0 {
			copy.TotalTokens = previous.TotalTokens
		}
		if fields&usage.Cached == 0 {
			copy.CachedTokens = previous.CachedTokens
		}
		if fields&usage.Reasoning == 0 {
			copy.ReasoningTokens = previous.ReasoningTokens
		}
		if fields&usage.ToolUsePrompt == 0 {
			copy.ToolUsePromptTokens = previous.ToolUsePromptTokens
		}
		fields |= previous.Fields()
	}
	if next.KnownFields != nil || (previous != nil && previous.KnownFields != nil) || fields != usage.BasicFields {
		copy.KnownFields = &fields
	}
	return &copy
}

func additionalContextMessage(items []string) string {
	var sb strings.Builder
	sb.WriteString("[工具附加上下文]")
	for _, item := range items {
		sb.WriteString("\n- ")
		sb.WriteString(item)
	}
	return sb.String()
}
