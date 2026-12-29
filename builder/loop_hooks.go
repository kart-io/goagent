package builder

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/kart-io/goagent/builder/contextpolicy"
	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/observe"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	toolspkg "github.com/kart-io/goagent/tools"
)

// 循环扩展点统一作用于所有 Agent（含零工具对话）；RequestHook 因 ModelRequest.Client 类型约束需要
// llm.ToolStreamClient。持久运行中，PreStep、TurnStopping、提示词段落与上下文、收件箱的输入按步骤记入日志，
// 恢复时回放记录而不重新计算；Request 钩子须是确定性的；RequestError 钩子在同一条回合记录内原样重试，
// 替换消息或客户端只在非持久运行中生效。

// Step is the state before one model request.
type Step struct {
	// Index is the index of the model request within the turn, starting at 0.
	Index int
	// Messages are the messages to be sent; PreStep may rewrite them (for
	// example, to compact). The rewritten messages become the history for
	// subsequent steps.
	Messages []llm.Message
	// Inputs is the number of user inputs newly received this step at the end
	// of Messages: turn input, Steer, Inject, and Redirect corrections,
	// excluding TurnStopping continuation messages.
	Inputs int
	// Final reports whether this is the last model request of the turn: tools
	// are no longer offered (except ReturnDirectTools) and the model must
	// answer directly.
	Final bool
}

// PreStepResult is the result of a PreStep. When Halt is true, the model is not
// requested and the turn ends with Answer as its final reply. When Stop is
// non-empty, the model is not requested and the run fails with a
// *LoopExhaustedError whose Code is errors.KindRejected and whose Reason is
// Stop. Either ends the step without running later PreStep hooks; setting both
// is an error.
type PreStepResult struct {
	Halt   bool   `json:"halt,omitzero"`
	Answer string `json:"answer,omitempty"`
	Stop   string `json:"stop,omitempty"`
}

// PreStepHook runs after inbox input is claimed and before the request is
// assembled; returning an error aborts the run.
type PreStepHook func(ctx context.Context, step *Step) (PreStepResult, error)

// ModelRequest is the model request about to be sent. Request hooks may replace
// Client (routing, switching models) or modify the parameters of Request; Tools
// is read-only.
type ModelRequest struct {
	Step int
	// Final is the same as Step.Final: this is the last request of the turn,
	// and Tools contains only ReturnDirectTools.
	Final   bool
	Client  llm.ToolStreamClient
	Request *llm.CompletionRequest
	Tools   []interfaces.Tool
}

// RequestHook runs before a model request is sent; returning an error aborts
// the run.
type RequestHook func(ctx context.Context, req *ModelRequest) error

// ModelResponse is one successful model response in the native tool loop. It
// is a copy: changes made by a hook are not applied. The response has passed
// the loop's structural checks but may still be empty (when no re-ask is left)
// or contain tool calls that the step did not offer or whose arguments are
// invalid (when Loop.ToolErrorFeedback hands them back to the model).
type ModelResponse struct {
	// Step is the index of the model request within the turn.
	Step int
	// Final is the same as Step.Final.
	Final            bool
	Content          string
	ReasoningContent string
	ToolCalls        []llm.ToolCall
	FinishReason     string
	// ResponseModel is the model reported by the provider; empty means
	// unreported.
	ResponseModel string
}

// ResponseHook runs after a model response is received and before the loop
// acts on it; returning an error aborts the run with that error. A rejected
// response does not enter history, the session log, or the model cache, and
// its tool calls do not run; text already streamed to the consumer is not
// withdrawn. The hook must be deterministic and free of side effects: it also
// decides whether the model cache may store or reuse a response, so it can
// run twice for one response, and a durable run re-runs it on the replayed
// response when resuming.
type ResponseHook func(ctx context.Context, resp *ModelResponse) error

// RequestErrorAction is the action taken after a model request fails. The zero
// value is RequestFail.
type RequestErrorAction int

const (
	// RequestFail defers to the next hook; when all hooks give up, the run
	// fails with the original error.
	RequestFail RequestErrorAction = iota
	// RequestRetry retries this step after applying the RequestErrorDecision.
	RequestRetry
)

