package session

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/gofrs/flock"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/internal/txnlog"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/internal/osfs"
)

const fileVersion = "goagent-session-v1"

// fileHeader 是会话文件的第一行。
type fileHeader struct {
	Session string `json:"session"`
	Version string `json:"version"`
}

// FileStore stores each session as a JSONL file: the first line is the file
// header, and each later line holds all events of one Append (a JSON array), so
// an Append is either fully readable as a line or absent. An incomplete
// trailing line (a crash during a write) is ignored on read and truncated
// before the next Append. Appends happen under a session-level flock and are
// fsynced; Read takes no lock. As with durable.FileStore, use a local file
// system with reliable lock and rename semantics.
type FileStore struct {
	dir string

	mu    sync.Mutex
	cache map[string]readPos
}

const maxReadPosCacheEntries = 4096

// readPos 记录上次读到的文件末尾，使"读取上次之后的事件"只读新增部分。
// tail 是末尾前最后一个完整行的起点，续读前据此核对文件未被删除重建（可能由别的实例或进程完成）。
type readPos struct {
	offset int64
	tail   int64
	seq    int64
}

func (s *FileStore) putReadPos(id string, pos readPos) {
	s.mu.Lock()
	if _, exists := s.cache[id]; !exists && len(s.cache) >= maxReadPosCacheEntries {
		// 有界缓存防止长生命周期进程因归档不删除会话导致内存单调增长；淘汰后仅回退全量重读，不影响正确性。
		for k := range s.cache {
			delete(s.cache, k)
			break
		}
	}
	s.cache[id] = pos
	s.mu.Unlock()
}

// NewFileStore stores sessions under dir, creating the directory if it does not
// exist.
func NewFileStore(dir string) (*FileStore, error) {
	path, err := filepath.Abs(dir)
	if err != nil {
		return nil, err
	}
	if err := mkdirAllSync(path); err != nil {
		return nil, err
	}
	return &FileStore{dir: path, cache: map[string]readPos{}}, nil
}

func digest(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])
}

func (s *FileStore) path(id string) string { return filepath.Join(s.dir, digest(id)+".jsonl") }

// lockFile 加锁后复核路径上的文件仍是所持句柄的 inode：Delete 会在持锁时删除锁文件，
// 锁在已删除旧文件上的等待者与新文件的持有者互不排斥，此时换新文件重试。
func lockFile(ctx context.Context, path string) (func() error, error) {
	for {
		lock := flock.New(path)
		ok, err := lock.TryLockContext(ctx, 20*time.Millisecond)
		if err != nil {
			if ctx.Err() != nil {
				return nil, fmt.Errorf("%w: %w", durable.ErrLockUnavailable, ctx.Err())
			}
			return nil, err
		}
		if !ok {
			return nil, durable.ErrLockUnavailable
		}
		current, err := lockCurrent(lock, path)
		if err == nil && current {
			return lock.Close, nil
		}
		if err = errors.Join(err, lock.Close()); err != nil {
			return nil, err
		}
	}
}

// lockCurrent 报告 path 上的文件是否仍是 lock 所持句柄对应的文件。
func lockCurrent(lock *flock.Flock, path string) (bool, error) {
	held, err := lock.Stat()
	if err != nil {
		return false, err
	}
	current, err := os.Stat(path)
	if err != nil {
		return false, ignoreNotExist(err)
	}
	return os.SameFile(held, current), nil
}

