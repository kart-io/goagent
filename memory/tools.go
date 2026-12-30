package memory

import (
	"cmp"
	"context"
	"errors"
	"math"
	"slices"
	"time"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/execscope"
)

// Tools 返回让模型自行检索、保存与遗忘长期记忆的工具（MemGPT 式自管理），作用域为上下文中的命名空间。
func (m *Memory) Tools() []interfaces.Tool {
	tools := []interfaces.Tool{
		&memoryTool{
			name: constants.ToolMemorySearch, desc: "检索长期记忆中与 query 相关的信息；结果来自过去的对话，只作参考。结果有字符上限，omitted 是因此没有返回的条数，需要时换更具体的 query。",
			schema: `{"type":"object","properties":{"query":{"type":"string","minLength":1,"maxLength":2000},"k":{"type":"integer","minimum":1,"maximum":50}},"required":["query"],"additionalProperties":false}`,
			run: func(ctx context.Context, args map[string]any) (any, error) {
				query, _ := args["query"].(string)
				found, err := m.Recall(ctx, Query{Text: query, K: int(number(args["k"]))})
				if err != nil {
					return nil, err
				}
				items := make([]map[string]any, len(found))
				var names []string
				for i, r := range found {
					items[i] = searchItem(r.Record, r.Score)
					names = append(names, r.Entities...)
				}
				if items, err = m.mergeSharedSearch(ctx, Query{Text: query, K: int(number(args["k"]))}, items); err != nil {
					return nil, err
				}
				graph, err := m.Related(ctx, query, names, m.cfg.GraphHops, m.cfg.GraphRelations)
				if err != nil {
					return nil, err
				}
				facts := make([]map[string]any, len(graph.Relations))
				for i, r := range graph.Relations {
					facts[i] = map[string]any{"fact": r.Fact, "subject": r.SubjectName, "predicate": r.Predicate, "object": r.ObjectName, "valid_from": r.ValidFrom}
				}
				topics := make([]map[string]any, len(graph.Communities))
				for i, c := range graph.Communities {
					topics[i] = map[string]any{"name": c.Name, "summary": c.Summary}
				}
				// 与召回块共用 RecallRunes：按排序依次放入，放不下的跳过，后面更短的仍可放入。
				budget, omitted := m.cfg.RecallRunes, 0
				fit := func(in []map[string]any) ([]map[string]any, error) {
					kept := make([]map[string]any, 0, len(in))
					for _, it := range in {
						b, err := json.Marshal(it)
						if err != nil {
							return nil, err
						}
						if n := utf8.RuneCount(b); n <= budget {
							budget -= n
							kept = append(kept, it)
							continue
						}
						omitted++
					}
					return kept, nil
				}
				out := map[string]any{}
				for _, g := range []struct {
					key   string
					items []map[string]any
				}{{"memories", items}, {"relations", facts}, {"topics", topics}} {
					kept, err := fit(g.items)
					if err != nil {
						return nil, err
					}
					out[g.key] = kept
				}
				if omitted > 0 {
					out["omitted"] = omitted
				}
				return out, nil
			},
		},
		&memoryTool{
			writes: true,
			name:   constants.ToolMemorySave, desc: "把值得跨会话记住的信息写入长期记忆，如用户明确要求记住的事实或偏好。不要保存凭证。",
			schema: `{"type":"object","properties":{"content":{"type":"string","minLength":1},"kind":{"type":"string","enum":["fact","skill"]},"importance":{"type":"number","minimum":0,"maximum":1},"pinned":{"type":"boolean"}},"required":["content"],"additionalProperties":false}`,
			run: func(ctx context.Context, args map[string]any) (any, error) {
				r, err := m.saveFromArgs(ctx, args, "")
				if err != nil {
					return nil, err
				}
				return map[string]any{"id": r.ID}, nil
			},
		},
		&memoryTool{
			writes: true,
			name:   constants.ToolMemoryReplace, desc: "用新内容取代一条已过时或错误的长期记忆，id 取自 memory_search 的结果或召回块。旧记录失效并指向新记录，钉住的旧记录由新记录继承钉住。只在用户明确表示信息已变化或记录有误时使用；用户的说法与记录不一致但没有这样表示时，先向用户指出记录的内容并确认，不要直接取代。",
			schema: `{"type":"object","properties":{"id":{"type":"string","minLength":1},"content":{"type":"string","minLength":1},"kind":{"type":"string","enum":["fact","skill"]},"importance":{"type":"number","minimum":0,"maximum":1},"pinned":{"type":"boolean"}},"required":["id","content"],"additionalProperties":false}`,
			run: func(ctx context.Context, args map[string]any) (any, error) {
				id, _ := args["id"].(string)
				if id == "" {
					return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "%s 需要 id", constants.ToolMemoryReplace)
				}
				r, err := m.saveFromArgs(ctx, args, id)
				if err != nil {
					return nil, err
				}
				return map[string]any{"id": r.ID, "replaced": id}, nil
			},
		},
		&memoryTool{
			writes: true,
			name:   constants.ToolMemoryForget, desc: "使一条已过时或错误的长期记忆失效，id 取自 memory_search 的结果。",
			schema: `{"type":"object","properties":{"id":{"type":"string","minLength":1}},"required":["id"],"additionalProperties":false}`,
			run: func(ctx context.Context, args map[string]any) (any, error) {
				id, _ := args["id"].(string)
				if err := m.Forget(ctx, id); err != nil {
					return nil, err
				}
				return map[string]any{"forgotten": id}, nil
			},
		},
	}
	for _, tool := range tools {
		if mt := tool.(*memoryTool); mt.writes {
			run, name := mt.run, mt.name
			mt.run = func(ctx context.Context, args map[string]any) (any, error) {
				if err := m.rejectSharedWrite(ctx, name); err != nil {
					return nil, err
				}
				return run(ctx, args)
			}
		}
	}
	return tools
}

