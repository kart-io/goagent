package skills

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"path"
	"strings"

	agenterrors "github.com/kart-io/goagent/errors"
)

// DiscoverFS is Discover for a generic fs.FS whose top-level directories are
// skills (<name>/SKILL.md), such as an embed.FS or os.Root.FS(). source labels
// the origin in Metadata.Source ("<source>/<name>/SKILL.md") and is used
// verbatim, so it may be a URL such as "embed://builtin".
//
// Whether symbolic links are followed is decided by fsys, not by this
// package: embed.FS has none, os.Root.FS() confines them to the root, while
// os.DirFS follows them without any boundary. The caller is responsible for
// passing an fs.FS whose behavior it trusts. Files are checked with fs.Stat
// before they are opened, so a FIFO or device is rejected instead of blocking;
// fs.FS offers no way to close the window in which a file is replaced between
// the two. The returned Catalog holds no
// handles beyond fsys itself, which the caller keeps ownership of; Close
// only marks the Catalog closed.
//
// A SKILL.md that is a dangling link is an error, as in Discover, if fsys
// implements fs.ReadLinkFS; otherwise the directory looks like one without a
// SKILL.md and is skipped.
func DiscoverFS(ctx context.Context, fsys fs.FS, source string, opts DiscoverOptions) (*Catalog, error) {
	if fsys == nil {
		return nil, agenterrors.New(agenterrors.KindInvalidConfig, "nil skill source fs")
	}
	return discoverSources(ctx, opts, &fsSource{fsys: fsys, dir: ".", label: source})
}

// fsSource reads one directory of an fs.FS; dir is "." for the top level.
type fsSource struct {
	fsys  fs.FS
	dir   string
	label string
}

// sourcePath 不用 path.Join 拼接标签：标签可以是 URL，Clean 会把其中的 // 合并。
func (s *fsSource) sourcePath(skill string) string {
	label := s.label
	if label != "" && !strings.HasSuffix(label, "/") {
		label += "/"
	}
	return label + path.Join(skill, ManifestFile)
}

func (s *fsSource) resolve(name string) (string, error) {
	full := path.Join(s.dir, name)
	if !fs.ValidPath(full) || (s.dir != "." && full != s.dir && !strings.HasPrefix(full, s.dir+"/")) {
		return "", &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	return full, nil
}

func (s *fsSource) readDir(name string, remaining *int) (_ []fs.DirEntry, err error) {
	full, err := s.resolve(name)
	if err != nil {
		return nil, err
	}
	f, err := s.fsys.Open(full)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	dir, ok := f.(fs.ReadDirFile)
	if !ok {
		return nil, &fs.PathError{Op: "readdir", Path: full, Err: agenterrors.New(agenterrors.KindInvalidInput, "not a directory")}
	}
	// ReadDir(n) 可以只返回一部分，须读到 io.EOF、空批次或超出条目上限为止。
	var entries []fs.DirEntry
	for count := readDirCount(*remaining); count < 0 || len(entries) < count; {
		n := count
		if n > 0 {
			n -= len(entries)
		}
		batch, err := dir.ReadDir(n)
		entries = append(entries, batch...)
		if err != nil && !errors.Is(err, io.EOF) {
			return nil, err
		}
		if err != nil || len(batch) == 0 || n < 0 {
			break
		}
	}
	return takeEntries(entries, remaining)
}

func (s *fsSource) readFile(name string, limit int64) (_ []byte, err error) {
	full, err := s.resolve(name)
	if err != nil {
		return nil, err
	}
	// 打开命名管道会一直等待写入者，且 fs.FS 不能指定非阻塞打开，只能先查类型。
	info, err := fs.Stat(s.fsys, full)
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, errNotRegular()
	}
	f, err := s.fsys.Open(full)
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, f.Close()) }()
	info, err = f.Stat()
	if err != nil {
		return nil, err
	}
	return readLimited(f, info, limit)
}

func (s *fsSource) lstat(name string) (fs.FileInfo, error) {
	full, err := s.resolve(name)
	if err != nil {
		return nil, err
	}
	return fs.Lstat(s.fsys, full)
}

func (s *fsSource) openChild(name string) (source, error) {
	full, err := s.resolve(name)
	if err != nil {
		return nil, err
	}
	info, err := fs.Stat(s.fsys, full)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, &fs.PathError{Op: "open", Path: full, Err: agenterrors.New(agenterrors.KindInvalidInput, "not a directory")}
	}
	return &fsSource{fsys: s.fsys, dir: full, label: s.label}, nil
}

func (s *fsSource) close() error { return nil }
