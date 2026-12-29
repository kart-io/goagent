package spill

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

func dispatcher(t *testing.T, s *Store, extra ...interfaces.Tool) *tools.Dispatcher {
	t.Helper()
	registry := tools.NewRegistry()
	for _, tool := range append(extra, s.ReadTool()) {
		require.NoError(t, registry.Register(tool))
	}
	d, err := tools.NewDispatcher(registry, tools.DispatchConfig{Pipeline: &tools.Pipeline{Post: []tools.PostRule{{Spec: tools.HookSpec{Name: "post-0"}, Hook: s.Hook()}}}})
	require.NoError(t, err)
	return d
}

func fixed(name string, result any) interfaces.Tool {
	return tools.NewBaseTool(name, "test", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: result}, nil
	})
}

// 模型看到的分页默认值必须与省略 limit 时的实际读取边界一致。
func TestReadToolSchemaDefaultMatchesPagination(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 1<<20)
	require.NoError(t, err)
	tool := s.ReadTool()
	var schema struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	require.NoError(t, json.Unmarshal([]byte(tool.ArgsSchema()), &schema))
	var describedLimit int
	_, err = fmt.Sscanf(schema.Properties["limit"].Description, "最多读取的行数，默认 %d", &describedLimit)
	require.NoError(t, err)
	require.Equal(t, constants.DefaultSpillReadLimitLines, describedLimit)

	total := describedLimit + 2
	page := sessionDir("s") + "/page.txt"
	require.NoError(t, os.MkdirAll(filepath.Join(dir, sessionDir("s")), 0o700))
	require.NoError(t, os.WriteFile(filepath.Join(dir, page), []byte(strings.Repeat("一行\n", total)), 0o600))
	for _, tc := range []struct {
		name    string
		args    map[string]any
		wantEnd int
	}{
		{name: "省略上限", args: map[string]any{"path": page}, wantEnd: describedLimit},
		{name: "显式覆盖上限", args: map[string]any{"path": page, "limit": 1}, wantEnd: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := tool.Invoke(tools.WithSessionID(context.Background(), "s"), &interfaces.ToolInput{Args: tc.args})
			require.NoError(t, err)
			require.True(t, out.Success)
			result := out.Result.(map[string]any)
			require.Equal(t, tc.wantEnd, result["end_line"])
			require.Equal(t, total, result["total_lines"])
			require.Equal(t, tc.wantEnd, strings.Count(result["content"].(string), "\n"))
		})
	}
}

func TestSpill(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 1000)
	require.NoError(t, err)
	big := strings.Repeat("中", 3000)
	d := dispatcher(t, s, fixed("fetch", map[string]any{"body": big}), fixed("small", "ok"))
	ctx := tools.WithSessionID(context.Background(), "s/1")

	out, err := d.Invoke(ctx, tools.ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{CallID: "c/1", Args: map[string]any{}}})
	require.NoError(t, err)
	res := out.Result.(map[string]any)
	require.Equal(t, true, res["truncated"])
	// 目录名带版本段与原 ID 的哈希，与真名为 s_1 的会话区分开。
	path := res["spill_path"].(string)
	require.Regexp(t, `^v1\.s_1\.[0-9a-f]{32}/fetch-c_1\.txt$`, path)
	require.Equal(t, constants.SpillPreviewRunes, len([]rune(res["preview"].(string))))
	data, err := os.ReadFile(filepath.Join(dir, path))
	require.NoError(t, err)
	require.Contains(t, string(data), big)

	read, err := d.Invoke(ctx, tools.ToolRequest{Name: constants.ToolReadSpill, Input: &interfaces.ToolInput{Args: map[string]any{"path": res["spill_path"], "limit": float64(1)}}})
	require.NoError(t, err)
	require.Equal(t, "     1\t== body ==\n", read.Result.(map[string]any)["content"])

	out, err = d.Invoke(ctx, tools.ToolRequest{Name: "small", Input: &interfaces.ToolInput{Args: map[string]any{}}})
	require.NoError(t, err)
	require.Equal(t, "ok", out.Result)

	// 目录外与已清理的文件交给模型，不中止运行。
	for _, p := range []string{"../outside.txt", filepath.Dir(path) + "/missing.txt"} {
		read, err = d.Invoke(ctx, tools.ToolRequest{Name: constants.ToolReadSpill, Input: &interfaces.ToolInput{Args: map[string]any{"path": p}}})
		require.NoError(t, err)
		_, rejected := tools.RejectedResult(read)
		require.True(t, rejected, p)
	}

	require.NoError(t, os.Chtimes(filepath.Join(dir, path), time.Now().Add(-2*time.Hour), time.Now().Add(-2*time.Hour)))
	require.NoError(t, s.Prune(time.Hour))
	_, err = os.Stat(filepath.Join(dir, path))
	require.True(t, os.IsNotExist(err))
}

