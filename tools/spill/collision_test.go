package spill

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

type spillCall struct{ session, tool, id string }

// spillOnce 以 call 的身份调用返回 content 的工具，返回模型看到的 spill_path（写入失败时为空）与完整替换结果。
func spillOnce(t *testing.T, s *Store, c spillCall, content string) (string, map[string]any) {
	t.Helper()
	d := dispatcher(t, s, fixed(c.tool, content))
	ctx := tools.WithSessionID(context.Background(), c.session)
	out, err := d.Invoke(ctx, tools.ToolRequest{Name: c.tool, Input: &interfaces.ToolInput{CallID: c.id, Args: map[string]any{}}})
	require.NoError(t, err)
	res := out.Result.(map[string]any)
	path, _ := res["spill_path"].(string)
	return path, res
}

// readSpill 以 session 的身份经模型可见的 read_spill 读回 path 的全部内容（去掉行号）。读取方是同一目录上
// MaxBytes 足够大的 Store，一次读完，不受被测 Store 的输出上限截断。
func readSpill(t *testing.T, s *Store, session, path string) string {
	t.Helper()
	reader, err := New(s.Dir(), 1<<20)
	require.NoError(t, err)
	ctx := tools.WithSessionID(context.Background(), session)
	out, err := reader.ReadTool().Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"path": path}})
	require.NoError(t, err)
	require.True(t, out.Success, "read_spill 应能读到 %s", path)
	var lines []string
	for _, line := range strings.Split(strings.TrimSuffix(out.Result.(map[string]any)["content"].(string), "\n"), "\n") {
		_, text, _ := strings.Cut(line, "\t")
		lines = append(lines, text)
	}
	return strings.Join(lines, "\n")
}

// requireNoTempFiles 断言目录中没有发布过程遗留的临时文件。
func requireNoTempFiles(t *testing.T, dir string) {
	t.Helper()
	require.NoError(t, filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		require.False(t, strings.HasPrefix(d.Name(), ".goagent-write-"), "遗留临时文件 %s", p)
		return nil
	}))
}

// 命名映射有损或 CallID 重复时，后一次落盘不得覆盖前一次：两次调用各拿到不同的 spill_path，经 read_spill 各自读回自己的内容。
func TestSpillNameCollisionsDoNotOverwrite(t *testing.T) {
	tests := []struct {
		name          string
		first, second spillCall
	}{
		{"同会话重复使用 CallID", spillCall{"s", "t", "call_0"}, spillCall{"s", "t", "call_0"}},
		{"会话名替换后同名", spillCall{"a/b", "t", "1"}, spillCall{"a_b", "t", "1"}},
		{"CallID 替换后同名", spillCall{"s", "t", "x.y"}, spillCall{"s", "t", "x_y"}},
		{"工具名与 CallID 的分隔符有歧义", spillCall{"s", "a-b", "c"}, spillCall{"s", "a", "b-c"}},
		{"空会话与 default 会话同名", spillCall{"", "t", "1"}, spillCall{"default", "t", "1"}},
		{"两次调用都没有会话", spillCall{"", "t", "1"}, spillCall{"", "t", "1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := New(dir, 10)
			require.NoError(t, err)
			firstContent, secondContent := strings.Repeat("甲", 100), strings.Repeat("乙", 100)

			firstPath, _ := spillOnce(t, s, tt.first, firstContent)
			secondPath, _ := spillOnce(t, s, tt.second, secondContent)
			require.NotEmpty(t, firstPath)
			require.NotEmpty(t, secondPath)
			require.NotEqual(t, firstPath, secondPath)
			require.Equal(t, firstContent, readSpill(t, s, tt.first.session, firstPath), "先落盘的结果被覆盖")
			require.Equal(t, secondContent, readSpill(t, s, tt.second.session, secondPath))
			requireNoTempFiles(t, dir)
		})
	}
}

