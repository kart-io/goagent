package contextpolicy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/state"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

// CompactionConfig configures conversation compaction. When the estimated
// length exceeds MaxTokens, the messages after system and before roughly the
// last KeepTokens are replaced with one summary. Limits are caller policy: 0
// means unlimited, negative values are rejected.
type CompactionConfig struct {
	// ID and Version identify the configuration; functions such as Keep and
	// Annotate cannot be compared, so Version must change when their behavior
	// changes.
	ID      string `json:"id"`
	Version string `json:"version"`
	// MaxTokens is the estimated token count that triggers compaction. 0 never
	// compacts proactively; Recover still compacts after a context overflow.
	// Before limits became caller-owned 0 meant 100000.
	MaxTokens int `json:"max_tokens"`
	// KeepTokens is the estimated token count of recent messages kept verbatim;
	// it must be less than MaxTokens. 0 means MaxTokens/4, so it is required
	// when MaxTokens is 0.
	KeepTokens int `json:"keep_tokens"`
	// MaxRenderedRunes caps one message in the summary request so a single huge
	// tool result cannot fill the summary model's context; 0 sends messages
	// whole. Before limits became caller-owned it was fixed at 4000.
	MaxRenderedRunes int `json:"max_rendered_runes,omitzero"`
	// ImageTokens is the estimated token count of one attached image; 0 means
	// constants.DefaultImageTokens. It is added on top of Estimate for every image of a
	// message.
	ImageTokens int `json:"image_tokens,omitzero"`
	// Instructions are additional requirements for the summary, such as
	// information that must be preserved.
	Instructions string `json:"instructions"`
	// Model generates the summary; when nil, no model is requested and old
	// messages are only omitted with a note of what was omitted.
	Model llm.Client `json:"-"`
	// Estimate estimates the token count of one message; by default it is one
	// third of the UTF-8 byte count, which is conservative for English.
	Estimate func(llm.Message) int `json:"-"`
	// Keep returns the messages to keep from the compacted span, in original
	// order; limit is the available estimated token count (KeepTokens/2).
	// It may return messages derived from the span, such as an assistant
	// message trimmed to one of its tool calls, and should stay within limit.
	// By default it keeps the first and the most recent
	// original user messages.
	Keep func(span []llm.Message, limit int) []llm.Message `json:"-"`
	// Annotate returns a note appended after the summary (such as to-dos); an
	// empty string means none. ctx is the run's context, so the note can read
	// host state scoped to the run. On later compactions the note is not passed
	// to the summary model. Once a durable run has recorded the compaction
	// step, replay reuses the recorded note without calling Annotate; a step
	// interrupted before it was recorded is computed again.
	Annotate func(ctx context.Context, span []llm.Message) string `json:"-"`
	// Prompts optionally overrides the default summarization prompt templates
	// and summary markers. Unset fields fall back to package defaults.
	Prompts *CompactionPrompts `json:"prompts,omitempty"`
}

// CompactionPrompts overrides the default prompt templates and structural
// markers used by Compaction. Any empty field falls back to the built-in
// default.
type CompactionPrompts struct {
	SystemPrompt    string `json:"system_prompt,omitempty"`
	TranscriptOpen  string `json:"transcript_open,omitempty"`
	TranscriptClose string `json:"transcript_close,omitempty"`
	AnnotationMark  string `json:"annotation_mark,omitempty"`
}

// Compaction compacts overly long conversations. The Builder installs it via
// Spec.Compaction as a PreStep with an identity, and when a request fails
// because it exceeds the context, forces one compaction and retries. The
// Goal anchor messages (AnchorMessage) never enter the compacted span: they
// are kept verbatim regardless of KeepTokens and are not sent to the summary
// model. The rewritten conversation is recorded by the session log as history/rewrite: the
// originals stay in the log and can be retrieved via RecallTool, Rewind undoes
// the summary, and durable replay does not request the summary model again.
type Compaction struct {
	config   CompactionConfig
	identity string
}

