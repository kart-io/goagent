package session

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

// Recorder syncs a session's conversation to the journal. It appends only what
// differs from the result derived from the journal: new messages are recorded
// one by one, and rewritten history is recorded as one history/rewrite. Only
// one Recorder should write messages to a session at a time; boundary/snapshot
// events appended by other writers in the meantime are skipped, and events of
// other types make writes return ErrSessionConflict.
type Recorder struct {
	store        Store
	id           string
	seq          int64
	events       []Event // 不含 boundary/snapshot
	system       string
	tools        string
	derived      []Entry
	derivedValid bool
	deriveErr    error
}

// OpenRecorder reads all events of a session (empty if the session does not
// exist) and returns the Recorder along with the events read.
func OpenRecorder(ctx context.Context, store Store, id string) (*Recorder, []Event, error) {
	if err := validID(id); err != nil {
		return nil, nil, err
	}
	events, err := store.Read(ctx, id, 0)
	if err != nil && !errors.Is(err, ErrSessionNotFound) {
		return nil, nil, err
	}
	r := &Recorder{store: store, id: id}
	r.absorb(events)
	return r, events, nil
}

func (r *Recorder) absorb(events []Event) {
	for _, ev := range cloneEvents(events) {
		r.seq = ev.Seq
		switch ev.Type {
		case constants.SessionEventBoundarySnapshot:
			continue
		case constants.SessionEventSystemMessage:
			var d MessageData
			if json.Unmarshal(ev.Data, &d) == nil {
				r.system = d.Message.Content
			}
		case constants.SessionEventToolDefinitions:
			r.tools = string(ev.Data)
		}
		r.events = append(r.events, ev)
		// session/rewind 与中止轮次的 turn/end（Aborted: true）均会撤销此前区间，必须使增量缓存失效。
		if undoes(ev) {
			r.derivedValid = false
			r.derived = nil
			r.deriveErr = nil
			continue
		}
		if r.derivedValid && r.deriveErr == nil {
			next, err := applyDerivedEvent(r.derived, ev)
			if err != nil {
				r.deriveErr = err
				r.derived = nil
			} else {
				r.derived = next
			}
		}
	}
}

func (r *Recorder) currentEntries() ([]Entry, error) {
	if !r.derivedValid {
		entries, err := Derive(r.events)
		r.derived = entries
		r.deriveErr = err
		r.derivedValid = true
	}
	return r.derived, r.deriveErr
}

// Seq returns the last known sequence number.
func (r *Recorder) Seq() int64 { return r.seq }

// Events returns an independent copy of the known non-snapshot events.
func (r *Recorder) Events() []Event { return cloneEvents(r.events) }

// Append appends events and returns them with assigned sequence numbers.
func (r *Recorder) Append(ctx context.Context, events ...Event) ([]Event, error) {
	if len(events) == 0 {
		return nil, nil
	}
	for {
		last, err := r.store.Append(ctx, r.id, r.seq, events...)
		if err == nil {
			added := assign(ctx, events, last-int64(len(events)))
			r.absorb(added)
			return added, nil
		}
		if !errors.Is(err, ErrSessionConflict) {
			return nil, err
		}
		newer, rerr := r.store.Read(ctx, r.id, r.seq)
		if rerr != nil {
			return nil, rerr
		}
		for _, ev := range newer {
			if ev.Type != constants.SessionEventBoundarySnapshot {
				return nil, fmt.Errorf("%w：序号 %d 处出现了其他写入者的 %s", ErrSessionConflict, ev.Seq, ev.Type)
			}
		}
		if len(newer) == 0 {
			return nil, err
		}
		r.absorb(newer)
	}
}

// SyncSystem records the system prompt when it differs from the last recorded
// one.
func (r *Recorder) SyncSystem(ctx context.Context, system string) error {
	msg := llm.SystemMessage(system)
	if sameMessage(llm.SystemMessage(r.system), msg) {
		return nil
	}
	ev, err := NewEvent(constants.SessionEventSystemMessage, MessageData{Message: msg})
	if err != nil {
		return err
	}
	_, err = r.Append(ctx, ev)
	return err
}

// RecordManifest appends a request/manifest event. It does not affect the
// derived conversation.
func (r *Recorder) RecordManifest(ctx context.Context, m RequestManifest) error {
	ev, err := NewEvent(constants.SessionEventRequestManifest, m)
	if err != nil {
		return err
	}
	_, err = r.Append(ctx, ev)
	return err
}

