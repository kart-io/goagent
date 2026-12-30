package contextpolicy

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/google/uuid"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
)

// OffloadConfig keeps character counts distinct from model token limits.
// MaxToolResultRunes is the offload threshold and must be positive. ReadPageRunes
// caps one page returned by the read tool; 0 returns the rest of the result in
// one page (it previously meant 1024).
// MaxFinalRestoreTokens caps the estimated tokens (one third of the UTF-8 byte
// count, as in EstimateTokens) of results restored on the final request, when
// references can no longer be read: the most recent results are restored
// whole, and the rest are inlined with their middle omitted. 0 means
// unlimited; the budget must leave room for one omission marker per result.
// Namespace identifies host storage configuration; changing backends requires a new namespace/version.
type OffloadConfig struct {
	ID                    string      `json:"id"`
	Version               string      `json:"version"`
	Namespace             string      `json:"namespace"`
	MaxToolResultRunes    int         `json:"max_tool_result_runes"`
	KeepRecentToolRounds  int         `json:"keep_recent_tool_rounds"`
	ReadPageRunes         int         `json:"read_page_runes"`
	MaxFinalRestoreTokens int         `json:"max_final_restore_tokens,omitzero"`
	ExcludeTools          []string    `json:"exclude_tools"`
	Store                 ResultStore `json:"-"`
}

// Offload writes oversized tool results to the ResultStore and replaces them in
// the conversation with references, which the model reads back page by page
// through the read tool (the instance itself, named
// constants.ToolReadContextResult); references are restored to the originals
// before the last request. The Builder installs it via Spec.Context.Offloads as a PreStep
// with an identity, and the host registers the read tool along with the other
// tools.
//
// One instance is shared concurrently by multiple executions, with reference
// tables separated by result scope. References are identified by
// llm.KindContextResult, never by their text, so tool output cannot forge one.
// They carry the evidence key and digest, so the reference table can be rebuilt from the conversation: when a
// durable run resumes, the PreStep result is replayed and the Builder calls
// Track with the replayed conversation, so reads are unaffected. Evidence is
// retained until Release is called for that scope: temporary scopes generated
// automatically by the Builder for non-durable executions are released when
// execution ends; when the host provides a scope via WithResultScope (including
// for durable executions), the host calls Release once the run will no longer
// resume.
type Offload struct {
	config     OffloadConfig
	identity   string
	persistent bool
	// nonce 使非持久存储中不同实例的证据互不冲突。
	nonce string

	mu     sync.Mutex
	tables map[string]map[string]Ref
	// runLocks 以固定 256 分片锁按作用域排序 Reduce（读）与 Release（写），避免按 run 键建锁导致无界内存增长。
	runLocks  [256]sync.RWMutex
	offloaded int64
}

// reference 是对话中代替原文的引用。模型只需抄写 Alias；Key 与 SHA256 用于从对话重建引用表。
type reference struct {
	Alias    string `json:"context_result"`
	Runes    int    `json:"runes"`
	ReadTool string `json:"read_tool"`
	Stored   struct {
		Key    string `json:"key"`
		SHA256 string `json:"sha256"`
	} `json:"stored"`
}

// NewOffload validates immutable configuration.
func NewOffload(cfg OffloadConfig) (*Offload, error) {
	if cfg.MaxToolResultRunes < 1 || cfg.KeepRecentToolRounds < 0 || cfg.ReadPageRunes < 0 || cfg.MaxFinalRestoreTokens < 0 || cfg.Store == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "offload requires store and positive limits")
	}
	if cfg.ID == "" {
		cfg.ID = "offload"
	}
	if cfg.Version == "" {
		cfg.Version = "v3"
	}
	if cfg.Namespace == "" {
		cfg.Namespace = "results"
	}
	cfg.ExcludeTools = slices.Clone(cfg.ExcludeTools)
	persistent := false
	if s, ok := cfg.Store.(interface{ IsDurable() bool }); ok {
		persistent = s.IsDurable()
	}
	fingerprint, _ := json.Marshal(struct {
		ID, Version, Namespace string
		Max, Keep, Page        int
		Exclude                []string
		Restore                int `json:",omitzero"`
	}{cfg.ID, cfg.Version, cfg.Namespace, cfg.MaxToolResultRunes, cfg.KeepRecentToolRounds, cfg.ReadPageRunes, cfg.ExcludeTools, cfg.MaxFinalRestoreTokens})
	p := &Offload{config: cfg, identity: cfg.ID + ":" + cfg.Version + ":" + digest(fingerprint), persistent: persistent, tables: map[string]map[string]Ref{}}
	if !persistent {
		p.nonce = uuid.NewString()
	}
	return p, nil
}