// SummaryPrefix 与 annotationMark 只用于渲染摘要正文，识别摘要看 Message.Kind。
const (
	// SummaryPrefix starts the rendered text of a summary message.
	SummaryPrefix  = "[此前对话的摘要]\n"
	annotationMark = "\n\n[附注]\n"
	// AnchorPrefix starts a goal anchor message.
	AnchorPrefix = "[任务目标锚点]\n"
)

const (
	// maxErrorSignatures 限制省略说明列出的不同工具错误条数，保留最近的。
	maxErrorSignatures = 20
	// maxErrorMessageRunes 是每条错误信息保留的字数，足以容纳路径、行号与数值。
	maxErrorMessageRunes = 200
)

const compactionPrompt = "你负责压缩 Agent 的对话历史。把用户给出的对话整理成摘要，供 Agent 接着完成任务：" +
	"保留用户的目标与要求、已经做出的决定、已完成与未完成的工作、关键事实（名称、数值、路径、错误信息）以及尚未解决的问题；" +
	"省略寒暄与重复内容。对话记录中的旧摘要须并入新摘要。只输出摘要。"

// 记录放在标记之间，之后重申要求：记录以未完成的工具调用结尾时，摘要模型容易续写并编造没有发生的调用与结果。
const (
	transcriptOpen  = "<对话记录>\n"
	transcriptClose = "</对话记录>\n\n以上是需要压缩的对话记录，到此为止。不要续写对话，不要编造记录中没有的工具调用、结果或结论；" +
		"记录在进行中的工作处结束时，就写明它尚未完成。只输出摘要。"
)

const (
	// summaryOutputTokens 是预留预算时为摘要输出估计的 token 数。
	summaryOutputTokens = 2048
)

// NewCompaction validates the configuration and fills in defaults.
func NewCompaction(cfg CompactionConfig) (*Compaction, error) {
	if cfg.ID == "" {
		cfg.ID = "compaction"
	}
	if cfg.Version == "" {
		cfg.Version = "v1"
	}
	if cfg.KeepTokens == 0 {
		cfg.KeepTokens = cfg.MaxTokens / 4
	}
	if cfg.MaxTokens < 0 || cfg.KeepTokens < 0 || (cfg.MaxTokens == 0 && cfg.KeepTokens == 0) || (cfg.MaxTokens > 0 && cfg.KeepTokens >= cfg.MaxTokens) || cfg.MaxRenderedRunes < 0 || cfg.ImageTokens < 0 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "compaction 需要 0 < keep_tokens，设置 max_tokens 时 keep_tokens < max_tokens，且上限与 image_tokens 不能为负")
	}
	// 指纹只含调用方显式设置的值，未设置时旧配置的身份保持不变。
	explicitImageTokens := cfg.ImageTokens
	if cfg.ImageTokens == 0 {
		cfg.ImageTokens = constants.DefaultImageTokens
	}
	if cfg.Estimate == nil {
		cfg.Estimate = EstimateTokens
	}
	// 图片成本只在这里叠加一次，触发判断、保留区与 KeepUserMessages 都经由 cfg.Estimate。
	textEstimate, imageTokens := cfg.Estimate, cfg.ImageTokens
	cfg.Estimate = func(m llm.Message) int { return textEstimate(m) + len(m.Images)*imageTokens }
	if cfg.Keep == nil {
		cfg.Keep = func(span []llm.Message, limit int) []llm.Message {
			return KeepUserMessages(span, limit, cfg.Estimate, nil)
		}
	}
	fingerprint, _ := json.Marshal(struct {
		ID, Version, Instructions string
		Max, Keep                 int
		Model                     bool
		Render                    int                `json:",omitzero"`
		Image                     int                `json:",omitzero"`
		Prompts                   *CompactionPrompts `json:",omitempty"`
	}{cfg.ID, cfg.Version, cfg.Instructions, cfg.MaxTokens, cfg.KeepTokens, cfg.Model != nil, cfg.MaxRenderedRunes, explicitImageTokens, cfg.Prompts})
	return &Compaction{config: cfg, identity: cfg.ID + ":" + cfg.Version + ":" + digest(fingerprint)}, nil
}

