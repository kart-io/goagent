package revision

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/internal/dirsync"
)

// FileArchive 保留目录句柄，以只增不改的 JSON 对象存放全部资源。
// 目录必须由可信调用方拥有；文件系统须支持硬链接和目录同步。
type FileArchive struct {
	mu       sync.RWMutex
	root     *os.Root
	closed   bool
	closeErr error
}

var _ Archive = (*FileArchive)(nil)

// Open 创建或打开归档目录。新建的每级目录都会同步其父目录，同步失败时返回错误。
// 后续操作始终相对于保留的目录句柄。
func Open(dir string) (*FileArchive, error) {
	if err := mkdirAllSync(filepath.Clean(dir)); err != nil {
		return nil, err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	return &FileArchive{root: root}, nil
}

// mkdirAllSync 逐级创建缺失目录并同步其父目录，防止掉电后丢失新建目录及其中已确认写入的归档。
func mkdirAllSync(dir string) error {
	info, err := os.Stat(dir)
	if err == nil {
		if !info.IsDir() {
			return &os.PathError{Op: "mkdir", Path: dir, Err: syscall.ENOTDIR}
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	parent := filepath.Dir(dir)
	if parent != dir {
		if err := mkdirAllSync(parent); err != nil {
			return err
		}
	}
	mkdirErr := os.Mkdir(dir, 0o700)
	if mkdirErr != nil && !errors.Is(mkdirErr, fs.ErrExist) {
		return mkdirErr
	}
	if err := syncPath(parent); err != nil {
		if mkdirErr == nil {
			// 撤回本次创建，否则重试时目录已存在，会跳过同步。
			err = errors.Join(err, os.Remove(dir))
		}
		return fmt.Errorf("同步归档目录的父目录失败：%w", err)
	}
	return nil
}

func syncPath(path string) error {
	dir, err := os.Open(path) // #nosec G304 -- 只打开归档根目录及其上级目录做 fsync
	if err != nil {
		return err
	}
	return errors.Join(dirsync.Sync(dir), dir.Close())
}

// Put 封存副本并原子发布；相同内容去重，已有损坏对象报错且绝不覆盖。
func (a *FileArchive) Put(ctx context.Context, def Definition, files map[string][]byte) (AgentRevision, error) {
	if err := ctx.Err(); err != nil {
		return AgentRevision{}, err
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if err := a.ready(ctx); err != nil {
		return AgentRevision{}, err
	}
	rev, err := Seal(def, files)
	if err != nil {
		return AgentRevision{}, err
	}
	if err = ctx.Err(); err != nil {
		return AgentRevision{}, err
	}
	if old, err := a.load(ctx, rev.ID); err == nil {
		if err := a.syncDirectory(); err != nil {
			return AgentRevision{}, err
		}
		return old, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		return AgentRevision{}, err
	}
	data, err := json.Marshal(rev)
	if err != nil {
		return AgentRevision{}, err
	}
	if len(data) > constants.MaxRevisionArchiveBytes {
		return AgentRevision{}, invalid("归档超过字节上限")
	}
	// 随机名称配合 O_EXCL，临时文件同样只通过保留的根目录访问。
	name := tempPrefix + rand.Text() + tempSuffix
	f, err := a.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return AgentRevision{}, err
	}
	defer func() { _ = a.root.Remove(name) }()
	_, writeErr := f.Write(data)
	if writeErr == nil {
		writeErr = f.Sync()
	}
	writeErr = errors.Join(writeErr, f.Close())
	if writeErr != nil {
		return AgentRevision{}, writeErr
	}
	if err := ctx.Err(); err != nil {
		return AgentRevision{}, err
	}
	// Link 是跨句柄、跨进程的 create-if-absent；Rename 会覆盖目标，不能用于这里。
	if err = a.root.Link(name, rev.ID+".json"); err != nil {
		if !errors.Is(err, fs.ErrExist) {
			return AgentRevision{}, err
		}
		old, err := a.load(ctx, rev.ID)
		if err != nil {
			return AgentRevision{}, err
		}
		if err := a.syncDirectory(); err != nil {
			return AgentRevision{}, err
		}
		return old, nil
	}
	// 对象已发布：临时文件由 defer 删除，删除失败只留下可由 PruneTemp 回收的文件，不影响结果。
	if err := a.syncDirectory(); err != nil {
		return AgentRevision{}, err
	}
	return rev, nil
}

const (
	tempPrefix = ".revision-"
	tempSuffix = ".tmp"
)

// PruneTemp 删除崩溃遗留、修改时间早于 olderThan 的发布临时文件，不触碰已发布对象。
// 归档可由多个进程共用，仍在写入且已超过该时长的临时文件会被删除，其 Put 返回错误且不发布；
// 因此 olderThan 须大于最长一次写入。
func (a *FileArchive) PruneTemp(ctx context.Context, olderThan time.Duration) (err error) {
	if olderThan < 0 {
		return invalid("临时文件保留时长不能为负：%v", olderThan)
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if err := a.ready(ctx); err != nil {
		return err
	}
	dir, err := a.root.Open(".")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return err
	}
	// wallclock: 与文件系统修改时间比较，只能使用系统时钟。
	cutoff := time.Now().Add(-olderThan)
	var errs []error
	for _, entry := range entries {
		if err := ctx.Err(); err != nil {
			return errors.Join(append(errs, err)...)
		}
		name := entry.Name()
		if !entry.Type().IsRegular() || !strings.HasPrefix(name, tempPrefix) || !strings.HasSuffix(name, tempSuffix) {
			continue
		}
		// Info 失败通常是文件已被并发删除或发布，跳过即可。
		if info, err := entry.Info(); err != nil || !info.ModTime().Before(cutoff) {
			continue
		}
		if err := a.root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// Load 校验大小、严格结构、规范字节和内容摘要，返回独立拥有的数据。
func (a *FileArchive) Load(ctx context.Context, id string) (AgentRevision, error) {
	if err := ctx.Err(); err != nil {
		return AgentRevision{}, err
	}
	a.mu.RLock()
	defer a.mu.RUnlock()
	if err := a.ready(ctx); err != nil {
		return AgentRevision{}, err
	}
	return a.load(ctx, id)
}

func (a *FileArchive) ready(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if a.closed || a.root == nil {
		return fs.ErrClosed
	}
	return nil
}

func (a *FileArchive) load(ctx context.Context, id string) (_ AgentRevision, err error) {
	if !validDigest(id) {
		return AgentRevision{}, invalid("修订标识必须是小写 SHA-256 摘要")
	}
	name := id + ".json"
	info, err := a.root.Lstat(name)
	if err != nil {
		return AgentRevision{}, err
	}
	if !info.Mode().IsRegular() {
		return AgentRevision{}, invalid("归档必须是普通文件")
	}
	if info.Size() > constants.MaxRevisionArchiveBytes {
		return AgentRevision{}, invalid("归档超过字节上限")
	}
	// 非阻塞打开可避免被替换为 FIFO 后挂起；打开后重新确认文件种类与大小。
	f, err := a.root.OpenFile(name, os.O_RDONLY|syscall.O_NONBLOCK, 0)
	if err != nil {
		return AgentRevision{}, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	opened, err := f.Stat()
	if err != nil {
		return AgentRevision{}, err
	}
	if !opened.Mode().IsRegular() || !os.SameFile(info, opened) {
		return AgentRevision{}, invalid("归档文件已改变")
	}
	if opened.Size() > constants.MaxRevisionArchiveBytes {
		return AgentRevision{}, invalid("归档超过字节上限")
	}
	data, err := io.ReadAll(io.LimitReader(f, constants.MaxRevisionArchiveBytes+1))
	if err != nil {
		return AgentRevision{}, err
	}
	if len(data) > constants.MaxRevisionArchiveBytes {
		return AgentRevision{}, invalid("归档超过字节上限")
	}
	if err := ctx.Err(); err != nil {
		return AgentRevision{}, err
	}
	if err := checkArchiveJSON(data); err != nil {
		return AgentRevision{}, err
	}
	var rev AgentRevision
	if err := json.Unmarshal(data, &rev, json.Strict); err != nil {
		return AgentRevision{}, invalid("归档结构无效：%v", err)
	}
	if rev.ID != id {
		return AgentRevision{}, invalid("归档标识与文件名不符")
	}
	sealed, err := Seal(rev.Definition, rev.Files)
	if err != nil {
		return AgentRevision{}, err
	}
	if sealed.ID != id {
		return AgentRevision{}, invalid("归档摘要与内容不符")
	}
	canonical, err := json.Marshal(sealed)
	if err != nil {
		return AgentRevision{}, err
	}
	if !bytes.Equal(data, canonical) {
		return AgentRevision{}, invalid("归档字节不是规范编码")
	}
	if err := ctx.Err(); err != nil {
		return AgentRevision{}, err
	}
	return sealed, nil
}

// 在结构解码与 base64 分配前，检查嵌套、定义大小和文件数量/大小。
func checkArchiveJSON(data []byte) error {
	dec := json.NewDecoder(bytes.NewReader(data), json.Strict)
	files, fileCount, fileKey := false, 0, true
	definitionStart := int64(-1)
	for {
		before := dec.InputOffset()
		tok, err := dec.ReadToken()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return invalid("归档 JSON 无效：%v", err)
		}
		depth := dec.StackDepth()
		if depth > constants.MaxRevisionJSONDepth+2 {
			return invalid("归档 JSON 嵌套超过上限")
		}
		// 只在顶层成员开始对象时取路径，避免长键下的数组每个元素重复复制祖先键名。
		pointer := ""
		if depth == 2 && tok.Kind() == '{' {
			pointer = string(dec.StackPointer())
			if pointer == "/definition" {
				definitionStart = before
			}
		}
		if definitionStart >= 0 {
			if dec.InputOffset()-definitionStart > constants.MaxRevisionDefinitionBytes+1 {
				return invalid("定义超过字节上限")
			}
			if depth == 1 && tok.Kind() == '}' {
				definitionStart = -1
			}
		}
		if pointer == "/files" && tok.Kind() == '{' {
			files = true
			continue
		}
		if files {
			if depth == 1 && tok.Kind() == '}' {
				files = false
				continue
			}
			if depth != 2 || tok.Kind() != '"' {
				return invalid("文件映射必须包含路径与 base64 字符串")
			}
			if fileKey {
				fileCount++
				if fileCount > constants.MaxRevisionFiles {
					return invalid("文件数量超过上限")
				}
			} else if len(tok.String()) > ((constants.MaxRevisionFileBytes+2)/3)*4 {
				return invalid("文件超过字节上限")
			}
			fileKey = !fileKey
		}
	}
}

func (a *FileArchive) syncDirectory() (err error) {
	dir, err := a.root.Open(".")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, dir.Close()) }()
	if err := dirsync.Sync(dir); err != nil {
		return fmt.Errorf("同步归档目录失败：%w", err)
	}
	return nil
}

// Close 等待正在进行的操作完成后释放目录句柄，可重复调用。
func (a *FileArchive) Close() error {
	a.mu.Lock()
	defer a.mu.Unlock()
	if !a.closed {
		a.closed = true
		if a.root != nil {
			a.closeErr = a.root.Close()
		}
	}
	return a.closeErr
}
