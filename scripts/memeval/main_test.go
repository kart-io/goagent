package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestRunRejectsBadInput(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.json")
	require.NoError(t, os.WriteFile(empty, []byte("[]"), 0o600))
	tests := []struct {
		name, format, data, chat, embed, systems string
		want                                     string
	}{
		{"未知格式", "squad", empty, "deepseek", "", "recent", "受支持的 -format"},
		{"缺少数据文件", "longmemeval", "", "deepseek", "", "recent", "需要 -data"},
		{"未知提供商", "longmemeval", empty, "nope", "", "recent", "未知提供商"},
		{"未知方案", "longmemeval", empty, "ollama", "", "recent,unknown", "未知方案"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := run(ctx, options{format: tt.format, data: tt.data, chat: tt.chat, embed: tt.embed, systems: tt.systems})
			require.ErrorContains(t, err, tt.want)
		})
	}
}

// 没有题目时不请求模型，只输出表头。
func TestRunWritesReport(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data.json")
	require.NoError(t, os.WriteFile(data, []byte("[]"), 0o600))
	out, results := filepath.Join(dir, "report.md"), filepath.Join(dir, "results.jsonl")
	require.NoError(t, run(context.Background(), options{format: "locomo", data: data, chat: "ollama:qwen", systems: "recent,memory", out: out, results: results}))
	report, err := os.ReadFile(out)
	require.NoError(t, err)
	require.Contains(t, string(report), "| 方案 | 题型 |")
	require.FileExists(t, results)
}

func TestRunRejectsBadStoreOptions(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data.json")
	require.NoError(t, os.WriteFile(data, []byte("[]"), 0o600))
	base := options{format: "locomo", data: data, chat: "ollama:qwen", systems: "memory", repeats: 1}
	tests := []struct {
		name string
		edit func(*options)
		want string
	}{
		{"保留与复用同用", func(o *options) { o.keep, o.reuse, o.results = dir, dir, "r.jsonl" }, "不能同时使用"},
		{"保留时多轮", func(o *options) { o.keep, o.repeats = dir, 2 }, "只能跑 1 轮"},
		{"复用时没有逐题结果", func(o *options) { o.reuse = dir }, "需要 -results"},
		{"系数个数不对", func(o *options) { o.weights = "1,0" }, "-weights"},
		{"系数不是数", func(o *options) { o.weights = "a,b,c" }, "-weights"},
		{"系数带尾巴", func(o *options) { o.weights = "1,0,0abc" }, "-weights"},
		{"系数为负", func(o *options) { o.weights = "1,-1,0" }, "-weights"},
		{"系数全为 0", func(o *options) { o.weights = "0,0,0" }, "不能全为 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			o := base
			tt.edit(&o)
			require.ErrorContains(t, run(context.Background(), o), tt.want)
		})
	}
}

// 没有题目时 -reuse 仍写出逐题结果与上下文文件，不写汇总报告。
func TestRunReuseWritesRecallOnly(t *testing.T) {
	dir := t.TempDir()
	data := filepath.Join(dir, "data.json")
	require.NoError(t, os.WriteFile(data, []byte("[]"), 0o600))
	out, results, dump := filepath.Join(dir, "report.md"), filepath.Join(dir, "results.jsonl"), filepath.Join(dir, "context.jsonl")
	require.NoError(t, run(context.Background(), options{
		format: "locomo", data: data, chat: "ollama:qwen", systems: "graph", repeats: 1,
		reuse: dir, out: out, results: results, dumpContext: dump, recallK: 12, recallRunes: 8000, weights: " 1, 0,0",
	}))
	require.FileExists(t, results)
	require.FileExists(t, dump)
	require.NoFileExists(t, out)
}

type countingEmbedder struct{ calls *int }

func (c countingEmbedder) Embed(context.Context, string) ([]float32, error) {
	*c.calls++
	return []float32{0.5, 0.25}, nil
}

func TestCachedEmbedderReusesVectors(t *testing.T) {
	calls := 0
	dir := filepath.Join(t.TempDir(), "embeddings", "model")
	for range 2 {
		// 每次新建实例：缓存在磁盘上，跨进程有效。
		emb := cachedEmbedder{EmbeddingClient: countingEmbedder{&calls}, dir: dir}
		for _, text := range []string{"a", "b", "a"} {
			vector, err := emb.Embed(context.Background(), text)
			require.NoError(t, err)
			require.Equal(t, []float32{0.5, 0.25}, vector)
		}
	}
	require.Equal(t, 2, calls, "每段文本只嵌入一次")
}
