package contextpolicy

import (
	"maps"
	"slices"

	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

// ContextSegment identifies one logical section of a model request accounted
// for by RequestBudget (K-16).
type ContextSegment string

const (
	// SegmentSystem is the system prompt (including PromptSections). Never trimmed.
	SegmentSystem ContextSegment = "system"
	// SegmentAnchor holds goal anchor messages (IsAnchor). Never trimmed.
	SegmentAnchor ContextSegment = "anchor"
	// SegmentHistory holds prior conversation turns and tool exchanges.
	SegmentHistory ContextSegment = "history"
	// SegmentInput holds the latest active turn exchange. Never trimmed.
	SegmentInput ContextSegment = "input"
	// SegmentMemory holds the long-term memory recall block.
	SegmentMemory ContextSegment = "memory"
	// SegmentRetrieval holds retrieved reference evidence messages.
	SegmentRetrieval ContextSegment = "retrieval"
	// SegmentPromptContext holds per-step dynamic PromptContexts.
	SegmentPromptContext ContextSegment = "prompt_context"
)

// RequestBudgetConfig configures request-level context budgeting across system,
// anchors, history, long-term memory, retrieval evidence, and step prompt
// contexts (K-16).
type RequestBudgetConfig struct {
	// MaxTokens is the total estimated token budget for a single assembled
	// model request. Must be positive.
	MaxTokens int `json:"max_tokens"`
	// Estimate estimates the token count of one message without its images.
	// Defaults to EstimateTokens when nil. constants.DefaultImageTokens is added
	// on top of it for every image of a message.
	Estimate func(llm.Message) int `json:"-"`
	// SectionCaps optionally caps individual trimmable segments
	// (SegmentHistory, SegmentMemory, SegmentRetrieval, SegmentPromptContext)
	// before applying the total MaxTokens budget. Zero means no per-segment cap;
	// negative values or unknown/non-trimmable segments are rejected.
	SectionCaps map[ContextSegment]int `json:"section_caps,omitempty"`
}

// RequestBudget deterministically accounts for and trims assembled model
// request sections within a single token budget (K-16).
type RequestBudget struct {
	maxTokens   int
	estimate    func(llm.Message) int
	sectionCaps map[ContextSegment]int
}

// RequestBudgetInput provides the logical sections assembled for one model request.
type RequestBudgetInput struct {
	Messages []llm.Message
	// TurnMessages is the number of trailing Messages that belong to the
	// current turn, starting with the user input that opened it. They are never
	// trimmed, even when further user messages follow that input. Zero protects
	// only the messages from the last user message on.
	TurnMessages int
	Memory       *llm.Message
	// MemoryTokens optionally overrides the estimated token count of Memory
	// (e.g. for deterministic durable replay after memory erasure). Zero uses
	// Estimate(Memory).
	MemoryTokens  int
	Retrieval     []llm.Message
	PromptContext *llm.Message
}

// ContextManifest summarizes estimated token usage per segment before and after
// RequestBudget trimming.
type ContextManifest struct {
	MaxTokens   int                    `json:"max_tokens"`
	TotalBefore int                    `json:"total_before"`
	TotalAfter  int                    `json:"total_after"`
	Before      map[ContextSegment]int `json:"before"`
	After       map[ContextSegment]int `json:"after"`
	Trimmed     []ContextSegment       `json:"trimmed,omitempty"`
}

// RequestBudgetOutput holds the final request messages, memory placement, and
// accounting manifest produced by RequestBudget.Apply.
type RequestBudgetOutput struct {
	Messages    []llm.Message
	MemoryIndex int
	MemoryText  string
	Manifest    ContextManifest
}

// NewRequestBudget validates cfg and creates an immutable RequestBudget.
func NewRequestBudget(cfg RequestBudgetConfig) (*RequestBudget, error) {
	if cfg.MaxTokens <= 0 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "request budget max_tokens must be positive")
	}
	caps := make(map[ContextSegment]int, len(cfg.SectionCaps))
	for seg, capVal := range cfg.SectionCaps {
		switch seg {
		case SegmentHistory, SegmentMemory, SegmentRetrieval, SegmentPromptContext:
		default:
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "request budget section cap %q is invalid or non-trimmable", seg)
		}
		if capVal < 0 {
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "request budget section cap for %q must not be negative", seg)
		}
		if capVal > 0 {
			caps[seg] = capVal
		}
	}
	est := cfg.Estimate
	if est == nil {
		est = EstimateTokens
	}
	return &RequestBudget{
		maxTokens: cfg.MaxTokens,
		// 图片成本只在这里叠加一次，与 Compaction 的口径一致。
		estimate:    func(m llm.Message) int { return est(m) + len(m.Images)*constants.DefaultImageTokens },
		sectionCaps: caps,
	}, nil
}

