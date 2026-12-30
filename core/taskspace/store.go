package taskspace

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"strings"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
)

// Config tunes a Space.
//
// LedgerSize bounds the recent writes kept per entry; 0 means
// constants.DefaultTaskspaceLedgerSize. A retry whose write has been pushed
// out of the ledger by LedgerSize later writes to the same entry runs again
// as a fresh write: mutable classes are overwritten, immutable ones succeed
// when the content is unchanged, and a write with ExpectVersion fails with
// KindConflict.
//
// MaxEntries bounds the entries of one task; 0 means unlimited. A write that
// would create an entry past the bound fails with KindRejected; rewrites of
// existing entries and host writes with Put.System set are not affected, and
// entries under a class's SystemKeys do not count toward the bound.
type Config struct {
	LedgerSize int
	MaxEntries int
}

// ScopePrefix prefixes the durable.Scoped namespace of each task.
const ScopePrefix = "taskspace/"

const (
	snapshotVersion = "taskspace/v1"
	snapshotPlan    = "taskspace"
	manifestID      = "goagent/taskspace/manifest"
	entryIDPrefix   = "goagent/taskspace/entry/"
	// CurrentVersionAttr names the slog attribute of a KindConflict error that
	// carries the entry's current version.
	CurrentVersionAttr = "current_version"
)

// New returns a Space over store, which must implement durable.Scoped. The
// host owns store: Space never closes it. Removed task namespaces leave
// tombstones that the host reclaims with durable.Scoped.PruneRemoved, using a
// window longer than any task's recovery time.
func New(store durable.Store, cfg Config) (Space, error) {
	scoped, ok := store.(durable.Scoped)
	if !ok || store == nil {
		return nil, agentErrors.New(agentErrors.KindInvalidConfig, "任务工作区需要实现 durable.Scoped 的存储")
	}
	if cfg.LedgerSize < 0 || cfg.MaxEntries < 0 {
		return nil, agentErrors.Newf(agentErrors.KindInvalidConfig, "LedgerSize 与 MaxEntries 不能为负：%d、%d", cfg.LedgerSize, cfg.MaxEntries)
	}
	if cfg.LedgerSize == 0 {
		cfg.LedgerSize = constants.DefaultTaskspaceLedgerSize
	}
	return &space{store: scoped, cfg: cfg}, nil
}

type space struct {
	store durable.Scoped
	cfg   Config
}

type manifest struct {
	Seq     int64                    `json:"seq"`
	Entries map[string]manifestEntry `json:"entries"`
}

type manifestEntry struct {
	Version int64  `json:"version"`
	Digest  string `json:"digest"`
	Seq     int64  `json:"seq"`
	Bytes   int    `json:"bytes"`
}

// countUserEntries 返回计入 MaxEntries 的条目数，系统键条目只有宿主能写，不计入。
func (m manifest) countUserEntries() (n int) {
	for ck := range m.Entries {
		class, key, _ := strings.Cut(ck, "/")
		if !isSystemKey(classes[Class(class)], key) {
			n++
		}
	}
	return n
}

type entryRecord struct {
	Entry  Entry        `json:"entry"`
	Recent []ledgerItem `json:"recent,omitempty"`
}

type ledgerItem struct {
	WriteKey string `json:"write_key"`
	Version  int64  `json:"version"`
	Digest   string `json:"digest"`
}

func manifestKey(c Class, key string) string { return string(c) + "/" + key }

func entryID(c Class, key string) string {
	sum := sha256.Sum256([]byte(key))
	return entryIDPrefix + string(c) + "/" + hex.EncodeToString(sum[:])
}

func (s *space) scope(ctx context.Context) (durable.Store, error) {
	task := TaskFrom(ctx)
	if task == "" {
		return nil, agentErrors.New(agentErrors.KindPermissionDenied, "上下文未绑定任务，不能访问任务工作区")
	}
	return s.store.Scope(ScopePrefix + task), nil
}