// 会话目录中已有同名文件时保持原样，新结果落到带后缀的新文件。
func TestSpillKeepsExistingFile(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 10)
	require.NoError(t, err)
	sd := sessionDir("s")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, sd), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, sd, "t-1.txt"), []byte("旧结果"), 0o600))

	content := strings.Repeat("新", 100)
	path, _ := spillOnce(t, s, spillCall{"s", "t", "1"}, content)
	require.NotEqual(t, sd+"/t-1.txt", path)
	require.Regexp(t, `^`+regexp.QuoteMeta(sd)+`/t-1-[0-9a-f]{16}\.txt$`, path)
	require.Equal(t, "旧结果", readSpill(t, s, "s", sd+"/t-1.txt"))
	require.Equal(t, content, readSpill(t, s, "s", path))
	requireNoTempFiles(t, dir)
}

// 并发落盘同一个 CallID（含不同 Store 实例共用目录）时每次调用拿到不同路径，文件内容与调用一一对应。
func TestSpillConcurrentSameCallID(t *testing.T) {
	dir := t.TempDir()
	const writers = 16
	paths := make([]string, writers)
	start := make(chan struct{})
	var wg sync.WaitGroup
	for i := range writers {
		s, err := New(dir, 10)
		require.NoError(t, err)
		d := dispatcher(t, s, fixed("t", fmt.Sprintf("%02d", i)+strings.Repeat("x", 100)))
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			ctx := tools.WithSessionID(context.Background(), "s")
			out, err := d.Invoke(ctx, tools.ToolRequest{Name: "t", Input: &interfaces.ToolInput{CallID: "same", Args: map[string]any{}}})
			if err == nil {
				paths[i], _ = out.Result.(map[string]any)["spill_path"].(string)
			}
		}()
	}
	close(start)
	wg.Wait()

	s, err := New(dir, 10)
	require.NoError(t, err)
	seen := map[string]bool{}
	for i, p := range paths {
		require.NotEmpty(t, p, "第 %d 次调用没有落盘", i)
		require.False(t, seen[p], "路径 %s 被多次返回", p)
		seen[p] = true
		require.Equal(t, fmt.Sprintf("%02d", i)+strings.Repeat("x", 100), readSpill(t, s, "s", p))
	}
	requireNoTempFiles(t, dir)
}

// 随机后缀也被占用时返回错误并退化为只给预览，已有文件不被覆盖。
func TestSpillSecondCollisionFailsWithoutOverwrite(t *testing.T) {
	orig := randomID
	t.Cleanup(func() { randomID = orig })
	randomID = func() (string, error) { return "0000000000000000", nil }

	dir := t.TempDir()
	s, err := New(dir, 10)
	require.NoError(t, err)
	sd := sessionDir("s")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, sd), 0o700))
	existing := map[string]string{sd + "/t-1.txt": "原名文件", sd + "/t-1-0000000000000000.txt": "后缀文件"}
	for name, content := range existing {
		require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600))
	}

	path, res := spillOnce(t, s, spillCall{"s", "t", "1"}, strings.Repeat("新", 100))
	require.Empty(t, path)
	require.Contains(t, res["note"], "could not be saved")
	require.NotEmpty(t, res["preview"])
	for name, content := range existing {
		require.Equal(t, content, readSpill(t, s, "s", name))
	}
	requireNoTempFiles(t, dir)
}

// 写入前 ctx 已结束时返回错误，不留下目标文件或临时文件。
func TestSpillWriteCanceledLeavesNothing(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 10)
	require.NoError(t, err)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = s.write(ctx, &tools.Call{SessionID: "s", Tool: "t", CallID: "1"}, []byte("内容"))
	require.ErrorIs(t, err, context.Canceled)
	_, err = os.Stat(filepath.Join(dir, sessionDir("s"), "t-1.txt"))
	require.ErrorIs(t, err, fs.ErrNotExist)
	requireNoTempFiles(t, dir)
}