// RequestErrorDecision is a RequestError hook's decision. A non-nil Messages
// replaces the messages before retrying (compaction), a non-nil Client switches
// to that client (fallback), and Delay is the wait before retrying.
type RequestErrorDecision struct {
	Action   RequestErrorAction
	Messages []llm.Message
	Client   llm.ToolStreamClient
	Delay    time.Duration
}

// RequestFailure is one failed model request. Attempt is the number of times
// this step has already recovered based on hook decisions.
type RequestFailure struct {
	Step, Attempt int
	Err           error
	Class         llm.ClassifiedError
	Messages      []llm.Message
	// Emitted reports whether the failed request has already emitted content to
	// the consumer, so retrying as-is would duplicate output; it is always
	// false when WithReplayablePartialOutput is enabled.
	Emitted bool
}

// RequestErrorHook runs when a model request fails; the first decision
// returning RequestRetry takes effect.
type RequestErrorHook func(ctx context.Context, failure *RequestFailure) (RequestErrorDecision, error)

func defaultRetryBackoff(retry int) time.Duration {
	return min(constants.DefaultTransientRetryBaseDelay<<min(retry-1, 5), constants.DefaultTransientRetryMaxDelay)
}

// RetryTransient returns a RequestError hook that retries transient failures
// as-is: it retries only failures llm.ClassifyError deems retryable (429, 5xx,
// and connection errors), and does not retry once the failed request has
// emitted content, to avoid duplicate output. When the server sends Retry-After
// it waits accordingly; otherwise it uses backoff (when nil, exponential growth
// starting at 500ms, capped at 8s). It gives up when the wait would pass the
// ctx deadline or Retry-After exceeds 1 minute. retries is the number of
// retries after the first request, so 0 never retries; it caps the recoveries
// already made in this step and shares Loop.MaxRequestRecoveries with
// recoveries by other hooks.
func RetryTransient(retries int, backoff func(retry int) time.Duration) RequestErrorHook {
	if backoff == nil {
		backoff = defaultRetryBackoff
	}
	return func(ctx context.Context, f *RequestFailure) (RequestErrorDecision, error) {
		if f.Emitted || f.Attempt >= retries || !f.Class.Retryable {
			return RequestErrorDecision{}, nil
		}
		var delay time.Duration
		if pe := (*llm.ProviderError)(nil); errors.As(f.Err, &pe) && pe.RetryAfter > 0 {
			if pe.RetryAfter > constants.MaxModelRetryAfter {
				return RequestErrorDecision{}, nil
			}
			delay = pe.RetryAfter
		} else {
			delay = max(backoff(f.Attempt+1), 0)
		}
		// wallclock: ctx 截止时间由运行时按墙钟计时，剩余时长须用墙钟比较。
		if deadline, ok := ctx.Deadline(); ok && time.Until(deadline) <= delay {
			return RequestErrorDecision{}, nil
		}
		return RequestErrorDecision{Action: RequestRetry, Delay: delay}, nil
	}
}

// Stopping is the state when the turn is about to end.
type Stopping struct {
	Step   int
	Answer string
	// Continued is the number of times the turn has already continued (Steer
	// wake-ups and TurnStopping).
	Continued int
	// Blocked is the number of continuations initiated by TurnStopping in this
	// turn, excluding Steer wake-ups; hooks use it to limit retries and avoid
	// continuing forever.
	Blocked int
}

// TurnStoppingHook runs when the model gives its final reply and the inbox has
// no pending Steer; returning a non-empty string appends it as a user message
// and continues the turn (goal-driven, like the Claude Code Stop hook). At
// least one more step with tools must remain after continuing; otherwise it
// does not run, the turn ends with the original reply, and
// turn_stopping_skipped is recorded in the result metadata.
type TurnStoppingHook func(ctx context.Context, stopping *Stopping) (continueWith string, err error)