func ignoreNotExist(err error) error {
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

// Lock implements Store.
func (s *FileStore) Lock(ctx context.Context, id, name string) (context.Context, func() error, error) {
	unlock, err := lockFile(ctx, filepath.Join(s.dir, digest(id)+"."+digest(name)+".lock"))
	if err != nil {
		return nil, nil, err
	}
	// flock 不会丢失，原样返回 ctx。
	return ctx, unlock, nil
}

// scan 读取文件中 start 偏移之后的完整行，start 为 0 时校验文件头。
// 返回事件、最后一个完整行的起点（没有读到完整行时为 -1）与结束偏移。
func scan(r io.Reader, start int64, id string) (events []Event, tail, end int64, err error) {
	br := bufio.NewReaderSize(r, 64*1024)
	tail, end = -1, start
	for {
		line, err := br.ReadBytes('\n')
		if errors.Is(err, io.EOF) {
			// 没有换行的末尾是写入中崩溃留下的不完整行。
			return events, tail, end, nil
		}
		if err != nil {
			return nil, 0, 0, err
		}
		if end == 0 {
			var h fileHeader
			if json.Unmarshal(line, &h) != nil || h.Version != fileVersion || h.Session != id {
				return nil, 0, 0, agentErrors.Newf(agentErrors.KindInvalidInput, "会话文件头无效")
			}
		} else {
			var batch []Event
			if err := json.Unmarshal(line, &batch); err != nil {
				return nil, 0, 0, fmt.Errorf("会话文件在偏移 %d 处损坏: %w", end, err)
			}
			events = append(events, batch...)
		}
		tail = end
		end += int64(len(line))
	}
}

// stableTail 返回 r 中 [start, size) 的一致内容。读取不加锁，末尾不完整的行可能同时被另一写入者截断重写，
// 分次读取会把新旧内容拼成一行：以换行结尾时其中都是不再变化的完整行，否则反复读取直到两次相同。
func stableTail(r io.ReaderAt, start, size int64) (io.Reader, error) {
	section := io.NewSectionReader(r, start, size-start)
	if size <= start {
		return section, nil
	}
	var last [1]byte
	if n, err := r.ReadAt(last[:], size-1); n == 1 && last[0] == '\n' {
		return section, nil
	} else if err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	var prev []byte
	for first := true; ; first = false {
		cur, err := io.ReadAll(io.NewSectionReader(r, start, size-start))
		if err != nil {
			return nil, err
		}
		if !first && bytes.Equal(cur, prev) {
			return bytes.NewReader(cur), nil
		}
		prev = cur
	}
}

// load 读取会话中序号大于 after 的事件，返回最后序号与文件中完整内容的结束偏移。
func (s *FileStore) load(id string, after int64) (events []Event, last, end int64, err error) {
	f, err := openFile(s.path(id), os.O_RDONLY)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, 0, 0, ErrSessionNotFound
	}
	if err != nil {
		return nil, 0, 0, err
	}
	defer func() { _ = f.Close() }()
	s.mu.Lock()
	pos, cached := s.cache[id]
	s.mu.Unlock()
	start := int64(0)
	if cached && pos.seq-1 <= after && stillAt(f, pos) {
		start = pos.offset
		// 要的是缓存的末事件及其后：从末行起点续读，末行即末批，含该事件。
		if pos.seq > after {
			start = pos.tail
		}
	}
	info, err := f.Stat()
	if err != nil {
		return nil, 0, 0, err
	}
	r, err := stableTail(f, start, info.Size())
	if err != nil {
		return nil, 0, 0, err
	}
	all, tail, end, err := scan(r, start, id)
	if err != nil {
		return nil, 0, 0, err
	}
	last = pos.seq
	if start == 0 {
		last = 0
	}
	if len(all) > 0 {
		last = all[len(all)-1].Seq
	}
	// 没有任何完整批次却不止文件头：首次追加失败或崩溃的残余，会话从未建立。只有完整文件头的是 Fork 出的空会话。
	if last == 0 && (end == 0 || end < info.Size()) {
		return nil, 0, 0, ErrSessionNotFound
	}
	if tail < 0 {
		tail = pos.tail
		if start == 0 {
			tail = 0
		}
	}
	s.putReadPos(id, readPos{offset: end, tail: tail, seq: last})
	n := sort.Search(len(all), func(i int) bool { return all[i].Seq > after })
	return all[n:], last, end, nil
}

// stillAt 报告缓存的位置是否仍指向同一份日志：tail 处是一个完整行，且该行最后的序号与缓存一致
// （只有文件头时为 0）。从 offset 续读只依赖这一前缀，内容相同的重建文件同样可以续读。
// 校验要解码整条末行，代价与末批大小成正比。
func stillAt(f *os.File, pos readPos) bool {
	if pos.offset == 0 {
		return true
	}
	if pos.tail == 0 {
		return pos.seq == 0 && validLine(f, 0, pos.offset) != nil
	}
	line := validLine(f, pos.tail-1, pos.offset)
	var batch []Event
	if line == nil || json.Unmarshal(line[1:], &batch) != nil || len(batch) == 0 {
		return false
	}
	return batch[len(batch)-1].Seq == pos.seq
}