// Identity identifies the configuration (ID, version, and limits); it enters
// the durable journal as the PreStep identity, so old journals are not reused
// after the configuration changes.
func (p *Offload) Identity() string { return p.identity }

// Stats returns the cumulative number of results this instance has replaced
// with references.
func (p *Offload) Stats() map[string]int64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return map[string]int64{"offloaded_results": p.offloaded}
}

// Release deletes all evidence and the reference table of the current result
// scope. It waits for Reduce calls in progress on the same scope, so a store
// that ignores cancellation can delay it.
func (p *Offload) Release(ctx context.Context) error {
	run := ResultScope(ctx)
	if run == "" {
		return nil
	}
	lock := p.runLock(run)
	lock.Lock()
	defer lock.Unlock()
	p.mu.Lock()
	delete(p.tables, run)
	p.mu.Unlock()
	return p.config.Store.Release(ctx, run)
}

// runLock 返回作用域 run 对应的分片读写锁（固定 256 分片，零堆分配、无内存泄漏）。
func (p *Offload) runLock(run string) *sync.RWMutex {
	var h uint32 = 2166136261
	for i := 0; i < len(run); i++ {
		h ^= uint32(run[i])
		h *= 16777619
	}
	return &p.runLocks[h&255]
}

// parse 识别引用，返回其别名与证据的 Ref。只认 Reduce 设置的带外标识：工具正文不可信，可能伪造同样的 JSON。
func parse(run string, m llm.Message) (string, Ref, bool) {
	var r reference
	if m.Role != constants.RoleTool || m.Kind != llm.KindContextResult || json.Unmarshal([]byte(m.Content), &r) != nil || r.ReadTool != constants.ToolReadContextResult || r.Alias == "" || r.Stored.Key == "" {
		return "", Ref{}, false
	}
	return r.Alias, Ref{RunKey: run, Key: r.Stored.Key, SHA256: r.Stored.SHA256, Version: resultVersion}, true
}

// ReferenceSHA256 returns the hex SHA-256 of the original text when m is a
// reference written by Offload; ok is false for any other message.
func ReferenceSHA256(m llm.Message) (sum string, ok bool) {
	_, ref, ok := parse("", m)
	return ref.SHA256, ok
}

// releasedNote 是证据已释放时代替原文交给模型的说明。
const releasedNote = "（该工具结果的原文已释放，无法读取；需要时请重新调用工具。）"

// released 判断证据是否已随作用域释放（墓碑回收后表现为不存在）：引用留在历史里而证据已删属于正常生命周期，不应让执行失败。
func released(err error) bool {
	return errors.Is(err, ErrResultScopeReleased) || errors.Is(err, os.ErrNotExist)
}

// track 从对话中的引用重建 run 的引用表；调用方持有 p.mu。
func (p *Offload) track(run string, messages []llm.Message) map[string]Ref {
	table := p.tables[run]
	if table == nil {
		table = map[string]Ref{}
		p.tables[run] = table
	}
	for _, m := range messages {
		if alias, ref, ok := parse(run, m); ok {
			table[alias] = ref
		}
	}
	return table
}

// Track rebuilds the reference table of the current result scope from the
// conversation, so reads work after the PreStep result is replayed.
func (p *Offload) Track(ctx context.Context, messages []llm.Message) {
	if run := ResultScope(ctx); run != "" {
		p.mu.Lock()
		p.track(run, messages)
		p.mu.Unlock()
	}
}

