package builder

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/execscope"
	"github.com/kart-io/goagent/llm"
)

// 持久收件箱记录的输入种类。
const (
	inboxKindSteer    = "steer"
	inboxKindInject   = "inject"
	inboxKindFollowup = "followup"
)

type inboxKind int

const (
	inboxSteer inboxKind = iota
	inboxInject
)

type inboxItem struct {
	Kind inboxKind `json:"kind"`
	Text string    `json:"text"`
	// Seq is the sequence number in the durable inbox; it is 0 for non-durable
	// runs. Claim records carry it so that resume can identify the same input.
	Seq uint64 `json:"seq,omitzero"`
}

type followupItem struct {
	Text string
	Seq  uint64
}

// followupBatch 是一轮 Followup 的领取记录。
type followupBatch struct {
	Texts []string `json:"texts"`
	Seqs  []uint64 `json:"seqs,omitempty"`
}

// inbox 是运行中的 Agent 收到的输入。Steer 与 Inject 在下一步作为 user 消息追加（Steer 在即将结束时唤醒续跑，
// Inject 不唤醒）；Redirect 取消进行中的模型请求；Followup 排到下一轮。
type inbox struct {
	mu        sync.Mutex
	items     []inboxItem
	redirects []string
	followups []followupItem
	// durable 非 nil 时，输入写入持久收件箱后才算接受。
	durable *durable.Inbox
	// writeTimeout 是单次收件箱写入的时限，来自 WithPersistTimeout。
	writeTimeout time.Duration
	// seen 是非持久运行的 SteerOnce 去重键；持久运行的键随收件箱落盘。
	seen map[string]struct{}
	// cancelModel 只在模型请求进行中且允许重定向时非空。
	cancelModel context.CancelCauseFunc
	done        bool
	// transcript 是上一轮结束时的对话（不含 system 与运行上下文），供 Followup 续接；轮次开始时先记为历史加本轮输入。
	transcript []llm.Message
}

type (
	inboxKey   struct{}
	historyKey struct{}
	// handleRunKey 携带当前轮次在 Handle 运行中的位置（handleRun）。
	handleRunKey struct{}
)

func (b *inbox) record(transcript []llm.Message) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.transcript = transcript
}

func inboxFrom(ctx context.Context) *inbox {
	b, _ := ctx.Value(inboxKey{}).(*inbox)
	return b
}

// persist 把输入写入持久收件箱，返回序号；非持久运行为 0。调用方持有 b.mu：
// 写入期间不能结束收件箱，否则已落盘的输入会同时收到 ErrHandleDone。
// persist 在持有 b.mu 时写盘，写入时间不超过 writeTimeout，调用方取消时提前返回。
func (b *inbox) persist(ctx context.Context, kind, text string) (uint64, error) {
	if b.durable == nil {
		return 0, nil
	}
	ctx, cancel := context.WithTimeout(ctx, b.writeTimeout)
	defer cancel()
	return b.durable.Append(ctx, kind, text)
}

func (b *inbox) push(ctx context.Context, kind inboxKind, text string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return ErrAgentHandleDone
	}
	name := inboxKindInject
	if kind == inboxSteer {
		name = inboxKindSteer
	}
	seq, err := b.persist(ctx, name, text)
	if err != nil {
		return err
	}
	b.items = append(b.items, inboxItem{Kind: kind, Text: text, Seq: seq})
	return nil
}

// ack 确认输入已领取：从持久收件箱和内存中移除。恢复时领取记录会重放，内存中可能还有这些输入，所以两边都按序号移除。
func (b *inbox) ack(seqs []uint64) error {
	if b == nil || b.durable == nil || len(seqs) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), b.writeTimeout)
	defer cancel()
	if err := b.durable.Ack(ctx, seqs...); err != nil {
		return err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.items = slices.DeleteFunc(b.items, func(item inboxItem) bool { return slices.Contains(seqs, item.Seq) })
	b.followups = slices.DeleteFunc(b.followups, func(item followupItem) bool { return slices.Contains(seqs, item.Seq) })
	return nil
}