// 名字接近或超过单段上限时仍能落盘，碰撞后加上随机后缀也不超限，不退化为只给预览。
func TestSpillLongNamesStillSpillAfterCollision(t *testing.T) {
	// 工具名、"-" 与 CallID 合起来恰好占满为后缀预留后的 234 字节。
	fill := maxNameBytes - suffixBytes - len(".txt") - len("t-")
	tests := []struct {
		name          string
		first, second spillCall
	}{
		{"文件名恰好占满预留后的上限", spillCall{"s", "t", strings.Repeat("a", fill)}, spillCall{"s", "t", strings.Repeat("a", fill)}},
		{"文件名比上限多一个字节", spillCall{"s", "t", strings.Repeat("a", fill+1)}, spillCall{"s", "t", strings.Repeat("a", fill+1)}},
		{"原名合法但加后缀会超限", spillCall{"s", "t", strings.Repeat("a", maxNameBytes-len(".txt")-len("t-"))}, spillCall{"s", "t", strings.Repeat("a", maxNameBytes-len(".txt")-len("t-"))}},
		{"超长多字节 CallID", spillCall{"s", "t", strings.Repeat("调", 200)}, spillCall{"s", "t", strings.Repeat("调", 200)}},
		{"超长工具名", spillCall{"s", strings.Repeat("工", 120), "1"}, spillCall{"s", strings.Repeat("工", 120), "1"}},
		{"超长会话名", spillCall{strings.Repeat("会", 120), "t", "1"}, spillCall{strings.Repeat("会", 120), "t", "1"}},
		// 非法字节替换为 3 字节的 U+FFFD，替换后才超限；先截断再替换会超限。
		{"字符替换后变长的 CallID", spillCall{"s", "t", strings.Repeat("\xff", 100)}, spillCall{"s", "t", strings.Repeat("\xff", 100)}},
		{"截断后前缀相同的不同 CallID", spillCall{"s", "t", strings.Repeat("a", 300) + "1"}, spillCall{"s", "t", strings.Repeat("a", 300) + "2"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			s, err := New(dir, 10)
			require.NoError(t, err)
			firstContent, secondContent := strings.Repeat("甲", 100), strings.Repeat("乙", 100)

			firstPath, res := spillOnce(t, s, tt.first, firstContent)
			require.NotEmpty(t, firstPath, "首次落盘退化为预览：%v", res["note"])
			secondPath, res := spillOnce(t, s, tt.second, secondContent)
			require.NotEmpty(t, secondPath, "碰撞后落盘退化为预览：%v", res["note"])
			require.NotEqual(t, firstPath, secondPath)
			for _, p := range []string{firstPath, secondPath} {
				for _, seg := range strings.Split(p, "/") {
					require.LessOrEqual(t, len(seg), maxNameBytes, "路径段超限：%s", seg)
					require.True(t, utf8.ValidString(seg), "截断切开了多字节字符：%q", seg)
				}
			}
			require.Equal(t, firstContent, readSpill(t, s, tt.first.session, firstPath))
			require.Equal(t, secondContent, readSpill(t, s, tt.second.session, secondPath))
			requireNoTempFiles(t, dir)
		})
	}
}

// 不超限的名字原样保留，超限的名字截到字符边界并接上整段哈希，结果恰好不超过上限。
func TestFitName(t *testing.T) {
	tests := []struct {
		name string
		in   string
		max  int
		same bool
	}{
		{"未超限原样保留", strings.Repeat("a", 10), 10, true},
		{"恰好等于上限", strings.Repeat("a", 234), 234, true},
		{"超限一个字节", strings.Repeat("a", 235), 234, false},
		{"ASCII 超限", strings.Repeat("a", 300), 234, false},
		{"多字节字符跨越截断点", "ab" + strings.Repeat("调", 100), 234, false}, // 截断点 217 落在第 72 个“调”中间
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := fitName(tt.in, tt.max)
			require.LessOrEqual(t, len(got), tt.max)
			require.True(t, utf8.ValidString(got))
			if tt.same {
				require.Equal(t, tt.in, got)
				return
			}
			require.Regexp(t, `-[0-9a-f]{16}$`, got)
			require.Equal(t, got, fitName(tt.in, tt.max), "同一名字必须映射到同一结果")
			require.NotEqual(t, got, fitName(tt.in+"x", tt.max), "前缀相同的不同名字必须可区分")
		})
	}
}
