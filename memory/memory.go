package memory

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"strings"
	"sync/atomic"
	"time"
	"unicode"

	"github.com/google/uuid"
	"golang.org/x/sync/singleflight"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
)

// Weights 是召回打分 α·相关性 + β·新近性 + γ·重要性 的系数（Generative Agents）。
type Weights struct {
	Relevance  float64 `json:"relevance"`
	Recency    float64 `json:"recency"`
	Importance float64 `json:"importance"`
}

// Retention 是删除策略。衰减只影响召回排序；删除只发生在 TTL 到期、超出容量与失效后超过保留期。
type Retention struct {
	// TTL 按类别给出记录的存活时间（从创建起），未列出的类别不过期。
	TTL map[Kind]time.Duration `json:"ttl"`
	// MaxRecords 是每个命名空间未钉住的有效记录上限，超出时淘汰得分最低的；0 表示不限。
	MaxRecords int `json:"max_records"`
	// InvalidRetention 是失效记录的保留期，默认 30 天。
	InvalidRetention time.Duration `json:"invalid_retention"`
}

// ContextLayout limits the space available to pinned records during snapshot selection.
type ContextLayout struct {
	// CoreRunes caps complete pinned lines including separators. Zero excludes all pinned records.
	CoreRunes int `json:"core_runes"`
}

// Config 配置长期记忆。Durable 必填：记录、图谱与抽取任务都存于其中。
// Index 与 Embedder 同时提供时启用向量召回，否则只按文本重合召回；Model 与 Sessions 同时提供时 Worker 才能抽取。
type Config struct {
	// Background enables durable admission and retries for maintenance work.
	Background *BackgroundConfig `json:"-"`
	// Durable 是记忆数据的持久存储，须同时实现 durable.Scoped（作用域用于 Purge 的整体删除）。
	Durable durable.Store `json:"-"`
	// MaxStateBytes 是一个命名空间的数据（state）解压后的上限，默认 8 MiB；删除类操作不受限制。存储设置不进入 Identity。
	MaxStateBytes int `json:"-"`
	// StateCacheBytes 是进程内 state 解码缓存的容量，按估计的堆占用（解压后字节数的 2.5 倍）计，默认 64 MiB；负数关闭缓存。
	StateCacheBytes int `json:"-"`
	// EraseWithin 是遗忘或删除之后、旧内容从基础快照中物理擦除的时限，默认 5 分钟（增量提交第 6 节）。
	EraseWithin time.Duration `json:"-"`
	// OnErase 在 Forget、Rewound 提交之后与 Purge 的旧作用域清理时调用，清除依据这些记忆生成的派生副本（如模型缓存）；
	// 失败时由维护在 EraseWithin 内重做。为 nil 时不擦除。
	OnErase EraseFunc `json:"-"`
	// RollbackWindow 大于 0 时开启删除日志：遗忘与 Purge 先记入日志，数据回滚之后宿主据此重放删除；Prune 删除超过窗口的条目。
	// 默认 0（关闭），此时数据回滚不能保证删除承诺。
	RollbackWindow time.Duration `json:"-"`
	// RetireGrace 是 Purge 后旧作用域留在 retiring 中的时长，默认 10 分钟：到期时再清理一次索引，清掉提交后才写入的迟到向量。
	// 须大于 Index 单次写入的超时与重试时间之和。
	RetireGrace time.Duration `json:"-"`
	// ReindexEvery 是维护（Maintain）每隔多少轮对有登记的命名空间执行一次 Reindex(false)，默认 30。
	ReindexEvery int                 `json:"-"`
	Index        Index               `json:"-"`
	Embedder     llm.EmbeddingClient `json:"-"`
	// EmbedModel 标识嵌入模型，其摘要是索引键的一部分；改变后用 Reindex 重建索引。
	EmbedModel string        `json:"embed_model"`
	Model      llm.Client    `json:"-"`
	Sessions   session.Store `json:"-"`
	// Graph 为真时同时抽取实体与关系（时序知识图谱），召回时取距种子实体 GraphHops 跳内的关系，按 PageRank 取至多 GraphRelations 条。
	Graph          bool `json:"-"`
	GraphHops      int  `json:"graph_hops"`
	GraphRelations int  `json:"graph_relations"`
	// Communities 为真时 Worker 在每个任务后划分社区并为变化的社区写摘要（每个变化的社区一次模型调用），
	// 召回时附上至多 GraphCommunities 个相关社区的摘要。需要 Graph。
	Communities      bool `json:"communities"`
	GraphCommunities int  `json:"graph_communities"`
	// Instructions 是对抽取的补充要求，如需要记住或不得记住的内容。它排在抽取提示词之后，
	// 其中的语言要求或其他语言的记忆示例可能盖过“沿用对话原文语言”的规则。
	Instructions string `json:"instructions"`
	// TrackAccess 为真时记录召回的访问时间：召回后异步批量写入，失败忽略；新近性与容量淘汰按最近访问计。
	// 默认关闭，此时新近性按创建时间计，召回不产生写入。
	TrackAccess bool `json:"track_access,omitzero"`

	RecallK int `json:"recall_k"`
	// RecallRunes 是整个召回块的字符上限，含块头（约 60 个字符）与换行；小于块头时召回块总为空。
	// memory_search 的结果也受它限制：各条目 JSON 编码后的字符数合计不超过此值，外层结构不计入。
	RecallRunes int `json:"recall_runes"`
	// ContextLayout optionally limits pinned records within RecallRunes.
	ContextLayout       *ContextLayout `json:"context_layout,omitempty"`
	Weights             Weights        `json:"weights"`
	HalfLife            time.Duration  `json:"half_life"`
	ReconcileCandidates int            `json:"reconcile_candidates"`
	ReflectionThreshold float64        `json:"reflection_threshold"`
	JobAttempts         int            `json:"job_attempts"`
	Retention           Retention      `json:"retention"`

	// Now 是时钟，nil 时用 time.Now；评测与回放注入固定时间，使新近性不随运行耗时变化。不进入 Identity。
	// 对话时间（抽取提示中的日期、记录的 ValidFrom、关系的生效时间）取会话事件的 Time，不受它控制，只在事件缺少时间时回退到它。
	Now func() time.Time `json:"-"`
}

