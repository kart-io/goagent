package memeval

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/memory"
)

// System 是被评测的记忆方案。Ingest 灌入一个 Case 的历史，返回只服务该 Case 的检索器；不同 Case 可并发灌入。
type System interface {
	Name() string
	Ingest(ctx context.Context, c Case) (Retriever, error)
}

// Retriever 为一道题给出放入请求的上下文。
type Retriever interface {
	Context(ctx context.Context, q Question) (Retrieved, error)
}

// Retrieved 是一道题取到的上下文；Sessions 是上下文内容所依据的会话 ID，用于计算证据召回率。
type Retrieved struct {
	Text     string
	Sessions []string
	// Selection 是召回块的选择明细（入选在前），只有长期记忆方案给出。
	Selection []Selection
}

// Selection 是召回块的一个候选条目。Kind 为 record、relation 或 community；Reason 为 selected 或未入选的原因
// （见 memory.Selection）；Runes 含与前一行之间的分隔；Sources 是入选记录的来源会话数。
type Selection struct {
	Kind    string `json:"kind"`
	Reason  string `json:"reason"`
	Runes   int    `json:"runes"`
	Sources int    `json:"sources,omitzero"`
}

// Recent 是没有长期记忆的基线：从最近的会话往前取原文，直到 Runes 个字符，相当于只靠会话日志与上下文窗口。
type Recent struct{ Runes int }

func (Recent) Name() string { return "recent" }

func (r Recent) Ingest(_ context.Context, c Case) (Retriever, error) {
	return recentCase{c: c, runes: cmp.Or(r.Runes, constants.DefaultMemoryRecallRunes)}, nil
}

type recentCase struct {
	c     Case
	runes int
}

func (r recentCase) Context(_ context.Context, q Question) (Retrieved, error) {
	budget := r.runes
	var blocks []string
	var ids []string
	for i := len(r.c.Sessions) - 1; i >= 0 && budget > 0; i-- {
		s := r.c.Sessions[i]
		if s.Date.After(q.Date) && !q.Date.IsZero() {
			continue
		}
		var sb strings.Builder
		fmt.Fprintf(&sb, "[%s]\n", s.Date.Format(time.DateTime))
		for _, t := range s.Turns {
			fmt.Fprintf(&sb, "%s: %s\n", t.Role, t.Content)
		}
		text := []rune(sb.String())
		if len(text) > budget {
			// 保留会话末尾：越靠近提问时间越可能相关。
			text = text[len(text)-budget:]
		}
		budget -= len(text) + 1 // 会话之间的换行
		if strings.TrimSpace(string(text)) == "" {
			// 只截到末尾的换行：没有该会话的内容，不算依据。
			continue
		}
		blocks = append(blocks, string(text))
		ids = append(ids, s.ID)
	}
	slices.Reverse(blocks)
	return Retrieved{Text: strings.Join(blocks, "\n"), Sessions: ids}, nil
}

// Memory 是长期记忆方案：每个会话作为一轮写入会话日志并登记抽取任务，按时间顺序处理完后按题召回。
// Configure 在每个 Case 的新存储上补齐配置（模型、嵌入、是否启用图谱与社区等）；没有给出 Durable 时，
// 每个 Case 在 Dir（空时为系统临时目录）下新建一个 FileStore，由调用方在评测结束后删除 Dir。
// 灌入的是 Case 的全部会话，包括晚于提问日期的；Recent 会排除这类会话，数据集含有它们时两者的结果不可直接比较。
type Memory struct {
	Label     string
	Configure func(sessions session.Store) memory.Config
	Dir       string
	// Stores 非空时每个 Case 的存储固定在 Stores/Label/Case ID，评测结束后保留；灌完的 Case 再次运行时不重新灌入，
	// 灌入失败或被取消的 Case 目录随即删除，所以中断后可以接着跑。同一 Case 只灌入一次，不能与多轮重复同用。
	// 存储由 Memory 自己建，Configure 不能再给 Durable。
	Stores string
	// Reuse 为真时只打开 Stores 下灌完的存储，没有灌完的报错。
	Reuse bool
}

func (m *Memory) Name() string { return m.Label }

