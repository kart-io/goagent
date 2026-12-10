package spill

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

func readVia(t *testing.T, d *tools.Dispatcher, ctx context.Context, args map[string]any) map[string]any {
	t.Helper()
	out, err := d.Invoke(ctx, tools.ToolRequest{Name: constants.ToolReadSpill, Input: &interfaces.ToolInput{Args: args}})
	require.NoError(t, err)
	require.True(t, out.Success)
	return out.Result.(map[string]any)
}

// 默认参数下经同一钩子分页读完大文件：每页都有内容、不再落盘，拼起来与原文一致。
func TestReadSpillPagesLargeResultWithinMaxBytes(t *testing.T) {
	const maxBytes = 32 << 10
	s, err := New(t.TempDir(), maxBytes)
	require.NoError(t, err)
	var lines []string
	for i := range 3000 {
		lines = append(lines, fmt.Sprintf("第%04d行 %s", i, strings.Repeat("x", 90)))
	}
	original := strings.Join(lines, "\n")
	d := dispatcher(t, s, fixed("fetch", original))
	ctx := tools.WithSessionID(context.Background(), "s")
	out, err := d.Invoke(ctx, tools.ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{CallID: "c", Args: map[string]any{}}})
	require.NoError(t, err)
	path := out.Result.(map[string]any)["spill_path"].(string)

	var got []string
	offset, pages := 1, 0
	for {
		res := readVia(t, d, ctx, map[string]any{"path": path, "offset": float64(offset)})
		require.Nil(t, res["truncated"], "read_spill 的输出不应再次落盘")
		content := res["content"].(string)
		require.NotEmpty(t, content)
		require.LessOrEqual(t, len(content), maxBytes)
		for _, line := range strings.Split(strings.TrimSuffix(content, "\n"), "\n") {
			_, text, _ := strings.Cut(line, "\t")
			got = append(got, text)
		}
		pages++
		end := res["end_line"].(int)
		if end == res["total_lines"].(int) {
			require.Nil(t, res["note"])
			break
		}
		require.Contains(t, res["note"], fmt.Sprintf("offset %d", end+1))
		offset = end + 1
	}
	require.Greater(t, pages, 1)
	require.Equal(t, original, strings.Join(got, "\n"))
}

// 单行超过 MaxBytes 时截断这一行并说明，下一页从下一行开始。
func TestReadSpillCutsLineLongerThanMaxBytes(t *testing.T) {
	dir := t.TempDir()
	s, err := NewWithConfig(dir, Config{MaxBytes: 100})
	require.NoError(t, err)
	page := sessionDir("s") + "/long.txt"
	require.NoError(t, os.MkdirAll(filepath.Join(dir, sessionDir("s")), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, page), []byte(strings.Repeat("长", 500)+"\n短\n"), 0o600))
	ctx := tools.WithSessionID(context.Background(), "s")
	d := dispatcher(t, s)

	res := readVia(t, d, ctx, map[string]any{"path": page})
	content := res["content"].(string)
	require.LessOrEqual(t, len(content), 100)
	require.True(t, utf8.ValidString(content))
	require.True(t, strings.HasPrefix(content, "     1\t长"))
	require.True(t, strings.HasSuffix(content, "…\n"))
	require.Equal(t, 1, res["end_line"])
	require.Contains(t, res["note"], "line 1")
	require.Contains(t, res["note"], "offset 2")

	res = readVia(t, d, ctx, map[string]any{"path": page, "offset": float64(2)})
	require.Equal(t, "     2\t短\n", res["content"])
}

// 落盘失败的说明只给模型类别，不带宿主路径。
func TestSpillWriteFailureNoteHidesHostPath(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("依赖 Unix 目录权限拒绝写入")
	}
	dir := t.TempDir()
	s, err := New(dir, 10)
	require.NoError(t, err)
	// 会话目录只读时创建临时文件失败，系统错误带宿主绝对路径。
	sd := filepath.Join(dir, sessionDir("s"))
	require.NoError(t, os.Mkdir(sd, 0o500))
	t.Cleanup(func() { _ = os.Chmod(sd, 0o700) })
	_, res := spillOnce(t, s, spillCall{"s", "fetch", "c"}, strings.Repeat("x", 100))
	require.Contains(t, res["note"], "could not be saved")
	require.NotContains(t, res["note"], dir)
	require.NotContains(t, res["note"], sessionDir("s"))
}

// 预览按字符截断，非法 UTF-8 不会让预览无法编码。
func TestSpillPreviewIsValidUTF8(t *testing.T) {
	s, err := NewWithConfig(t.TempDir(), Config{MaxBytes: 10, PreviewRunes: 5})
	require.NoError(t, err)
	_, res := spillOnce(t, s, spillCall{"s", "fetch", "c"}, "中\xff文"+strings.Repeat("x", 100))
	preview := res["preview"].(string)
	require.True(t, utf8.ValidString(preview))
	require.Equal(t, 5, utf8.RuneCountInString(preview))
}

// 落盘文件与会话目录只对宿主进程用户可读。
func TestSpillFilesArePrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows 不支持 Unix 权限位")
	}
	dir := t.TempDir()
	s, err := New(dir, 10)
	require.NoError(t, err)
	path, _ := spillOnce(t, s, spillCall{"s", "fetch", "c"}, strings.Repeat("x", 100))
	info, err := os.Stat(filepath.Join(dir, path))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o600), info.Mode().Perm())
	info, err = os.Stat(filepath.Join(dir, sessionDir("s")))
	require.NoError(t, err)
	require.Equal(t, os.FileMode(0o700), info.Mode().Perm())
}

// MaxBytes 放不下行号与省略号时仍返回一行，输出只多出这两部分，续读不会卡住。
func TestReadSpillTinyMaxBytesStillAdvances(t *testing.T) {
	for _, maxBytes := range []int{1, 10, 11, 12, 20} {
		t.Run(fmt.Sprint(maxBytes), func(t *testing.T) {
			dir := t.TempDir()
			s, err := NewWithConfig(dir, Config{MaxBytes: maxBytes})
			require.NoError(t, err)
			page := sessionDir("s") + "/p.txt"
			require.NoError(t, os.MkdirAll(filepath.Join(dir, sessionDir("s")), 0o700))
			require.NoError(t, os.WriteFile(filepath.Join(dir, page), []byte("abcdefghij\nk\n"), 0o600))
			d := dispatcher(t, s)
			ctx := tools.WithSessionID(context.Background(), "s")
			res := readVia(t, d, ctx, map[string]any{"path": page})
			content := res["content"].(string)
			require.Equal(t, 1, res["end_line"])
			require.LessOrEqual(t, len(content), max(maxBytes, len("     1\t…\n")))
			require.True(t, strings.HasPrefix(content, "     1\t"))
			res = readVia(t, d, ctx, map[string]any{"path": page, "offset": float64(2)})
			require.Equal(t, 2, res["end_line"])
		})
	}
}

// 连续的非法字节在预览里逐个替换，字符数与 PreviewRunes 一致。
func TestSpillPreviewReplacesEachInvalidByte(t *testing.T) {
	s, err := NewWithConfig(t.TempDir(), Config{MaxBytes: 10, PreviewRunes: 3})
	require.NoError(t, err)
	_, res := spillOnce(t, s, spillCall{"s", "fetch", "c"}, "\xff\xff\xffabc"+strings.Repeat("x", 100))
	require.Equal(t, "���", res["preview"])
}