// Memory 是一个长期记忆实例，可被多个 Agent 与会话并发共享；读写按上下文中的命名空间隔离。
type Memory struct {
	cfg      Config
	identity string
	now      func() time.Time
	cache    *stateCache
	// modelTag 是 EmbedModel 的摘要，写入索引键。
	modelTag string
	// decodes 合并同一提交的并发解码（G1 建议 8）。
	decodes singleflight.Group
	// commitTimeout 是一次提交的时间上限（constants.MemoryCommitTimeout），测试可以调小。
	commitTimeout time.Duration
	// 压缩的触发条件（增量提交 4.1），测试可以调小。
	overlaySoft, overlayHard, overlayItems int
	// baseShare：覆盖层达到基础快照解压后大小的 1/baseShare 时压缩；0 表示不按比例压缩。
	baseShare   int
	eraseWithin time.Duration
	// compactErrors 计数提交成功之后失败的压缩；compactions 计数成功切换的基础快照。
	compactErrors, compactions atomic.Int64
	// eraseErrors 计数提交之后失败的擦除（已交给维护重做）。
	eraseErrors atomic.Int64
	// droppedJobs 计数没有处理就丢弃的任务（跨越 Purge、没有作用域、state 超限或登记后发生了遗忘）。
	droppedJobs atomic.Int64
	// sharedReadErrors 计数召回时因读取失败被丢弃的共享命名空间（写命名空间读取失败不计，整体失败）。
	sharedReadErrors atomic.Int64
	// maintenance 计数 Maintain 的轮次，用于每 ReindexEvery 轮的定期维护。
	maintenance atomic.Int64
	access      accessBatcher
}

// New 校验并补齐配置。
//
// 不运行 Worker（Run 或 ProcessPending）的部署必须运行 RunMaintenance（或定期调用 Maintain）：
// 否则 Purge 中断后的旧作用域与 Forget 之后残留的向量不会被清理。
func New(cfg Config) (*Memory, error) {
	if err := cfg.Background.validate(); err != nil {
		return nil, err
	}
	if cfg.Background != nil {
		b := *cfg.Background
		cfg.Background = &b
	}
	if cfg.Durable == nil || (cfg.Index == nil) != (cfg.Embedder == nil) || (cfg.Communities && !cfg.Graph) {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "长期记忆需要 Durable；Index 与 Embedder 须同时提供；Communities 需要 Graph")
	}
	if _, ok := cfg.Durable.(durable.Scoped); !ok {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "长期记忆的 Durable 须实现 durable.Scoped")
	}
	defaults := []struct {
		zero bool
		set  func()
	}{
		{cfg.RecallK <= 0, func() { cfg.RecallK = constants.DefaultMemoryRecallK }},
		{cfg.RecallRunes <= 0, func() { cfg.RecallRunes = constants.DefaultMemoryRecallRunes }},
		{cfg.Weights == (Weights{}), func() { cfg.Weights = Weights{Relevance: 0.6, Recency: 0.2, Importance: 0.2} }},
		{cfg.HalfLife <= 0, func() { cfg.HalfLife = constants.DefaultMemoryRecencyHalfLife }},
		{cfg.ReconcileCandidates <= 0, func() { cfg.ReconcileCandidates = constants.DefaultMemoryReconcileCandidates }},
		{cfg.ReflectionThreshold <= 0, func() { cfg.ReflectionThreshold = constants.DefaultMemoryReflectionThreshold }},
		{cfg.JobAttempts <= 0, func() { cfg.JobAttempts = constants.DefaultMemoryJobAttempts }},
		{cfg.Retention.InvalidRetention <= 0, func() { cfg.Retention.InvalidRetention = constants.DefaultMemoryInvalidRetention }},
		{cfg.GraphHops <= 0, func() { cfg.GraphHops = constants.DefaultMemoryGraphHops }},
		{cfg.GraphRelations <= 0, func() { cfg.GraphRelations = constants.DefaultMemoryGraphRelations }},
		{cfg.GraphCommunities <= 0, func() { cfg.GraphCommunities = constants.DefaultMemoryGraphCommunities }},
		{cfg.MaxStateBytes <= 0, func() { cfg.MaxStateBytes = constants.DefaultMemoryMaxStateBytes }},
		{cfg.StateCacheBytes == 0, func() { cfg.StateCacheBytes = constants.DefaultMemoryStateCacheBytes }},
		{cfg.EraseWithin <= 0, func() { cfg.EraseWithin = constants.DefaultMemoryEraseWithin }},
		{cfg.RetireGrace <= 0, func() { cfg.RetireGrace = constants.DefaultMemoryRetireGrace }},
		{cfg.ReindexEvery <= 0, func() { cfg.ReindexEvery = constants.DefaultMemoryReindexEvery }},
	}
	for _, d := range defaults {
		if d.zero {
			d.set()
		}
	}
	if cfg.ContextLayout != nil {
		layout := *cfg.ContextLayout
		if layout.CoreRunes < 0 || layout.CoreRunes > cfg.RecallRunes-recallHeaderRunes {
			return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "核心记忆额度 %d 超出召回块可用范围", layout.CoreRunes)
		}
		cfg.ContextLayout = &layout
	}
	// Purge 之后旧作用域只在 RetireGrace 内重复擦除，短于 EraseWithin 时擦除窗口会提前结束。
	if cfg.OnErase != nil && cfg.RetireGrace < cfg.EraseWithin {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "配置 OnErase 时 RetireGrace（%s）不得小于 EraseWithin（%s）", cfg.RetireGrace, cfg.EraseWithin)
	}
	cfg.RecallK = min(cfg.RecallK, constants.MaxMemoryRecallK)
	now := cfg.Now
	if now == nil {
		now = time.Now // wallclock: Config.Now 未注入时按文档回退系统时钟。
	}
	// 外层的 Graph 字段沿用 G0 的指纹形式：配置不变时 Identity 不变，已有的召回快照照常恢复。
	fingerprint, err := json.Marshal(struct {
		Config
		Graph bool
	}{cfg, cfg.Graph})
	if err != nil {
		return nil, err
	}
	return &Memory{
		cfg: cfg, identity: fmt.Sprintf("memory:%x", sha256.Sum256(fingerprint)), now: now,
		modelTag: modelTag(cfg.EmbedModel), cache: newStateCache(cfg.StateCacheBytes), commitTimeout: constants.MemoryCommitTimeout,
		overlaySoft: overlaySoftBytes, overlayHard: overlayHardBytes, overlayItems: overlayMaxItems, baseShare: baseShareDiv, eraseWithin: cfg.EraseWithin,
	}, nil
}