func (s *space) Read(ctx context.Context, c Class, key string) (Entry, error) {
	if _, ok := classes[c]; !ok {
		return Entry{}, agentErrors.Newf(agentErrors.KindInvalidInput, "未知分类 %q", c)
	}
	if err := CheckKey(key); err != nil {
		return Entry{}, err
	}
	st, err := s.scope(ctx)
	if err != nil {
		return Entry{}, err
	}
	if !ViewFrom(ctx).canRead(key) {
		return Entry{}, agentErrors.Newf(agentErrors.KindPermissionDenied, "无权读取 %s/%s", c, key)
	}
	var rec entryRecord
	found, err := load(ctx, st, entryID(c, key), &rec)
	if err != nil {
		return Entry{}, err
	}
	if !found {
		return Entry{}, agentErrors.Newf(agentErrors.KindNotFound, "条目 %s/%s 不存在", c, key)
	}
	return rec.Entry, nil
}

func (s *space) List(ctx context.Context, c Class, prefix string) ([]Summary, error) {
	if _, ok := classes[c]; c != "" && !ok {
		return nil, agentErrors.Newf(agentErrors.KindInvalidInput, "未知分类 %q", c)
	}
	st, err := s.scope(ctx)
	if err != nil {
		return nil, err
	}
	var m manifest
	if _, err := load(ctx, st, manifestID, &m); err != nil {
		return nil, err
	}
	view := ViewFrom(ctx)
	out := []Summary{}
	for ck, e := range m.Entries {
		class, key, _ := strings.Cut(ck, "/")
		if (c != "" && Class(class) != c) || !strings.HasPrefix(key, prefix) || !view.canRead(key) {
			continue
		}
		out = append(out, Summary{Class: Class(class), Key: key, Version: e.Version, Digest: e.Digest, Seq: e.Seq, Bytes: e.Bytes})
	}
	slices.SortFunc(out, func(a, b Summary) int { return int(a.Seq - b.Seq) })
	return out, nil
}

func (s *space) Recall(ctx context.Context, c Class, key, writeKey string) (Result, bool, error) {
	if writeKey == "" {
		return Result{}, false, nil
	}
	if _, ok := classes[c]; !ok {
		return Result{}, false, agentErrors.Newf(agentErrors.KindInvalidInput, "未知分类 %q", c)
	}
	if err := CheckKey(key); err != nil {
		return Result{}, false, err
	}
	if err := checkWriteKey(writeKey); err != nil {
		return Result{}, false, err
	}
	st, err := s.scope(ctx)
	if err != nil {
		return Result{}, false, err
	}
	if !ViewFrom(ctx).canWrite(key) {
		return Result{}, false, agentErrors.Newf(agentErrors.KindPermissionDenied, "无权查询 %s/%s 的写入记录", c, key)
	}
	var rec entryRecord
	if _, err := load(ctx, st, entryID(c, key), &rec); err != nil {
		return Result{}, false, err
	}
	res, ok := rec.recall(c, key, writeKey)
	return res, ok, nil
}

func (s *space) Resolve(ctx context.Context, ref Ref) (Entry, error) {
	if ref.Kind != RefEntry {
		return Entry{}, agentErrors.Newf(agentErrors.KindInvalidInput, "只能解析条目引用，收到 %q", ref.Kind)
	}
	if err := checkRef(ref); err != nil {
		return Entry{}, err
	}
	c, key, version, _ := parseEntryLocator(ref.Locator)
	e, err := s.Read(ctx, c, key)
	if err != nil {
		return Entry{}, err
	}
	if e.Version != version || e.Digest != ref.SHA256 {
		return Entry{}, conflict(e.Version, "引用 %s 已过期：条目当前版本 %d", ref.Locator, e.Version)
	}
	return e, nil
}