// SyncTools records the tool definitions when they differ from the last
// recorded ones.
func (r *Recorder) SyncTools(ctx context.Context, tools []ToolDefinition) error {
	if len(tools) == 0 {
		if r.tools == "" {
			return nil
		}
		// nil 与空切片都表示移除工具，统一编码以避免重复清空事件。
		tools = []ToolDefinition{}
	}
	ev, err := NewEvent(constants.SessionEventToolDefinitions, ToolsData{Tools: tools})
	if err != nil || string(ev.Data) == r.tools {
		return err
	}
	_, err = r.Append(ctx, ev)
	return err
}

// Sync makes the conversation derived from the journal equal to messages
// (excluding system). tools gives tool result information keyed by tool call
// ID; results it omits keep the information already recorded for that ID. taint is the run's current taint and is recorded on every message event
// written; a change in taint alone writes nothing.
func (r *Recorder) Sync(ctx context.Context, messages []llm.Message, tools map[string]ToolMeta, taint []string) error {
	entries, err := r.currentEntries()
	if err != nil {
		return err
	}
	p := 0
	for p < len(entries) && p < len(messages) && sameMessage(entries[p].Message, messages[p]) {
		p++
	}
	// 改写会带上往轮保留下来的工具结果，而 tools 通常只有本轮的，缺的沿用日志里的记录。
	recorded := map[string]*ToolMeta{}
	for _, e := range entries {
		if e.Tool != nil {
			recorded[e.Message.ToolCallID] = e.Tool
		}
	}
	data := func(m llm.Message) MessageData {
		d := MessageData{Message: m, Kind: m.Kind, Taint: taint}
		if m.Role != constants.RoleTool {
			return d
		}
		if meta, ok := tools[m.ToolCallID]; ok {
			d.Tool = &meta
		} else {
			d.Tool = recorded[m.ToolCallID]
		}
		return d
	}
	var events []Event
	tail := p // messages[tail:] 是日志里没有的新消息，逐条记成独立事件
	if p < len(entries) {
		// 改写从被改写的第一条消息所在事件开始，替代消息包含该事件中未改动的部分。
		start, surface := rewriteRange(entries, p)
		// 新消息不能只存在于改写里：再次被改写后 Archived 取不回它的原文。
		tail = start + newTail(entries[start:], messages[start:])
		rewrite := RewriteData{Messages: []MessageData{}}
		for _, m := range messages[start:tail] {
			rewrite.Messages = append(rewrite.Messages, data(m))
		}
		ev, err := NewEvent(constants.SessionEventHistoryRewrite, rewrite)
		if err != nil {
			return err
		}
		ev.Surface = &surface
		events = append(events, ev)
	}
	for _, m := range messages[tail:] {
		typ := constants.SessionEventUserMessage
		switch m.Role {
		case constants.RoleAssistant:
			typ = constants.SessionEventAssistantMessage
		case constants.RoleTool:
			typ = constants.SessionEventToolResult
		}
		ev, err := NewEvent(typ, data(m))
		if err != nil {
			return err
		}
		events = append(events, ev)
	}
	_, err = r.Append(ctx, events...)
	return err
}

// rewriteRange 返回从 entries[p] 起改写时的起始位置与替换区间：区间恰好覆盖 entries[start:]。
// 日志里有只覆盖前段的改写时，条目序号不随位置递增，所以取序号的最小与最大值，并向前扩到更早的条目都不在区间内。
func rewriteRange(entries []Entry, p int) (start int, surface Surface) {
	start = p
	for {
		surface = Surface{Start: entries[start].Seq, End: entries[start].Seq}
		for _, e := range entries[start:] {
			surface.Start, surface.End = min(surface.Start, e.Seq), max(surface.End, e.Seq)
		}
		i := slices.IndexFunc(entries[:start], func(e Entry) bool { return surface.covers(e.Seq) })
		if i < 0 {
			return start, surface
		}
		start = i
	}
}