// CacheStats 返回 state 解码缓存的计数。
func (m *Memory) CacheStats() CacheStats {
	s, n := m.cache.snapshot()
	s.Bytes = n
	return s
}

// Identity 标识召回配置；写入召回快照，配置改变后旧快照恢复时召回为空。
func (m *Memory) Identity() string { return m.identity }

// sentinel 是包内控制流使用的哨兵错误，按值比较，不带 Kind。
type sentinel string

func (e sentinel) Error() string { return string(e) }

// isSentinel 沿错误链按身份查找 target。
func isSentinel(err, target error) bool {
	for err != nil {
		if err == target {
			return true
		}
		switch e := err.(type) {
		case interface{ Unwrap() []error }:
			for _, inner := range e.Unwrap() {
				if isSentinel(inner, target) {
					return true
				}
			}
			return false
		case interface{ Unwrap() error }:
			err = e.Unwrap()
		default:
			return false
		}
	}
	return false
}

// errNoChange 由修改函数返回，表示没有需要提交的修改：mutate 不提交，返回当前 state。
const errNoChange = sentinel("长期记忆没有需要提交的修改")

// conflict 返回 KindConflict 错误。
func conflict(format string, args ...any) error {
	return agentErrors.Newf(agentErrors.KindConflict, format, args...)
}

func notFound(id string) error {
	return agentErrors.Newf(agentErrors.KindNotFound, "长期记忆记录 %q 不存在", id)
}

// prepare 补齐记录的默认值并校验：ID 为空时生成，命名空间取 ns，生效时间默认为创建时间。
func (m *Memory) prepare(r Record, ns []string) (Record, error) {
	r.Namespace = ns
	if r.ID == "" {
		r.ID = uuid.NewString()
	}
	if r.Kind == "" {
		r.Kind = KindFact
	}
	if r.CreatedAt.IsZero() {
		r.CreatedAt = m.now()
	}
	if r.ValidFrom.IsZero() {
		r.ValidFrom = r.CreatedAt
	}
	r.Occurred = normalizeOccurred(r.Kind, r.Occurred)
	r.Keywords, r.Entities, r.Sources = slices.Clone(r.Keywords), slices.Clone(r.Entities), slices.Clone(r.Sources)
	r.MergedFrom, r.ReflectedFrom, r.Evidence = slices.Clone(r.MergedFrom), slices.Clone(r.ReflectedFrom), slices.Clone(r.Evidence)
	return r, r.validate()
}

// createRecord 在 tx 中新建记录，分配实例号，Revision 与 ContentRev 为 1；ID 已存在时不写入并返回 false。
func createRecord(t *tx, r Record) bool {
	if _, ok := t.Records.Get(r.ID); ok {
		return false
	}
	r.Incarnation, r.Revision, r.ContentRev = t.incarnation(), 1, 1
	t.Records.Put(r.ID, r)
	return true
}

// checkRefs 校验调用方给出的依赖引用：所指记录须在本命名空间内、版本与引用一致且未被擦除。已失效的记录可以引用。
func checkRefs(t *tx, r Record) error {
	for _, ref := range slices.Concat(r.MergedFrom, r.ReflectedFrom, r.evidenceRefs()) {
		if cur, ok := t.Records.Get(ref.ID); !ok || refOf(cur) != ref || erased(cur) {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "长期记忆记录 %q 引用的记录 %q 不存在、版本不符或已被擦除", r.ID, ref.ID)
		}
	}
	return nil
}

// Remember 写入一条新记录（命名空间取自上下文），返回补齐后的记录。ID 为空时生成；ID 已存在时返回 KindConflict，修改用 Update。
// 嵌入在锁外完成，向量在提交之后写入；作用域在嵌入期间改变（Purge）时重试一次，仍改变则返回 KindConflict。
// 返回 ErrMemoryCommitUnknown 时，用同一个 ID 重试：得到 KindConflict 说明上一次其实已经提交。
// ID 留空时每次调用生成新 ID，重试可能写出两条内容相同的记录；需要重试幂等时由调用方指定 ID。
func (m *Memory) Remember(ctx context.Context, r Record) (Record, error) {
	return m.remember(ctx, r, "", "")
}