// PromptScope is the information available when computing prompt sections and
// contexts.
type PromptScope struct {
	// SessionID is the same session ID that tool calls see: a session declared
	// by the host in ctx takes precedence; otherwise it is the value from
	// Identity.SessionID.
	SessionID string
	Step      int
	// Final is the same as Step.Final. Final and Deadline are provided only to
	// PromptContext; sections must not change within a turn, so both are zero
	// values when computing them.
	Final bool
	// Deadline is the run's deadline (Loop.Timeout or the caller's ctx), or the
	// zero value when there is none. In a durable run it is recorded in the
	// journal with the context.
	Deadline time.Time
}

// PromptSection goes into the system message. It is computed once at the start
// of each run turn and stays byte-identical within a turn, keeping the prompt
// cache prefix stable. It suits identity, rules, and project notes. Sections
// are sorted by Order, then Name.
type PromptSection struct {
	Name  string
	Order int
	Text  func(PromptScope) string
}

// PromptContext is recomputed every step and attached as one user message at
// the end of that request; it does not enter later history. It suits volatile
// state such as the working directory, approval mode, or a to-do summary.
type PromptContext struct {
	Name  string
	Order int
	Text  func(PromptScope) string
}

// loopIntent 是循环扩展点记录的意图。
var loopIntent = json.RawMessage(`"goagent-loop-v1"`)

// journaled 在持久运行中把 compute 的结果记入日志，恢复时回放记录而不重新计算；非持久运行直接计算。
func journaled[T any](ctx context.Context, id string, compute func(context.Context) (T, error)) (T, error) {
	return journaledIntent(ctx, id, loopIntent, compute)
}

// journaledIntent 与 journaled 相同，记录的意图为 intent：恢复时意图不同即失败。
// 计算中途崩溃或被取消时没有结果可回放，恢复时重新计算（RetryInterrupted），与 Dispatcher 的默认策略一致。
func journaledIntent[T any](ctx context.Context, id string, intent json.RawMessage, compute func(context.Context) (T, error)) (T, error) {
	var zero T
	if !durable.HasJournal(ctx) {
		return compute(ctx)
	}
	record, err := durable.Do(ctx, id, intent, durable.OperationPolicy{MaxAttempts: 3, RetryFailed: true, RetryInterrupted: true},
		func(c context.Context) (json.RawMessage, error) {
			v, err := compute(c)
			if err != nil {
				return nil, err
			}
			return json.Marshal(v)
		})
	if err != nil {
		return zero, err
	}
	var v T
	if err := json.Unmarshal(record.Value, &v); err != nil {
		return zero, fmt.Errorf("%s: %w", id, err)
	}
	return v, nil
}

type promptText struct {
	name  string
	order int
	text  func(PromptScope) string
}

// renderPrompt 按 Order、Name 拼接非空的段落。
func renderPrompt(items []promptText, scope PromptScope) string {
	slices.SortStableFunc(items, func(a, b promptText) int {
		if a.order != b.order {
			return a.order - b.order
		}
		return strings.Compare(a.name, b.name)
	})
	var parts []string
	for _, item := range items {
		if text := strings.TrimSpace(item.text(scope)); text != "" {
			parts = append(parts, text)
		}
	}
	return strings.Join(parts, "\n\n")
}

func (a *ConfigurableAgent) sectionText(scope PromptScope) string {
	items := make([]promptText, len(a.config.PromptSections))
	for i, s := range a.config.PromptSections {
		items[i] = promptText{s.Name, s.Order, s.Text}
	}
	return renderPrompt(items, scope)
}

func (a *ConfigurableAgent) contextText(scope PromptScope) string {
	items := make([]promptText, len(a.config.PromptContexts))
	for i, c := range a.config.PromptContexts {
		items[i] = promptText{c.Name, c.Order, c.Text}
	}
	return renderPrompt(items, scope)
}

// stepContextMessage 是附在请求末尾的上下文消息。
func stepContextMessage(text string) llm.Message {
	return llm.UserMessage("[运行上下文]\n" + text)
}

// withSections 把提示词段落追加到 system 消息，没有 system 消息时插在最前。
func withSections(messages []llm.Message, text string) []llm.Message {
	if text == "" {
		return messages
	}
	if len(messages) > 0 && messages[0].Role == constants.RoleSystem {
		out := slices.Clone(messages)
		out[0].Content = strings.TrimSpace(out[0].Content + "\n\n" + text)
		return out
	}
	return append([]llm.Message{llm.SystemMessage(text)}, messages...)
}