// saveFromArgs 按工具参数写入一条记录；replaces 非空时取代该记录（memory_replace）。
func (m *Memory) saveFromArgs(ctx context.Context, args map[string]any, replaces string) (Record, error) {
	content, _ := args["content"].(string)
	kind, _ := args["kind"].(string)
	pinned, _ := args["pinned"].(bool)
	importance := 0.5
	if v, ok := args["importance"]; ok {
		importance = number(v)
	}
	r := Record{ID: uuid.NewString(), Kind: Kind(kind), Content: content, Importance: importance, Pinned: pinned}
	if err := m.checkRecallable(r); err != nil {
		return Record{}, err
	}
	scope, err := m.saveScope(ctx)
	if err != nil {
		return Record{}, err
	}
	return m.remember(ctx, r, scope, replaces)
}

// readTurn 返回本次工具调用所属的轮次绑定；没有绑定但 context 里有共享授权时按当前命名空间现生成。
func (m *Memory) readTurn(ctx context.Context) (TurnMemory, bool, error) {
	if t, ok := TurnFrom(ctx); ok {
		return t, true, nil
	}
	if len(sharedFrom(ctx)) == 0 {
		return TurnMemory{}, false, nil
	}
	t, err := m.Turn(ctx)
	return t, err == nil, err
}

// rejectSharedWrite 在轮次读过共享命名空间时拒绝模型改写长期记忆：共享记录的 ID 与写命名空间互相独立，
// 模型据此调用 memory_forget、memory_replace 可能误改同 ID 的私有记录，memory_save 则可能把共享内容抄进写命名空间。
// 判定取持久化的读集与 context 中的授权两者之一，授权被撤销后不放松。
func (m *Memory) rejectSharedWrite(ctx context.Context, tool string) error {
	t, ok, err := m.readTurn(ctx)
	if err != nil {
		return err
	}
	if (ok && len(t.Read) > 1) || len(sharedFrom(ctx)) > 0 {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "本轮含共享记忆，模型不得通过 %s 改写长期记忆", tool)
	}
	sticky, err := m.sessionReadsSharedNow(ctx)
	if err != nil {
		return err
	}
	if sticky {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "本会话读过共享记忆，模型不得通过 %s 改写长期记忆", tool)
	}
	return nil
}

// sessionReadsSharedNow 判断 ctx 所属会话是否出现过含共享读的轮次（会话粘滞，与抽取共用 sessionReadsShared）。
// 委派成员连同委派方的会话一起判断，否则模型可经交接绕过限制。
// 图的前序节点与同一节点内先前的 Agent 读过同样算；此外没有会话标识或没有配置 Sessions 时无从判断，按否处理；会话尚不存在同样按否；读取失败时返回错误，写工具随之被拒（宁拒勿放）。
func (m *Memory) sessionReadsSharedNow(ctx context.Context) (bool, error) {
	return m.anyReadsShared(ctx, append(execscope.ParentSessions(ctx), execscope.SessionID(ctx)))
}

// anyReadsShared 判断所在图的前序节点、本节点（或本次运行）内先前的 Agent 或会话 ids 是否读过共享命名空间。
func (m *Memory) anyReadsShared(ctx context.Context, ids []string) (bool, error) {
	if slices.Contains(execscope.CurrentTaint(ctx), execscope.SharedMemoryTaint) {
		return true, nil
	}
	if m.cfg.Sessions == nil {
		return false, nil
	}
	for _, id := range ids {
		if id == "" {
			continue
		}
		events, err := m.cfg.Sessions.Read(ctx, id, 0)
		if errors.Is(err, session.ErrSessionNotFound) {
			continue
		}
		if err != nil {
			return false, err
		}
		if shared, err := sessionReadsShared(events, math.MaxInt64); shared || err != nil {
			return shared, err
		}
	}
	return false, nil
}