// remember 写入作用域 expect；expect 为空时写入当前作用域，期间发生 Purge 则在新作用域重试一次。
// 指定的作用域已不是当前作用域时返回 errScopeChanged。replaces 非空时在同一提交中取代该有效记录：
// 旧记录以 superseded 失效、SupersededBy 指向新记录，新记录继承钉住（与整理阶段一致）；旧记录不存在返回 KindNotFound，已失效返回 KindConflict。
// 新记录没有写事件时间时继承旧记录写明的事件时间。
func (m *Memory) remember(ctx context.Context, r Record, expect, replaces string) (Record, error) {
	ns, err := requireNamespace(ctx)
	if err != nil {
		return Record{}, err
	}
	if r, err = m.prepare(r, ns); err != nil {
		return Record{}, err
	}
	scope := expect
	if scope == "" {
		meta, err := m.loadMeta(ctx, ns)
		if err != nil {
			return Record{}, err
		}
		scope = meta.Current
	}
	vec, err := m.embed(ctx, r.Content)
	if err != nil {
		return Record{}, err
	}
	var out, replaced Record
	write := func(t *tx) error {
		r := r
		if replaces != "" {
			old, ok := t.Records.Get(replaces)
			if !ok {
				return notFound(replaces)
			}
			if !old.Valid() {
				return conflict("长期记忆记录 %q 已失效，不能被取代", replaces)
			}
			r.Pinned = r.Pinned || old.Pinned
			// 只照抄写明的区间：回落出来的起点是旧记录被说起的时间，状态变更时不该带给新记录。
			if r.Occurred.IsZero() {
				r.Occurred = old.Occurred
			}
			replaced = old
		}
		// 判重先于引用校验：结果未知后用同一 ID 重试，要得到冲突而不是输入错误。
		if _, ok := t.Records.Get(r.ID); ok {
			return conflict("长期记忆记录 %q 已存在：修改用 Update", r.ID)
		}
		if err := checkRefs(t, r); err != nil {
			return err
		}
		createRecord(t, r)
		if replaces != "" {
			t.Records.Put(replaces, replaced.invalidated(r.CreatedAt, ReasonSuperseded, r.ID))
		}
		out, _ = t.Records.Get(r.ID)
		return nil
	}
	for attempt := 0; ; attempt++ {
		_, err = m.mutate(ctx, ns, scope, write)
		if !isSentinel(err, errScopeChanged) || expect != "" || attempt > 0 {
			break
		}
		meta, err := m.loadMeta(ctx, ns)
		if err != nil {
			return Record{}, err
		}
		scope = meta.Current
	}
	if err != nil {
		return Record{}, err
	}
	err = m.writeIndex(ctx, ns, scope, recordSpace, []indexKey{recordKey(out)}, [][]float32{vec})
	if replaces != "" {
		err = errors.Join(err, m.dropIndex(ctx, ns, scope, recordSpace, recordKey(replaced)))
	}
	return out, err
}

// Patch 是 Update 的修改项，nil 的字段不变。
type Patch struct {
	Content    *string
	Keywords   *[]string
	Entities   *[]string
	Importance *float64
	Pinned     *bool
	// Occurred replaces the event time without changing ContentRev. A start-only interval becomes a point on an episode or reflection.
	Occurred *Interval
}

// Update 修改一条有效记录：要求记录的 Revision 等于 expect，否则返回 KindConflict（并发修改或已失效）；记录不存在时返回 KindNotFound。
// Revision 加一；正文改变时 ContentRev 加一，在同一提交中级联重算（派生自旧正文的关系与名称来源删除），并在提交后重写向量。
// 按 expect 判重，结果未知时重试是幂等的。
func (m *Memory) Update(ctx context.Context, id string, expect int64, p Patch) (Record, error) {
	ns, err := requireNamespace(ctx)
	if err != nil {
		return Record{}, err
	}
	meta, err := m.loadMeta(ctx, ns)
	if err != nil {
		return Record{}, err
	}
	var vec []float32
	if p.Content != nil {
		if vec, err = m.embed(ctx, *p.Content); err != nil {
			return Record{}, err
		}
	}
	var out Record
	var changed bool
	var c cascaded
	now := m.now()
	_, err = m.mutate(ctx, ns, meta.Current, func(t *tx) error {
		c = cascaded{}
		r, ok := t.Records.Get(id)
		if !ok {
			return notFound(id)
		}
		if !r.Valid() || r.Revision != expect {
			return conflict("长期记忆记录 %q 已被修改或已失效（修订号 %d，期望 %d）", id, r.Revision, expect)
		}
		changed = p.Content != nil && *p.Content != r.Content
		if p.Content != nil {
			r.Content = *p.Content
		}
		if p.Keywords != nil {
			r.Keywords = slices.Clone(*p.Keywords)
		}
		if p.Entities != nil {
			r.Entities = slices.Clone(*p.Entities)
		}
		if p.Importance != nil {
			r.Importance = *p.Importance
		}
		if p.Pinned != nil {
			r.Pinned = *p.Pinned
		}
		if p.Occurred != nil {
			r.Occurred = normalizeOccurred(r.Kind, *p.Occurred)
		}
		r.Revision++
		if changed {
			r.ContentRev++
		}
		if err := r.validate(); err != nil {
			return err
		}
		t.Records.Put(id, r)
		out, _ = t.Records.Get(id)
		if changed {
			// 派生自旧正文的关系与名称来源不再成立（版本落后），由级联删除。
			c = m.cascadeTx(t, now)
		}
		return nil
	})
	if err != nil {
		return Record{}, err
	}
	if !changed {
		return out, nil
	}
	old := recordKey(out)
	old.ContentRev--
	return out, errors.Join(m.writeIndex(ctx, ns, meta.Current, recordSpace, []indexKey{recordKey(out)}, [][]float32{vec}),
		m.dropIndex(ctx, ns, meta.Current, recordSpace, old), m.indexAfter(ctx, ns, meta.Current, c))
}

// Get 返回当前命名空间中的一条记录（含失效记录）；不存在时返回 KindNotFound。
func (m *Memory) Get(ctx context.Context, id string) (Record, error) {
	ns, err := requireNamespace(ctx)
	if err != nil {
		return Record{}, err
	}
	_, s, err := m.read(ctx, ns)
	if err != nil {
		return Record{}, err
	}
	r, ok := s.Records[id]
	if !ok {
		return Record{}, notFound(id)
	}
	return recordKind.clone(r), nil
}

// Query 是一次召回。Text 为空时只按新近性与重要性排序。
type Query struct {
	Text  string
	K     int
	Kinds []Kind
	// Time keeps only records whose time intersects the window. A fact or skill with a start but no end counts as ongoing,
	// so it matches every later window; write To equal to From for a one-off. With a vector index the candidate pool is
	// widened but still bounded, so a record matched by similarity alone can be missed in a narrow window.
	Time *TimeFilter
}