func (m *Memory) Ingest(ctx context.Context, c Case) (_ Retriever, err error) {
	sessions := session.NewMemoryStore()
	cfg := m.Configure(sessions)
	if cfg.Now == nil {
		// 时钟固定在最后一个会话的时间：新近性不随评测耗时变化，同一份模型输出的两次运行召回相同。
		var last time.Time
		for _, s := range c.Sessions {
			if s.Date.After(last) {
				last = s.Date
			}
		}
		cfg.Now = func() time.Time { return last }
	}
	// 时钟可能是固定的，等不到失败任务的 RetryAt：重试前把偏移调到那一刻，会话处理完归零。
	var skew atomic.Int64
	base := cfg.Now
	cfg.Now = func() time.Time { return base().Add(time.Duration(skew.Load())) }
	ingested, done := false, ""
	switch {
	case cfg.Durable == nil:
		var dir string
		var complete bool
		if dir, complete, err = m.storeDir(c); err != nil {
			return nil, err
		}
		if m.Stores != "" {
			ingested, done = complete, dir+completeSuffix
			if !complete {
				// 目录是这次新建的：灌入没有完成就删掉，下次运行从头灌这个 Case。
				defer func() {
					if err != nil {
						_ = os.RemoveAll(dir)
						_ = os.Remove(done)
					}
				}()
			}
		}
		if cfg.Durable, err = durable.NewFileStore(dir); err != nil {
			return nil, err
		}
	case m.Stores != "" || m.Reuse:
		return nil, invalid("Stores 与 Reuse 不能和 Configure 给出的 Durable 同用")
	}
	mem, err := memory.New(cfg)
	if err != nil {
		return nil, err
	}
	ns := []string{c.ID}
	if ingested {
		if cfg.Index != nil {
			if err := mem.Reindex(memory.WithNamespace(ctx, ns...), false); err != nil {
				return nil, err
			}
		}
		return memoryCase{mem: mem, ns: ns}, nil
	}
	for _, s := range c.Sessions {
		from, to, err := appendSession(ctx, sessions, s)
		if err != nil {
			return nil, err
		}
		turn, err := mem.Turn(memory.WithNamespace(ctx, ns...))
		if err != nil {
			return nil, err
		}
		// 会话 ID 可能重复，与 Builder 一样以会话和序号区间作任务键。
		job := memory.Job{Key: fmt.Sprintf("%s/%d/%d", s.ID, from, to), Namespace: ns, Session: s.ID, From: from, To: to, Scope: turn.Scope, TurnSeq: turn.Seq}
		// 按时间顺序逐个处理，使后面的会话能更新或否定前面的记忆。
		err = processJob(ctx, mem, job, func(retryAt time.Time) { skew.Store(int64(max(0, retryAt.Sub(base())))) })
		skew.Store(0)
		if err != nil {
			return nil, fmt.Errorf("会话 %s：%w", s.ID, err)
		}
	}
	if done != "" {
		if err := os.WriteFile(done, nil, 0o600); err != nil {
			return nil, err
		}
	}
	return memoryCase{mem: mem, ns: ns}, nil
}

// processJob 登记 job 并处理到完成。失败的任务退避后按 JobAttempts 重试，重试前用 advance 把时钟调到 RetryAt。
// 不计入任务的错误（反思、社区、维护、取锁等）最多尝试 chatAttempts 次。任务被丢弃，或处理一轮后既没有完成、
// 也没有记下失败（如后台预算耗尽、预算池冻结）时返回错误：再等下去也不会完成。
func processJob(ctx context.Context, mem *memory.Memory, job memory.Job, advance func(time.Time)) error {
	if err := mem.Enqueue(ctx, job); err != nil {
		return err
	}
	key, attempts, failures := job.Key, 0, 0
	for {
		_, roundErr := mem.ProcessPending(ctx)
		if err := ctx.Err(); err != nil {
			return err
		}
		j, ok, err := mem.Job(memory.WithNamespace(ctx, job.Namespace...), job.Key)
		switch {
		case err != nil:
			return errors.Join(err, roundErr)
		case !ok || j.Status == memory.JobDropped:
			return errors.Join(agentErrors.Newf(agentErrors.KindInternal, "抽取任务被丢弃（如记忆数据达到 MaxStateBytes）"), roundErr)
		case j.Status == memory.JobFailed:
			return agentErrors.Newf(agentErrors.KindInternal, "抽取失败：%s", j.Error)
		case j.Status == memory.JobDone && roundErr == nil:
			return nil
		case j.Attempts > attempts:
			attempts = j.Attempts
			if err := sleep(ctx, chatBackoff(attempts)); err != nil {
				return err
			}
			advance(j.RetryAt)
			continue
		case roundErr == nil:
			return agentErrors.Newf(agentErrors.KindInternal, "抽取任务没有进展：%s", cmp.Or(j.Error, "后台预算耗尽或预算池已冻结"))
		}
		if failures++; failures == chatAttempts {
			return roundErr
		}
		if err := sleep(ctx, chatBackoff(failures)); err != nil {
			return err
		}
		if j.Status == memory.JobDone {
			// 反思与社区只在处理过任务的一轮中执行：为没有消息的轮次结束事件登记一个任务，不请求模型即完成，使它们重做。
			job.Key, job.From, attempts = fmt.Sprintf("%s/maintain/%d", key, failures), job.To, 0
			if err := mem.Enqueue(ctx, job); err != nil {
				return err
			}
		}
	}
}

// completeSuffix 接在存储目录名后，是灌入完成的标记文件：灌到一半的存储不能拿来召回。
const completeSuffix = ".complete"

