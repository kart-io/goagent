package durable

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/internal/txnlog"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/internal/osfs"
)

// FileStoreOption configures a FileStore when created by NewFileStore.
type FileStoreOption func(*FileStore)

// WithFileStoreClock supplies an instance-level clock for scope pruning.
func WithFileStoreClock(clock interfaces.Clock) FileStoreOption {
	return func(s *FileStore) {
		if clock != nil {
			s.clock = clock
		}
	}
}

// FileStore uses OS-backed per-run locks, fsync and same-directory atomic rename.
// Use a local filesystem with reliable file locks/rename semantics. It is not a
// distributed lease service; network filesystem guarantees must be verified.
// Per-ID ".lock" files stay on disk on purpose: FileStore has no per-ID delete
// to reclaim them under the lock, and lockers do not re-check the file
// identity after acquiring, so unlinking one could give two holders a lock.
type FileStore struct {
	dir   string
	clock interfaces.Clock
}

// NewFileStore returns a FileStore rooted at dir, creating it with mode 0700.
func NewFileStore(dir string, opts ...FileStoreOption) (*FileStore, error) {
	path, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err = mkdirAllSync(path); err != nil {
		return nil, err
	}
	s := &FileStore{dir: path, clock: interfaces.SystemClock()}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s, nil
}

func (s *FileStore) now() time.Time {
	if s == nil || s.clock == nil {
		return time.Now()
	}
	return s.clock.Now()
}
func (s *FileStore) path(id string) string { return filepath.Join(s.dir, digest(id)+".json") }

// Lock implements Store with an OS file lock, polling until it is acquired or
// ctx ends; the returned function releases it.
func (s *FileStore) Lock(ctx context.Context, id string) (context.Context, func() error, error) {
	lock := flock.New(s.path(id) + ".lock")
	ok, err := lock.TryLockContext(ctx, 20*time.Millisecond)
	if err != nil {
		return nil, nil, lockError(ctx, err)
	}
	if !ok {
		return nil, nil, ErrLockUnavailable
	}
	// flock 不会丢失，原样返回 ctx：派生子 ctx 只会让自定义 Context 的取消变成异步传播。
	return ctx, lock.Close, nil
}

// Load implements Store. It first rolls forward any SaveAll interrupted by a
// crash, and wraps JSON decode failures as a corrupt checkpoint.
func (s *FileStore) Load(ctx context.Context, id string) (*Snapshot, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.recover(ctx); err != nil {
		return nil, err
	}
	return s.read(id)
}

// read 直接读取 id 的快照，不前滚。
func (s *FileStore) read(id string) (*Snapshot, error) {
	var data []byte
	err := osfs.Retry(func() (err error) {
		data, err = os.ReadFile(s.path(id))
		return err
	})
	if err != nil {
		return nil, err
	}
	var snapshot Snapshot
	if err = json.Unmarshal(data, &snapshot); err != nil {
		return nil, fmt.Errorf("corrupt checkpoint: %w", err)
	}
	return &snapshot, nil
}

// Save implements Store by writing a temporary file, fsyncing it, and
// renaming it over the checkpoint in the same directory. If a step after the
// rename fails, the error matches ErrCommitIncomplete.
func (s *FileStore) Save(ctx context.Context, id string, snapshot *Snapshot) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := s.recover(ctx); err != nil {
		return err
	}
	data, err := json.Marshal(snapshot)
	if err != nil {
		return err
	}
	committed, err := s.replace(ctx, id, data)
	return commitError(committed, err)
}

// commitError 让已过提交点的失败匹配 ErrCommitIncomplete。只用于本次写入自身的结果：
// 前滚先前提交时的失败不能经过这里，否则会把没有发生的写入报告为已生效。
func commitError(committed bool, err error) error {
	if err == nil || !committed {
		return err
	}
	return fmt.Errorf("%w: %w", ErrCommitIncomplete, err)
}