// TimeBasis selects which time of a record a TimeFilter compares.
type TimeBasis string

const (
	// ByOccurred compares the event time, falling back to ValidFrom when Occurred is unknown.
	ByOccurred TimeBasis = "occurred"
	// ByLearned compares CreatedAt.
	ByLearned TimeBasis = "learned"
)

var timeBases = []TimeBasis{ByOccurred, ByLearned}

// TimeFilter selects records whose time intersects [From, To]. A zero From leaves the window open below and a zero To
// open above; they cannot both be zero.
type TimeFilter struct {
	Basis TimeBasis
	From  time.Time
	To    time.Time
}

func (f TimeFilter) validate() error {
	switch {
	case !slices.Contains(timeBases, f.Basis):
		return agentErrors.Newf(agentErrors.KindInvalidInput, "时间过滤的 Basis 无效：%q", f.Basis)
	case f.From.IsZero() && f.To.IsZero():
		return agentErrors.Newf(agentErrors.KindInvalidInput, "时间过滤的 From 与 To 至少给一个")
	case !f.To.IsZero() && f.To.Before(f.From):
		return agentErrors.Newf(agentErrors.KindInvalidInput, "时间过滤的 To 早于 From")
	}
	return nil
}

func (f TimeFilter) matches(r Record) bool {
	iv := Interval{From: r.CreatedAt, To: r.CreatedAt}
	if f.Basis == ByOccurred {
		iv = r.occurred()
	}
	if !f.To.IsZero() && iv.From.After(f.To) {
		return false
	}
	return f.From.IsZero() || iv.To.IsZero() || !iv.To.Before(f.From)
}

// Scored 是召回结果。
type Scored struct {
	Record
	Score     float64
	Relevance float64
}

// recallK 返回一次召回的条数。
func (m *Memory) recallK(q Query) int {
	k := q.K
	if k <= 0 {
		k = m.cfg.RecallK
	}
	return min(k, constants.MaxMemoryRecallK)
}

// recallView 是一轮召回读取的数据：一次 read 的结果，以及（TrackAccess 开启时）访问记录。
type recallView struct {
	scope  string
	v      view
	access map[string]accessEntry
}

func (m *Memory) readRecall(ctx context.Context, ns []string) (recallView, error) {
	scope, v, err := m.readView(ctx, ns)
	if err != nil {
		return recallView{}, err
	}
	rv := recallView{scope: scope, v: v}
	if m.cfg.TrackAccess {
		if rv.access, err = m.loadAccess(ctx, ns, scope); err != nil {
			return recallView{}, err
		}
	}
	return rv, nil
}

// Recall 在当前命名空间的有效记录中混合召回：向量相似度与文本重合取较大者为相关性，再与新近性、重要性加权。
// 查询文本含字符对（至少两个字母或数字）时，相关性为 0 的记录不返回。
// 只读；TrackAccess 开启时在返回后异步记录访问时间。
func (m *Memory) Recall(ctx context.Context, q Query) ([]Scored, error) {
	ns, err := requireNamespace(ctx)
	if err != nil {
		return nil, err
	}
	if q.Time != nil {
		if err := q.Time.validate(); err != nil {
			return nil, err
		}
	}
	out, scope, err := m.search(ctx, ns, q)
	if err != nil {
		return nil, err
	}
	m.touch(ns, scope, out)
	return out, nil
}

// search 是不登记访问的召回，另返回读取时的作用域。
func (m *Memory) search(ctx context.Context, ns []string, q Query) ([]Scored, string, error) {
	rv, err := m.readRecall(ctx, ns)
	if err != nil {
		return nil, "", err
	}
	vector, err := m.vectorHits(ctx, ns, rv.scope, rv.v.cur, q)
	if err != nil {
		return nil, "", err
	}
	return m.rankState(rv.v.cur, rv.v.idx, q, vector, rv.access), rv.scope, nil
}

// lastUsed 是新近性的起点：TrackAccess 开启且有访问记录时为最近访问时间，否则为创建时间。
func lastUsed(r Record, access map[string]accessEntry) time.Time {
	if a, ok := access[r.ID]; ok && a.At.After(r.CreatedAt) {
		return a.At
	}
	return r.CreatedAt
}

func (m *Memory) recency(last, now time.Time) float64 {
	age := now.Sub(last)
	if age < 0 {
		return 1
	}
	return math.Pow(0.5, float64(age)/float64(m.cfg.HalfLife))
}

// bigrams 取去掉空白与标点后的相邻字符对（小写），对中英文都适用。
func bigrams(text string) map[string]bool {
	var runes []rune
	for _, r := range strings.ToLower(text) {
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			runes = append(runes, r)
		}
	}
	set := map[string]bool{}
	for i := 0; i+1 < len(runes); i++ {
		set[string(runes[i:i+2])] = true
	}
	return set
}

// overlap 是查询的字符对出现在记录中的比例。
func overlap(query, doc map[string]bool) float64 {
	if len(query) == 0 {
		return 0
	}
	n := 0
	for g := range query {
		if doc[g] {
			n++
		}
	}
	return float64(n) / float64(len(query))
}

// Pinned 返回当前命名空间钉住的有效记录（核心记忆），按创建时间排序。
func (m *Memory) Pinned(ctx context.Context) ([]Record, error) {
	ns, err := requireNamespace(ctx)
	if err != nil {
		return nil, err
	}
	_, s, err := m.read(ctx, ns)
	if err != nil {
		return nil, err
	}
	return pinnedOf(s), nil
}

// pinnedOf 返回 s 中钉住的有效记录，按创建时间、ID 排序。
func pinnedOf(s state) []Record {
	var out []Record
	for _, r := range s.Records {
		if r.Valid() && r.Pinned {
			out = append(out, recordKind.clone(r))
		}
	}
	slices.SortFunc(out, func(a, b Record) int {
		if c := a.CreatedAt.Compare(b.CreatedAt); c != 0 {
			return c
		}
		return strings.Compare(a.ID, b.ID)
	})
	return out
}

