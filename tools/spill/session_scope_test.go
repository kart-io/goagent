package spill

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
	"golang.org/x/text/cases"
	"golang.org/x/text/unicode/norm"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// requireReadRejected 断言 reader 会话读 path 被拒，且拒绝文本与“文件不存在”逐字相同，不泄露文件是否存在。
func requireReadRejected(t *testing.T, s *Store, reader, path string) {
	t.Helper()
	ctx := tools.WithSessionID(context.Background(), reader)
	out, err := s.ReadTool().Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"path": path}})
	require.NoError(t, err)
	msg, rejected := tools.RejectedResult(out)
	require.True(t, rejected, "会话 %q 不应读到 %s：%v", reader, path, out.Result)
	require.Equal(t, "spill file "+path+" does not exist (it may have been cleaned up)", msg)
}

// read_spill 只能读本会话写下的文件：其他会话的 spill_path、借 ".." 或多余路径段绕回其他会话目录、
// 根目录下的文件与绝对路径一律按不存在拒绝。
func TestReadSpillScopedToSession(t *testing.T) {
	tests := []struct {
		name           string
		writer, reader string
		path           func(dir, written string) string
	}{
		{"其他会话的 spill_path", "a", "b", func(_, p string) string { return p }},
		{"经本会话目录的 .. 回到其他会话", "a", "b", func(_, p string) string { return sessionDir("b") + "/../" + p }},
		{"经本会话子目录的 .. 回到其他会话", "a", "b", func(_, p string) string { return sessionDir("b") + "/x/../../" + p }},
		{"以 ./ 开头的其他会话路径", "a", "b", func(_, p string) string { return "./" + p }},
		{"其他会话文件的绝对路径", "a", "b", func(dir, p string) string { return filepath.Join(dir, p) }},
		{"本会话目录下多一层路径", "a", "a", func(_, p string) string { return sessionDir("a") + "/" + p }},
		{"本会话以 .. 回到自己的文件", "a", "a", func(_, p string) string { return sessionDir("a") + "/../" + p }},
		{"本会话文件的绝对路径", "a", "a", func(dir, p string) string { return filepath.Join(dir, p) }},
		// 下面几组会话名在改写后曾落到同一个目录。
		{"会话名替换后同名", "a/b", "a_b", func(_, p string) string { return p }},
		{"会话名替换后同名（反向）", "a_b", "a/b", func(_, p string) string { return p }},
		{"空会话读 default 会话", "default", "", func(_, p string) string { return p }},
		{"default 会话读空会话", "", "default", func(_, p string) string { return p }},
		{"截断后前缀相同的超长会话名", strings.Repeat("a", 300) + "1", strings.Repeat("a", 300) + "2", func(_, p string) string { return p }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := New(dir, 10)
			require.NoError(t, err)
			content := strings.Repeat("机密", 50)
			written, _ := spillOnce(t, s, spillCall{tt.writer, "t", "call_0"}, content)
			require.NotEmpty(t, written)
			require.Equal(t, content, readSpill(t, s, tt.writer, written), "写入方会话应能读回自己的文件")

			requireReadRejected(t, s, tt.reader, tt.path(dir, written))
		})
	}
}

// 根目录下或不属于任何会话目录的文件不对模型开放。
func TestReadSpillRejectsFilesOutsideSessionDir(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 10)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, sessionDir("a")), 0o700))
	for _, name := range []string{"page.txt", sessionDir("a") + "/page.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("内容"), 0o600))
	}
	requireReadRejected(t, s, "b", "page.txt")
	requireReadRejected(t, s, "b", sessionDir("a")+"/page.txt")
	requireReadRejected(t, s, "", "page.txt")
}

