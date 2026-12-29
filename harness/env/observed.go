package env

import (
	"context"
	"errors"
	"io/fs"
	"slices"
	"sync"

	"github.com/kart-io/goagent/internal/execscope"
)

// Observed 在 FileSystem 上实施"先读后改"：修改已存在的文件前必须经 ReadFile 读过，
// 写入时以读到的版本做条件写入，读取后被外部或其他会话改动则返回 ErrStale；新建文件以
// CreateIfAbsent 写入。观察记录按 ctx 中的会话 ID 隔离，未绑定会话 ID 的调用共享默认桶。
// 自己写入的内容视为当前会话已读。
type Observed struct {
	FileSystem
	mu   sync.Mutex
	seen map[string]map[string]Version
}

// NewObserved 包装 base。
func NewObserved(base FileSystem) *Observed {
	return &Observed{FileSystem: base, seen: map[string]map[string]Version{}}
}

func (o *Observed) getSeen(session, rel string) (Version, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if bucket := o.seen[session]; bucket != nil {
		v, ok := bucket[rel]
		return v, ok
	}
	return "", false
}

func (o *Observed) setSeen(session, rel string, v Version) {
	o.mu.Lock()
	defer o.mu.Unlock()
	bucket := o.seen[session]
	if bucket == nil {
		bucket = map[string]Version{}
		o.seen[session] = bucket
	}
	bucket[rel] = v
}

// ReadFile 读取并记录当前会话的版本。
func (o *Observed) ReadFile(ctx context.Context, p string) ([]byte, Version, error) {
	rel, err := o.Resolve(p)
	if err != nil {
		return nil, "", err
	}
	data, v, err := o.FileSystem.ReadFile(ctx, rel)
	if err != nil {
		return nil, "", err
	}
	o.setSeen(execscope.SessionID(ctx), rel, v)
	return data, v, nil
}

// Peek 读取但不记录，用于编辑前取得当前内容；随后的 WriteFile 仍以读过的版本做条件写入。
func (o *Observed) Peek(ctx context.Context, p string) ([]byte, Version, error) {
	return o.FileSystem.ReadFile(ctx, p)
}

// WriteFile 按当前会话的观察记录约束写入。intent 中的条件被观察记录取代，Perm 保留。
func (o *Observed) WriteFile(ctx context.Context, p string, data []byte, intent WriteIntent) (Version, error) {
	rel, err := o.Resolve(p)
	if err != nil {
		return "", err
	}
	session := execscope.SessionID(ctx)
	_, err = o.Stat(ctx, rel)
	switch {
	case err == nil:
		v, ok := o.getSeen(session, rel)
		if !ok {
			return "", ErrNotObserved
		}
		intent = WriteIntent{IfVersion: v, Perm: intent.Perm}
	case errors.Is(err, fs.ErrNotExist):
		// 读过之后文件被移走或删除，写入依据的内容已不在；清除记录后再写按新建处理。
		if _, ok := o.getSeen(session, rel); ok {
			o.ForgetSession(ctx, rel)
			return "", ErrStale
		}
		intent = WriteIntent{CreateIfAbsent: true, Perm: intent.Perm}
	default:
		return "", err
	}
	v, err := o.FileSystem.WriteFile(ctx, rel, data, intent)
	if err != nil {
		return "", err
	}
	o.setSeen(session, rel, v)
	return v, nil
}

// Remove 删除并清除各会话对该路径的观察记录。
func (o *Observed) Remove(ctx context.Context, p string) error {
	rel, err := entryPath(ctx, o, p)
	if err != nil {
		return err
	}
	if err := o.FileSystem.Remove(ctx, rel); err != nil {
		return err
	}
	o.Forget(rel)
	return nil
}

// Forget 清除各会话对指定路径的观察记录，之后修改须重新读取。路径的写法与 ReadFile 相同。
func (o *Observed) Forget(paths ...string) {
	paths = o.keys(paths)
	o.mu.Lock()
	defer o.mu.Unlock()
	for session := range o.seen {
		o.forget(session, paths...)
	}
}

// ForgetSession 清除当前会话对指定路径的观察记录；不传 paths 时清除当前会话的全部记录。
func (o *Observed) ForgetSession(ctx context.Context, paths ...string) {
	session := execscope.SessionID(ctx)
	keys := o.keys(paths)
	o.mu.Lock()
	defer o.mu.Unlock()
	if len(paths) == 0 {
		delete(o.seen, session)
		return
	}
	o.forget(session, keys...)
}

// keys 把路径换成观察记录的键，并保留原写法：文件被换成链接后，解析得到的是目标而不是原来的键。
func (o *Observed) keys(paths []string) []string {
	out := slices.Clone(paths)
	for _, p := range paths {
		if rel, err := o.Resolve(p); err == nil && rel != p {
			out = append(out, rel)
		}
	}
	return out
}

// forget 要求调用方持有 mu。
func (o *Observed) forget(session string, keys ...string) {
	bucket := o.seen[session]
	for _, key := range keys {
		delete(bucket, key)
	}
	if len(bucket) == 0 {
		delete(o.seen, session)
	}
}