// Forget 遗忘一条记录：标记为 forgotten（终态）并清空正文、关键词与实体，移出索引；基础快照中的旧内容在 EraseWithin 内物理擦除。
// 开启删除日志时先写日志。已遗忘时直接返回；记录不存在时返回 KindNotFound。同一提交中级联重算：由它合并或反思出的记录被擦除，
// 派生自这些记录的关系与实体名称被删除（设计 docs/design/MEMORY_G2_DERIVATION.md 第 3 节）；不级联到取代它的记录。
func (m *Memory) Forget(ctx context.Context, id string) error {
	ns, err := requireNamespace(ctx)
	if err != nil {
		return err
	}
	scope, s, err := m.read(ctx, ns)
	if err != nil {
		return err
	}
	r, ok := s.Records[id]
	if !ok {
		return notFound(id)
	}
	if r.InvalidReason == ReasonForgotten {
		return nil
	}
	now := m.now()
	if m.cfg.RollbackWindow > 0 {
		if err := m.logDeletion(ctx, ns, func(l *DeletionLog) { l.Forgotten = append(l.Forgotten, Deletion{ID: id, At: now}) }); err != nil {
			return err
		}
	}
	opts := []mutateOption{shrinking()}
	if m.cfg.Index != nil || m.cfg.OnErase != nil {
		// 提交之后、删除向量之前崩溃会留下残留：先登记"索引待清理"，由维护执行 Reindex(false)（设计 4.3）；擦除同样先登记，由维护重做到 Until。
		opts = append(opts, withBeforeSave(func(ctx context.Context, t *tx) error {
			if r, ok := t.Records.Get(id); !ok || r.InvalidReason == ReasonForgotten {
				return nil
			}
			if m.cfg.Index != nil {
				if err := m.register(ctx, queueEntry{Namespace: ns, Scope: t.scope, Reason: queueIndex}); err != nil {
					return err
				}
			}
			if m.cfg.OnErase != nil {
				return m.registerErase(ctx, ns, t.scope)
			}
			return nil
		}))
	}
	var old Record
	var c cascaded
	_, err = m.mutate(ctx, ns, scope, func(t *tx) error {
		old, c = Record{}, cascaded{}
		r, ok := t.Records.Get(id)
		if !ok {
			return notFound(id)
		}
		if r.InvalidReason == ReasonForgotten {
			return errNoChange
		}
		old = r
		forget(t, r, now)
		c = m.cascadeTx(t, now)
		return nil
	}, opts...)
	if err != nil || old.ID == "" {
		return err
	}
	m.eraseCommitted(ctx, ns, scope)
	return errors.Join(m.dropIndex(ctx, ns, scope, recordSpace, recordKey(old)), m.indexAfter(ctx, ns, scope, c))
}

// forget 在 tx 中遗忘 r：清空内容、标记擦除，并把 LastForgetSeq 设为本次提交的 Seq。
func forget(t *tx, r Record, at time.Time) {
	r = r.invalidated(at, ReasonForgotten, "")
	r.erase()
	r.ContentRev++
	t.Records.Put(r.ID, r)
	t.Records.MarkErasure(r.ID)
	t.SetLastForgetSeq(t.nextSeq())
}