// storeDir 返回 c 的存储目录，以及其中是否已经灌完。Stores 为空时是 Dir 下的新临时目录；
// 否则是 Stores 下的固定目录：灌到一半的目录不接着灌（会在旧记忆上重复抽取），报错让调用方删除。
func (m *Memory) storeDir(c Case) (dir string, complete bool, err error) {
	if m.Stores == "" {
		if m.Reuse {
			return "", false, invalid("Reuse 需要 Stores")
		}
		dir, err = os.MkdirTemp(m.Dir, "memeval-")
		return dir, false, err
	}
	if !dirName(m.Label) || !dirName(c.ID) {
		return "", false, invalid("方案名 %q 与对话 ID %q 不能用作目录名", m.Label, c.ID)
	}
	dir = filepath.Join(m.Stores, m.Label, c.ID)
	switch _, err := os.Stat(dir + completeSuffix); {
	case err == nil:
		return dir, true, nil
	case !errors.Is(err, fs.ErrNotExist):
		return "", false, err
	}
	if m.Reuse {
		return "", false, invalid("存储 %s 不存在或没有灌完，须先用保留模式灌入", dir)
	}
	if err := os.MkdirAll(filepath.Dir(dir), 0o750); err != nil {
		return "", false, err
	}
	if err := os.Mkdir(dir, 0o750); err != nil {
		if os.IsExist(err) {
			return "", false, invalid("存储 %s 灌到一半，删除该目录后重跑", dir)
		}
		return "", false, err
	}
	return dir, false, nil
}

// dirName 报告 name 能否作为单独一级目录名；以标记后缀结尾的名字会和别的目录的标记文件重名。
func dirName(name string) bool {
	return name != "." && filepath.IsLocal(name) && filepath.Base(name) == name && !strings.HasSuffix(name, completeSuffix)
}

type memoryCase struct {
	mem *memory.Memory
	ns  []string
}

// Context 与 Memory.Retrieve 走同一条路径（快照后水合），另外带出选择明细。
func (m memoryCase) Context(ctx context.Context, q Question) (Retrieved, error) {
	ctx = memory.WithNamespace(ctx, m.ns...)
	snap, ex, err := m.mem.ExplainSnapshot(ctx, q.Text)
	if err != nil {
		return Retrieved{}, err
	}
	got, _, err := m.mem.Hydrate(ctx, snap, snap.Refs)
	if err != nil {
		return Retrieved{}, err
	}
	sources := map[string]int{}
	for _, r := range got.Records {
		var seen []string
		for _, s := range r.Sources {
			if s.Session != "" && !slices.Contains(seen, s.Session) {
				seen = append(seen, s.Session)
			}
		}
		sources[r.ID] = len(seen)
	}
	out := Retrieved{Text: got.Text, Sessions: got.Sessions()}
	for _, group := range [][]memory.Selection{ex.Selected, ex.Omitted} {
		for _, s := range group {
			sel := Selection{Kind: string(s.Ref.Kind), Reason: s.Reason, Runes: s.Runes}
			if s.Ref.Kind == memory.RefRecord && s.Reason == "selected" {
				sel.Sources = sources[s.Ref.ID]
			}
			out.Selection = append(out.Selection, sel)
		}
	}
	return out, nil
}

// appendSession 把一个会话作为一轮写入会话日志，轮次开始事件的时间取会话日期，使记忆的生效时间与对话发生时间一致。
func appendSession(ctx context.Context, sessions session.Store, s Session) (int64, int64, error) {
	if len(s.Turns) == 0 {
		return 0, 0, invalid("会话 %s 没有消息", s.ID)
	}
	rec, raw, err := session.OpenRecorder(ctx, sessions, s.ID)
	if err != nil {
		return 0, 0, err
	}
	start, err := session.NewEvent(constants.SessionEventTurnStart, session.TurnStart{Input: s.Turns[0].Content})
	if err != nil {
		return 0, 0, err
	}
	start.Time = s.Date
	batch := []session.Event{start}
	if !slices.ContainsFunc(raw, func(ev session.Event) bool { return ev.Type == constants.SessionEventSchema }) {
		schema, err := session.NewSchemaEvent()
		if err != nil {
			return 0, 0, err
		}
		batch = []session.Event{schema, start}
	}
	if _, err := rec.Append(ctx, batch...); err != nil {
		return 0, 0, err
	}
	from := rec.Seq()
	derived, err := session.DeriveMessages(rec.Events())
	if err != nil {
		return 0, 0, err
	}
	if err := rec.Sync(ctx, append(derived, s.Turns...), nil, nil); err != nil {
		return 0, 0, err
	}
	end, err := session.NewEvent(constants.SessionEventTurnEnd, session.TurnEnd{})
	if err != nil {
		return 0, 0, err
	}
	if _, err := rec.Append(ctx, end); err != nil {
		return 0, 0, err
	}
	return from, rec.Seq(), nil
}
