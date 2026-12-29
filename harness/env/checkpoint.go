package env

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"slices"
	"sort"
	"sync"

	"github.com/kart-io/goagent/internal/execscope"
)

// Change 是经 Checkpointed 改动过的一个文件。
type Change struct {
	Path string
	// Created 表示文件由本次会话新建，回滚时删除。
	Created bool
}

type original struct {
	existed bool
	content []byte
	perm    fs.FileMode
	// unreadable 表示被删除的是读不到目标内容的链接，无法还原。
	unreadable bool
}

// Checkpointed 在每个文件首次被写入或删除前保存原始状态，可列出改动并回滚。
// 只记录经它写入的改动；命令对文件的修改不在记录内。记录按 ctx 中的会话 ID 隔离，
// 未绑定会话 ID 的调用共享默认桶。原始内容留在内存中，直到回滚或 ForgetSession。
type Checkpointed struct {
	FileSystem
	mu        sync.Mutex
	originals map[string]map[string]original
}

// NewCheckpointed 包装 base。
func NewCheckpointed(base FileSystem) *Checkpointed {
	return &Checkpointed{FileSystem: base, originals: map[string]map[string]original{}}
}

// snapshot 读取文件当前状态，调用方须持有 mu。
func (c *Checkpointed) snapshot(ctx context.Context, session, rel string) (original, bool, error) {
	if bucket := c.originals[session]; bucket != nil {
		if _, ok := bucket[rel]; ok {
			return original{}, false, nil
		}
	}
	// rel 是链接而目标已改动过时，用目标登记的原始内容，不能把改动后的内容当成原文。
	if target, err := c.Resolve(rel); err == nil && target != rel {
		if o, ok := c.originals[session][target]; ok && o.existed && !o.unreadable {
			return o, true, nil
		}
	}
	info, err := c.Stat(ctx, rel)
	if errors.Is(err, fs.ErrNotExist) {
		return original{}, true, nil
	}
	if err != nil {
		return original{}, false, err
	}
	if info.IsDir() {
		return original{}, false, fmt.Errorf("%s is a directory", rel)
	}
	data, _, err := c.ReadFile(ctx, rel)
	if err != nil {
		return original{}, false, err
	}
	return original{existed: true, content: data, perm: info.Mode.Perm()}, true, nil
}

func (c *Checkpointed) setOriginal(session, rel string, o original) {
	bucket := c.originals[session]
	if bucket == nil {
		bucket = map[string]original{}
		c.originals[session] = bucket
	}
	bucket[rel] = o
}

func (c *Checkpointed) deleteOriginal(session, rel string) {
	bucket := c.originals[session]
	if bucket == nil {
		return
	}
	delete(bucket, rel)
	if len(bucket) == 0 {
		delete(c.originals, session)
	}
}