// restore 载入上次运行留下的未确认输入。
func (b *inbox) restore(entries []durable.InboxEntry) {
	for _, entry := range entries {
		switch entry.Kind {
		case inboxKindSteer:
			b.items = append(b.items, inboxItem{Kind: inboxSteer, Text: entry.Text, Seq: entry.Seq})
		case inboxKindInject:
			b.items = append(b.items, inboxItem{Kind: inboxInject, Text: entry.Text, Seq: entry.Seq})
		case inboxKindFollowup:
			b.followups = append(b.followups, followupItem{Text: entry.Text, Seq: entry.Seq})
		}
	}
}

// snapshotFollowups 复制当前排队的 Followup 批次（调用方持有 b.mu）。
func (b *inbox) snapshotFollowups() followupBatch {
	var claimed followupBatch
	for _, item := range b.followups {
		claimed.Texts = append(claimed.Texts, item.Text)
		if item.Seq != 0 {
			claimed.Seqs = append(claimed.Seqs, item.Seq)
		}
	}
	return claimed
}

// claimFollowups 领取下一轮的 Followup 批次，返回输入文本；没有批次时 ok 为假。
// 调用方在调用前不持有 b.mu：持久存储 I/O 在无锁状态下以 writeTimeout 有界执行，
// 避免阻塞并发 Steer/Inject/Followup/Redirect/PendingInputs。
func (b *inbox) claimFollowups(ctx context.Context, turn int) (batch followupBatch, ok bool, err error) {
	if !durable.HasJournal(ctx) {
		b.mu.Lock()
		batch = b.snapshotFollowups()
		b.followups = nil
		b.mu.Unlock()
		return batch, len(batch.Texts) > 0, nil
	}
	id := fmt.Sprintf("followup-batch/%d", turn)
	b.mu.Lock()
	snapshot := b.snapshotFollowups()
	b.mu.Unlock()

	ioCtx := ctx
	if b.writeTimeout > 0 {
		var cancel context.CancelFunc
		ioCtx, cancel = context.WithTimeout(ctx, b.writeTimeout)
		defer cancel()
	}
	record, err := durable.InspectOperation(ioCtx, id)
	if errors.Is(err, os.ErrNotExist) {
		if len(snapshot.Texts) == 0 {
			return batch, false, nil
		}
	} else if err != nil {
		return batch, false, err
	} else if record.Status == "completed" {
		if err = json.Unmarshal(record.Value, &batch); err != nil {
			return batch, false, fmt.Errorf("%s: %w", id, err)
		}
		return batch, true, nil
	}
	// 记录停在 pending 时重新领取：确认在记录完成之后才发生，这些输入还在收件箱里。
	batch, err = journaled(ioCtx, id, func(context.Context) (followupBatch, error) {
		b.mu.Lock()
		latest := b.snapshotFollowups()
		b.mu.Unlock()
		if len(latest.Texts) > 0 {
			return latest, nil
		}
		return snapshot, nil
	})
	return batch, err == nil, err
}

// drain 取出全部 Steer 与 Inject，按到达顺序。
func (b *inbox) drain() []inboxItem {
	b.mu.Lock()
	defer b.mu.Unlock()
	items := b.items
	b.items = nil
	return items
}

// wakes 报告是否有待处理的 Steer。
func (b *inbox) wakes() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, item := range b.items {
		if item.Kind == inboxSteer {
			return true
		}
	}
	return false
}

// requeue 把未能用于重定向的纠正放回收件箱，按 Steer 处理。
func (b *inbox) requeue(msgs []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, msg := range msgs {
		b.items = append(b.items, inboxItem{Kind: inboxSteer, Text: msg})
	}
}

// beginModel 登记进行中的模型请求；持久运行不登记，Redirect 因此降级为 Steer。
func (b *inbox) beginModel(cancel context.CancelCauseFunc) {
	b.mu.Lock()
	b.cancelModel = cancel
	b.mu.Unlock()
}

func (b *inbox) endModel() []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.cancelModel = nil
	redirects := b.redirects
	b.redirects = nil
	return redirects
}

// Handle is a handle to a running agent, created by ConfigurableAgent.Start.
type Handle struct {
	inbox  *inbox
	cancel context.CancelCauseFunc
	done   chan struct{}
	out    *AgentOutput
	err    error
}

