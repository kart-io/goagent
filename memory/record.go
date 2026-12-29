// Package memory 是跨会话的长期记忆：记录库保存正文，向量索引是可重建的投影，抽取与整理由 Worker 异步完成。
// 会话内的历史与压缩由会话日志与 contextpolicy.Compaction 负责，不在本包。设计见 docs/design/MEMORY_DESIGN.md。
package memory

import (
	"context"
	"slices"
	"strings"
	"time"

	agentErrors "github.com/kart-io/goagent/errors"
)

// Kind 是记录的功能类别。
type Kind string

const (
	// KindFact 是跨会话成立的事实与偏好（语义记忆）。
	KindFact Kind = "fact"
	// KindEpisode 是发生过的事件（情景记忆）。
	KindEpisode Kind = "episode"
	// KindReflection 是从经历中提炼的结论与教训（Generative Agents 反思、Reflexion）。
	KindReflection Kind = "reflection"
	// KindSkill 是可复用的做法（程序记忆）。
	KindSkill Kind = "skill"
	// KindObservation is a conclusion consolidated from several records; Evidence lists what it rests on.
	KindObservation Kind = "observation"
)

var kinds = []Kind{KindFact, KindEpisode, KindReflection, KindSkill, KindObservation}

// ongoing 标出没有终点时按持续至今处理的类型；其余类型按时间点处理。kinds 中每个类型都要有一行。
var ongoing = map[Kind]bool{KindFact: true, KindSkill: true, KindObservation: true, KindEpisode: false, KindReflection: false}

// Interval is the closed time range [From, To]. A zero From means unknown, and To must then be zero too.
// A non-zero From with a zero To means ongoing since From; a point in time has To equal to From.
type Interval struct {
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
}

// IsZero reports whether the interval is unknown.
func (iv Interval) IsZero() bool { return iv.From.IsZero() }

func (iv Interval) validate() error {
	if !iv.To.IsZero() && (iv.From.IsZero() || iv.To.Before(iv.From)) {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "记录的事件时间须有起点，且终点不早于起点")
	}
	// 展示与正文上限的估算都按四位年份。
	for _, at := range []time.Time{iv.From, iv.To} {
		if !at.IsZero() && (at.Year() < 1 || at.Year() > 9999) {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "记录的事件时间年份须在 1 到 9999 之间：%d", at.Year())
		}
	}
	return nil
}

// normalizeOccurred 补全外部输入的区间：类型按时间点处理而 To 为零时，To 取 From。
func normalizeOccurred(k Kind, iv Interval) Interval {
	if !iv.From.IsZero() && iv.To.IsZero() && !ongoing[k] {
		iv.To = iv.From
	}
	return iv
}

// Polarity says whether a piece of evidence supports or contradicts the observation that cites it.
type Polarity string

const (
	// Supports marks evidence the observation agrees with.
	Supports Polarity = "supports"
	// Contradicts marks evidence the observation was drawn in spite of.
	Contradicts Polarity = "contradicts"
)

// Evidence is one record an observation rests on, pinned to the version that was read.
type Evidence struct {
	Ref      RecordRef `json:"ref"`
	Polarity Polarity  `json:"polarity"`
}

// Source 是记录或关系的一个来源：会话、事件序号区间与生成它的抽取任务。
type Source struct {
	Session string `json:"session,omitempty"`
	From    int64  `json:"from,omitzero"`
	To      int64  `json:"to,omitzero"`
	Job     string `json:"job,omitempty"`
}

// InvalidReason 是记录失效的原因。
type InvalidReason string

const (
	// ReasonSuperseded：被新事实否定或合并，SupersededBy 指向新记录。
	ReasonSuperseded InvalidReason = "superseded"
	// ReasonRewound：来源轮次被退回；退回之前已被取代的保留 SupersededBy。
	ReasonRewound InvalidReason = "rewound"
	// ReasonExpired：TTL 到期或超出容量被淘汰。
	ReasonExpired InvalidReason = "expired"
	// ReasonForgotten：被遗忘，正文已清空，是终态。
	ReasonForgotten InvalidReason = "forgotten"
	// ReasonUnderived：所依据的记录被遗忘或回退。依据被遗忘时正文同时清空。
	ReasonUnderived InvalidReason = "underived"
)