// 不同会话 ID 得到不同目录名：改写后同名、空与 default、截断后同前缀的 ID 各得不同目录，且每段不超过单段上限。
func TestSessionDirInjective(t *testing.T) {
	long := strings.Repeat("会", 120)
	ids := []string{"s", "default", "", "a/b", "a_b", "a.b", ".", "..", "s_1", "s/1", "\xff", "�", long + "1", long + "2", "ab" + long, strings.Repeat("a", maxNameBytes), strings.Repeat("a", maxNameBytes+1)}
	// 以改写后目录名为 ID 的会话也不能落到原会话的目录。
	ids = append(ids, sessionDir("a/b"), sessionDir(""))
	seen := map[string]string{}
	for _, id := range ids {
		dir := sessionDir(id)
		require.LessOrEqual(t, len(dir), maxNameBytes, "%q", id)
		require.True(t, utf8.ValidString(dir), "%q", id)
		require.NotContains(t, []string{"", ".", ".."}, dir)
		require.False(t, strings.ContainsAny(dir, `/\`), "%q", id)
		if prev, dup := seen[dir]; dup {
			t.Fatalf("会话 %q 与 %q 映射到同一目录 %s", prev, id, dir)
		}
		seen[dir] = id
		require.Equal(t, dir, sessionDir(id), "同一会话必须映射到同一目录")
	}
}

// foldKey 模拟大小写与 Unicode 规范化都不敏感的文件系统（APFS、HFS+、NTFS、ext4 casefold 等）判定同名的方式。
func foldKey(name string) string {
	return norm.NFD.String(cases.Fold().String(norm.NFD.String(name)))
}

// 不同会话 ID 在大小写或 Unicode 规范化不敏感的文件系统上也不能落到同一目录：目录名只用小写 ASCII，
// 折叠与规范化对它不起作用，两两不同的名字折叠后仍两两不同。
func TestSessionDirDistinctUnderCaseAndNormalization(t *testing.T) {
	pairs := []struct{ name, a, b string }{
		{"大小写", "A", "a"},
		{"混合大小写", "Session-1", "session-1"},
		{"开尔文符号与 k", "K", "k"},
		{"预组合与组合字符", "café", "café"},
		{"ß 与 ss", "straße", "strasse"},
		{"全大写与预组合", "CAFÉ", "café"},
		{"韩文音节与字母组合", "한", "한"},
	}
	for _, tt := range pairs {
		t.Run(tt.name, func(t *testing.T) {
			a, b := sessionDir(tt.a), sessionDir(tt.b)
			require.NotEqual(t, foldKey(a), foldKey(b), "会话 %q 与 %q 的目录 %s、%s 在不敏感文件系统上同名", tt.a, tt.b, a, b)
		})
	}
	for _, id := range []string{"A", "K", "café", "café", "会话", "straße", "a.b", "", "s", "default"} {
		require.Regexp(t, `^v1\.[a-z0-9_-]*\.[0-9a-f]{32}$`, sessionDir(id), "%q", id)
	}
	// 前缀保留可读的会话名，便于排查；区分会话靠哈希。
	for id, prefix := range map[string]string{"s": "s", "Session-1": "session-1", "a/b": "a_b", "会话": "__", "": ""} {
		require.True(t, strings.HasPrefix(sessionDir(id), "v1."+prefix+"."), "%q → %s", id, sessionDir(id))
	}
}

// 本会话目录前缀之后只能是一个 spill 文件名：空名、"."、".."、含 "\" 或 NUL、超过单段上限或不以 .txt 结尾的名字
// 都按不存在拒绝，不返回目录读取或系统调用错误（含宿主绝对路径），也不读写入中途的临时文件。
func TestReadSpillRejectsMalformedFileName(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 10)
	require.NoError(t, err)
	sd := sessionDir("a")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, sd), 0o700))
	// 放真实文件，确保拒绝来自名字检查而非文件不存在；Linux 上 "\" 是普通字符。
	for _, f := range []string{`sub\page.txt`, "page", ".goagent-write-1"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, sd, f), []byte("内容"), 0o600))
	}
	for _, name := range []string{"", ".", "..", `sub\page.txt`, "x\x00", "page.txt\x00", "x\x00.txt", "page", ".goagent-write-1", strings.Repeat("a", maxNameBytes) + ".txt"} {
		requireReadRejected(t, s, "a", sd+"/"+name)
	}
}

// legacyDir 是升级前版本的会话目录名：替换 "/"、"\"、"." 与控制字符为 "_"，空会话用 default。
func legacyDir(id string) string {
	if id == "" {
		return "default"
	}
	return sanitize(id)
}

// 升级前写下的文件不能被新版任何会话读到：旧目录名不含 "."，新目录名都以版本段 "v1." 开头，两者不会相同，
// 即使旧目录名恰好等于某个合法会话 ID。
func TestReadSpillIgnoresLegacyLayout(t *testing.T) {
	ids := []string{"", "default", "a_b", "a/b", "a.b", "s", "session-1", "A", "会话"}
	for _, writer := range ids {
		require.NotContains(t, legacyDir(writer), ".", "旧目录名不含点")
		for _, reader := range ids {
			require.NotEqual(t, legacyDir(writer), sessionDir(reader), "旧会话 %q 的目录被新会话 %q 沿用", writer, reader)
		}
	}
	dir := t.TempDir()
	s, err := New(dir, 10)
	require.NoError(t, err)
	var legacy []string
	for _, writer := range ids {
		name := legacyDir(writer) + "/t-c.txt"
		require.NoError(t, os.MkdirAll(filepath.Join(dir, legacyDir(writer)), 0o700))
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte("旧版机密"), 0o600))
		legacy = append(legacy, name)
	}
	for _, reader := range ids {
		for _, name := range legacy {
			requireReadRejected(t, s, reader, name)
		}
	}
}

// 本会话目录里的符号链接不能把读取带到会话目录以外，哪怕目标仍在 spill 根目录内；会话目录本身是链接时同样拒绝。
func TestReadSpillRejectsSymlinks(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 10)
	require.NoError(t, err)
	victim, _ := spillOnce(t, s, spillCall{"b", "t", "c"}, strings.Repeat("机密", 50))
	require.NotEmpty(t, victim)
	sd := sessionDir("a")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, sd), 0o700))
	require.NoError(t, os.Symlink(filepath.Join(dir, victim), filepath.Join(dir, sd, "file.txt")))
	require.NoError(t, os.Symlink(dir, filepath.Join(dir, sd, "root.txt")))
	requireReadRejected(t, s, "a", sd+"/file.txt")
	requireReadRejected(t, s, "a", sd+"/root.txt")

	// 会话 c 的目录是指向会话 b 目录的链接。
	require.NoError(t, os.Symlink(filepath.Join(dir, sessionDir("b")), filepath.Join(dir, sessionDir("c"))))
	requireReadRejected(t, s, "c", sessionDir("c")+"/"+filepath.Base(victim))
}

// 名字合法但读取失败（这里是同名目录）时返回错误，错误文本不含宿主绝对路径。
func TestReadSpillErrorHidesHostPath(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 10)
	require.NoError(t, err)
	name := sessionDir("a") + "/d.txt"
	require.NoError(t, os.MkdirAll(filepath.Join(dir, name), 0o700))
	_, err = s.ReadTool().Invoke(tools.WithSessionID(context.Background(), "a"), &interfaces.ToolInput{Args: map[string]any{"path": name}})
	require.Error(t, err)
	require.NotContains(t, err.Error(), dir)
	require.Contains(t, err.Error(), name)
}