// preStepOutcome 是一步 PreStep 的日志记录；Hook 是发出 Halt 或 Stop 的钩子。
type preStepOutcome struct {
	Messages []llm.Message `json:"messages"`
	Result   PreStepResult `json:"result"`
	Hook     string        `json:"hook,omitempty"`
	// Kinds 与 Messages 按下标对齐：llm.Message.Kind 不参与 JSON，journal 往返后靠它还原。
	Kinds []llm.Kind `json:"kinds,omitempty"`
}

func (a *ConfigurableAgent) runPreStep(ctx context.Context, round, inputs int, final bool, messages []llm.Message) (preStepOutcome, error) {
	if len(a.config.PreStep) == 0 {
		return preStepOutcome{Messages: messages}, nil
	}
	intent, err := hookIntent(a.config.PreStep, false)
	if err != nil {
		return preStepOutcome{}, err
	}
	out, err := journaledIntent(ctx, fmt.Sprintf("loop/pre/%d", round), intent, func(ctx context.Context) (preStepOutcome, error) {
		step := &Step{Index: round, Messages: messages, Inputs: inputs, Final: final}
		for _, p := range a.config.PreStep {
			before := slices.Clone(step.Messages)
			var r PreStepResult
			ok, err := runRule(ctx, "PreStep", p.Spec, func() (e error) { r, e = p.Hook(ctx, step); return })
			if err != nil {
				return preStepOutcome{}, err
			}
			if !ok {
				step.Messages = before
				continue
			}
			if r.Halt && r.Stop != "" {
				return preStepOutcome{}, agentErrors.Newf(agentErrors.KindInternal, "PreStep 钩子 %q 不能同时返回 Halt 与 Stop", p.Spec.Name)
			}
			if r.Halt || r.Stop != "" {
				return withKinds(preStepOutcome{Messages: step.Messages, Result: r, Hook: p.Spec.Name}), nil
			}
		}
		return withKinds(preStepOutcome{Messages: step.Messages}), nil
	})
	if err != nil {
		return preStepOutcome{}, err
	}
	// journal 往返会丢掉 Message.Kind，有无 journal 都从 Kinds 还原，保证两条路径一致。
	if len(out.Kinds) == len(out.Messages) {
		for i, k := range out.Kinds {
			if out.Messages[i].Kind != k {
				out.Messages[i].Kind = k
			}
		}
	}
	return out, nil
}

// withKinds 记下 Messages 的 Kind；全为 KindNone 时不写入，保持记录精简。
func withKinds(o preStepOutcome) preStepOutcome {
	if !slices.ContainsFunc(o.Messages, func(m llm.Message) bool { return m.Kind != llm.KindNone }) {
		return o
	}
	o.Kinds = make([]llm.Kind, len(o.Messages))
	for i, m := range o.Messages {
		o.Kinds[i] = m.Kind
	}
	return o
}

func (a *ConfigurableAgent) runTurnStopping(ctx context.Context, stopping *Stopping) (string, error) {
	return journaled(ctx, fmt.Sprintf("loop/stopping/%d", stopping.Step), func(ctx context.Context) (string, error) {
		for _, rule := range a.config.TurnStopping {
			var next string
			ok, err := runRule(ctx, "TurnStopping", rule.Spec, func() (e error) {
				next, e = rule.Hook(ctx, stopping)
				return
			})
			if err != nil {
				return "", err
			}
			// 按 FailOpen 跳过的钩子视为没有意见，它随错误返回的内容不采用。
			if ok && strings.TrimSpace(next) != "" {
				return next, nil
			}
		}
		return "", nil
	})
}