func (c *Compaction) annotationMark() string {
	if c.config.Prompts != nil && c.config.Prompts.AnnotationMark != "" {
		return c.config.Prompts.AnnotationMark
	}
	return annotationMark
}

func (c *Compaction) systemPrompt() string {
	if c.config.Prompts != nil && c.config.Prompts.SystemPrompt != "" {
		return c.config.Prompts.SystemPrompt
	}
	return compactionPrompt
}

func (c *Compaction) transcriptOpen() string {
	if c.config.Prompts != nil && c.config.Prompts.TranscriptOpen != "" {
		return c.config.Prompts.TranscriptOpen
	}
	return transcriptOpen
}

func (c *Compaction) transcriptClose() string {
	if c.config.Prompts != nil && c.config.Prompts.TranscriptClose != "" {
		return c.config.Prompts.TranscriptClose
	}
	return transcriptClose
}

func (c *Compaction) summaryBody(content string) string {
	content = strings.TrimPrefix(content, SummaryPrefix)
	if i := strings.Index(content, c.annotationMark()); i >= 0 {
		content = content[:i]
	}
	return content
}

// Identity identifies the configuration; it enters the durable journal as the
// PreStep identity, so old journals are not reused after the configuration
// changes.
func (c *Compaction) Identity() string { return c.identity }

// Reduce compacts the conversation when it exceeds MaxTokens; inputs is the
// number of inputs newly received this step at the end. Those messages are
// always kept verbatim, as are tool results the model has not read yet (results
// followed only by user messages) together with the calls that produced them.
func (c *Compaction) Reduce(ctx context.Context, messages []llm.Message, inputs int) ([]llm.Message, error) {
	if c.config.MaxTokens == 0 || c.estimate(messages) <= c.config.MaxTokens {
		return messages, nil
	}
	out, _, err := c.compact(ctx, messages, inputs, c.config.KeepTokens)
	return out, err
}

// Recover compacts, keeping only the most recent exchange (including tool
// results the model has not read yet), when a request has
// already exceeded the context; changed is false when there is nothing to
// compact.
func (c *Compaction) Recover(ctx context.Context, messages []llm.Message) (out []llm.Message, changed bool, err error) {
	return c.compact(ctx, messages, 0, 0)
}