// replace 把 id 的快照原子替换为 data；committed 报告替换是否已生效，与 err 无关。
func (s *FileStore) replace(ctx context.Context, id string, data []byte) (committed bool, err error) {
	file, err := os.CreateTemp(s.dir, tempPrefix+"*")
	if err != nil {
		return false, err
	}
	name := file.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err = file.Write(data); err != nil {
		_ = file.Close()
		return false, err
	}
	if err = file.Sync(); err != nil {
		_ = file.Close()
		return false, err
	}
	if err = file.Close(); err != nil {
		return false, err
	}
	if err = ctx.Err(); err != nil {
		return false, err
	}
	if err = osfs.Retry(func() error { return os.Rename(name, s.path(id)) }); err != nil {
		return false, err
	}
	dir, err := os.Open(s.dir)
	if err != nil {
		return true, err
	}
	defer func() { _ = dir.Close() }()
	return true, osfs.SyncDir(dir)
}

// txnWrite 是提交日志中的一项写入。
type txnWrite struct {
	ID   string          `json:"id"`
	Data json.RawMessage `json:"data"`
}

// recover 前滚崩溃留下的批量写入。Load 和 Save 都先调用它，提交点之后不会读到旧值，也不会被迟到的前滚覆盖新值。
func (s *FileStore) recover(ctx context.Context) error {
	return txnlog.New(s.dir).Recover(ctx, s.applyTxn)
}

func (s *FileStore) applyTxn(payload []byte) error {
	var writes []txnWrite
	if err := json.Unmarshal(payload, &writes); err != nil {
		return fmt.Errorf("批量写入记录损坏: %w", err)
	}
	// 本存储写出的每条记录都有 data；没有的是共用目录的会话存储的提交。
	if slices.ContainsFunc(writes, func(w txnWrite) bool { return len(w.Data) == 0 }) {
		return txnlog.ErrForeign
	}
	for _, write := range writes {
		// 提交点已过，应用不再受调用方取消影响。
		if _, err := s.replace(context.Background(), write.ID, write.Data); err != nil {
			return err
		}
	}
	return nil
}

// SaveAll implements Store: the batch commits once the commit file is renamed
// into place, and if the process crashes while applying it, the next Load or
// Save rolls it forward. If a step after the commit fails, the error matches
// ErrCommitIncomplete.
func (s *FileStore) SaveAll(ctx context.Context, writes ...Write) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := ValidateWrites(writes); err != nil {
		return err
	}
	if len(writes) == 0 {
		return nil
	}
	txn := make([]txnWrite, len(writes))
	for i, write := range writes {
		data, err := json.Marshal(write.Snapshot)
		if err != nil {
			return err
		}
		txn[i] = txnWrite{ID: write.ID, Data: data}
	}
	payload, err := json.Marshal(txn)
	if err != nil {
		return err
	}
	committed, err := txnlog.New(s.dir).Commit(ctx, payload, s.applyTxn)
	return commitError(committed, err)
}

// fileScope 是 FileStore 的作用域：数据位于 scopes/<摘要>/，闸门文件 scopes/<摘要>.gate 位于目录之外。
// 写入方在闸门上持共享锁，RemoveScope 持排他锁写入墓碑后删除目录，因此两者在本机所有进程间互斥；
// 墓碑（非空闸门）在删除后保留，使迟到的写入被拒绝而不是重建目录，直到 PruneRemoved 将其回收。
type fileScope struct {
	files *FileStore
	gate  string
}

const (
	scopesDir  = "scopes"
	gateExt    = ".gate"
	tempPrefix = ".checkpoint-"
)

var scopeTombstone = []byte("removed\n")

// afterTombstone 仅供测试：墓碑落盘后、删除目录前调用，用于模拟进程在此处崩溃。
var afterTombstone func()

func (s *FileStore) scope(name string) *fileScope {
	root := filepath.Join(s.dir, scopesDir)
	return &fileScope{files: &FileStore{dir: filepath.Join(root, digest(name))}, gate: filepath.Join(root, digest(name)+gateExt)}
}