// requestRecovery 返回本步模型请求失败时依次询问 RequestError 钩子的函数，取第一个重试决定；*attempt 累计本步的恢复次数，
// 达到 MaxRequestRecoveries 后不再询问。messages 是钩子看到的本步对话。
func (a *ConfigurableAgent) requestRecovery(step int, messages *[]llm.Message, attempt *int) requestRecovery {
	if len(a.config.RequestErrorHooks) == 0 {
		return nil
	}
	return func(ctx context.Context, emitted bool, err error) (*RequestErrorDecision, error) {
		if *attempt >= a.config.MaxRequestRecoveries {
			return nil, nil
		}
		failure := &RequestFailure{Step: step, Attempt: *attempt, Err: err, Class: llm.ClassifyError(err), Messages: *messages, Emitted: emitted && !a.config.ReplayablePartialOutput}
		for _, rule := range a.config.RequestErrorHooks {
			var d RequestErrorDecision
			ok, herr := runRule(ctx, "RequestError", rule.Spec, func() (e error) { d, e = rule.Hook(ctx, failure); return })
			if herr != nil {
				return nil, herr
			}
			if ok && d.Action == RequestRetry {
				*attempt++
				return &d, nil
			}
		}
		return nil, nil
	}
}

// checkResponse 依次执行 Response 钩子，每个钩子拿到独立副本。inLoop 为假时用于缓存校验：失败只表示不缓存，
// 不中止运行也不发事件；FailOpen 钩子出错按通过处理，与循环里跳过它的结论一致。
func (a *ConfigurableAgent) checkResponse(ctx context.Context, round int, final bool, turn *llm.StreamChunk, inLoop bool) error {
	for _, rule := range a.config.ResponseHooks {
		resp := &ModelResponse{Step: round, Final: final, Content: turn.Content, ReasoningContent: turn.ReasoningContent, ToolCalls: slices.Clone(turn.ToolCalls), FinishReason: turn.FinishReason, ResponseModel: turn.ResponseModel}
		fn := func() error { return rule.Hook(ctx, resp) }
		if inLoop {
			if _, err := runRule(ctx, "Response", rule.Spec, fn); err != nil {
				return err
			}
			continue
		}
		if err := callHook(ctx, "Response", fn); err != nil && !failOpenSkips(ctx, rule.Spec, err) {
			return err
		}
	}
	return nil
}

// callHook 把钩子的 panic 转为错误。
func callHook(ctx context.Context, name string, fn func() error) (err error) {
	defer recoverPanic(ctx, name+" 钩子", &err)
	return fn()
}

// redirection 是被 Redirect 取消的请求：已流出的文本与纠正消息。
type redirection struct {
	partial  string
	messages []string
}

// turnMessages 返回 msgs 末尾从本轮输入 question 开始的消息条数。历史可能已被 PreStep 或恢复改写，因此按内容从末尾查找；
// 输入已被改写或并入摘要时返回 0，由预算按最后一条 user 消息处理。
func turnMessages(msgs []llm.Message, question llm.Message) int {
	if question.Role == "" {
		return 0
	}
	for i := len(msgs) - 1; i >= 0; i-- {
		if m := msgs[i]; m.Role == question.Role && m.Kind == question.Kind && m.Content == question.Content && reflect.DeepEqual(m.Images, question.Images) {
			return len(msgs) - i
		}
	}
	return 0
}