// Rewound 处理会话 sessionID 被回退事件 seq（session.Rewind 的返回值）退回到序号 to：使任一来源轮次有消息位于 to 之后（被遮蔽）的记录失效（rewound；已被取代的也改记为 rewound，此后不再恢复），删除这些轮次产生的关系派生与实体名称来源，
// 并恢复只被它们取代的旧记录与旧关系（连续取代时沿取代关系看最终的取代者）：退回的轮次不再留下记忆，也不会带走更早轮次的事实。被遗忘的记录不动；取代者是被遗忘而不是被退回的，不恢复。
// 同时写回退标记，丢弃本会话中含被遮蔽消息的待处理任务（计入 DroppedJobs），并为被 to 切开的轮次补登可见部分 [From, to] 的抽取任务。
// 恢复的对象经过级联重算核对（设计 docs/design/MEMORY_G2_DERIVATION.md 第 4、5 节）。一次提交，即使没有其他变化也提交；宿主在 session.Rewind 之后调用。
// 在 seq 之后开始的轮次不受影响，失败时可用相同参数重试，其间会话可以继续写入新轮次。seq 不大于 to 时返回 KindInvalidInput。
func (m *Memory) Rewound(ctx context.Context, sessionID string, to, seq int64) error {
	if seq <= to {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "回退事件序号 %d 必须大于回退目标 %d", seq, to)
	}
	ns, err := requireNamespace(ctx)
	if err != nil {
		return err
	}
	now := m.now()
	var gone, restored []Record
	var c cascaded
	var scope string
	var dropped int64
	_, err = m.mutate(ctx, ns, "", func(t *tx) error {
		gone, restored, c, scope, dropped = nil, nil, cascaded{}, t.scope, 0
		// 在任何删除之前记下有效的关系：删除派生后，替代者可能已不再有效。
		before := maps.Clone(t.Edges.m)
		patch := cutTurns(t, sessionID, to, now)
		mk := rewindMarker{Session: sessionID, To: to, Event: seq, Seq: t.nextSeq(), At: now}
		t.Markers.Put(mk.key(), mk)
		t.SetLastRewindSeq(mk.Seq)
		for _, k := range t.Jobs.Keys() {
			if j, _ := t.Jobs.Get(k); j.Status == JobPending && rewound([]Source{j.source()}, mk) {
				j.Status, j.Error = JobDropped, errJobStale.Error()
				t.Jobs.Put(k, j)
				dropped++
			}
		}
		for _, j := range patch {
			t.Jobs.Put(j.Key, j)
		}
		for _, id := range t.Records.Keys() {
			r, _ := t.Records.Get(id)
			if !rewound(r.Sources, mk) {
				continue
			}
			switch {
			case r.Valid():
				t.Records.Put(id, r.invalidated(now, ReasonRewound, ""))
				gone = append(gone, r)
			case r.InvalidReason == ReasonSuperseded:
				// 已被取代的也记为退回，之后退回取代者时不再恢复；保留 SupersededBy，更早的记录沿它判断能否恢复。
				t.Records.Put(id, r.invalidated(r.InvalidAt, ReasonRewound, r.SupersededBy))
			}
		}
		for _, id := range t.Records.Keys() {
			r, _ := t.Records.Get(id)
			// 依据被遗忘而擦除过的记录不恢复（B4）。
			if r.InvalidReason != ReasonSuperseded || erased(r) {
				continue
			}
			if replacementRewound(t, r.SupersededBy) {
				r.InvalidAt, r.InvalidReason, r.SupersededBy = time.Time{}, "", ""
				r.Revision++
				t.Records.Put(id, r)
				restored = append(restored, r)
			}
		}
		graph := dropRewoundOrigins(t, mk)
		c = cascade(t, now)
		// 替代者在本次调用中失效（只可能因回退）时恢复被它取代的关系；已有同三元组的有效关系时不恢复。
		valid := map[[3]string]bool{}
		for _, e := range t.Edges.m {
			if e.Valid() {
				valid[[3]string{e.Subject, e.Predicate, e.Object}] = true
			}
		}
		for _, id := range t.Edges.Keys() {
			e := t.Edges.m[id]
			if e.InvalidReason != ReasonSuperseded {
				continue
			}
			if !edgeReplacementLost(t, before, e.SupersededBy) {
				// 中间的取代者随本次回退删除：改指仍存在的下一个，之后退回最终取代者时才能恢复。
				if next := nextReplacement(t, before, e.SupersededBy); next != e.SupersededBy {
					e, _ = t.Edges.Get(id)
					e.SupersededBy = next
					e.Revision++
					t.Edges.Put(id, e)
				}
				continue
			}
			if triple := [3]string{e.Subject, e.Predicate, e.Object}; !valid[triple] {
				e, _ = t.Edges.Get(id)
				e.InvalidAt, e.InvalidatedAt, e.InvalidReason, e.SupersededBy = time.Time{}, time.Time{}, "", ""
				e.Revision++
				t.Edges.Put(id, e)
				valid[triple] = true
				graph.touch(e.Subject, e.Object)
			}
		}
		c.merge(cascade(t, now))
		c.merge(graph)
		m.syncGraph(t, c)
		return nil
	}, shrinking(), withBeforeSave(func(ctx context.Context, t *tx) error {
		// beforeSave 在 fn 之前运行，与 fn 看到同一份修改前的 state。
		if len(cutTurns(t, sessionID, to, now)) > 0 {
			if err := m.register(ctx, queueEntry{Namespace: ns, Scope: t.scope, Reason: queueJobs}); err != nil {
				return err
			}
		}
		if m.cfg.OnErase != nil {
			return m.registerErase(ctx, ns, t.scope)
		}
		return nil
	}))
	if err != nil {
		return err
	}
	m.eraseCommitted(ctx, ns, scope)
	m.droppedJobs.Add(dropped)
	errs := []error{m.dropIndex(ctx, ns, scope, recordSpace, keysOf(gone)...), m.indexAfter(ctx, ns, scope, c)}
	var vecs [][]float32
	for _, r := range restored {
		vec, err := m.embed(ctx, r.Content)
		if err != nil {
			return errors.Join(append(errs, err)...)
		}
		vecs = append(vecs, vec)
	}
	return errors.Join(append(errs, m.writeIndex(ctx, ns, scope, recordSpace, keysOf(restored), vecs))...)
}

// replacementRewound 报告取代者 id 是否已因回退失效。取代者被退回之前自己又被取代时，沿取代关系看最终的取代者：
// 一次退回多轮与以任意顺序逐轮退回结果相同。
func replacementRewound(t *tx, id string) bool {
	for seen := map[string]bool{}; !seen[id]; {
		seen[id] = true
		by, ok := t.Records.m[id]
		if !ok || by.InvalidReason != ReasonRewound {
			return false
		}
		if by.SupersededBy == "" {
			return true
		}
		id = by.SupersededBy
	}
	return false
}

// edgeReplacementLost 报告取代关系 id 是否在本次回退中失效；before 是回退之前的关系。
// 取代者自己又被取代、且在本次回退中删除时，沿 before 里的取代关系看最终的取代者。
func edgeReplacementLost(t *tx, before map[string]Edge, id string) bool {
	for seen := map[string]bool{}; !seen[id]; {
		seen[id] = true
		was, ok := before[id]
		now, exists := t.Edges.m[id]
		if !ok || was.Valid() {
			return ok && (!exists || !now.Valid())
		}
		if was.InvalidReason != ReasonSuperseded || exists {
			return false
		}
		id = was.SupersededBy
	}
	return false
}

// nextReplacement 返回取代关系 id；它已被取代且在本次回退中删除时，沿 before 里的取代关系返回第一个仍存在的，没有时返回 id 本身。
func nextReplacement(t *tx, before map[string]Edge, id string) string {
	next := id
	for seen := map[string]bool{}; !seen[next]; {
		seen[next] = true
		if _, exists := t.Edges.m[next]; exists {
			return next
		}
		was, ok := before[next]
		if !ok || was.InvalidReason != ReasonSuperseded {
			return id
		}
		next = was.SupersededBy
	}
	return id
}