// Scope implements Scoped. The directory is created on first write, and loading
// a nonexistent record creates no files; Load on a removed scope returns
// ErrScopeRemoved.
func (s *FileStore) Scope(name string) Store { return s.scope(name) }

// RemoveScope implements Scoped: it waits for in-flight writes to finish,
// persists a tombstone, and then deletes the scope directory. If it crashes
// midway the tombstone is already in effect, and calling it again cleans up the
// remaining data. Each removed scope keeps one tombstone file (8 bytes),
// reclaimed by PruneRemoved.
func (s *FileStore) RemoveScope(ctx context.Context, name string) (err error) {
	scope := s.scope(name)
	gate, err := lockGate(ctx, scope.gate, false, true)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, gate.Close()) }()
	removed, err := scopeRemoved(gate)
	if err == nil && !removed {
		err = writeTombstone(scope.gate)
	}
	if err != nil {
		return err
	}
	if afterTombstone != nil {
		afterTombstone()
	}
	return osfs.Retry(func() error { return os.RemoveAll(scope.files.dir) })
}

// PruneRemoved implements Scoped: it reclaims removed scopes whose tombstone
// write time (the gate file's mtime) is earlier than now-olderThan, deleting
// leftover directories and tombstones under the gate's exclusive lock so that
// it is mutually exclusive with writes. Guarantee boundary: late writes within
// the threshold are still rejected; after a tombstone is reclaimed, a late
// write to a scope of the same name succeeds and leaves residue, so olderThan
// must exceed the longest retry or recovery window. It also deletes snapshot
// temp files a crashed write left in the store and in each scope that are older
// than olderThan; a write still in progress past that age fails instead of
// committing, so olderThan must also exceed the longest snapshot write.
// Per-ID lock files are kept: deleting one would race with a writer waiting
// on it. On Windows a reclaimed tombstone is emptied instead of deleted, so an
// empty gate file remains per removed scope.
func (s *FileStore) PruneRemoved(ctx context.Context, olderThan time.Duration) error {
	if olderThan < 0 {
		return agentErrors.Newf(agentErrors.KindInvalidInput, "墓碑保留时长不能为负：%v", olderThan)
	}
	cutoff := s.now().Add(-olderThan)
	if err := pruneTemp(ctx, s.dir, cutoff); err != nil {
		return err
	}
	root := filepath.Join(s.dir, scopesDir)
	entries, err := os.ReadDir(root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		if err = ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if entry.IsDir() {
			errs = append(errs, pruneTemp(ctx, filepath.Join(root, entry.Name()), cutoff))
			continue
		}
		name, ok := strings.CutSuffix(entry.Name(), gateExt)
		if !ok {
			continue
		}
		// 预筛避免为未过期的闸门加锁；文件已被并发回收时跳过，加锁后再以持锁视图复核。
		if info, err := entry.Info(); err != nil || !expired(info, cutoff) {
			continue
		}
		errs = append(errs, pruneScope(ctx, filepath.Join(root, name), filepath.Join(root, entry.Name()), cutoff))
	}
	return errors.Join(errs...)
}

// pruneTemp 删除 dir 中修改时间早于 cutoff 的快照临时文件；目录被并发回收时视为已清理。
func pruneTemp(ctx context.Context, dir string, cutoff time.Time) error {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	var errs []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		if entry.IsDir() || !strings.HasPrefix(entry.Name(), tempPrefix) {
			continue
		}
		if info, err := entry.Info(); err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := os.Remove(filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func expired(info os.FileInfo, cutoff time.Time) bool {
	return info.Size() > 0 && info.ModTime().Before(cutoff)
}

func pruneScope(ctx context.Context, dir, path string, cutoff time.Time) (err error) {
	gate, err := lockGate(ctx, path, false, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, gate.Close()) }()
	info, err := gate.Stat()
	if err != nil || !expired(info, cutoff) {
		return err
	}
	if err = osfs.Retry(func() error { return os.RemoveAll(dir) }); err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		// 持锁时闸门打开着，不能删除；先放锁再删会误删别人随后写入的墓碑。清空即视为未删除，空闸门留在原地。
		return os.Truncate(path, 0)
	}
	return os.Remove(path)
}

