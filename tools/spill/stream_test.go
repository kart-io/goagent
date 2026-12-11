package spill

import (
	"context"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/harness/env"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// referenceRead 是整文件读入后分页的原实现，流式读取的结果须与它逐字段一致。
func referenceRead(cfg Config, name, data string, offset, limit int) *interfaces.ToolOutput {
	text := strings.TrimSuffix(data, "\n")
	total := strings.Count(text, "\n") + 1
	if offset > total {
		return tools.Rejected(fmt.Sprintf("offset %d exceeds total lines %d", offset, total), nil)
	}
	for range offset - 1 {
		_, text, _ = strings.Cut(text, "\n")
	}
	var sb strings.Builder
	var note string
	end := offset - 1
	for end < total && end-offset+1 < limit {
		line, rest, _ := strings.Cut(text, "\n")
		if cut, ok := cutRunes(line, cfg.MaxLineRunes); ok {
			line = cut + "…"
		}
		prefix := fmt.Sprintf("%6d\t", end+1)
		if room := cfg.MaxBytes - sb.Len() - len(prefix) - len("\n"); len(line) > room {
			if sb.Len() > 0 {
				note = fmt.Sprintf("output reached the %d-byte limit; continue with offset %d", cfg.MaxBytes, end+1)
				break
			}
			line = truncate(line, max(room-len("…"), 0)) + "…"
			note = fmt.Sprintf("line %d exceeds the %d-byte limit and was cut; continue with offset %d", end+1, cfg.MaxBytes, end+2)
		}
		sb.WriteString(prefix + line + "\n")
		end++
		text = rest
		if note != "" {
			break
		}
	}
	result := map[string]any{"path": name, "content": sb.String(), "start_line": offset, "end_line": end, "total_lines": total}
	if note != "" && end < total {
		result["note"] = note
	}
	return &interfaces.ToolOutput{Success: true, Result: result}
}

func TestReadSpillStreamingMatchesWholeFileRead(t *testing.T) {
	long := strings.Repeat("长行内容", 40)
	files := map[string]string{
		"空文件":         "",
		"单个换行":        "\n",
		"无末尾换行":       "一\n二\n三",
		"末尾一个换行":      "一\n二\n三\n",
		"末尾多个换行":      "一\n二\n\n\n",
		"空行夹杂":        "\n\n甲\n\n乙",
		"CRLF":        "a\r\nb\r\n",
		"超长行":         "短\n" + long + "\n短\n" + long,
		"非法 UTF-8":    "前\xff\xfe后\n" + strings.Repeat("\xe4\xb8", 70) + "\n尾",
		"多字节跨缓冲区边界":   strings.Repeat("x", 4095) + "中文" + strings.Repeat("y", 5000) + "\n结束",
		"末行恰为缓冲区整数倍":  "a\n" + strings.Repeat("x", 4096),
		"末行恰为两倍缓冲区":   "a\n" + strings.Repeat("x", 8192),
		"唯一一行恰为缓冲区大小": strings.Repeat("x", 4096),
	}
	configs := []Config{
		{MaxBytes: 64},
		{MaxBytes: 64, MaxLineRunes: 5},
		{MaxBytes: 10},
		{MaxBytes: 1},
		{MaxBytes: 300, MaxLineRunes: 100},
		{MaxBytes: 4100},
		{MaxBytes: math.MaxInt},
	}
	reads := [][2]int{{1, 1}, {1, 2}, {1, math.MaxInt}, {2, 1}, {2, 3}, {3, math.MaxInt}, {4, 1}, {5, 2}, {7, 1}}
	for fname, data := range files {
		for _, cfg := range configs {
			dir := t.TempDir()
			s, err := NewWithConfig(dir, cfg)
			require.NoError(t, err)
			sd := sessionDir("s")
			require.NoError(t, os.MkdirAll(filepath.Join(dir, sd), 0o700))
			name := sd + "/f.txt"
			require.NoError(t, os.WriteFile(filepath.Join(dir, name), []byte(data), 0o600))
			tool := s.ReadTool()
			ctx := tools.WithSessionID(context.Background(), "s")
			for _, r := range reads {
				t.Run(fmt.Sprintf("%s/MaxBytes=%d,MaxLineRunes=%d/offset=%d,limit=%d", fname, cfg.MaxBytes, cfg.MaxLineRunes, r[0], r[1]), func(t *testing.T) {
					got, err := tool.Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{"path": name, "offset": r[0], "limit": r[1]}})
					require.NoError(t, err)
					require.Equal(t, referenceRead(cfg, name, data, r[0], r[1]), got)
				})
			}
		}
	}
}

// read_spill 按页读取，不受 LocalFS 整文件读取上限约束。
func TestReadSpillIgnoresWholeFileReadLimit(t *testing.T) {
	dir := t.TempDir()
	s, err := NewWithConfig(dir, Config{MaxBytes: 4096})
	require.NoError(t, err)
	s.fs, err = env.NewLocalFS(dir, env.WithReadLimit(1024))
	require.NoError(t, err)
	sd := sessionDir("s")
	require.NoError(t, os.MkdirAll(filepath.Join(dir, sd), 0o700))
	data := strings.Repeat(strings.Repeat("页", 100)+"\n", 100)
	require.NoError(t, os.WriteFile(filepath.Join(dir, sd, "big.txt"), []byte(data), 0o600))

	out, err := s.ReadTool().Invoke(tools.WithSessionID(context.Background(), "s"),
		&interfaces.ToolInput{Args: map[string]any{"path": sd + "/big.txt", "offset": 100, "limit": 1}})
	require.NoError(t, err)
	res := out.Result.(map[string]any)
	require.Equal(t, 100, res["total_lines"])
	require.Equal(t, fmt.Sprintf("%6d\t%s\n", 100, strings.Repeat("页", 100)), res["content"])
}
