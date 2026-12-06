// tool-selector 用离线模型演示 Hooks.ToolFilters：按问题关键词挑选工具，并在每步去掉已经用过的工具，
// 两步任务的每一步因此看到不同的工具集。
package main

import (
	"context"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/observe"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
)

// keywords 声明每个工具对应的问题关键词。
var keywords = map[string][]string{
	"calculator":  {"计算", "加", "乘"},
	"search":      {"搜索", "查找"},
	"file_reader": {"读取", "文件"},
}

// recordingModel 记录每次请求提供给模型的工具名。
type recordingModel struct {
	*mocks.ScriptedClient
	offered [][]string
}

func (m *recordingModel) CompleteToolsStream(ctx context.Context, req *llm.CompletionRequest, ts []interfaces.Tool) (<-chan *llm.StreamChunk, error) {
	m.offered = append(m.offered, names(ts))
	return m.ScriptedClient.CompleteToolsStream(ctx, req, ts)
}

// printFiltered 打印被过滤掉的工具。
type printFiltered struct{}

func (printFiltered) Observe(_ context.Context, e observe.Event) {
	if e.Type == "tool_filtered" {
		fmt.Printf("  过滤：%s\n", e.Path)
	}
}

func main() {
	offered, result, err := run(context.Background())
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	for i, names := range offered {
		fmt.Printf("第 %d 步提供的工具：%v\n", i, names)
	}
	fmt.Println("结果：", result)
}

// run 执行一次两步任务，返回每步提供给模型的工具与最终结果。
func run(ctx context.Context) ([][]string, any, error) {
	model := &recordingModel{ScriptedClient: mocks.NewScriptedClient(
		mocks.ToolCallReply("先计算", mocks.ToolCall("c1", "calculator", "{}")),
		mocks.ToolCallReply("再搜索", mocks.ToolCall("c2", "search", "{}")),
		mocks.TextReply("答复", "2+3=5，已搜索相关资料"),
	)}
	agent, err := builder.Build(context.Background(), builder.Spec{Client: model, Tools: []interfaces.Tool{fakeTool("calculator", "5"), fakeTool("search", "资料"), fakeTool("file_reader", "内容")}, Loop: builder.LoopConfig{MaxIterations: 4}, Hooks: builder.HooksConfig{ToolFilters: []builder.HookRule[builder.ToolFilterHook]{{Spec: tools.HookSpec{Name: "keyword", Version: "v1"}, Hook: byKeyword}, {Spec: tools.HookSpec{Name: "skip-used", Version: "v1", Priority: 1}, Hook: skipUsed}}}})
	if err != nil {
		return nil, nil, err
	}
	out, err := agent.AsRunnable().Invoke(observe.WithObserver(ctx, printFiltered{}), "请计算 2 加 3，再搜索相关资料")
	if err != nil {
		return nil, nil, err
	}
	return model.offered, out.Result, nil
}

// byKeyword 只保留问题中出现关键词的工具。
func byKeyword(_ context.Context, s *builder.ToolSelection) (builder.ToolFilterResult, error) {
	question := ""
	for _, m := range s.Messages {
		if m.Role == constants.RoleUser {
			question = m.Content
		}
	}
	keep := []string{}
	for _, t := range s.Tools {
		if slices.ContainsFunc(keywords[t.Name()], func(k string) bool { return strings.Contains(question, k) }) {
			keep = append(keep, t.Name())
		}
	}
	return builder.ToolFilterResult{Keep: keep, Reason: "问题关键词"}, nil
}

// skipUsed 去掉本轮已经调用过的工具。
func skipUsed(_ context.Context, s *builder.ToolSelection) (builder.ToolFilterResult, error) {
	var used []string
	for _, m := range s.Messages {
		for _, c := range m.ToolCalls {
			used = append(used, c.Function.Name)
		}
	}
	keep := []string{}
	for _, t := range s.Tools {
		if !slices.Contains(used, t.Name()) {
			keep = append(keep, t.Name())
		}
	}
	return builder.ToolFilterResult{Keep: keep, Reason: "已调用"}, nil
}

func fakeTool(name, result string) interfaces.Tool {
	return tools.NewBaseTool(name, name+" 演示工具", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true, Result: result}, nil
	})
}

func names(ts []interfaces.Tool) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.Name()
	}
	return out
}
