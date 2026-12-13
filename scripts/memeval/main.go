// memeval 在 LongMemEval 或 LOCOMO 上对比"只有最近原文"与长期记忆的各个配置，输出 Markdown 汇总与逐题 JSONL。
// 需要真实模型：抽取、作答与判定各调用一次以上，长期记忆方案每个会话还有若干次整理调用，先用较小的 -sample 估算费用。
package main

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"flag"
	"fmt"
	"math"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/llm/providers"
	"github.com/kart-io/goagent/memory"
	"github.com/kart-io/goagent/memory/memeval"
)

// clients 是可用的提供商；API Key 与地址从各自的环境变量读取（如 DEEPSEEK_API_KEY、SILICONFLOW_API_KEY）。
var clients = map[string]func(...llm.ClientOption) (llm.Client, error){
	"deepseek":    func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewDeepSeekWithOptions(o...) },
	"openai":      func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewOpenAIWithOptions(o...) },
	"siliconflow": func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewSiliconFlowWithOptions(o...) },
	"kimi":        func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewKimiWithOptions(o...) },
	"ollama":      func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewOllamaWithOptions(o...) },
	"gemini":      func(o ...llm.ClientOption) (llm.Client, error) { return providers.NewGeminiWithOptions(o...) },
}

var loaders = map[string]func(*os.File) ([]memeval.Case, error){
	"longmemeval": func(f *os.File) ([]memeval.Case, error) { return memeval.LoadLongMemEval(f) },
	"locomo":      func(f *os.File) ([]memeval.Case, error) { return memeval.LoadLoCoMo(f) },
}

// options 是一次评测的命令行参数。
type options struct {
	format, data                 string
	sample, repeats, concurrency int
	chat, judge, embed, systems  string
	recentRunes, maxTokens       int
	out, results                 string
	keep, reuse, dumpContext     string
	recallK, recallRunes         int
	weights                      string
}