// lockGate 在闸门上加锁并确认锁住的仍是路径上的当前文件：PruneRemoved 会删除闸门，
// 锁在已删除旧文件上的进程与新文件的持有者互不排斥，此时换新文件重试。create 为 false 时闸门不存在返回 os.ErrNotExist。
func lockGate(ctx context.Context, path string, shared, create bool) (*flock.Flock, error) {
	flag := os.O_RDONLY
	if create {
		if err := mkdirAllSync(filepath.Dir(path)); err != nil {
			return nil, err
		}
		flag |= os.O_CREATE
	}
	for {
		gate := flock.New(path, flock.SetFlag(flag))
		try := gate.TryLockContext
		if shared {
			try = gate.TryRLockContext
		}
		ok, err := try(ctx, 20*time.Millisecond)
		if err == nil && !ok {
			err = ErrLockUnavailable
		}
		if err != nil {
			return nil, lockError(ctx, err)
		}
		held, err := gate.Stat()
		var current os.FileInfo
		if err == nil {
			current, err = os.Stat(path)
		}
		if err == nil && os.SameFile(held, current) {
			return gate, nil
		}
		if err = errors.Join(ignoreNotExist(err), gate.Close()); err != nil {
			return nil, err
		}
		if !create {
			return nil, os.ErrNotExist
		}
	}
}

// lockError 把 ctx 结束导致的等锁失败标记为 ErrLockUnavailable，同时保留 ctx 错误；其他错误（如 I/O）原样返回。
func lockError(ctx context.Context, err error) error {
	if ctx.Err() != nil && errors.Is(err, ctx.Err()) {
		return fmt.Errorf("%w: %w", ErrLockUnavailable, err)
	}
	return err
}

