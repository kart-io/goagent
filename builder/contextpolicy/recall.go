package contextpolicy

import (
	"bytes"
	"container/list"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

// RecallTool lets the model retrieve original messages in this session that
// were replaced by compaction or offloading (messages rewritten by
// history/rewrite in the log and not yet undone). The session ID comes from the
// request context (tools.WithSessionID; the Builder fills in
// Spec.Identity.SessionID by default), so only this session can be read.
type RecallTool struct {
	store  session.Store
	config RecallConfig
	// 缓存放在指针后面，RecallTool 仍可比较。
	cache *recallCache
}

// recallCache 按会话缓存日志，事件数据总量不超过 limit。
type recallCache struct {
	limit int
	mu    sync.Mutex
	byID  map[string]*list.Element // 值为 *recallLog
	lru   *list.List               // 队首最近使用
	used  int
}

// recallLog 是缓存的会话日志与由它算出的已归档消息，两者只读，可被并发调用共享。
type recallLog struct {
	id       string
	events   []session.Event
	archived []session.Entry
	size     int
}

// RecallConfig limits what one recall_history call returns. Limits are caller
// policy: 0 means unlimited, negative values are rejected.
type RecallConfig struct {
	// MaxLimit caps the number of messages the model may ask for in one call;
	// a call without limit still returns constants.DefaultRecallHistoryLimit.
	MaxLimit int
	// MaxRunes truncates the content and the arguments of each tool call of a
	// returned message separately, marking the cut.
	MaxRunes int
	// CacheBytes caps the event Data, summed over all sessions, kept between
	// calls so that a call reads only the events appended since the previous
	// one; the least recently used sessions are dropped first and a session
	// larger than the cap is not kept. Only event Data counts toward the cap:
	// event headers and the decoded messages also stay in memory, so the
	// cache uses more than CacheBytes. 0 disables the cache, so every call
	// reads the whole log. Before reusing a session the tool rereads its last
	// cached event and reads the whole log again if that event changed, which
	// catches a session deleted and recreated with different content; a
	// recreated log identical up to that event is reused.
	CacheBytes int
}

// NewRecallTool returns a recall tool that reads session logs from store; it
// must use the same store as Spec.Context.SessionLog. It keeps the fixed caps it always
// had (constants.MaxRecallHistoryLimit messages, constants.MaxRecallHistoryRunes
// per message) and caches constants.RecallHistoryCacheBytes of event Data; use
// NewRecallToolConfig to choose them.
func NewRecallTool(store session.Store) (*RecallTool, error) {
	return NewRecallToolConfig(store, RecallConfig{
		MaxLimit:   constants.MaxRecallHistoryLimit,
		MaxRunes:   constants.MaxRecallHistoryRunes,
		CacheBytes: constants.RecallHistoryCacheBytes,
	})
}

// NewRecallToolConfig is NewRecallTool with caller-owned limits.
func NewRecallToolConfig(store session.Store, cfg RecallConfig) (*RecallTool, error) {
	if store == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "recall_history 需要会话日志存储")
	}
	if cfg.MaxLimit < 0 || cfg.MaxRunes < 0 || cfg.CacheBytes < 0 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "recall_history 的上限不能为负")
	}
	return &RecallTool{store: store, config: cfg, cache: &recallCache{limit: cfg.CacheBytes, byID: map[string]*list.Element{}, lru: list.New()}}, nil
}

// Name returns constants.ToolRecallHistory.
func (r *RecallTool) Name() string { return constants.ToolRecallHistory }

// Descriptor implements interfaces.DescribedTool: a recall only reads the
// session log, so calls may run concurrently and after the run was tainted.
func (r *RecallTool) Descriptor() interfaces.ToolMetadata {
	return interfaces.ToolMetadata{ConcurrentSafe: true, ReadOnly: true}
}

// Description returns the model-facing description of recall_history.
func (r *RecallTool) Description() string {
	return "取回本会话中已被压缩为摘要的原始消息。query 按子串过滤；before 只返回序号小于它的消息，用上次结果的 next_before 向前翻页；limit 默认 20。"
}

// ArgsSchema returns the JSON schema for query, before and limit; limit is
// capped at MaxLimit when set.
func (r *RecallTool) ArgsSchema() string {
	limit := `{"type":"integer","minimum":1}`
	if r.config.MaxLimit > 0 {
		limit = fmt.Sprintf(`{"type":"integer","minimum":1,"maximum":%d}`, r.config.MaxLimit)
	}
	return `{"type":"object","properties":{"query":{"type":"string"},"before":{"type":"integer","minimum":1},"limit":` + limit + `},"additionalProperties":false}`
}

type recalled struct {
	Seq       int64          `json:"seq"`
	Role      string         `json:"role"`
	Content   string         `json:"content"`
	Tool      string         `json:"tool,omitempty"`
	ToolCalls []recalledCall `json:"tool_calls,omitempty"`
}

// recalledCall 是助手消息发起的一次工具调用；只带正文的话，正文为空的调用消息什么也取不回来。
type recalledCall struct {
	Name      string `json:"name"`
	Arguments string `json:"arguments"`
}

// matches 判断消息正文、工具调用名或参数是否含 query。
func matches(m llm.Message, query string) bool {
	return strings.Contains(m.Content, query) || slices.ContainsFunc(m.ToolCalls, func(tc llm.ToolCall) bool {
		return strings.Contains(tc.Function.Name, query) || strings.Contains(tc.Function.Arguments, query)
	})
}