// Record 是一条长期记忆。InvalidAt 非零表示已失效，InvalidReason 给出原因；失效记录不再被召回，保留 Retention.InvalidRetention 后删除。
// Incarnation 是记录在作用域内的实例号，创建时分配、不再改变；Revision 每次修改加一，ContentRev 只在正文改变时加一，二者从 1 起。
type Record struct {
	ID            string        `json:"id"`
	Namespace     []string      `json:"namespace"`
	Kind          Kind          `json:"kind"`
	Content       string        `json:"content"`
	Keywords      []string      `json:"keywords,omitempty"`
	Entities      []string      `json:"entities,omitempty"`
	Importance    float64       `json:"importance"`
	Pinned        bool          `json:"pinned,omitzero"`
	ValidFrom     time.Time     `json:"valid_from"`
	InvalidAt     time.Time     `json:"invalid_at,omitzero"`
	InvalidReason InvalidReason `json:"invalid_reason,omitempty"`
	SupersededBy  string        `json:"superseded_by,omitempty"`
	// Sources 是内容所依据的全部轮次；合并更新时继承旧记录的来源，手动写入时为空。
	Sources []Source `json:"sources,omitempty"`
	// MergedFrom 是整理合并时展示给模型的全部候选；其中任一条被擦除，本记录随之擦除（underived）。
	MergedFrom []RecordRef `json:"merged_from,omitempty"`
	// ReflectedFrom 是反思所依据的情景；其中任一条被擦除，本记录随之擦除，被回退时本记录失效（underived）。
	ReflectedFrom []RecordRef `json:"reflected_from,omitempty"`
	// Evidence is what an observation rests on, and is only allowed on KindObservation, which needs at least one.
	// When any of it is erased the observation is erased too; when any of it is rewound the observation becomes invalid (underived).
	Evidence    []Evidence `json:"evidence,omitempty"`
	CreatedAt   time.Time  `json:"created_at"`
	Incarnation int64      `json:"incarnation,omitzero"`
	Revision    int64      `json:"revision,omitzero"`
	ContentRev  int64      `json:"content_rev,omitzero"`
	// Reflected 表示该情景已参与过反思。
	Reflected bool `json:"reflected,omitzero"`
	// Occurred is when the thing the content describes happened, as opposed to when it was said (ValidFrom) or learned (CreatedAt).
	// Zero means unknown: time filters then fall back to ValidFrom, as a point for episodes and reflections and as ongoing for facts and skills.
	// Remember and Update turn a start-only interval on an episode or reflection into a point; pass the whole-day range when only the date is known.
	Occurred Interval `json:"occurred,omitzero"`
}

// occurred 返回记录的明确区间：Occurred 为零时按类型从 ValidFrom 回落。
func (r Record) occurred() Interval {
	if !r.Occurred.IsZero() {
		return r.Occurred
	}
	return normalizeOccurred(r.Kind, Interval{From: r.ValidFrom})
}

// evidenceRefs 返回证据所指的记录。
func (r Record) evidenceRefs() []RecordRef {
	if len(r.Evidence) == 0 {
		return nil
	}
	refs := make([]RecordRef, len(r.Evidence))
	for i, e := range r.Evidence {
		refs[i] = e.Ref
	}
	return refs
}

// erase 清空正文与从正文派生的字段。依赖引用保留，级联反查还要用。
func (r *Record) erase() {
	r.Content, r.Keywords, r.Entities, r.Occurred = "", nil, nil, Interval{}
}

// Valid 报告记录是否仍然有效。
func (r Record) Valid() bool { return r.InvalidAt.IsZero() }

// invalidated 返回在 at 以 reason 失效的副本；by 是取代它的记录（只用于 superseded）。
func (r Record) invalidated(at time.Time, reason InvalidReason, by string) Record {
	r.InvalidAt, r.InvalidReason, r.SupersededBy = at, reason, by
	r.Revision++
	return r
}

func (r Record) validate() error {
	if r.ID == "" || strings.TrimSpace(r.Content) == "" || !slices.Contains(kinds, r.Kind) || r.Importance < 0 || r.Importance > 1 {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "记录需要 ID、内容、合法类别与 [0,1] 内的重要度")
	}
	if r.InvalidAt.IsZero() != (r.InvalidReason == "") {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "记录的失效时间与失效原因须同时设置")
	}
	if err := r.Occurred.validate(); err != nil {
		return err
	}
	if r.Kind != KindObservation && len(r.Evidence) > 0 {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "证据只能写在 observation 上：%q", r.Kind)
	}
	if r.Kind == KindObservation && len(r.Evidence) == 0 {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "observation 至少要有一条证据")
	}
	for _, e := range r.Evidence {
		if e.Polarity != Supports && e.Polarity != Contradicts {
			return agentErrors.Newf(agentErrors.KindInvalidInput, "证据的极性须为 supports 或 contradicts：%q", e.Polarity)
		}
	}
	return ValidateNamespace(r.Namespace)
}

type namespaceKey struct{}

// WithNamespace 绑定记忆的命名空间，如 {租户, 用户}。命名空间须由宿主依据可信身份给出：读写只在该命名空间内进行。
func WithNamespace(ctx context.Context, namespace ...string) context.Context {
	return context.WithValue(ctx, namespaceKey{}, slices.Clone(namespace))
}

// NamespaceFrom 返回绑定的命名空间；未绑定时为 nil。
func NamespaceFrom(ctx context.Context) []string {
	ns, _ := ctx.Value(namespaceKey{}).([]string)
	return slices.Clone(ns)
}

// requireNamespace 返回绑定的合法命名空间；没有时拒绝读写，避免落入所有调用方共享的空间。
// context 中有轮次绑定时取它的写命名空间，轮次内的读写不随宿主之后的绑定改变。
func requireNamespace(ctx context.Context) ([]string, error) {
	ns := NamespaceFrom(ctx)
	if t, ok := TurnFrom(ctx); ok {
		ns = slices.Clone(t.Write)
	}
	if err := ValidateNamespace(ns); err != nil {
		return nil, err
	}
	return ns, nil
}

// ValidateNamespace 校验长期记忆的命名空间：非空，组件不能为空白，也不能含 NUL。违反时返回 KindInvalidInput。
func ValidateNamespace(ns []string) error {
	if len(ns) == 0 || slices.ContainsFunc(ns, func(s string) bool { return strings.TrimSpace(s) == "" }) {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "长期记忆需要命名空间：用 memory.WithNamespace 绑定可信身份")
	}
	// 索引与缓存以 NUL 连接命名空间组件，组件含 NUL 时不同的命名空间会得到同一个键。
	if slices.ContainsFunc(ns, func(s string) bool { return strings.ContainsRune(s, 0) }) {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "长期记忆的命名空间组件不能包含 NUL")
	}
	return nil
}