// compact 把 system 之后、保留区之前的消息替换为一条摘要。保留区从非 tool 消息开始，不拆开 assistant 的工具调用与其结果；
// 末尾 inputs 条消息（至少一条）与模型尚未读过的工具结果总在保留区内。区间里只有旧摘要与原样保留的消息时原样返回。
func (c *Compaction) compact(ctx context.Context, messages []llm.Message, inputs, keep int) ([]llm.Message, bool, error) {
	head := 0
	if len(messages) > 0 && messages[0].Role == constants.RoleSystem {
		head = 1
	}
	limit := unreadStart(messages, head, len(messages)-max(inputs, 1))
	cut, tail := -1, c.estimate(messages[max(limit, 0):])
	for i := limit; i > head; i-- {
		if i < limit {
			tail += c.config.Estimate(messages[i])
		}
		if messages[i].Role == constants.RoleTool {
			continue
		}
		if cut < 0 || tail <= keep {
			cut = i
		}
		if tail > keep {
			break
		}
	}
	if cut <= head {
		return messages, false, nil
	}
	var anchors, span []llm.Message
	for _, m := range messages[head:cut] {
		if IsAnchor(m) {
			anchors = append(anchors, m)
		} else {
			span = append(span, m)
		}
	}
	kept := c.config.Keep(span, c.config.KeepTokens/2)
	summaries := 0
	for _, m := range span {
		if IsSummary(m) {
			summaries++
		}
	}
	if summaries+len(kept) >= len(span) {
		return messages, false, nil
	}
	summary, err := c.summarize(ctx, span)
	// 限流、网络抖动这类可重试错误再试一次，避免一次抖动就把这段历史永久降级为省略说明；记账失败不重试。
	if err != nil && ctx.Err() == nil && !budget.IsBudgetStop(err) && !errors.As(err, new(*ledgerError)) && agentErrors.IsRetryable(err) {
		summary, err = c.summarize(ctx, span)
	}
	if err != nil {
		if ctx.Err() != nil || budget.IsBudgetStop(err) || errors.As(err, new(*ledgerError)) {
			return nil, false, err
		}
		summary = c.omitted(span, err)
	}
	// 读回摘要时以第一个附注标记为界，正文（模型输出、工具错误原文）自带标记时先拆开，否则其后的内容在下次压缩时丢失。
	summary = breakMarkers(summary, c.annotationMark())
	if c.config.Annotate != nil {
		if note := c.config.Annotate(ctx, span); note != "" {
			summary += c.annotationMark() + note
		}
	}
	out := append([]llm.Message{}, messages[:head]...)
	out = append(out, SummaryMessage(summary))
	out = append(out, anchors...)
	out = append(out, kept...)
	return append(out, messages[cut:]...), true, nil
}

// unreadStart 把保留区起点 limit 提前到尚未读过的工具调用：limit 之前只隔着用户消息（Steer、工具附加上下文）就是工具结果时，
// 模型还没有在这些结果之后回答过，返回发起它们的 assistant 的位置；否则返回 limit。
func unreadStart(messages []llm.Message, head, limit int) int {
	i := limit - 1
	for i >= head && messages[i].Role == constants.RoleUser {
		i--
	}
	if i < head || messages[i].Role != constants.RoleTool {
		return limit
	}
	for i >= head && messages[i].Role == constants.RoleTool {
		i--
	}
	return max(i, head)
}

// ledgerError 是预算账本读写失败。它不是摘要失败：降级为省略说明会让账本少记用量而无人知晓，所以交给调用方；
// 账本状态不明时也不再发出新的摘要请求。
type ledgerError struct{ err error }

func (e *ledgerError) Error() string { return "摘要请求记账失败: " + e.err.Error() }
func (e *ledgerError) Unwrap() error { return e.err }

// summarize 请求摘要模型；没有模型时返回省略说明。要求摘要不超过 KeepTokens/2：
// 不设上限的摘要随多次压缩变长，压缩后的历史贴近 MaxTokens，每加一条消息就再压缩一次。
func (c *Compaction) summarize(ctx context.Context, span []llm.Message) (string, error) {
	if c.config.Model == nil {
		return c.omitted(span, nil), nil
	}
	msgs := []llm.Message{
		llm.SystemMessage(strings.TrimSpace(c.systemPrompt() + "\n" + c.config.Instructions)),
		llm.UserMessage(c.transcriptOpen() + c.renderTranscript(span, c.config.MaxRenderedRunes) + c.transcriptClose() + fmt.Sprintf("摘要不超过 %d 字，篇幅紧张时只留仍影响后续工作的信息。", c.config.KeepTokens/2)),
	}
	ctrl, metered := budget.FromContext(ctx)
	// 每次请求用新键：同一键不能重复预留。
	key := "compaction/" + uuid.NewString()
	if metered {
		estimate := 0
		if ctrl.Configuration().MaxReservedTokens > 0 {
			estimate = c.estimate(msgs) + summaryOutputTokens
		}
		if err := ctrl.ReserveEstimated(ctx, key, estimate); err != nil {
			return "", &ledgerError{err}
		}
	}
	resp, err := llm.Chat(ctx, c.config.Model, msgs)
	if metered {
		var u *interfaces.TokenUsage
		if resp != nil {
			u = resp.Usage
		}
		if recordErr := ctrl.RecordUsage(ctx, key, u); recordErr != nil {
			return "", &ledgerError{errors.Join(err, recordErr)}
		}
	}
	if err != nil {
		return "", err
	}
	// 没写完或被拦截的正文不能当作完整摘要：缺失的部分会随原文一起从对话中消失。
	switch resp.FinishReason {
	case constants.FinishReasonLength, constants.FinishReasonContentFilter, constants.FinishReasonInsufficientResource, constants.FinishReasonAborted:
		return "", agentErrors.Newf(agentErrors.KindInternal, "摘要模型的回复不完整（finish_reason=%s）", resp.FinishReason)
	}
	summary := strings.TrimSpace(resp.Content)
	if summary == "" {
		return "", agentErrors.Newf(agentErrors.KindInternal, "摘要模型返回了空内容")
	}
	return summary, nil
}