func (s *space) Release(ctx context.Context, task string) error {
	if task == "" {
		return agentErrors.New(agentErrors.KindInvalidInput, "释放任务工作区需要任务 ID")
	}
	return s.store.RemoveScope(ctx, ScopePrefix+task)
}

func (s *space) Write(ctx context.Context, p Put) (Result, error) {
	spec, err := checkPut(p)
	if err != nil {
		return Result{}, err
	}
	st, err := s.scope(ctx)
	if err != nil {
		return Result{}, err
	}
	id := entryID(p.Class, p.Key)
	// 所有写者都先锁 manifest 再锁条目，顺序固定；SaveAll 写到的每个 ID 都持锁。
	for _, lockID := range []string{manifestID, id} {
		lockCtx, unlock, err := st.Lock(ctx, lockID)
		if err != nil {
			return Result{}, err
		}
		ctx = lockCtx
		defer func() { _ = unlock() }()
	}
	var m manifest
	if _, err := load(ctx, st, manifestID, &m); err != nil {
		return Result{}, err
	}
	var rec entryRecord
	exists, err := load(ctx, st, id, &rec)
	if err != nil {
		return Result{}, err
	}
	// 账本判重先于视图与版本校验：重试时版本已前进，不能再按 CAS 判定；
	// writeKey 是调用级执行键，命中即同一调用的重试，原调用已过视图检查。
	if res, ok := rec.recall(p.Class, p.Key, p.WriteKey); ok {
		return res, nil
	}
	if !ViewFrom(ctx).canWrite(p.Key) {
		return Result{}, agentErrors.Newf(agentErrors.KindPermissionDenied, "无权写入 %s/%s", p.Class, p.Key)
	}
	if isSystemKey(spec, p.Key) && !p.System {
		return Result{}, agentErrors.Newf(agentErrors.KindPermissionDenied, "%s/%s 只能由宿主写入", p.Class, p.Key)
	}
	if !exists && !p.System && s.cfg.MaxEntries > 0 {
		if n := m.countUserEntries(); n >= s.cfg.MaxEntries {
			return Result{}, agentErrors.Newf(agentErrors.KindRejected, "任务工作区已有 %d 个条目，达到上限，不能再新建 %s/%s", n, p.Class, p.Key)
		}
	}
	digest, err := digestOf(p)
	if err != nil {
		return Result{}, err
	}
	cur := rec.Entry.Version
	if exists && !spec.Mutable {
		if rec.Entry.Digest == digest {
			return Result{Class: p.Class, Key: p.Key, Version: cur, Digest: digest}, nil
		}
		return Result{}, conflict(cur, "%s/%s 不可修改，更正请新写一条并用 supersedes 指向它", p.Class, p.Key)
	}
	if p.ExpectVersion != nil && *p.ExpectVersion != cur {
		return Result{}, conflict(cur, "%s/%s 当前版本为 %d，期望 %d", p.Class, p.Key, cur, *p.ExpectVersion)
	}
	var author []string
	if principal, ok := interfaces.PrincipalFrom(ctx); ok {
		author = principal.DelegationChain
	}
	next := entryRecord{
		Entry:  Entry{Class: p.Class, Key: p.Key, Version: cur + 1, Body: p.Body, Refs: slices.Clone(p.Refs), Supersedes: p.Supersedes, Author: author, Digest: digest},
		Recent: rec.Recent,
	}
	if p.WriteKey != "" {
		next.Recent = append(slices.Clone(next.Recent), ledgerItem{WriteKey: p.WriteKey, Version: next.Entry.Version, Digest: digest})
		if over := len(next.Recent) - s.cfg.LedgerSize; over > 0 {
			next.Recent = next.Recent[over:]
		}
	}
	if m.Entries == nil {
		m.Entries = map[string]manifestEntry{}
	}
	m.Seq++
	m.Entries[manifestKey(p.Class, p.Key)] = manifestEntry{Version: next.Entry.Version, Digest: digest, Seq: m.Seq, Bytes: len(p.Body)}
	result := Result{Class: p.Class, Key: p.Key, Version: next.Entry.Version, Digest: digest}
	writes := make([]durable.Write, 0, 2)
	for _, w := range []struct {
		id string
		v  any
	}{{manifestID, m}, {id, next}} {
		snap, err := encode(w.id, w.v)
		if err != nil {
			return Result{}, err
		}
		writes = append(writes, durable.Write{ID: w.id, Snapshot: snap})
	}
	// 开始提交后不再受调用方取消影响：文件后端在 rename 前才检查 ctx，取消落在提交与应用之间会让调用方无法判断是否已写入。
	// 因此提交与重读都脱离取消，同时用 DurableCompletionSaveTimeout 限制上限，防止后端挂起导致永久阻塞（D-12）。
	saveCtx, saveCancel := context.WithTimeout(context.WithoutCancel(ctx), constants.DurableCompletionSaveTimeout)
	err = st.SaveAll(saveCtx, writes...)
	saveCancel()
	if err != nil {
		// 提交结果可能未知（如连接中断）：重读条目，确认是本次写入则视为成功，否则把原错误交给调用方重试。
		var again entryRecord
		loadCtx, loadCancel := context.WithTimeout(context.WithoutCancel(ctx), constants.DurableCompletionSaveTimeout)
		_, loadErr := load(loadCtx, st, id, &again)
		loadCancel()
		if loadErr != nil {
			return Result{}, err
		}
		// 租约可能已被接管，版本与内容相同也可能是别人写的：有 WriteKey 时只认账本；
		// 没有时无从区分，失锁一律按未写入报告。
		if p.WriteKey != "" {
			if res, ok := again.recall(p.Class, p.Key, p.WriteKey); ok {
				return res, nil
			}
			return Result{}, err
		}
		// 保存超时等错误本身不含失锁，租约可能在此期间丢失，还要看锁 ctx 的结束原因。
		lost := errors.Is(err, durable.ErrLeaseLost) || errors.Is(context.Cause(ctx), durable.ErrLeaseLost)
		if !lost && again.Entry.Version == result.Version && again.Entry.Digest == digest {
			return result, nil
		}
		return Result{}, err
	}
	return result, nil
}