// Start runs the agent in the background and returns a handle through which the
// host can add input while it runs. It supports both zero-tool chat and native
// tool loops. In a durable run, input counts as accepted only after it is
// written to the durable inbox; if the write fails, the input method returns an
// error. Calling Start again with the same execution key restores unclaimed
// input and continues Followup rounds by the recorded batches; the host need
// not rebuild it and should not resubmit.
func (a *ConfigurableAgent) Start(ctx context.Context, input string) *Handle {
	return a.StartWithEvents(ctx, input, nil)
}

// StartWithEvents behaves like Start and additionally delivers every streaming
// AgentEvent (text deltas, tool steps, sources, usage) synchronously to onEvent
// across the initial turn and any Followup turns. onEvent may be nil and must
// not block indefinitely so the underlying stream can drain cleanly on cancel.
func (a *ConfigurableAgent) StartWithEvents(ctx context.Context, input string, onEvent func(AgentEvent)) *Handle {
	ctx, cancel := context.WithCancelCause(ctx)
	h := &Handle{inbox: &inbox{writeTimeout: a.config.persistTimeout()}, cancel: cancel, done: make(chan struct{})}
	fail := func(err error) *Handle {
		h.err = err
		h.inbox.done = true
		close(h.done)
		cancel(nil)
		return h
	}
	if a.llmClient == nil {
		return fail(agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "llm_client", "LLM client is required"))
	}
	if _, ok := a.llmClient.(llm.ToolStreamClient); len(a.tools) > 0 && !ok {
		return fail(agentErrors.Newf(agentErrors.KindInvalidConfig, "%s: %s: %s", "builder", "llm_client", "configured tools require llm.ToolStreamClient"))
	}
	box, entries, err := durable.OpenInbox(ctx)
	if err != nil {
		return fail(fmt.Errorf("打开持久收件箱: %w", err))
	}
	h.inbox.durable = box
	h.inbox.restore(entries)
	go h.run(ctx, func(turnCtx context.Context, turnInput string) (*AgentOutput, error) {
		return a.invokeHandleTurn(turnCtx, turnInput, onEvent)
	}, input)
	return h
}

// invokeHandleTurn consumes the same ExecuteStream source as AsRunnable, but
// waits for its producer to close even on cancellation. Handle owns this turn:
// reporting completion while its tools/cleanup still use the inbox or execution
// scope would make Wait and a terminal PendingInputs snapshot premature.
func (a *ConfigurableAgent) invokeHandleTurn(ctx context.Context, input string, onEvent func(AgentEvent)) (*AgentOutput, error) {
	turnCtx, cancelTurn := context.WithCancelCause(ctx)
	defer cancelTurn(nil)
	var result streamResult
	events, err := a.executeStream(turnCtx, input, &result)
	if err != nil {
		return nil, err
	}
	var callbackErr error
	for ev := range events {
		if onEvent != nil && callbackErr == nil {
			if pErr := invokeEventCallback(ctx, onEvent, ev); pErr != nil {
				callbackErr = pErr
				cancelTurn(pErr)
			}
		}
	}
	if callbackErr != nil {
		return nil, callbackErr
	}
	// Closing events synchronizes result publication, including errors which
	// could not be sent as public events after ctx was canceled.
	if result.err != nil {
		return nil, result.err
	}
	if cause := context.Cause(ctx); cause != nil {
		return nil, cause
	}
	if result.output == nil {
		return nil, io.ErrUnexpectedEOF
	}
	return result.output, nil
}

func invokeEventCallback(ctx context.Context, onEvent func(AgentEvent), ev AgentEvent) (err error) {
	defer func() {
		if p := recover(); p != nil {
			err = execscope.RecoverPanicError(ctx, "builder", "builder.StartWithEvents.onEvent", p)
		}
	}()
	onEvent(ev)
	return nil
}

// handleRun 是 Handle 一次运行中当前轮次的位置，第 0 轮用宿主的执行键，之后每轮由它派生。
type handleRun struct {
	root string
	turn int
}

func (r handleRun) key(turn int) string {
	if turn == 0 {
		return r.root
	}
	return durable.ChildKey(r.root, fmt.Sprintf("followup/%d", turn))
}