// Invoke fetches messages whose content, tool call name or tool call arguments
// contain query, from the most recent backward, returning
// results in ascending sequence order; next_before of 0 means there are no
// earlier matches.
func (r *RecallTool) Invoke(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	id := tools.SessionIDFrom(ctx)
	if id == "" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "recall_history 需要会话 ID")
	}
	var args map[string]any
	if input != nil {
		args = input.Args
	}
	query, _ := args["query"].(string)
	before, limit := intArg(args["before"]), intArg(args["limit"])
	if limit <= 0 {
		limit = constants.DefaultRecallHistoryLimit
	}
	if r.config.MaxLimit > 0 {
		limit = min(limit, int64(r.config.MaxLimit))
	}
	archived, err := r.archived(ctx, id)
	if err != nil {
		return nil, err
	}
	var out []recalled
	next := int64(0)
	for i := len(archived) - 1; i >= 0; i-- {
		e := archived[i]
		if (before > 0 && e.Seq >= before) || (query != "" && !matches(e.Message, query)) {
			continue
		}
		if int64(len(out)) == limit {
			next = out[len(out)-1].Seq
			break
		}
		item := recalled{Seq: e.Seq, Role: e.Message.Role, Content: r.clip(e.Message.Content)}
		for _, tc := range e.Message.ToolCalls {
			item.ToolCalls = append(item.ToolCalls, recalledCall{Name: tc.Function.Name, Arguments: r.clip(tc.Function.Arguments)})
		}
		if e.Tool != nil {
			item.Tool = e.Tool.Name
		}
		out = append(out, item)
	}
	slices.Reverse(out)
	b, err := json.Marshal(map[string]any{"messages": out, "next_before": next})
	if err != nil {
		return nil, err
	}
	return &interfaces.ToolOutput{Success: true, Result: string(b)}, nil
}

func (r *RecallTool) clip(s string) string {
	if r.config.MaxRunes > 0 {
		return truncateRunes(s, r.config.MaxRunes)
	}
	return s
}

// archived 返回会话的已归档消息。有缓存时只读缓存末事件及其后的事件：末事件对得上就接上新增部分，
// 没有新增时直接复用上次算出的结果；对不上说明会话被删除重建，整段重读。
func (r *RecallTool) archived(ctx context.Context, id string) ([]session.Entry, error) {
	if r.config.CacheBytes == 0 {
		events, err := r.store.Read(ctx, id, 0)
		if err != nil {
			return nil, err
		}
		return session.Archived(events)
	}
	var events []session.Event
	if prev := r.cache.lookup(id); prev != nil {
		last := prev.events[len(prev.events)-1]
		tail, err := r.store.Read(ctx, id, last.Seq-1)
		if err != nil {
			if errors.Is(err, session.ErrSessionNotFound) {
				r.cache.drop(prev)
			}
			return nil, err
		}
		if len(tail) > 0 && sameEvent(tail[0], last) {
			if len(tail) == 1 {
				return prev.archived, nil
			}
			// Concat 总是新建切片，不改动其他调用仍在读取的缓存。
			events = slices.Concat(prev.events, tail[1:])
		} else {
			// 会话已重建：先移除旧缓存，否则重建后的日志 seq 更小时 keep 会把它当作更旧的读取而保留旧缓存。
			r.cache.drop(prev)
		}
	}
	if events == nil {
		all, err := r.store.Read(ctx, id, 0)
		if err != nil {
			return nil, err
		}
		events = all
	}
	archived, err := session.Archived(events)
	if err != nil {
		return nil, err
	}
	r.cache.keep(&recallLog{id: id, events: events, archived: archived})
	return archived, nil
}

func (c *recallCache) lookup(id string) *recallLog {
	c.mu.Lock()
	defer c.mu.Unlock()
	el, ok := c.byID[id]
	if !ok {
		return nil
	}
	c.lru.MoveToFront(el)
	return el.Value.(*recallLog)
}

// keep 缓存 log；并发调用中读得更旧的一方不覆盖更新的缓存。超过上限时从最久未用的会话开始淘汰。
func (c *recallCache) keep(log *recallLog) {
	if len(log.events) == 0 {
		return
	}
	for _, e := range log.events {
		log.size += len(e.Data)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.byID[log.id]; ok {
		cur := el.Value.(*recallLog)
		if session.LastSeq(cur.events) > session.LastSeq(log.events) {
			return
		}
		c.removeLocked(el)
	}
	if log.size > c.limit {
		return
	}
	c.byID[log.id] = c.lru.PushFront(log)
	c.used += log.size
	for c.used > c.limit {
		c.removeLocked(c.lru.Back())
	}
}

// drop 只移除仍是 log 的缓存项，不误删并发调用刚写入的新缓存。
func (c *recallCache) drop(log *recallLog) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if el, ok := c.byID[log.id]; ok && el.Value == log {
		c.removeLocked(el)
	}
}

func (c *recallCache) removeLocked(el *list.Element) {
	log := c.lru.Remove(el).(*recallLog)
	delete(c.byID, log.id)
	c.used -= log.size
}

func sameEvent(a, b session.Event) bool {
	return a.Seq == b.Seq && a.Type == b.Type && a.Time.Equal(b.Time) && bytes.Equal(a.Data, b.Data) &&
		(a.Surface == b.Surface || (a.Surface != nil && b.Surface != nil && *a.Surface == *b.Surface))
}

func intArg(v any) int64 {
	switch n := v.(type) {
	case int64:
		return n
	case int:
		return int64(n)
	case float64:
		return int64(n)
	}
	return 0
}