// validLine 读取 [from, to)，它须以换行结尾，from 大于 0 时还须以换行开头；不满足时返回 nil。
func validLine(f *os.File, from, to int64) []byte {
	b := make([]byte, to-from)
	if _, err := f.ReadAt(b, from); err != nil || b[len(b)-1] != '\n' || (from > 0 && b[0] != '\n') {
		return nil
	}
	return b
}

// Read implements Store.
func (s *FileStore) Read(ctx context.Context, id string, after int64) ([]Event, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if err := s.recover(ctx); err != nil {
		return nil, err
	}
	events, _, _, err := s.load(id, after)
	return events, err
}

// Append implements Store.
func (s *FileStore) Append(ctx context.Context, id string, expected int64, events ...Event) (last int64, err error) {
	if err := validID(id); err != nil {
		return 0, err
	}
	unlock, err := lockFile(ctx, s.path(id)+".lock")
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	if err := s.recover(ctx); err != nil {
		return 0, err
	}
	return s.appendLocked(ctx, id, expected, events)
}

// appendLocked 比较序号并追加；调用方持有 id 的会话锁。
func (s *FileStore) appendLocked(ctx context.Context, id string, expected int64, events []Event) (last int64, err error) {
	_, cur, end, err := s.load(id, 1<<62)
	created := errors.Is(err, ErrSessionNotFound)
	if err != nil && !created {
		return 0, err
	}
	if cur != expected {
		return 0, fmt.Errorf("%w：期望序号 %d，当前 %d", ErrSessionConflict, expected, cur)
	}
	if len(events) == 0 {
		return cur, nil
	}
	var buf bytes.Buffer
	// 首次写入的残余也按不存在处理：从头重写文件，并同步目录以覆盖尚未持久化的创建操作。
	if created {
		header, _ := json.Marshal(fileHeader{Session: id, Version: fileVersion})
		buf.Write(append(header, '\n'))
	}
	batch, err := json.Marshal(assign(ctx, events, expected))
	if err != nil {
		return 0, err
	}
	tail := end + int64(buf.Len())
	buf.Write(append(batch, '\n'))
	f, err := openFile(s.path(id), os.O_RDWR|os.O_CREATE)
	if err != nil {
		return 0, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	// 截掉末尾不完整的行，或上次失败的写入留下的残余。
	if err := f.Truncate(end); err != nil {
		return 0, err
	}
	if _, err := f.WriteAt(buf.Bytes(), end); err != nil {
		_ = f.Truncate(end)
		return 0, err
	}
	if err := f.Sync(); err != nil {
		_ = f.Truncate(end)
		return 0, err
	}
	if created {
		if err := syncDir(s.dir); err != nil {
			_ = f.Truncate(end)
			return 0, err
		}
	}
	last = expected + int64(len(events))
	s.putReadPos(id, readPos{offset: end + int64(buf.Len()), tail: tail, seq: last})
	return last, nil
}

// recover 前滚崩溃留下的批量追加。读写前都先调用，提交点之后不会读到缺少事件的会话。
func (s *FileStore) recover(ctx context.Context) error {
	return txnlog.New(s.dir).Recover(ctx, s.applyTxn)
}

// applyTxn 应用提交的批次。提交可能已部分应用，序号已到达的会话跳过。
// 前滚时不取会话锁：提交存在期间，其他写入者都会先在 recover 中等待提交日志锁。
func (s *FileStore) applyTxn(payload []byte) error {
	var batches []struct {
		ID       string
		Expected *int64
		Events   []Event
	}
	if err := json.Unmarshal(payload, &batches); err != nil {
		return fmt.Errorf("批量追加记录损坏: %w", err)
	}
	for _, batch := range batches {
		// 本存储写出的每条记录都有 Expected；没有的是共用目录的 durable.FileStore 的提交。
		if batch.Expected == nil {
			return txnlog.ErrForeign
		}
	}
	for _, batch := range batches {
		if len(batch.Events) == 0 {
			continue
		}
		_, cur, _, err := s.load(batch.ID, 1<<62)
		if err != nil && !errors.Is(err, ErrSessionNotFound) {
			return err
		}
		if cur >= *batch.Expected+int64(len(batch.Events)) {
			continue
		}
		if _, err := s.appendLocked(context.Background(), batch.ID, *batch.Expected, batch.Events); err != nil {
			return err
		}
	}
	return nil
}

// AppendAll implements BatchAppender: it takes the session locks in byte order and
// compares all sequence numbers; the batch commits once the commit file is
// renamed into place. If a step after the commit fails, the error matches
// durable.ErrCommitIncomplete: read the sessions again instead of retrying,
// which would report ErrSessionConflict.
func (s *FileStore) AppendAll(ctx context.Context, batches ...AppendBatch) (lasts []int64, err error) {
	if err := ValidateBatches(batches); err != nil {
		return nil, err
	}
	if len(batches) == 0 {
		return nil, nil
	}
	ids := make([]string, len(batches))
	for i, batch := range batches {
		ids[i] = batch.ID
	}
	sort.Strings(ids)
	for _, id := range ids {
		unlock, lockErr := lockFile(ctx, s.path(id)+".lock")
		if lockErr != nil {
			return nil, lockErr
		}
		defer func() { err = errors.Join(err, unlock()) }()
	}
	if err = s.recover(ctx); err != nil {
		return nil, err
	}
	lasts = make([]int64, len(batches))
	txn := make([]AppendBatch, len(batches))
	for i, batch := range batches {
		_, cur, _, loadErr := s.load(batch.ID, 1<<62)
		if loadErr != nil && !errors.Is(loadErr, ErrSessionNotFound) {
			return nil, loadErr
		}
		if cur != batch.Expected {
			return nil, fmt.Errorf("%w：会话 %q 期望序号 %d，当前 %d", ErrSessionConflict, batch.ID, batch.Expected, cur)
		}
		txn[i] = AppendBatch{ID: batch.ID, Expected: batch.Expected, Events: assign(ctx, batch.Events, batch.Expected)}
		lasts[i] = batch.Expected + int64(len(batch.Events))
	}
	payload, err := json.Marshal(txn)
	if err != nil {
		return nil, err
	}
	committed, err := txnlog.New(s.dir).Commit(ctx, payload, s.applyTxn)
	if err != nil {
		if committed {
			err = fmt.Errorf("%w: %w", durable.ErrCommitIncomplete, err)
		}
		return nil, err
	}
	return lasts, nil
}

// openFile 打开会话文件；Windows 上文件正被删除时重试，之后得到不存在或新文件。
func openFile(path string, flag int) (f *os.File, err error) {
	err = osfs.Retry(func() (err error) {
		f, err = os.OpenFile(path, flag, 0o600) // #nosec G304 -- 路径由存储目录与会话摘要拼成
		return err
	})
	return f, err
}

func syncDir(dir string) error {
	d, err := os.Open(dir) // #nosec G304 -- 只打开存储自身的目录做 fsync
	if err != nil {
		return err
	}
	defer func() { _ = d.Close() }()
	return osfs.SyncDir(d)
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
		if err := syncDir(filepath.Dir(target)); err != nil {
			return err
		}
	}
	return nil
}