// WriteFile 写入后记录当前会话首次修改前的状态；返回错误且文件没有改动时不留记录，
// 发布后才出错、或无法确认是否已改动时保留记录，仍可回滚。
func (c *Checkpointed) WriteFile(ctx context.Context, p string, data []byte, intent WriteIntent) (Version, error) {
	rel, err := c.Resolve(p)
	if err != nil {
		return "", err
	}
	session := execscope.RootSession(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	o, record, err := c.snapshot(ctx, session, rel)
	if err != nil {
		return "", err
	}
	v, err := c.FileSystem.WriteFile(ctx, rel, data, intent)
	if err != nil {
		if record && c.mayHaveWritten(ctx, rel, o, err) {
			c.setOriginal(session, rel, o)
		}
		return "", err
	}
	if record {
		c.setOriginal(session, rel, o)
	}
	return v, nil
}

// mayHaveWritten 在写入报错后判断文件是否可能已更新：发布后的持久化确认也会失败，此时新内容已可见。
func (c *Checkpointed) mayHaveWritten(ctx context.Context, rel string, o original, writeErr error) bool {
	for _, refused := range []error{ErrExists, ErrStale, ErrOutsideWorkspace, ErrReadOnly} {
		if errors.Is(writeErr, refused) {
			return false
		}
	}
	// ctx 可能正是写入失败的原因，核对不随它取消。
	ctx = context.WithoutCancel(ctx)
	info, err := c.Stat(ctx, rel)
	if err != nil {
		return o.existed || !errors.Is(err, fs.ErrNotExist)
	}
	if !o.existed || info.Mode.Perm() != o.perm {
		return true
	}
	data, _, err := c.ReadFile(ctx, rel)
	return err != nil || !bytes.Equal(data, o.content)
}

// Remove 删除成功后记录当前会话的原始状态；文件原本不存在时删除即复原，记录随之清除。
// 被删除的符号链接回滚时恢复为普通文件；目标悬空、在工作区外或不是可读普通文件的链接照样删除，
// 但只登记为改动，Revert 对它返回错误。
func (c *Checkpointed) Remove(ctx context.Context, p string) error {
	rel, err := entryPath(ctx, c, p)
	if err != nil {
		return err
	}
	session := execscope.RootSession(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	o, record, err := c.snapshot(ctx, session, rel)
	if err != nil {
		if info, ok := lookupEntry(ctx, c, rel); !ok || info.Mode&fs.ModeSymlink == 0 {
			return err
		}
		o, record = original{existed: true, unreadable: true}, true
	}
	if err := c.FileSystem.Remove(ctx, rel); err != nil {
		return err
	}
	if record {
		c.setOriginal(session, rel, o)
	}
	if bucket := c.originals[session]; bucket != nil && !bucket[rel].existed {
		c.deleteOriginal(session, rel)
	}
	return nil
}

// ForgetSession accepts the current session's changes: it drops the saved
// originals for paths, or for every path when none are given, so they can no
// longer be reverted and their memory is released. Files are not touched and
// paths without a record are ignored. Originals are kept until reverted or
// forgotten, so long-lived hosts should call it when a session ends.
func (c *Checkpointed) ForgetSession(ctx context.Context, paths ...string) {
	session := execscope.RootSession(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(paths) == 0 {
		delete(c.originals, session)
		return
	}
	for _, p := range paths {
		if rel, err := c.recorded(ctx, session, p); err == nil {
			c.deleteOriginal(session, rel)
		}
	}
}

// recorded 找出 p 对应的记录键，没有记录时返回解析后的路径。调用方须持有 mu。
func (c *Checkpointed) recorded(ctx context.Context, session, p string) (string, error) {
	bucket := c.originals[session]
	// Changes 给出的路径直接可用：文件此后可能只改了大小写，重新解析会得到另一个写法。
	if _, ok := bucket[p]; ok {
		return p, nil
	}
	// 先按条目自身的位置查找：文件被换成链接后，Resolve 得到的是链接目标，不是要回滚的文件。
	rel, err := entryPath(ctx, c, p)
	if _, ok := bucket[rel]; err == nil && !ok {
		rel, err = c.Resolve(p)
	}
	return rel, err
}

// Changes 返回所有会话改动过的文件并集，按路径排序；按会话查询请使用 ChangesFor。
func (c *Checkpointed) Changes() []Change {
	c.mu.Lock()
	defer c.mu.Unlock()
	merged := map[string]bool{}
	for _, bucket := range c.originals {
		for rel, o := range bucket {
			merged[rel] = merged[rel] || !o.existed
		}
	}
	out := make([]Change, 0, len(merged))
	for rel, created := range merged {
		out = append(out, Change{Path: rel, Created: created})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// ChangesFor 返回当前会话改动过的文件，按路径排序。
func (c *Checkpointed) ChangesFor(ctx context.Context) []Change {
	session := execscope.RootSession(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	bucket := c.originals[session]
	out := make([]Change, 0, len(bucket))
	for rel, o := range bucket {
		out = append(out, Change{Path: rel, Created: !o.existed})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Path < out[j].Path })
	return out
}

// unmoved 确认记录的位置没有被后来的符号链接改道：删除只看父目录，写回还要看条目本身。
func (c *Checkpointed) unmoved(ctx context.Context, rel string, write bool) error {
	at, err := entryPath(ctx, c, rel)
	if err == nil && write && sameEntry(ctx, c, rel, at) {
		at, err = c.Resolve(rel)
	}
	if err != nil {
		return err
	}
	if !sameEntry(ctx, c, rel, at) {
		return fmt.Errorf("now resolves to %s through a symbolic link", at)
	}
	return nil
}

// clearEmptyDir 删除占住原文件位置的空目录（含嵌套的空目录）；其中还有任何文件或链接时报错，什么都不删。
func (c *Checkpointed) clearEmptyDir(ctx context.Context, rel string) error {
	info, err := c.Stat(ctx, rel)
	if err != nil || !info.IsDir() {
		return nil // 不存在或不是目录，由随后的写入处理
	}
	var dirs []string
	err = c.Walk(ctx, rel, func(i Info) error {
		if !i.IsDir() {
			return fmt.Errorf("%s is now a directory containing %s", rel, i.Path)
		}
		dirs = append(dirs, i.Path)
		return nil
	})
	if err != nil {
		return err
	}
	for _, dir := range slices.Backward(dirs) {
		if err := c.FileSystem.Remove(ctx, dir); err != nil {
			return err
		}
	}
	return nil
}

// Revert 把当前会话修改过的文件恢复到该会话首次修改前的状态：原有文件写回原内容与权限位，
// 新建的文件被删除；不传 paths 时回滚当前会话全部改动。
// 原文件的位置变成目录时，先删除其中由本会话新建的文件；目录随之为空才删除并写回，否则报错且保留目录。
// 路径解析与越界检查由底层 FileSystem 负责；文件或其父目录后来被换成符号链接的，报错而不写到别处。
// 单个文件失败不影响其余文件，失败的文件保留在 Changes 中。
// 回滚绕过外层的 Observed，之后修改这些文件须重新读取。
func (c *Checkpointed) Revert(ctx context.Context, paths ...string) error {
	session := execscope.RootSession(ctx)
	c.mu.Lock()
	defer c.mu.Unlock()
	bucket := c.originals[session]
	var errs []error
	targets := map[string]bool{}
	if len(paths) == 0 {
		for rel := range bucket {
			targets[rel] = true
		}
	}
	for _, p := range paths {
		rel, err := c.recorded(ctx, session, p)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p, err))
			continue
		}
		if _, ok := bucket[rel]; !ok {
			errs = append(errs, fmt.Errorf("%s has no recorded changes", rel))
			continue
		}
		targets[rel] = true
	}
	// 先删新建的文件再写回原有的：原文件的位置可能已变成目录，里面正是新建的文件。
	order := make([]string, 0, len(targets))
	for rel := range targets {
		order = append(order, rel)
	}
	sort.Slice(order, func(i, j int) bool {
		if a, b := bucket[order[i]].existed, bucket[order[j]].existed; a != b {
			return !a
		}
		return order[i] < order[j]
	})
	for _, rel := range order {
		o := bucket[rel]
		if o.unreadable {
			errs = append(errs, fmt.Errorf("revert %s: it was a symbolic link whose target could not be read; recreate it manually", rel))
			continue
		}
		err := c.unmoved(ctx, rel, o.existed)
		if err != nil {
			errs = append(errs, fmt.Errorf("revert %s: %w", rel, err))
			continue
		}
		if o.existed {
			if err = c.clearEmptyDir(ctx, rel); err == nil {
				_, err = c.FileSystem.WriteFile(ctx, rel, o.content, WriteIntent{Perm: o.perm})
			}
		} else if err = c.FileSystem.Remove(ctx, rel); errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		if err != nil {
			errs = append(errs, fmt.Errorf("revert %s: %w", rel, err))
			continue
		}
		c.deleteOriginal(session, rel)
	}
	return errors.Join(errs...)
}