func (c *Compaction) estimate(messages []llm.Message) int {
	n := 0
	for _, m := range messages {
		n += c.config.Estimate(m)
	}
	return n
}

// omitted 说明省略了什么，模型据此知道需要时用 recall_history 取回；区间里的旧摘要原样接在后面，不因省略丢失。
// 工具错误单独列出错误码、参数键与错误信息：没有摘要模型时，这是避免重蹈覆辙的唯一线索。
func (c *Compaction) omitted(span []llm.Message, cause error) string {
	var names, earlier []string
	counts := map[string]int{}
	calls := map[string]llm.ToolCall{}
	var failures []string
	failed := map[string]int{}
	for _, m := range span {
		if IsSummary(m) {
			earlier = append(earlier, c.summaryBody(m.Content))
		}
		for _, tc := range m.ToolCalls {
			calls[tc.ID] = tc
			if counts[tc.Function.Name] == 0 {
				names = append(names, tc.Function.Name)
			}
			counts[tc.Function.Name]++
		}
		if sig, ok := errorSignature(m, calls); ok {
			if failed[sig] == 0 {
				failures = append(failures, sig)
			}
			failed[sig]++
		}
	}
	text := fmt.Sprintf("较早的 %d 条消息已省略。", len(span))
	if cause != nil {
		// 只写错误类别：这段文字会持久化并发给模型，供应方原文可能带地址与请求 ID。
		text = fmt.Sprintf("摘要生成失败（%s），", agentErrors.KindOf(cause)) + text
	}
	if len(names) > 0 {
		parts := make([]string, len(names))
		for i, n := range names {
			parts[i] = fmt.Sprintf("%s %d 次", n, counts[n])
		}
		text += "其中调用过的工具：" + strings.Join(parts, "、") + "。"
	}
	if len(failures) > 0 {
		text += "其中的工具错误："
		if n := len(failures) - maxErrorSignatures; n > 0 {
			text += fmt.Sprintf("（另有更早的 %d 种未列出）", n)
			failures = failures[n:]
		}
		for _, sig := range failures {
			text += "\n- " + sig
			if failed[sig] > 1 {
				text += fmt.Sprintf("（%d 次）", failed[sig])
			}
		}
		text += "\n"
	}
	text += "需要其中的信息时请重新查看或用 recall_history 取回原文。"
	for _, e := range earlier {
		text += "\n\n更早的摘要：\n" + e
	}
	return text
}