func (r entryRecord) recall(c Class, key, writeKey string) (Result, bool) {
	if writeKey == "" {
		return Result{}, false
	}
	for _, item := range r.Recent {
		if item.WriteKey == writeKey {
			return Result{Class: c, Key: key, Version: item.Version, Digest: item.Digest}, true
		}
	}
	return Result{}, false
}

func digestOf(p Put) (string, error) {
	data, err := json.Marshal(struct {
		Body       string `json:"body"`
		Refs       []Ref  `json:"refs"`
		Supersedes string `json:"supersedes"`
	}{p.Body, p.Refs, p.Supersedes})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:]), nil
}

func conflict(current int64, format string, args ...any) error {
	err := agentErrors.Newf(agentErrors.KindConflict, format, args...)
	err.Attrs = []slog.Attr{slog.Int64(CurrentVersionAttr, current)}
	return err
}

func load(ctx context.Context, st durable.Store, id string, v any) (bool, error) {
	snap, err := st.Load(ctx, id)
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if snap.Version != snapshotVersion || snap.Plan != snapshotPlan {
		return false, agentErrors.Newf(agentErrors.KindInternal, "任务工作区快照 %q 的版本 %q 无法识别", id, snap.Version)
	}
	if err := json.Unmarshal(snap.Data, v); err != nil {
		return false, fmt.Errorf("任务工作区快照 %q：%w", id, err)
	}
	return true, nil
}

func encode(id string, v any) (*durable.Snapshot, error) {
	data, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return &durable.Snapshot{Version: snapshotVersion, Plan: snapshotPlan, RunID: id, Data: data}, nil
}