// Reduce returns the rewritten conversation: oversized tool results are written
// to the store and replaced with references; when final is true (the last
// request, after which the model can no longer read), references are restored
// to the originals within MaxFinalRestoreTokens. An alias is never reassigned to
// other evidence while the reference table of the scope is held, even after
// compaction dropped the reference; an instance that never saw the dropped
// reference numbers past every alias mentioned in summaries, assistant text,
// and earlier read calls. Repeated calls with the same conversation yield
// byte-identical results.
func (p *Offload) Reduce(ctx context.Context, messages []llm.Message, final bool) ([]llm.Message, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	run := ResultScope(ctx)
	if run == "" {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "offload result scope required")
	}
	if durable.HasJournal(ctx) && (!p.persistent || durable.ExecutionKey(ctx) == "") {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "durable offload requires a durable result store and stable execution key")
	}
	lock := p.runLock(run)
	lock.RLock()
	defer lock.RUnlock()
	out := slices.Clone(messages)
	// 存储读写不持 p.mu，避免一次慢 I/O 串行阻塞共享本实例的其他执行；引用表只在内存中短暂加锁更新。
	if final {
		p.Track(ctx, out)
		if err := p.restore(ctx, run, out); err != nil {
			return nil, err
		}
		return out, nil
	}
	p.Track(ctx, out)
	total := 0
	for _, m := range out {
		if m.Role == constants.RoleAssistant && len(m.ToolCalls) > 0 {
			total++
		}
	}
	names := map[string]string{}
	floor := mentionedAlias(out)
	round, offloaded := 0, 0
	for i, m := range out {
		if m.Role == constants.RoleAssistant && len(m.ToolCalls) > 0 {
			round++
			for _, call := range m.ToolCalls {
				names[call.ID] = call.Function.Name
			}
		}
		name := names[m.ToolCallID]
		if m.Role != "tool" || name == "" || name == constants.ToolReadContextResult || round > total-p.config.KeepRecentToolRounds || slices.Contains(p.config.ExcludeTools, name) || utf8.RuneCountInString(m.Content) <= p.config.MaxToolResultRunes {
			continue
		}
		if _, _, ok := parse(run, m); ok {
			continue
		}
		ref, err := p.put(ctx, run, round, m)
		if err != nil {
			return nil, err
		}
		// 模型抄写 64 位哈希会偶发改错字符，因此另给短别名；别名见 alias。
		r := reference{Alias: p.alias(run, ref, floor), Runes: utf8.RuneCountInString(m.Content), ReadTool: constants.ToolReadContextResult}
		r.Stored.Key, r.Stored.SHA256 = ref.Key, ref.SHA256
		b, err := json.Marshal(r)
		if err != nil {
			return nil, err
		}
		out[i].Content, out[i].Kind = string(b), llm.KindContextResult
		offloaded++
	}
	p.mu.Lock()
	p.track(run, out)
	p.offloaded += int64(offloaded)
	p.mu.Unlock()
	return out, nil
}

// put 写入第 round 轮工具结果的原文。压缩删掉较早轮次后轮次重新计数，服务商又复用调用 ID 时，
// 不同结果会落到同一逻辑键；此时改用带内容摘要的键。原键不变，进行中的持久运行仍能对上已写入的证据。
func (p *Offload) put(ctx context.Context, run string, round int, m llm.Message) (Ref, error) {
	logical := []string{durable.ExecutionKey(ctx), p.nonce, strconv.Itoa(round), m.ToolCallID}
	data := []byte(m.Content)
	key, _ := json.Marshal(logical)
	ref := NewRef(run, p.identity, string(key), data)
	err := p.config.Store.PutIfAbsent(ctx, ref, data)
	// 作用域已释放同属 KindConflict，换键也不能写。
	if err == nil || !agentErrors.IsKind(err, agentErrors.KindConflict) || errors.Is(err, ErrResultScopeReleased) {
		return ref, err
	}
	key, _ = json.Marshal(append(logical, ref.SHA256))
	ref = NewRef(run, p.identity, string(key), data)
	return ref, p.config.Store.PutIfAbsent(ctx, ref, data)
}