// requestTurn 组装并发送本步的模型请求：附加运行上下文、执行 Request 钩子；失败时按 RequestError 钩子恢复，
// 原样重试在模型操作内进行，替换消息或客户端时在这里重新组装，替换的消息作为新的历史返回。被 Redirect 取消时返回 redirection。
func (a *ConfigurableAgent) requestTurn(ctx context.Context, box *inbox, round int, client llm.Client, messages []llm.Message, question llm.Message, tools []interfaces.Tool, final, allowEmpty bool, recall json.RawMessage, evidence []llm.Message, emit func(AgentEvent) error) (*llm.StreamChunk, *redirection, []llm.Message, error) {
	baseSlot, err := a.hydrateRecall(ctx, recall, round)
	if err != nil {
		return nil, nil, messages, err
	}
	// 采用过的记录全被删除时只发召回标题、不发记录内容：Request 钩子增删消息造成位移后，
	// 意图仍能按正文找回召回位置。
	if baseSlot.text == "" && baseSlot.placeholder != "" {
		baseSlot.text = a.config.LongTermMemory.RecallPrefix()
	}
	// 持久运行下记录召回块的估算 Token 数（不含正文），使 Forget 删除记录后回放时的预算裁剪决策保持一致，不触发意图冲突。
	var recallTokens int
	if a.config.RequestBudget != nil && baseSlot.text != "" {
		recallTokens, err = journaled(ctx, fmt.Sprintf("loop/budget_recall/%d", round), func(context.Context) (int, error) {
			return a.config.RequestBudget.EstimateMessage(llm.UserMessage(baseSlot.text)), nil
		})
		if err != nil {
			return nil, nil, messages, err
		}
	}
	// 召回、检索证据与运行上下文只进入本步请求，不进入历史：替换消息后重新组装时从 baseSlot 重新推导，避免 RequestError 恢复丢失记忆。
	var ctxText string
	withContext := func(msgs []llm.Message) ([]llm.Message, recallSlot, error) {
		attemptSlot := baseSlot
		var ctxMsg *llm.Message
		ctxText = ""
		if len(a.config.PromptContexts) > 0 {
			text, err := journaled(ctx, fmt.Sprintf("loop/context/%d", round), func(context.Context) (string, error) {
				deadline, _ := ctx.Deadline()
				return a.contextText(PromptScope{SessionID: toolspkg.SessionIDFrom(ctx), Step: round, Final: final, Deadline: deadline}), nil
			})
			if err != nil {
				return nil, recallSlot{}, err
			}
			if text != "" {
				m := stepContextMessage(text)
				ctxMsg = &m
				ctxText = m.Content
			}
		}
		if a.config.RequestBudget != nil {
			var memMsg *llm.Message
			if attemptSlot.text != "" {
				m := llm.UserMessage(attemptSlot.text)
				memMsg = &m
			}
			budgeted := applyRequestBudget(ctx, a.config.RequestBudget, contextpolicy.RequestBudgetInput{
				Messages:      msgs,
				TurnMessages:  turnMessages(msgs, question),
				Memory:        memMsg,
				MemoryTokens:  recallTokens,
				Retrieval:     evidence,
				PromptContext: ctxMsg,
			})
			attemptSlot.index = budgeted.MemoryIndex
			attemptSlot.text = budgeted.MemoryText
			if budgeted.MemoryIndex < 0 {
				attemptSlot.placeholder = ""
			}
			if len(budgeted.Manifest.Trimmed) > 0 {
				observe.Emit(ctx, observe.Event{Type: "context_budget_trimmed", Path: "context_budget"})
			}
			return budgeted.Messages, attemptSlot, nil
		}
		out := slices.Clone(msgs)
		attemptSlot.index = len(out)
		if attemptSlot.text != "" {
			out = append(out, llm.UserMessage(attemptSlot.text))
		}
		out = append(out, evidence...)
		if ctxMsg != nil {
			out = append(out, *ctxMsg)
		}
		return out, attemptSlot, nil
	}
	var temp float64
	if a.config.TemperatureSet {
		temp = a.config.Temperature
	}
	buildModelReq := func(curClient llm.Client, curMsgs []llm.Message) (llm.Client, *llm.CompletionRequest, recallSlot, error) {
		reqMessages, attemptSlot, err := withContext(curMsgs)
		if err != nil {
			return nil, nil, recallSlot{}, err
		}
		compReq := &llm.CompletionRequest{Reasoning: a.config.Reasoning.Clone(), Messages: reqMessages, MaxTokens: a.config.MaxTokens, Temperature: temp, TemperatureSet: a.config.TemperatureSet}
		if len(a.config.RequestHooks) == 0 {
			return curClient, compReq, attemptSlot, nil
		}
		native, ok := curClient.(llm.ToolStreamClient)
		if !ok {
			return nil, nil, recallSlot{}, agentErrors.Newf(agentErrors.KindInvalidConfig, "RequestHook需要ToolStreamClient")
		}
		req := &ModelRequest{Step: round, Final: final, Client: native, Request: compReq, Tools: tools}
		for _, rule := range a.config.RequestHooks {
			saved := *req
			var savedReq llm.CompletionRequest
			if req.Request != nil {
				savedReq = *req.Request
				savedReq.Messages = slices.Clone(req.Request.Messages)
				savedReq.Reasoning = req.Request.Reasoning.Clone()
				saved.Request = &savedReq
			}
			ok, err := runRule(ctx, "Request", rule.Spec, func() error { return rule.Hook(ctx, req) })
			if err != nil {
				return nil, nil, recallSlot{}, err
			}
			if !ok {
				*req = saved
			}
		}
		if req.Client == nil || req.Request == nil {
			return nil, nil, recallSlot{}, agentErrors.Newf(agentErrors.KindInternal, "模型客户端或请求被 Request 钩子清空")
		}
		return req.Client, req.Request, attemptSlot, nil
	}
	record := func(req *llm.CompletionRequest, slot recallSlot) error {
		return a.recordRequestManifest(ctx, round, req.Messages, requestSources{memoryIndex: slot.index, memoryText: slot.text, evidence: evidence, promptCtx: ctxText})
	}
	curClient, curReq, curSlot, err := buildModelReq(client, messages)
	if err != nil {
		return nil, nil, messages, err
	}
	if err := record(curReq, curSlot); err != nil {
		return nil, nil, messages, err
	}
	curSlot.refresh = a.refreshRecall(curSlot)
	var check func(*llm.StreamChunk) error
	if len(a.config.ResponseHooks) > 0 {
		check = func(turn *llm.StreamChunk) error { return a.checkResponse(ctx, round, final, turn, false) }
	}
	redirectable := box != nil && !durable.HasJournal(ctx)
	attempt := 0
	for {
		turnCtx, cancel := context.WithCancelCause(ctx)
		var partial strings.Builder
		stepEmit := func(e AgentEvent) error {
			if e.Type == "text" {
				partial.WriteString(e.Delta)
			}
			return emit(e)
		}
		recovery := a.requestRecovery(round, &messages, &attempt)
		if ask := recovery; ask != nil {
			recovery = func(ctx context.Context, emitted bool, err error) (*RequestErrorDecision, error) {
				d, e := ask(ctx, emitted, err)
				if d != nil {
					// 决定重试即作废本次尝试已流出的文本，Redirect 只保留被它取消的那次请求的文本。
					partial.Reset()
				}
				return d, e
			}
		}
		if redirectable {
			box.beginModel(cancel)
		}
		turn, err := readJournaledTurn(withTurnMigration(withInterruptedModelResend(withRequestRecovery(turnCtx, recovery), a.config.InterruptedModelResends), a.config.TurnMigration), round, curClient, curReq, tools, allowEmpty, a.config.ToolErrorFeedback, curSlot, check, stepEmit)
		var redirects []string
		if redirectable {
			redirects = box.endModel()
		}
		cause := context.Cause(turnCtx)
		cancel(nil)
		if len(redirects) > 0 {
			if err != nil && errors.Is(cause, ErrModelRedirected) && ctx.Err() == nil {
				return nil, &redirection{partial: partial.String(), messages: redirects}, messages, nil
			}
			// 请求在取消前已经完成：纠正按 Steer 在下一步领取。
			box.requeue(redirects)
		}
		if err == nil {
			return turn, nil, messages, nil
		}
		var replan *replanRequest
		if !errors.As(err, &replan) || ctx.Err() != nil {
			return nil, nil, messages, err
		}
		decision := replan.decision
		nextClient := curClient
		if decision.Messages != nil {
			messages = decision.Messages
		}
		if decision.Client != nil {
			nextClient = decision.Client
		}
		if decision.Messages != nil || decision.Client != nil {
			if curClient, curReq, curSlot, err = buildModelReq(nextClient, messages); err != nil {
				return nil, nil, messages, err
			}
			if err := record(curReq, curSlot); err != nil {
				return nil, nil, messages, err
			}
			curSlot.refresh = a.refreshRecall(curSlot)
		}
		if decision.Delay > 0 {
			timer := time.NewTimer(decision.Delay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return nil, nil, messages, ctx.Err()
			case <-timer.C:
			}
		}
	}
}

func metadataInt(m map[string]interface{}, key string) int {
	v, _ := m[key].(int)
	return v
}