func main() {
	var o options
	flag.StringVar(&o.format, "format", "longmemeval", "数据集格式：longmemeval 或 locomo")
	flag.StringVar(&o.data, "data", "", "数据文件，如 longmemeval_oracle.json 或 locomo10.json")
	flag.IntVar(&o.sample, "sample", 20, "按题型分层抽取的题目数，0 表示全部")
	flag.IntVar(&o.repeats, "repeats", 1, "重复次数；每轮重新抽取记忆，用于估计波动")
	flag.IntVar(&o.concurrency, "concurrency", 4, "同时处理的（轮次、方案、对话）组合数")
	flag.StringVar(&o.chat, "chat", "deepseek", "抽取与作答模型，格式为 提供商[:模型]")
	flag.StringVar(&o.judge, "judge", "", "判定模型，格式同 -chat；为空时与 -chat 相同（官方用 gpt-4o-2024-08-06）")
	flag.StringVar(&o.embed, "embed", "", "嵌入模型，格式为 提供商:模型，如 gemini:gemini-embedding-001；为空时只按文本重合召回")
	flag.StringVar(&o.systems, "systems", "recent,memory,graph,community", "参与对比的方案，逗号分隔：recent、memory、graph、community")
	flag.IntVar(&o.recentRunes, "recent-runes", 0, "recent 方案的上下文字符数，0 表示与召回块同为默认预算")
	flag.IntVar(&o.maxTokens, "max-tokens", 8000, "抽取与作答模型的最大输出 token；长会话的抽取结果（含关系）会超过提供商的默认值而被截断")
	flag.StringVar(&o.out, "out", "", "Markdown 汇总写入的文件，为空时打印")
	flag.StringVar(&o.results, "results", "", "逐题结果写入的 JSONL 文件")
	flag.StringVar(&o.keep, "keep", "", "把每段对话灌入后的存储保留在这个目录下（按方案与对话分子目录），供 -reuse 使用；灌完的对话再次运行时不重新灌入；只能跑 1 轮")
	flag.StringVar(&o.reuse, "reuse", "", "不灌入、不作答也不判定：打开 -keep 留下的目录，只跑召回，逐题结果里只有召回相关的字段")
	flag.StringVar(&o.dumpContext, "dump-context", "", "把每道题的上下文正文写入这个 JSONL 文件")
	flag.IntVar(&o.recallK, "recall-k", 0, "长期记忆方案的 RecallK，0 表示默认值")
	flag.IntVar(&o.recallRunes, "recall-runes", 0, "长期记忆方案的 RecallRunes，0 表示默认值")
	flag.StringVar(&o.weights, "weights", "", "召回打分的系数 相关性,新近性,重要性，如 1,0,0；为空时用默认值")
	flag.Parse()
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if err := run(ctx, o); err != nil {
		fmt.Fprintln(os.Stderr, "memeval:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, o options) error {
	format, data, chatSpec, judgeSpec, embedSpec := o.format, o.data, o.chat, o.judge, o.embed
	load, ok := loaders[format]
	if !ok || data == "" {
		return fmt.Errorf("需要 -data 与受支持的 -format（longmemeval、locomo），当前为 %q", format)
	}
	f, err := os.Open(data) // #nosec G304 -- 读取命令行指定的数据集
	if err != nil {
		return err
	}
	cases, err := load(f)
	_ = f.Close()
	if err != nil {
		return err
	}
	cases = memeval.Sample(cases, o.sample)
	model, err := newClient(chatSpec, llm.WithMaxTokens(o.maxTokens))
	if err != nil {
		return err
	}
	judgeModel := model
	if judgeSpec != "" {
		if judgeModel, err = newClient(judgeSpec); err != nil {
			return err
		}
	}
	var embedder llm.EmbeddingClient
	embedModel := ""
	if embedSpec != "" {
		provider, name, _ := strings.Cut(embedSpec, ":")
		c, err := newClient(provider, llm.WithEmbeddingModel(name))
		if err != nil {
			return err
		}
		if embedder, ok = c.(llm.EmbeddingClient); !ok {
			return fmt.Errorf("提供商 %s 不支持嵌入", provider)
		}
		embedModel = name
	}
	stores := cmp.Or(o.reuse, o.keep)
	switch {
	case o.keep != "" && o.reuse != "":
		return fmt.Errorf("-keep 与 -reuse 不能同时使用")
	case stores != "" && o.repeats > 1:
		return fmt.Errorf("-keep 与 -reuse 只能跑 1 轮，当前 -repeats 为 %d", o.repeats)
	case o.reuse != "" && o.results == "":
		return fmt.Errorf("-reuse 只输出逐题结果，需要 -results")
	}
	if embedder != nil && stores != "" {
		// 目录名带提供商：不同提供商的同名模型不共用向量。
		embedder = cachedEmbedder{EmbeddingClient: embedder, dir: filepath.Join(stores, "embeddings", url.PathEscape(embedSpec))}
	}
	recall, err := recallConfig(o)
	if err != nil {
		return err
	}
	dir, err := os.MkdirTemp("", "memeval-")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	configure := func(graph, communities bool) func(session.Store) memory.Config {
		return func(sessions session.Store) memory.Config {
			cfg := recall
			cfg.Sessions, cfg.Model, cfg.Graph, cfg.Communities = sessions, model, graph, communities
			if embedder != nil {
				cfg.Index, cfg.Embedder, cfg.EmbedModel = memory.NewMemoryIndex(), embedder, embedModel
			}
			return cfg
		}
	}
	available := map[string]memeval.System{
		"recent":    memeval.Recent{Runes: o.recentRunes},
		"memory":    &memeval.Memory{Label: "memory", Configure: configure(false, false), Dir: dir, Stores: stores, Reuse: o.reuse != ""},
		"graph":     &memeval.Memory{Label: "graph", Configure: configure(true, false), Dir: dir, Stores: stores, Reuse: o.reuse != ""},
		"community": &memeval.Memory{Label: "community", Configure: configure(true, true), Dir: dir, Stores: stores, Reuse: o.reuse != ""},
	}
	var selected []memeval.System
	for _, name := range strings.Split(o.systems, ",") {
		sys, ok := available[strings.TrimSpace(name)]
		if !ok {
			return fmt.Errorf("未知方案 %q", name)
		}
		selected = append(selected, sys)
	}
	runner := memeval.Runner{Systems: selected, Answerer: model, Judge: judgeModel, Repeats: o.repeats, Concurrency: o.concurrency, RecallOnly: o.reuse != "", Progress: func(r memeval.Result) {
		fmt.Fprintf(os.Stderr, "run=%d %s %s correct=%v evidence=%v\n", r.Run, r.System, r.QuestionID, r.Correct, r.EvidenceHit)
	}}
	res, runErr := runner.Run(ctx, cases)
	if o.results != "" {
		var sb strings.Builder
		for _, r := range res {
			// json.Encode 自带换行。
			if err := json.Encode(&sb, r); err != nil {
				return err
			}
		}
		if err := os.WriteFile(o.results, []byte(sb.String()), 0o644); err != nil { // #nosec G306 -- 评测结果供人阅读，权限有意为 0644
			return err
		}
	}
	if o.dumpContext != "" {
		var sb strings.Builder
		for _, r := range res {
			line := struct {
				Run        int    `json:"run"`
				System     string `json:"system"`
				QuestionID string `json:"question_id"`
				Context    string `json:"context"`
			}{r.Run, r.System, r.QuestionID, r.Context}
			if err := json.Encode(&sb, line); err != nil {
				return err
			}
		}
		if err := os.WriteFile(o.dumpContext, []byte(sb.String()), 0o644); err != nil { // #nosec G306 -- 评测结果供人阅读，权限有意为 0644
			return err
		}
	}
	if o.reuse != "" {
		// 只跑召回时没有作答，准确率汇总没有意义。
		return runErr
	}
	questions := 0
	for _, c := range cases {
		questions += len(c.Questions)
	}
	report := fmt.Sprintf("数据集：%s（%s），%d 段对话、%d 题，重复 %d 轮；模型 %s，判定 %s，嵌入 %s\n\n%s", format, filepath.Base(data), len(cases), questions,
		max(o.repeats, 1), chatSpec, cmp.Or(judgeSpec, chatSpec), cmp.Or(embedSpec, "无"), memeval.Report(res))
	if runErr != nil {
		report += "\n失败的组合（其题目缺少结果，两两比较只用双方都有结果的题）：\n\n```text\n" + runErr.Error() + "\n```\n"
	}
	if o.out == "" {
		fmt.Print(report)
	} else if err := os.WriteFile(o.out, []byte(report), 0o644); err != nil { // #nosec G306 -- 评测报告供人阅读，权限有意为 0644
		return err
	}
	return runErr
}

// newClient 按 "提供商[:模型]" 创建温度为 0 的客户端；opts 追加在后。
func newClient(spec string, opts ...llm.ClientOption) (llm.Client, error) {
	provider, model, _ := strings.Cut(spec, ":")
	build, ok := clients[provider]
	if !ok {
		names := make([]string, 0, len(clients))
		for name := range clients {
			names = append(names, name)
		}
		slices.Sort(names)
		return nil, fmt.Errorf("未知提供商 %q，可选：%s", provider, strings.Join(names, "、"))
	}
	base := []llm.ClientOption{llm.WithTemperature(0)}
	if model != "" {
		base = append(base, llm.WithModel(model))
	}
	return build(append(base, opts...)...)
}

// recallConfig 把召回相关的参数解析成配置。memory 会把非正数换成默认值、把过大的 RecallK 截到上限，
// 诊断时参数不能被悄悄改掉，所以这里直接拒绝。
func recallConfig(o options) (memory.Config, error) {
	cfg := memory.Config{RecallK: o.recallK, RecallRunes: o.recallRunes}
	if o.recallK < 0 || o.recallK > constants.MaxMemoryRecallK {
		return cfg, fmt.Errorf("-recall-k 需要在 0 到 %d 之间，当前为 %d", constants.MaxMemoryRecallK, o.recallK)
	}
	if o.recallRunes < 0 {
		return cfg, fmt.Errorf("-recall-runes 不能为负，当前为 %d", o.recallRunes)
	}
	if o.weights == "" {
		return cfg, nil
	}
	parts := strings.Split(o.weights, ",")
	fields := []*float64{&cfg.Weights.Relevance, &cfg.Weights.Recency, &cfg.Weights.Importance}
	if len(parts) != len(fields) {
		return cfg, fmt.Errorf("-weights 需要三个逗号分隔的数，当前为 %q", o.weights)
	}
	for i, part := range parts {
		v, err := strconv.ParseFloat(strings.TrimSpace(part), 64)
		if err != nil || v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
			return cfg, fmt.Errorf("-weights 需要三个逗号分隔的非负数，当前为 %q", o.weights)
		}
		*fields[i] = v
	}
	// 全 0 会被 memory 当作未设置而换成默认值。
	if cfg.Weights == (memory.Weights{}) {
		return cfg, fmt.Errorf("-weights 不能全为 0")
	}
	return cfg, nil
}

// cachedEmbedder 把向量按文本存到 dir 下：-reuse 重建索引和换参数重跑同一批题目时不再请求嵌入服务。
type cachedEmbedder struct {
	llm.EmbeddingClient
	dir string
}

func (c cachedEmbedder) Embed(ctx context.Context, text string) ([]float32, error) {
	sum := sha256.Sum256([]byte(text))
	path := filepath.Join(c.dir, hex.EncodeToString(sum[:])+".json")
	if data, err := os.ReadFile(path); err == nil { // #nosec G304 -- 路径由调用方给的目录与哈希拼成
		var vector []float32
		if err := json.Unmarshal(data, &vector); err == nil && len(vector) > 0 {
			return vector, nil
		}
	}
	vector, err := c.EmbeddingClient.Embed(ctx, text)
	if err != nil {
		return nil, err
	}
	data, err := json.Marshal(vector)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(c.dir, 0o750); err != nil {
		return nil, err
	}
	// 先写临时文件再改名：并发写同一文本时读者不会读到半个文件。
	tmp, err := os.CreateTemp(c.dir, "tmp-")
	if err != nil {
		return nil, err
	}
	_, err = tmp.Write(data)
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(tmp.Name())
		return nil, err
	}
	return vector, nil
}