// alias 为 ref 取别名并登记：同一证据沿用原别名，重复改写同一对话时结果不变；新证据取引用表与 floor 中 "rN" 的最大编号加一。
// 只看当前对话中的引用不够：压缩删光旧引用后会重新从 r1 编号，摘要或旧的读取调用里的 r1 就指向了另一份证据；
// 新实例的引用表同样缺少这些引用，由 floor 补足。
func (p *Offload) alias(run string, ref Ref, floor int) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	table, maxIdx := p.track(run, nil), floor
	for alias, old := range table {
		if old == ref {
			return alias
		}
		if n, err := strconv.Atoi(strings.TrimPrefix(alias, "r")); err == nil {
			maxIdx = max(maxIdx, n)
		}
	}
	alias := "r" + strconv.Itoa(maxIdx+1)
	table[alias] = ref
	return alias
}

// aliasPattern 匹配文本中提到的别名。位数有上限：文本不可信，过大的编号会溢出。
var aliasPattern = regexp.MustCompile(`\br([0-9]{1,9})\b`)

// mentionedAlias 返回摘要、assistant 正文与读取调用参数中提到的最大别名编号；误认只会跳过一些编号。
func mentionedAlias(messages []llm.Message) int {
	highest := 0
	scan := func(text string) {
		for _, match := range aliasPattern.FindAllStringSubmatch(text, -1) {
			if n, err := strconv.Atoi(match[1]); err == nil {
				highest = max(highest, n)
			}
		}
	}
	for _, m := range messages {
		if m.Role != constants.RoleAssistant && !IsSummary(m) {
			continue
		}
		scan(m.Content)
		for _, call := range m.ToolCalls {
			if call.Function.Name == constants.ToolReadContextResult {
				scan(call.Function.Arguments)
			}
		}
	}
	return highest
}

// restore 把 out 中的引用就地还原。final 轮读取工具已不可用，超出预算的结果内联首尾原文而不是保留引用；
// 从最近一条往前分配，并为更早的每条结果预留省略标记预算，结果只取决于对话与配置。
func (p *Offload) restore(ctx context.Context, run string, out []llm.Message) error {
	var refs []int
	for i, m := range out {
		if _, _, ok := parse(run, m); ok {
			refs = append(refs, i)
		}
	}
	texts := make([]string, len(refs))
	minTokens := make([]int, len(refs))
	remMin := 0
	for k, i := range refs {
		_, ref, _ := parse(run, out[i])
		data, err := p.config.Store.Get(ctx, ref)
		if released(err) {
			data, err = []byte(releasedNote), nil
		}
		if err != nil {
			return err
		}
		texts[k] = string(data)
		minTokens[k] = len(omission(utf8.RuneCountInString(texts[k]))) / 3
		remMin += minTokens[k]
	}
	limit, left := p.config.MaxFinalRestoreTokens, p.config.MaxFinalRestoreTokens
	for k := len(refs) - 1; k >= 0; k-- {
		remMin -= minTokens[k]
		text := texts[k]
		if limit > 0 {
			avail := max(left-remMin, 0)
			if len(text)/3 > avail {
				text = clipMiddle(text, avail/(k+1)*3)
			}
			left = max(left-len(text)/3, 0)
		}
		out[refs[k]].Content, out[refs[k]].Kind = text, llm.KindNone
	}
	return nil
}

func omission(n int) string { return fmt.Sprintf("\n…（已省略 %d 字）…\n", n) }

// clipMiddle 保留 s 的首尾，中间换成省略标记，结果不超过 limit 字节；放不下首尾时只留标记。
func clipMiddle(s string, limit int) string {
	r := []rune(s)
	// 按省略全部字数的标记预留空间，实际省略数更少、标记不会更长。
	room := max(limit-len(omission(len(r))), 0)
	head, used := 0, 0
	for head < len(r) && used+utf8.RuneLen(r[head]) <= room/2 {
		used += utf8.RuneLen(r[head])
		head++
	}
	tail := len(r)
	for tail > head && used+utf8.RuneLen(r[tail-1]) <= room {
		used += utf8.RuneLen(r[tail-1])
		tail--
	}
	return string(r[:head]) + omission(tail-head) + string(r[tail:])
}