// Delete implements Deleter. Except on Windows it also removes the session's
// lock file while holding the lock; every locker re-checks the file identity after acquiring,
// so a waiter on the removed file retries instead of sharing the lock.
func (s *FileStore) Delete(ctx context.Context, id string) (err error) {
	if err := validID(id); err != nil {
		return err
	}
	unlock, err := lockFile(ctx, s.path(id)+".lock")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	if err := s.recover(ctx); err != nil {
		return err
	}
	if err := osfs.Retry(func() error { return os.Remove(s.path(id)) }); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	s.mu.Lock()
	delete(s.cache, id)
	s.mu.Unlock()
	// Windows 不能删除仍被本进程打开的文件，锁文件留在原地。
	var removeErr error
	if runtime.GOOS != "windows" {
		removeErr = ignoreNotExist(os.Remove(s.path(id) + ".lock"))
		removeErr = errors.Join(removeErr, s.removeNamedLocks(ctx, id))
	}
	return errors.Join(removeErr, syncDir(s.dir))
}

// removeNamedLocks 逐个加锁后清理该会话的所有命名锁文件（<digest(id)>.*.lock），
// 避免删除会话后目录中长期残留命名锁文件（D-13）。
func (s *FileStore) removeNamedLocks(ctx context.Context, id string) error {
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return err
	}
	prefix := digest(id) + "."
	var removeErr error
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() || !strings.HasPrefix(name, prefix) || !strings.HasSuffix(name, ".lock") {
			continue
		}
		lockPath := filepath.Join(s.dir, name)
		unlock, err := lockFile(ctx, lockPath)
		if err != nil {
			removeErr = errors.Join(removeErr, err)
			continue
		}
		rmErr := ignoreNotExist(os.Remove(lockPath))
		removeErr = errors.Join(removeErr, rmErr, unlock())
	}
	return removeErr
}