// handleRunFrom 返回执行键 key 所在的 Handle 运行；ctx 里没有或属于外层 Agent 时，key 自己就是第 0 轮。
func handleRunFrom(ctx context.Context, key string) handleRun {
	if r, ok := ctx.Value(handleRunKey{}).(handleRun); ok && r.key(r.turn) == key {
		return r
	}
	return handleRun{root: key}
}

func (h *Handle) run(ctx context.Context, invoke func(context.Context, string) (*AgentOutput, error), input string) {
	defer close(h.done)
	defer h.cancel(nil)
	defer func() {
		if p := recover(); p != nil {
			h.inbox.mu.Lock()
			h.out, h.err = nil, execscope.RecoverPanicError(ctx, "builder", "builder.Handle.run", p)
			h.inbox.done = true
			h.inbox.mu.Unlock()
		}
	}()
	parentKey := durable.ExecutionKey(ctx)
	var history []llm.Message
	for turn := 0; ; turn++ {
		// 首轮也绑定（空）历史：在工具内启动时 ctx 带着父 Agent 的对话，子 Agent 不得继承。
		turnCtx := context.WithValue(context.WithValue(ctx, inboxKey{}, h.inbox), historyKey{}, history)
		if durable.HasJournal(ctx) {
			run := handleRun{root: parentKey, turn: turn}
			turnCtx = context.WithValue(turnCtx, handleRunKey{}, run)
			if turn > 0 {
				turnCtx = durable.WithExecutionKey(turnCtx, run.key(turn))
			}
		}
		// 中间件可能吞掉失败并给出自己的回答，这一轮不会走到 finish；先记下输入，后续轮次才知道用户说过什么。
		h.inbox.record(append(slices.Clone(history), llm.UserMessage(input)))
		out, err := invoke(turnCtx, input)
		h.inbox.mu.Lock()
		if cause := context.Cause(ctx); cause != nil {
			if err == nil {
				err = cause
			} else if !errors.Is(err, cause) {
				err = errors.Join(err, cause)
			}
		}
		h.out, h.err = out, err
		if err != nil {
			h.inbox.done = true
			h.inbox.mu.Unlock()
			return
		}
		h.inbox.mu.Unlock()

		var batch followupBatch
		var ok bool
		for {
			batch, ok, err = h.inbox.claimFollowups(ctx, turn+1)
			if err != nil {
				h.inbox.mu.Lock()
				h.out, h.err = nil, err
				h.inbox.done = true
				h.inbox.mu.Unlock()
				return
			}
			if ok {
				h.inbox.mu.Lock()
				history = h.inbox.transcript
				h.inbox.mu.Unlock()
				break
			}
			// 复检期间是否有并发 Followup 到达，避免无锁检查与置 done 之间丢失输入。
			h.inbox.mu.Lock()
			if len(h.inbox.followups) == 0 {
				h.inbox.done = true
				h.inbox.mu.Unlock()
				return
			}
			h.inbox.mu.Unlock()
		}
		if err := h.inbox.ack(batch.Seqs); err != nil {
			h.inbox.mu.Lock()
			h.out, h.err = nil, fmt.Errorf("确认 Followup: %w", err)
			h.inbox.done = true
			h.inbox.mu.Unlock()
			return
		}
		input = strings.Join(batch.Texts, "\n\n")
	}
}

// PendingInput is one input still queued in a Handle. Kind is "steer", "inject",
// "redirect", or "followup". A Redirect falling back to Steer is reported as steer.
type PendingInput struct {
	Kind string `json:"kind"`
	Text string `json:"text"`
}

// PendingInputs returns an independent, non-consuming snapshot of inputs the
// execution loop has not claimed. It is safe during execution and after Wait.
// Order is preserved within each queue, not across queues. Claimed inputs are
// absent even if a later model request fails: absence is not delivery or effect
// confirmation. In a durable run an accepted input is also on disk until claimed,
// so a later Start with the same execution key restores it.
// After the Handle ends, the host decides what to do with remaining inputs;
// this method does not start new turns or bypass iteration/budget limits.
func (h *Handle) PendingInputs() []PendingInput {
	h.inbox.mu.Lock()
	defer h.inbox.mu.Unlock()
	var pending []PendingInput
	for _, item := range h.inbox.items {
		kind := "inject"
		if item.Kind == inboxSteer {
			kind = "steer"
		}
		pending = append(pending, PendingInput{Kind: kind, Text: item.Text})
	}
	for _, text := range h.inbox.redirects {
		pending = append(pending, PendingInput{Kind: "redirect", Text: text})
	}
	for _, item := range h.inbox.followups {
		pending = append(pending, PendingInput{Kind: "followup", Text: item.Text})
	}
	return pending
}