// 写入失败时仍返回预览与原因，调用不失败。
func TestSpillWriteFailure(t *testing.T) {
	dir := t.TempDir()
	s, err := New(dir, 10)
	require.NoError(t, err)
	// 会话目录的位置被普通文件占据，写入必然失败。
	require.NoError(t, os.WriteFile(filepath.Join(dir, sessionDir("s")), nil, 0o600))
	d := dispatcher(t, s, fixed("fetch", strings.Repeat("x", 100)))
	out, err := d.Invoke(tools.WithSessionID(context.Background(), "s"), tools.ToolRequest{Name: "fetch", Input: &interfaces.ToolInput{CallID: "c", Args: map[string]any{}}})
	require.NoError(t, err)
	res := out.Result.(map[string]any)
	require.Nil(t, res["spill_path"])
	require.Contains(t, res["note"], "could not be saved")
}

// Prune 只删 spill 目录内过期的文件，目录内指向外部的符号链接不会让外部文件被删。
// 遍历中途把子目录换成符号链接的竞态未覆盖。
func TestPruneStaysInsideDir(t *testing.T) {
	dir, outside := t.TempDir(), t.TempDir()
	s, err := New(dir, 10)
	require.NoError(t, err)
	old := time.Now().Add(-2 * time.Hour)

	target := filepath.Join(outside, "victim.txt")
	require.NoError(t, os.WriteFile(target, []byte("x"), 0o600))
	require.NoError(t, os.Chtimes(target, old, old))
	require.NoError(t, os.MkdirAll(filepath.Join(dir, "sess"), 0o750))
	stale := filepath.Join(dir, "sess", "stale.txt")
	fresh := filepath.Join(dir, "sess", "fresh.txt")
	for _, p := range []string{stale, fresh} {
		require.NoError(t, os.WriteFile(p, []byte("x"), 0o600))
	}
	require.NoError(t, os.Chtimes(stale, old, old))
	require.NoError(t, os.Symlink(target, filepath.Join(dir, "sess", "link.txt")))
	require.NoError(t, os.Symlink(outside, filepath.Join(dir, "linkdir")))

	require.NoError(t, s.Prune(time.Hour))

	_, err = os.Stat(stale)
	require.True(t, os.IsNotExist(err))
	_, err = os.Stat(fresh)
	require.NoError(t, err)
	_, err = os.Stat(target)
	require.NoError(t, err, "目录外的文件不能被删")
}

// 多个实例共用落盘目录并各自清理时，文件已被别人删掉即达到目的，不应中止本轮。
func TestConcurrentPrune(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	for range 20 {
		s, err := New(t.TempDir(), 10)
		require.NoError(t, err)
		dir := filepath.Join(s.Dir(), "v1.x")
		require.NoError(t, os.MkdirAll(dir, 0o700))
		for i := range 200 {
			f := filepath.Join(dir, fmt.Sprintf("查询-%d.txt", i))
			require.NoError(t, os.WriteFile(f, nil, 0o600))
			require.NoError(t, os.Chtimes(f, old, old))
		}
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i := range errs {
			wg.Go(func() { errs[i] = s.Prune(time.Minute) })
		}
		wg.Wait()
		require.NoError(t, errors.Join(errs...))
		left, err := os.ReadDir(dir)
		require.NoError(t, err)
		require.Empty(t, left)
	}
}