// List implements Store.
func (s *FileStore) List(ctx context.Context) ([]string, error) {
	if err := s.recover(ctx); err != nil {
		return nil, err
	}
	entries, err := os.ReadDir(s.dir)
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, e := range entries {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".jsonl") {
			continue
		}
		f, err := openFile(filepath.Join(s.dir, e.Name()), os.O_RDONLY)
		if errors.Is(err, fs.ErrNotExist) {
			// 列目录之后被 Delete 删除。
			continue
		}
		if err != nil {
			return nil, err
		}
		br := bufio.NewReader(f)
		line, err := br.ReadBytes('\n')
		var batch []byte
		var batchErr error
		if err == nil {
			batch, batchErr = br.ReadBytes('\n')
		}
		_ = f.Close()
		var h fileHeader
		if err != nil || json.Unmarshal(line, &h) != nil || h.Version != fileVersion {
			continue
		}
		// 与 load 一致：文件头之后只有半截批次的会话从未建立。
		if batchErr != nil && len(batch) > 0 {
			continue
		}
		ids = append(ids, h.Session)
	}
	sort.Strings(ids)
	return ids, nil
}

// Fork implements Store: it writes a temporary file under dst's session lock
// and then renames it, so dst either appears complete or does not exist. If
// syncing the directory after the rename fails, dst exists and the error
// matches durable.ErrCommitIncomplete.
func (s *FileStore) Fork(ctx context.Context, src, dst string, upTo int64) (err error) {
	if err := validID(dst); err != nil {
		return err
	}
	unlock, err := lockFile(ctx, s.path(dst)+".lock")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, unlock()) }()
	if err := s.recover(ctx); err != nil {
		return err
	}
	if _, _, _, err := s.load(dst, 1<<62); err == nil {
		return ErrSessionExists
	} else if !errors.Is(err, ErrSessionNotFound) {
		return err
	}
	events, err := s.Read(ctx, src, 0)
	if err != nil {
		return err
	}
	events = forkRange(events, upTo)
	var buf bytes.Buffer
	header, _ := json.Marshal(fileHeader{Session: dst, Version: fileVersion})
	buf.Write(append(header, '\n'))
	if len(events) > 0 {
		batch, err := json.Marshal(events)
		if err != nil {
			return err
		}
		buf.Write(append(batch, '\n'))
	}
	tmp, err := os.CreateTemp(s.dir, ".fork-*")
	if err != nil {
		return err
	}
	name := tmp.Name()
	defer func() { _ = os.Remove(name) }()
	if _, err := tmp.Write(buf.Bytes()); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := osfs.Retry(func() error { return os.Rename(name, s.path(dst)) }); err != nil {
		return err
	}
	if err := syncDir(s.dir); err != nil {
		return fmt.Errorf("%w: %w", durable.ErrCommitIncomplete, err)
	}
	return nil
}