// Steer queues msg for the next step: it is appended as a user message after
// the current tool batch finishes, and it wakes a round that is about to end so
// it continues. Successful enqueueing does not guarantee processing; input
// still unclaimed at the end can be queried with PendingInputs. In a durable
// run, successful enqueueing means it has been persisted.
func (h *Handle) Steer(ctx context.Context, msg string) error {
	return h.inbox.push(ctx, inboxSteer, msg)
}

// SteerOnce is like Steer, but accepts a given key only once; repeated calls
// return nil. In a durable run, the key and input are persisted atomically, so
// redelivery after the sender crashes, after the input has been claimed, or
// after a process restart never produces a second entry (within the same
// execution key, the most recent 256 keys are remembered); non-durable runs
// deduplicate only within this Handle.
func (h *Handle) SteerOnce(ctx context.Context, key, msg string) error {
	b := h.inbox
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.done {
		return ErrAgentHandleDone
	}
	var seq uint64
	if b.durable != nil {
		ctx, cancel := context.WithTimeout(ctx, b.writeTimeout)
		defer cancel()
		var duplicate bool
		var err error
		if seq, duplicate, err = b.durable.AppendOnce(ctx, key, inboxKindSteer, msg); err != nil || duplicate {
			return err
		}
	} else {
		if _, duplicate := b.seen[key]; duplicate {
			return nil
		}
		if b.seen == nil {
			b.seen = map[string]struct{}{}
		}
		b.seen[key] = struct{}{}
	}
	b.items = append(b.items, inboxItem{Kind: inboxSteer, Text: msg, Seq: seq})
	return nil
}

// Inject queues msg for the next step and sends it with the next model request,
// but does not wake a round that is about to end.
func (h *Handle) Inject(ctx context.Context, msg string) error {
	return h.inbox.push(ctx, inboxInject, msg)
}

// Followup queues msg after the current round ends, as the user input of a new
// round that continues this round's conversation.
func (h *Handle) Followup(ctx context.Context, msg string) error {
	h.inbox.mu.Lock()
	defer h.inbox.mu.Unlock()
	if h.inbox.done {
		return ErrAgentHandleDone
	}
	seq, err := h.inbox.persist(ctx, inboxKindFollowup, msg)
	if err != nil {
		return err
	}
	h.inbox.followups = append(h.inbox.followups, followupItem{Text: msg, Seq: seq})
	return nil
}

// Redirect cancels the in-flight model request, keeps the text already
// streamed, appends msg, and requests again; when no model request is in flight
// (for example, during tool execution) or in a durable run, it degrades to
// Steer.
func (h *Handle) Redirect(ctx context.Context, msg string) error {
	h.inbox.mu.Lock()
	if h.inbox.done {
		h.inbox.mu.Unlock()
		return ErrAgentHandleDone
	}
	if cancel := h.inbox.cancelModel; cancel != nil {
		h.inbox.redirects = append(h.inbox.redirects, msg)
		h.inbox.mu.Unlock()
		cancel(ErrModelRedirected)
		return nil
	}
	seq, err := h.inbox.persist(ctx, inboxKindSteer, msg)
	if err == nil {
		h.inbox.items = append(h.inbox.items, inboxItem{Kind: inboxSteer, Text: msg, Seq: seq})
	}
	h.inbox.mu.Unlock()
	return err
}

// Interrupt aborts the run; Wait returns cause (context.Canceled when cause is
// nil).
func (h *Handle) Interrupt(cause error) { h.cancel(cause) }

// Wait waits for all rounds to finish and returns the result of the last round.
// ctx only bounds the wait and does not cancel the Handle. After the run result
// is returned, unclaimed input can be queried with PendingInputs. After
// Interrupt, it still waits for the current round's ExecuteStream to exit,
// including tools and cleanup; host extensions must cooperate and return.
func (h *Handle) Wait(ctx context.Context) (*AgentOutput, error) {
	select {
	case <-h.done:
		return h.out, h.err
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