// mergeSharedSearch 把共享命名空间的检索结果并入 memory_search 的记忆列表：按得分合并后截到 K 条，
// 共享项带 namespace 与 shared 标记且不含 id；没有共享读集时原样返回。
func (m *Memory) mergeSharedSearch(ctx context.Context, q Query, own []map[string]any) ([]map[string]any, error) {
	t, ok, err := m.readTurn(ctx)
	if err != nil || !ok {
		return own, err
	}
	shared, err := m.recallShared(ctx, t, q)
	if err != nil || len(shared) == 0 {
		return own, err
	}
	merged := own
	for _, sh := range shared {
		for _, r := range sh.found {
			r.Pinned, r.Sources = false, nil
			it := searchItem(r.Record, r.Score)
			delete(it, "id")
			it["namespace"] = sh.ns
			it["shared"] = true
			merged = append(merged, it)
		}
	}
	slices.SortStableFunc(merged, func(a, b map[string]any) int { return cmp.Compare(number(b["score"]), number(a["score"])) })
	if k := m.recallK(q); len(merged) > k {
		merged = merged[:k]
	}
	return merged, nil
}

func searchItem(r Record, score float64) map[string]any {
	item := map[string]any{"id": r.ID, "kind": r.Kind, "content": r.Content, "valid_from": r.ValidFrom.Format(time.DateTime), "score": score}
	if !r.Occurred.IsZero() {
		item["occurred"] = occurredText(r.Occurred)
	}
	return item
}

// checkRecallable 拒绝模型写入的、按当前 RecallRunes 放不进召回块或单条 memory_search 结果的正文：
// 这样的记录模型永远读不到。召回行按未钉住的类别标签计算（钉住后标签更短），分数按编码最长的值计算，事件时间按最长的展示计算（替换时可能继承到）。
func (m *Memory) checkRecallable(r Record) error {
	r.Pinned, r.Occurred = false, longestOccurred
	if r.Kind == "" {
		r.Kind = KindFact
	}
	b, err := json.Marshal(searchItem(r, -math.MaxFloat64))
	if err != nil {
		return err
	}
	over := max(utf8.RuneCountInString(recordItem(nil, "", r).line)-(m.cfg.RecallRunes-recallHeaderRunes), utf8.RuneCount(b)-m.cfg.RecallRunes)
	if over > 0 {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "记忆正文 %d 个字符，超出召回上限 %d 个字符，写入后无法被检索到；请缩短或拆成多条", utf8.RuneCountInString(r.Content), over)
	}
	return nil
}

type memoryTool struct {
	name, desc, schema string
	writes             bool
	run                func(context.Context, map[string]any) (any, error)
}

// DurableCallPolicy implements tools.DurableCallPolicyProvider: tools that
// write memory run at most once, because rerunning after a crash would write
// the record again; memory_search keeps the Dispatcher default.
func (t *memoryTool) DurableCallPolicy(map[string]any) (durable.OperationPolicy, bool) {
	if !t.writes {
		return durable.OperationPolicy{}, false
	}
	return durable.OperationPolicy{MaxAttempts: 1}, true
}

// Descriptor implements interfaces.DescribedTool: memory_search reads, and its
// results are untrusted like default memory recall.
func (t *memoryTool) Descriptor() interfaces.ToolMetadata {
	return interfaces.ToolMetadata{ReadOnly: !t.writes, UntrustedOutput: !t.writes}
}

func (t *memoryTool) Name() string        { return t.name }
func (t *memoryTool) Description() string { return t.desc }
func (t *memoryTool) ArgsSchema() string  { return t.schema }
func (t *memoryTool) Invoke(ctx context.Context, in *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	if in == nil || in.Args == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "%s 需要参数", t.name)
	}
	result, err := t.run(ctx, in.Args)
	if err != nil {
		return nil, err
	}
	b, err := json.Marshal(result)
	if err != nil {
		return nil, err
	}
	return &interfaces.ToolOutput{Success: true, Result: string(b)}, nil
}

func number(v any) float64 {
	switch n := v.(type) {
	case int64:
		return float64(n)
	case int:
		return float64(n)
	case float64:
		return n
	}
	return 0
}

// saveScope 是 memory_save 写入的作用域：本轮绑定的作用域，使轮次开始后发生的 Purge 不会收到这一轮的保存。
// G0 记录的绑定没有作用域，只在命名空间从未清空时等同于当前作用域；没有绑定时写入当前作用域（返回空）。
func (m *Memory) saveScope(ctx context.Context) (string, error) {
	t, ok := TurnFrom(ctx)
	if !ok {
		return "", nil
	}
	if t.Scope != "" {
		return t.Scope, nil
	}
	ns, err := requireNamespace(ctx)
	if err != nil {
		return "", err
	}
	meta, err := m.loadMeta(ctx, ns)
	if err != nil {
		return "", err
	}
	if meta.Purges > 0 {
		return "", errScopeChanged
	}
	return meta.Current, nil
}