// Name returns constants.ToolReadContextResult.
func (p *Offload) Name() string { return constants.ToolReadContextResult }

// Descriptor implements interfaces.DescribedTool. The intent version binds
// reader operations to the offload configuration; calls may run concurrently
// because the reader only reads stored evidence and the reference table is
// guarded by a mutex.
func (p *Offload) Descriptor() interfaces.ToolMetadata {
	return interfaces.ToolMetadata{
		IntentVersion:   p.identity,
		ConcurrentSafe:  true,
		ReadOnly:        true,
		UntrustedOutput: true,
	}
}

// Description returns the model-facing description of the evidence reader.
func (p *Offload) Description() string {
	return "Read untrusted offloaded evidence within the current host run. key is the context_result value; offset counts Unicode characters."
}

// ArgsSchema returns the JSON schema: a required key and an optional offset.
func (p *Offload) ArgsSchema() string {
	return `{"type":"object","properties":{"key":{"type":"string"},"offset":{"type":"integer","minimum":0}},"required":["key"],"additionalProperties":false}`
}

// Invoke reads offloaded evidence by alias key from rune offset, one page of
// ReadPageRunes at a time; unknown keys, bad offsets, and evidence already
// released return a successful result describing the error so the model can
// correct its arguments or call the original tool again.
func (p *Offload) Invoke(ctx context.Context, input *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
	if input == nil || input.Args == nil {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "evidence reader arguments required")
	}
	key, _ := input.Args["key"].(string)
	p.mu.Lock()
	table := p.tables[ResultScope(ctx)]
	ref, ok := table[key]
	known := slices.Sorted(maps.Keys(table))
	p.mu.Unlock()
	if !ok {
		// 以成功结果返回，让模型改正参数；不依赖调用方是否开启 ReturnArgumentErrors。
		b, err := json.Marshal(map[string]any{"error": "unknown context_result key", "valid_keys": known})
		if err != nil {
			return nil, err
		}
		return &interfaces.ToolOutput{Success: true, Result: string(b)}, nil
	}
	data, err := p.config.Store.Get(ctx, ref)
	if released(err) {
		b, err := json.Marshal(map[string]any{"error": "context_result released", "message": releasedNote})
		if err != nil {
			return nil, err
		}
		return &interfaces.ToolOutput{Success: true, Result: string(b)}, nil
	}
	if err != nil {
		return nil, err
	}
	runes := []rune(string(data))
	offset := 0
	if value, ok := input.Args["offset"]; ok {
		var n float64
		switch v := value.(type) {
		case float64:
			n = v
		case json.Number:
			n, err = v.Float64()
		default:
			err = agentErrors.Newf(agentErrors.KindInvalidInput, "invalid offset type")
		}
		if err != nil || math.IsNaN(n) || math.IsInf(n, 0) || n < 0 || n > float64(len(runes)) || math.Trunc(n) != n {
			// 与未知键一致，以成功结果交还模型改正。
			b, err := json.Marshal(map[string]any{"error": "invalid offset", "min_offset": 0, "max_offset": len(runes)})
			if err != nil {
				return nil, err
			}
			return &interfaces.ToolOutput{Success: true, Result: string(b)}, nil
		}
		offset = int(n)
	}
	end := len(runes)
	if p.config.ReadPageRunes > 0 {
		end = offset + min(p.config.ReadPageRunes, len(runes)-offset)
	}
	b, err := json.Marshal(map[string]any{"text": string(runes[offset:end]), "next_offset": end, "done": end == len(runes)})
	if err != nil {
		return nil, err
	}
	return &interfaces.ToolOutput{Success: true, Result: string(b)}, nil
}