// dropRewoundOrigins 删除来源轮次被退回的关系派生与实体名称来源，返回涉及的实体；之后的级联据此重算。
func dropRewoundOrigins(t *tx, mk rewindMarker) cascaded {
	hit := func(o Origin) bool { return rewound([]Source{o.Source}, mk) }
	var changed cascaded
	for _, id := range t.Edges.Keys() {
		if !slices.ContainsFunc(t.Edges.m[id].Derivations, func(d Derivation) bool { return hit(d.Origin) }) {
			continue
		}
		e, _ := t.Edges.Get(id)
		e.Derivations = slices.DeleteFunc(e.Derivations, func(d Derivation) bool { return hit(d.Origin) })
		e.Revision++
		t.Edges.Put(id, e)
		changed.touch(e.Subject, e.Object)
	}
	for _, id := range t.Entities.Keys() {
		if !slices.ContainsFunc(t.Entities.m[id].Names, func(n EntityName) bool { return slices.ContainsFunc(n.Origins, hit) }) {
			continue
		}
		e, _ := t.Entities.Get(id)
		for i := range e.Names {
			e.Names[i].Origins = slices.DeleteFunc(e.Names[i].Origins, hit)
		}
		e.Names = slices.DeleteFunc(e.Names, func(n EntityName) bool { return len(n.Origins) == 0 })
		e.Revision++
		t.Entities.Put(id, e)
		changed.touch(id)
	}
	return changed
}

// Prune 按 Retention 在一次提交中整理当前命名空间：删除超过保留期的失效记录、关系与结束的任务，TTL 到期与超出容量的记录改为 expired，
// 再级联重算：派生自失效或已删除记录的关系与名称随之失效或删除，G1 写入的没有派生的关系与没有名称的实体被删除。
// 之后删除过期记录的向量，清理访问记录与超过 RollbackWindow 的删除日志条目。
func (m *Memory) Prune(ctx context.Context) error {
	ns, err := requireNamespace(ctx)
	if err != nil {
		return err
	}
	scope, err := m.currentScope(ctx, ns)
	if err != nil {
		return err
	}
	if m.cfg.Background != nil {
		ctx = m.maintenanceContext(ctx, ns, scope)
	}
	var access map[string]accessEntry
	if m.cfg.TrackAccess {
		if access, err = m.loadAccess(ctx, ns, scope); err != nil {
			return err
		}
	}
	now := m.now()
	var expired []Record
	var remaining map[string]bool
	var c cascaded
	_, err = m.mutate(ctx, ns, scope, func(t *tx) error {
		expired, remaining, c = nil, map[string]bool{}, cascaded{}
		changed := false
		var valid []Scored
		for _, id := range t.Records.Keys() {
			r, _ := t.Records.Get(id)
			ttl, expires := m.cfg.Retention.TTL[r.Kind]
			switch {
			case !r.Valid() && now.Sub(r.InvalidAt) > m.cfg.Retention.InvalidRetention:
				t.Records.Delete(id)
				changed = true
				continue
			case r.Valid() && expires && now.Sub(r.CreatedAt) > ttl:
				t.Records.Put(id, r.invalidated(now, ReasonExpired, ""))
				expired, changed = append(expired, r), true
			case r.Valid() && !r.Pinned:
				valid = append(valid, Scored{Record: r, Score: m.cfg.Weights.Recency*m.recency(lastUsed(r, access), now) + m.cfg.Weights.Importance*r.Importance})
			}
			remaining[id] = true
		}
		for _, id := range t.Edges.Keys() {
			// 旧版本写下的失效关系没有 InvalidatedAt，只能按 InvalidAt 计。
			if e, _ := t.Edges.Get(id); !e.Valid() && now.Sub(cmp.Or(e.InvalidatedAt, e.InvalidAt)) > m.cfg.Retention.InvalidRetention {
				t.Edges.Delete(id)
				changed = true
			}
		}
		// 结束的任务按同一保留期删除：完成的只留有键、完成时间与统计，失败与丢弃的按登记时间计。
		for _, key := range t.DoneJobs.Keys() {
			if at, _ := t.DoneJobs.Get(key); now.Sub(at) > m.cfg.Retention.InvalidRetention {
				t.DoneJobs.Delete(key)
				t.Finished.Delete(key)
				changed = true
			}
		}
		for _, key := range t.Jobs.Keys() {
			if j, _ := t.Jobs.Get(key); j.Status != JobPending && now.Sub(j.CreatedAt) > m.cfg.Retention.InvalidRetention {
				t.Jobs.Delete(key)
				changed = true
			}
		}
		// 回退标记按同一保留期回收；MarkerHorizon 推进到回收的最大 Seq，更早登记的任务因无从核对而丢弃（G2 设计第 5 节）。
		for _, key := range t.Markers.Keys() {
			if mk, _ := t.Markers.Get(key); now.Sub(mk.At) > m.cfg.Retention.InvalidRetention {
				t.Markers.Delete(key)
				t.SetMarkerHorizon(max(t.MarkerHorizon(), mk.Seq))
				changed = true
			}
		}
		if limit := m.cfg.Retention.MaxRecords; limit > 0 && len(valid) > limit {
			slices.SortFunc(valid, func(a, b Scored) int {
				if a.Score != b.Score {
					if a.Score < b.Score {
						return -1
					}
					return 1
				}
				return strings.Compare(a.ID, b.ID)
			})
			for _, r := range valid[:len(valid)-limit] {
				t.Records.Put(r.ID, r.invalidated(now, ReasonExpired, ""))
				expired, changed = append(expired, r.Record), true
			}
		}
		c = cascadeAll(t, now)
		m.syncGraph(t, c)
		if !changed && !t.changed() {
			return errNoChange
		}
		return nil
	}, shrinking())
	if err != nil {
		return err
	}
	if err := errors.Join(m.dropIndex(ctx, ns, scope, recordSpace, keysOf(expired)...), m.indexAfter(ctx, ns, scope, c)); err != nil {
		return err
	}
	if m.cfg.TrackAccess && slices.ContainsFunc(slices.Collect(maps.Keys(access)), func(id string) bool { return !remaining[id] }) {
		if err := m.editAccess(ctx, ns, scope, func(a map[string]accessEntry) {
			maps.DeleteFunc(a, func(id string, _ accessEntry) bool { return !remaining[id] })
		}); err != nil {
			return err
		}
	}
	return m.pruneDeletions(ctx, ns, now)
}

// currentScope 返回命名空间的当前作用域。
func (m *Memory) currentScope(ctx context.Context, ns []string) (string, error) {
	meta, err := m.loadMeta(ctx, ns)
	return meta.Current, err
}