func ignoreNotExist(err error) error {
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func scopeRemoved(gate *flock.Flock) (bool, error) {
	info, err := gate.Stat()
	if err != nil {
		return false, err
	}
	return info.Size() > 0, nil
}

func writeTombstone(path string) error {
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_TRUNC, 0o600) // #nosec G304 -- 路径由存储目录与 digest(name) 拼成，不含调用方原文
	if err != nil {
		return err
	}
	// Windows 的文件锁是强制的，闸门锁住第 0 字节，另一个句柄只能写它之后；判断墓碑只看文件非空。
	var offset int64
	if runtime.GOOS == "windows" {
		offset = 1
	}
	if _, err = file.WriteAt(scopeTombstone, offset); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Sync(); err != nil {
		_ = file.Close()
		return err
	}
	if err = file.Close(); err != nil {
		return err
	}
	dir, err := os.Open(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	return osfs.SyncDir(dir)
}

// mkdirAllSync 逐级创建缺失目录并在每级创建后 fsync 其父目录，防止掉电后新建目录项丢失（D-08）。
func mkdirAllSync(dir string) error {
	clean := filepath.Clean(dir)
	if info, err := os.Stat(clean); err == nil {
		if !info.IsDir() {
			return &os.PathError{Op: "mkdir", Path: clean, Err: syscall.ENOTDIR}
		}
		return nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	var missing []string
	cur := clean
	for {
		info, err := os.Stat(cur)
		if err == nil {
			if !info.IsDir() {
				return &os.PathError{Op: "mkdir", Path: cur, Err: syscall.ENOTDIR}
			}
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		missing = append(missing, cur)
		parent := filepath.Dir(cur)
		if parent == cur {
			break
		}
		cur = parent
	}
	for i := len(missing) - 1; i >= 0; i-- {
		target := missing[i]
		err := os.Mkdir(target, 0o700)
		if err != nil {
			if errors.Is(err, os.ErrExist) {
				info, statErr := os.Stat(target)
				if statErr != nil {
					return statErr
				}
				if !info.IsDir() {
					return &os.PathError{Op: "mkdir", Path: target, Err: syscall.ENOTDIR}
				}
				continue
			}
			return err
		}
		parent, openErr := os.Open(filepath.Dir(target))
		if openErr != nil {
			return openErr
		}
		syncErr := osfs.SyncDir(parent)
		closeErr := parent.Close()
		if syncErr != nil {
			return syncErr
		}
		if closeErr != nil {
			return closeErr
		}
	}
	return nil
}

// enter 在闸门上持共享锁并确认作用域未删除，返回的函数释放该锁。
func (s *fileScope) enter(ctx context.Context) (func() error, error) {
	gate, err := lockGate(ctx, s.gate, true, true)
	if err != nil {
		return nil, err
	}
	removed, err := scopeRemoved(gate)
	if err == nil && removed {
		err = ErrScopeRemoved
	}
	if err == nil {
		err = mkdirAllSync(s.files.dir)
	}
	if err != nil {
		return nil, errors.Join(err, gate.Close())
	}
	return gate.Close, nil
}

// Lock also holds the gate's shared lock for as long as the lock is held, so
// RemoveScope waits for it to be released.
func (s *fileScope) Lock(ctx context.Context, id string) (context.Context, func() error, error) {
	leave, err := s.enter(ctx)
	if err != nil {
		return nil, nil, err
	}
	lockCtx, unlock, err := s.files.Lock(ctx, id)
	if err != nil {
		return nil, nil, errors.Join(err, leave())
	}
	return lockCtx, func() error { return errors.Join(unlock(), leave()) }, nil
}

// Load does not lock unless a crashed or in-progress SaveAll has to be rolled
// forward: Save writes with an atomic rename, so reads always see a complete
// snapshot. It checks the tombstone before reading so that data left by a
// RemoveScope crash is unreadable, and rechecks after reading so that a
// RemoveScope completed during the read also takes effect. Rolling forward
// writes files, so it holds the gate's shared lock to exclude RemoveScope;
// otherwise Load only stats the gate and creates no files.
func (s *fileScope) Load(ctx context.Context, id string) (*Snapshot, error) {
	if err := s.checkRemoved(); err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	pending, err := txnlog.New(s.files.dir).Pending()
	if err != nil {
		return nil, err
	}
	var snapshot *Snapshot
	if pending {
		snapshot, err = s.loadPending(ctx, id)
	} else {
		snapshot, err = s.files.read(id)
	}
	if removed := s.checkRemoved(); removed != nil {
		return nil, removed
	}
	return snapshot, err
}

// loadPending 在闸门共享锁内前滚并读取，与 RemoveScope 删除目录互斥。
func (s *fileScope) loadPending(ctx context.Context, id string) (snapshot *Snapshot, err error) {
	// 写入方总是先建闸门；此时闸门不存在说明作用域已被 PruneRemoved 回收，按记录不存在处理。
	gate, err := lockGate(ctx, s.gate, true, false)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, gate.Close()) }()
	if removed, err := scopeRemoved(gate); err != nil {
		return nil, err
	} else if removed {
		return nil, ErrScopeRemoved
	}
	return s.files.Load(ctx, id)
}

// checkRemoved 不加锁读取闸门：非空即墓碑，返回 ErrScopeRemoved；闸门不存在视为未删除。
func (s *fileScope) checkRemoved() error {
	info, err := os.Stat(s.gate)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return nil
	case err != nil:
		return err
	case info.Size() > 0:
		return ErrScopeRemoved
	}
	return nil
}

func (s *fileScope) Save(ctx context.Context, id string, snapshot *Snapshot) (err error) {
	leave, err := s.enter(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, leave()) }()
	return s.files.Save(ctx, id, snapshot)
}

func (s *fileScope) SaveAll(ctx context.Context, writes ...Write) (err error) {
	leave, err := s.enter(ctx)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, leave()) }()
	return s.files.SaveAll(ctx, writes...)
}