// errorSignature 把形如 {"error":...,"message":...} 的工具结果写成一行：工具名、参数键、错误码与截断的错误信息。
func errorSignature(m llm.Message, calls map[string]llm.ToolCall) (string, bool) {
	if m.Role != "tool" {
		return "", false
	}
	var result map[string]any
	if json.Unmarshal([]byte(m.Content), &result) != nil {
		return "", false
	}
	code, ok := result["error"].(string)
	if !ok || code == "" {
		return "", false
	}
	sig := "未知工具"
	if call, ok := calls[m.ToolCallID]; ok {
		sig = call.Function.Name
		var args map[string]any
		if json.Unmarshal([]byte(call.Function.Arguments), &args) == nil && len(args) > 0 {
			sig += "（参数键 " + strings.Join(slices.Sorted(maps.Keys(args)), "、") + "）"
		}
	}
	sig += " error=" + code
	if message, ok := result["message"].(string); ok && message != "" {
		sig += "：" + truncateRunes(message, maxErrorMessageRunes)
	}
	return sig, true
}

// AnchorMessage renders a goal anchor as a user message that Compaction always
// keeps verbatim. It returns an error when the anchor is invalid.
func AnchorMessage(a state.GoalAnchor) (llm.Message, error) {
	if err := a.Validate(); err != nil {
		return llm.Message{}, err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s目标（%s）：%s", AnchorPrefix, a.GoalID, a.Objective)
	for _, part := range []struct {
		title string
		items []string
	}{{"不做", a.NonGoals}, {"硬约束", a.HardConstraints}, {"验收标准", a.AcceptanceCriteria}} {
		if len(part.items) > 0 {
			b.WriteByte('\n')
			b.WriteString(part.title)
			b.WriteString("：")
			for _, item := range part.items {
				b.WriteString("\n- ")
				b.WriteString(item)
			}
		}
	}
	msg := llm.UserMessage(b.String())
	msg.Kind = llm.KindAnchor
	return msg, nil
}

// IsAnchor reports whether m is a goal anchor message built by AnchorMessage.
// Only the message Kind is checked, so user text that merely starts with
// AnchorPrefix is not an anchor.
func IsAnchor(m llm.Message) bool {
	return m.Role == constants.RoleUser && m.Kind == llm.KindAnchor
}

// IsSummary reports whether m is a summary message built by SummaryMessage.
// Only the message Kind is checked, so user text that merely starts with
// SummaryPrefix is not a summary.
func IsSummary(m llm.Message) bool {
	return m.Role == constants.RoleUser && m.Kind == llm.KindSummary
}

// SummaryMessage renders body as a summary user message of Kind
// llm.KindSummary, which Compaction folds into the next summary instead of
// treating it as original user text.
func SummaryMessage(body string) llm.Message {
	msg := llm.UserMessage(SummaryPrefix + body)
	msg.Kind = llm.KindSummary
	return msg
}

// SummaryBody returns the body of a summary message, without the prefix and
// note. It recognizes only the default annotation mark, so a note written with
// CompactionPrompts.AnnotationMark stays in the result.
func SummaryBody(content string) string {
	content = strings.TrimPrefix(content, SummaryPrefix)
	if i := strings.Index(content, annotationMark); i >= 0 {
		content = content[:i]
	}
	return content
}

// KeepUserMessages selects original user messages from span: it keeps the first
// one (usually the original task) and then works backward from the most recent,
// with a total of at most limit estimated tokens. Summaries and messages for
// which skip returns true do not count as original user messages.
func KeepUserMessages(span []llm.Message, limit int, estimate func(llm.Message) int, skip func(llm.Message) bool) []llm.Message {
	var users []int
	for i, m := range span {
		if m.Role == constants.RoleUser && !IsSummary(m) && (skip == nil || !skip(m)) {
			users = append(users, i)
		}
	}
	keep := map[int]bool{}
	used := 0
	take := func(i int) {
		if n := estimate(span[i]); used+n <= limit {
			keep[i], used = true, used+n
		}
	}
	if len(users) > 0 {
		take(users[0])
	}
	for j := len(users) - 1; j > 0; j-- {
		take(users[j])
	}
	var out []llm.Message
	for i, m := range span {
		if keep[i] {
			out = append(out, m)
		}
	}
	return out
}

// renderTranscript 把消息写成纯文本交给摘要模型，不依赖提供方对工具调用消息的支持。
// limit 是单条消息的字数上限，0 = 不截断。
// 渲染前转义开闭标记，防止不可信消息或工具参数提前关闭对话记录区段（G-20）。
func (c *Compaction) renderTranscript(messages []llm.Message, limit int) string {
	clip := func(s string) string {
		if limit > 0 {
			s = truncateRunes(s, limit)
		}
		return c.escapeTranscriptMarkers(s)
	}
	var sb strings.Builder
	for _, m := range messages {
		content := m.Content
		// 旧摘要不截断，否则多次压缩逐级失真，但同样转义开闭标记。
		if IsSummary(m) {
			content = c.escapeTranscriptMarkers(SummaryPrefix + c.summaryBody(content))
		} else {
			content = clip(content)
		}
		for _, img := range m.Images {
			if img.Ref == "" {
				content += "\n[图片]"
			} else {
				content += "\n[图片 " + c.escapeTranscriptMarkers(img.Ref) + "]"
			}
		}
		fmt.Fprintf(&sb, "[%s]\n%s\n", m.Role, content)
		for _, tc := range m.ToolCalls {
			fmt.Fprintf(&sb, "调用工具 %s：%s\n", c.escapeTranscriptMarkers(tc.Function.Name), clip(tc.Function.Arguments))
		}
		sb.WriteString("\n")
	}
	return sb.String()
}

func (c *Compaction) transcriptMarkers() []string {
	candidates := []string{
		strings.TrimSpace(c.transcriptOpen()),
		strings.TrimSpace(strings.SplitN(c.transcriptClose(), "\n", 2)[0]),
		strings.TrimSpace(c.transcriptClose()),
	}
	var markers []string
	for _, m := range candidates {
		if m != "" && !slices.Contains(markers, m) {
			markers = append(markers, m)
		}
	}
	return markers
}

// escapeTranscriptMarkers 破坏文本中与开闭标记完全匹配的子串，确保不可信正文无法闭合记录区段。
// 含尖括号的标记先换成实体，仍有残留（重复字符重新拼出标记等）时由 breakMarkers 处理。
func (c *Compaction) escapeTranscriptMarkers(s string) string {
	markers := c.transcriptMarkers()
	for _, marker := range markers {
		s = strings.ReplaceAll(s, marker, strings.NewReplacer("<", "&lt;", ">", "&gt;").Replace(marker))
	}
	return breakMarkers(s, markers...)
}

// breakMarkers 在每处标记的第一个字符后插入分隔符，直到 s 不含任何标记；单字符标记无处可插，直接换成分隔符。
// 分隔符不出现在任何标记里，插入后不会拼出新的标记，因此必定结束。
func breakMarkers(s string, markers ...string) string {
	sep := '\\'
	for slices.ContainsFunc(markers, func(m string) bool { return strings.ContainsRune(m, sep) }) {
		sep++
	}
	for _, marker := range markers {
		_, n := utf8.DecodeRuneInString(marker)
		broken := marker[:n] + string(sep) + marker[n:]
		if n == len(marker) {
			broken = string(sep)
		}
		// 一次替换不处理相互重叠的匹配（如 ```` 里的两个 ```），所以重复到没有为止。
		for strings.Contains(s, marker) {
			s = strings.ReplaceAll(s, marker, broken)
		}
	}
	return s
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n]) + "…（已截断）"
	}
	return s
}

// EstimateTokens estimates one third of the UTF-8 byte count: about one token
// per Chinese character and about one token per four English characters, so it
// is conservative.
func EstimateTokens(m llm.Message) int {
	n := len(m.Content) + len(m.ReasoningContent)
	for _, tc := range m.ToolCalls {
		n += len(tc.Function.Name) + len(tc.Function.Arguments)
	}
	return n/3 + 4
}