// MaxTokens returns the configured total request token budget.
func (b *RequestBudget) MaxTokens() int {
	if b == nil {
		return 0
	}
	return b.maxTokens
}

// EstimateMessage returns the estimated token count of m using the budget's
// configured estimator plus the cost of its images (or EstimateTokens when b is
// nil).
func (b *RequestBudget) EstimateMessage(m llm.Message) int {
	if b == nil || b.estimate == nil {
		return EstimateTokens(m)
	}
	return b.estimate(m)
}

// Apply accounts for every context section and trims lowest-priority sections
// until the total estimated tokens fit within MaxTokens (or only non-trimmable
// segments—system, goal anchors, and the current turn—remain). The current turn
// starts at the last user message, or earlier when TurnMessages says so.
//
// Trimming order (first trimmed to last trimmed):
//  1. Per-segment SectionCaps (prompt_context, retrieval, memory, history)
//  2. Total budget overflow: prompt_context -> retrieval -> memory -> oldest history groups
//
// Assistant tool-call messages and their subsequent tool result messages are
// grouped atomically so history trimming never produces orphaned tool results.
func (b *RequestBudget) Apply(in RequestBudgetInput) RequestBudgetOutput {
	var system []llm.Message
	var anchors []llm.Message
	var history []llm.Message
	var latestInput []llm.Message

	msgs := in.Messages
	start := 0
	if len(msgs) > 0 && msgs[0].Role == constants.RoleSystem {
		system = []llm.Message{msgs[0]}
		start = 1
	}
	// 末尾至少保留最近一轮不可拆分的输入/工具交互（含发起该轮的 user 消息），
	// 确保最新输入不被裁掉且不留下孤立 assistant/tool 开头。
	inputStart := len(msgs)
	if len(msgs) > start {
		i := len(msgs) - 1
		for i > start && (msgs[i].Role != constants.RoleUser || IsAnchor(msgs[i])) {
			i--
		}
		// 本轮输入之后还可能有 Steer、重问等 user 消息，由调用方给出本轮条数时从本轮输入开始保留。
		inputStart = max(start, min(i, len(msgs)-in.TurnMessages))
	}
	for i := start; i < inputStart; i++ {
		if IsAnchor(msgs[i]) {
			anchors = append(anchors, msgs[i])
		} else {
			history = append(history, msgs[i])
		}
	}
	for i := inputStart; i < len(msgs); i++ {
		if IsAnchor(msgs[i]) {
			anchors = append(anchors, msgs[i])
		} else {
			latestInput = append(latestInput, msgs[i])
		}
	}

	historyGroups := groupHistoryExchanges(history)
	var memory *llm.Message
	if in.Memory != nil {
		cp := *in.Memory
		memory = &cp
	}
	retrieval := slices.Clone(in.Retrieval)
	var promptCtx *llm.Message
	if in.PromptContext != nil {
		cp := *in.PromptContext
		promptCtx = &cp
	}

	sumSlice := func(ms []llm.Message) int {
		n := 0
		for _, m := range ms {
			n += b.estimate(m)
		}
		return n
	}
	sumGroups := func(gs [][]llm.Message) int {
		n := 0
		for _, g := range gs {
			n += sumSlice(g)
		}
		return n
	}
	sumPtr := func(m *llm.Message) int {
		if m == nil {
			return 0
		}
		return b.estimate(*m)
	}
	memCost := func(m *llm.Message) int {
		if m == nil {
			return 0
		}
		if in.MemoryTokens > 0 {
			return in.MemoryTokens
		}
		return b.estimate(*m)
	}

	before := map[ContextSegment]int{
		SegmentSystem:        sumSlice(system),
		SegmentAnchor:        sumSlice(anchors),
		SegmentHistory:       sumGroups(historyGroups),
		SegmentInput:         sumSlice(latestInput),
		SegmentMemory:        memCost(memory),
		SegmentRetrieval:     sumSlice(retrieval),
		SegmentPromptContext: sumPtr(promptCtx),
	}
	totalBefore := 0
	for _, v := range before {
		totalBefore += v
	}

	trimmedSet := map[ContextSegment]bool{}
	markTrimmed := func(seg ContextSegment) { trimmedSet[seg] = true }

	// 1. 先执行分段上限（SectionCaps）。
	if capVal := b.sectionCaps[SegmentPromptContext]; capVal > 0 && sumPtr(promptCtx) > capVal {
		promptCtx = nil
		markTrimmed(SegmentPromptContext)
	}
	if capVal := b.sectionCaps[SegmentRetrieval]; capVal > 0 && sumSlice(retrieval) > capVal {
		for len(retrieval) > 0 && sumSlice(retrieval) > capVal {
			retrieval = retrieval[:len(retrieval)-1]
			markTrimmed(SegmentRetrieval)
		}
	}
	if capVal := b.sectionCaps[SegmentMemory]; capVal > 0 && memCost(memory) > capVal {
		memory = nil
		markTrimmed(SegmentMemory)
	}
	if capVal := b.sectionCaps[SegmentHistory]; capVal > 0 && sumGroups(historyGroups) > capVal {
		for len(historyGroups) > 0 && sumGroups(historyGroups) > capVal {
			historyGroups = historyGroups[1:]
			markTrimmed(SegmentHistory)
		}
	}

	currentTotal := func() int {
		return before[SegmentSystem] + before[SegmentAnchor] + before[SegmentInput] +
			sumGroups(historyGroups) + memCost(memory) + sumSlice(retrieval) + sumPtr(promptCtx)
	}

	// 2. 总预算超限时按优先级依次裁剪：PromptContext -> Retrieval -> Memory -> 最早的 History 组。
	if currentTotal() > b.maxTokens && promptCtx != nil {
		promptCtx = nil
		markTrimmed(SegmentPromptContext)
	}
	for currentTotal() > b.maxTokens && len(retrieval) > 0 {
		retrieval = retrieval[:len(retrieval)-1]
		markTrimmed(SegmentRetrieval)
	}
	if currentTotal() > b.maxTokens && memory != nil {
		memory = nil
		markTrimmed(SegmentMemory)
	}
	for currentTotal() > b.maxTokens && len(historyGroups) > 0 {
		historyGroups = historyGroups[1:]
		markTrimmed(SegmentHistory)
	}

	out := make([]llm.Message, 0, len(system)+len(anchors)+len(latestInput)+len(retrieval)+2)
	out = append(out, system...)
	out = append(out, anchors...)
	for _, g := range historyGroups {
		out = append(out, g...)
	}
	out = append(out, latestInput...)
	memIdx := -1
	memText := ""
	if memory != nil {
		memIdx = len(out)
		memText = memory.Content
		out = append(out, *memory)
	}
	out = append(out, retrieval...)
	if promptCtx != nil {
		out = append(out, *promptCtx)
	}

	after := map[ContextSegment]int{
		SegmentSystem:        before[SegmentSystem],
		SegmentAnchor:        before[SegmentAnchor],
		SegmentHistory:       sumGroups(historyGroups),
		SegmentInput:         before[SegmentInput],
		SegmentMemory:        memCost(memory),
		SegmentRetrieval:     sumSlice(retrieval),
		SegmentPromptContext: sumPtr(promptCtx),
	}
	totalAfter := 0
	for _, v := range after {
		totalAfter += v
	}
	trimmed := make([]ContextSegment, 0, len(trimmedSet))
	for seg := range trimmedSet {
		trimmed = append(trimmed, seg)
	}
	slices.Sort(trimmed)

	return RequestBudgetOutput{
		Messages:    out,
		MemoryIndex: memIdx,
		MemoryText:  memText,
		Manifest: ContextManifest{
			MaxTokens:   b.maxTokens,
			TotalBefore: totalBefore,
			TotalAfter:  totalAfter,
			Before:      maps.Clone(before),
			After:       after,
			Trimmed:     trimmed,
		},
	}
}

// groupHistoryExchanges 将每个完整对话轮次（从 user 起直到下一条 user 之前的所有 assistant/tool 消息）
// 归为同一原子组，避免裁剪后产生孤立 assistant 或孤立 tool 消息。
func groupHistoryExchanges(msgs []llm.Message) [][]llm.Message {
	if len(msgs) == 0 {
		return nil
	}
	var groups [][]llm.Message
	for i := 0; i < len(msgs); {
		j := i + 1
		for j < len(msgs) && msgs[j].Role != constants.RoleUser {
			j++
		}
		groups = append(groups, msgs[i:j])
		i = j
	}
	return groups
}