// newTail 返回 messages 中新增尾部的起点：最后一条保留的消息（按序与 entries 相同）或框架生成的消息（Kind 非空，如摘要）之后。
// 两者都没有时无法区分改写与新增，按位置对应，超出 entries 条数的才算新增。
func newTail(entries []Entry, messages []llm.Message) int {
	tail, next := 0, 0
	for i, m := range messages {
		if m.Kind != llm.KindNone {
			tail = i + 1
			continue
		}
		for j := next; j < len(entries); j++ {
			if sameMessage(entries[j].Message, m) {
				tail, next = i+1, j+1
				break
			}
		}
	}
	if tail == 0 {
		return min(len(entries), len(messages))
	}
	return tail
}

// Replayed reports whether messages equals the conversation derived from the
// journal at some event whose sequence number is not less than from: a
// recovering durable run that has replayed up to a previously recorded position
// does not need to record again.
func (r *Recorder) Replayed(from int64, messages []llm.Message) (bool, error) {
	var entries []Entry
	var applyErr error
	for i, ev := range r.events {
		if undoes(ev) {
			// Rewind 与中止轮次的 turn/end 会撤销此前区间，按前缀重算以保持精确语义（同时可清除被撤销的损坏事件错误）。
			entries, applyErr = Derive(r.events[:i+1])
		} else if applyErr == nil {
			entries, applyErr = applyDerivedEvent(entries, ev)
		}
		if ev.Seq < from {
			continue
		}
		if applyErr != nil {
			return false, applyErr
		}
		if len(entries) == len(messages) && sameEntryMessages(entries, messages) {
			return true, nil
		}
	}
	return false, nil
}

func sameEntryMessages(entries []Entry, messages []llm.Message) bool {
	for i := range entries {
		if !sameMessage(entries[i].Message, messages[i]) {
			return false
		}
	}
	return true
}

// sameMessage 比较日志里的消息与内存里的消息。日志消息经过 JSON 编码，非法 UTF-8 已被替换，
// 所以字段不等时再按编码后的形态比一次；只有含非法 UTF-8 的消息会在每次比对时走到编码。
func sameMessage(a, b llm.Message) bool {
	// Kind 不参与 JSON，必须在回退到编码比较之前单独比。
	if a.Kind != b.Kind {
		return false
	}
	if sameMessageFields(a, b) {
		return true
	}
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

// sameMessageFields 逐字段比较（忽略 nil 切片与空切片差异），不做 JSON 编解码。
func sameMessageFields(a, b llm.Message) bool {
	if a.Role != b.Role ||
		a.Content != b.Content ||
		a.Name != b.Name ||
		a.ReasoningContent != b.ReasoningContent ||
		a.ToolCallID != b.ToolCallID {
		return false
	}
	if len(a.ToolCalls) != len(b.ToolCalls) || !slices.Equal(a.ToolCalls, b.ToolCalls) {
		return false
	}
	if len(a.Images) != len(b.Images) || !slices.Equal(a.Images, b.Images) {
		return false
	}
	return sameProviderState(a.ProviderState, b.ProviderState)
}

func sameProviderState(a, b *llm.ProviderState) bool {
	aEmpty := a == nil || (a.Provider == "" && len(a.Data) == 0)
	bEmpty := b == nil || (b.Provider == "" && len(b.Data) == 0)
	if aEmpty && bEmpty {
		return true
	}
	if aEmpty != bEmpty {
		return false
	}
	if a.Provider != b.Provider {
		return false
	}
	if bytes.Equal(a.Data, b.Data) {
		return true
	}
	// JSON 原始字节格式不同（如空格/键序）时回退规范化编码比对。
	x, err1 := json.Marshal(a)
	y, err2 := json.Marshal(b)
	return err1 == nil && err2 == nil && bytes.Equal(x, y)
}

// Rewind rewinds the session to the state where messages after sequence number
// to are masked. expected is the last sequence number the caller saw (CAS): if
// new writes happened in between it returns ErrSessionConflict, and the caller should
// look again before deciding. Masked events remain in the journal, and durable
// operation snapshots are unaffected.
func Rewind(ctx context.Context, store Store, id string, to, expected int64) (int64, error) {
	if to < 0 || to >= expected {
		return 0, agentErrors.Newf(agentErrors.KindInvalidInput, "退回位置 %d 须在 [0, %d) 内", to, expected)
	}
	ev, err := NewEvent(constants.SessionEventRewind, struct {
		To int64 `json:"to"`
	}{to})
	if err != nil {
		return 0, err
	}
	ev.Surface = &Surface{Start: to + 1, End: expected}
	return store.Append(ctx, id, expected, ev)
}
