// task-workspace 用离线模型演示任务级工作区：第一个进程写入 note、finding、artifact，
// 重启后的第二个进程从同一存储读回 finding，最终答复引用该条目。
package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/taskspace"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	tstools "github.com/kart-io/goagent/tools/taskspace"
)

const (
	task    = "review-42"
	finding = `{"class":"finding","key":"api/auth","body":"登录接口未校验 token 过期时间","refs":[{"kind":"url","locator":"https://example.com/auth.go#L42"}]}`
)

var digestPattern = regexp.MustCompile(`"digest":"([0-9a-f]{64})"`)

func main() {
	if err := run(context.Background(), os.Stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

func run(ctx context.Context, out io.Writer) (err error) {
	directory, err := os.MkdirTemp("", "goagent-taskspace-")
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(directory)) }()

	first := mocks.NewScriptedClient(
		mocks.ToolCallReply("记录",
			mocks.ToolCall("w1", "workspace_write", `{"class":"note","key":"progress","body":"已检查 auth 模块"}`),
			mocks.ToolCall("w2", "workspace_write", finding)),
		mocks.ScriptedRule{Name: "归档", Respond: func(_ context.Context, req *llm.CompletionRequest) (mocks.ScriptedReply, error) {
			// 模型从 finding 的写入结果里取 digest，用它引用条目。
			digest, ok := lastDigest(req)
			if !ok {
				return mocks.ScriptedReply{}, errors.New("请求中没有 finding 的写入结果")
			}
			ref := fmt.Sprintf(`{"kind":"entry","locator":%q,"sha256":%q}`, taskspace.EntryLocator(taskspace.ClassFinding, "api/auth", 1), digest)
			return mocks.ScriptedReply{ToolCalls: []llm.ToolCall{
				mocks.ToolCall("w3", "workspace_write", `{"class":"artifact","key":"report","body":"审查报告：1 项发现","refs":[`+ref+`]}`),
			}}, nil
		}},
		mocks.TextReply("完成", "已记录发现并生成报告"),
	)
	if _, err := ask(ctx, directory, first, "审查 auth 模块并记录发现"); err != nil {
		return fmt.Errorf("第一个进程：%w", err)
	}
	if _, err := fmt.Fprintln(out, "进程 1：写入 note/progress、finding/api/auth、artifact/report"); err != nil {
		return err
	}

	second := mocks.NewScriptedClient(
		mocks.ToolCallReply("查看", mocks.ToolCall("r1", "workspace_list", `{}`)),
		mocks.ToolCallReply("读取", mocks.ToolCall("r2", "workspace_read", `{"class":"finding","key":"api/auth"}`)),
		mocks.ScriptedRule{
			Name: "答复", Match: mocks.RequestContains(`"key":"progress"`, `"key":"api/auth"`, `"key":"report"`, "登录接口未校验 token 过期时间"),
			Reply: mocks.ScriptedReply{Text: "上次审查的结论见 " + taskspace.EntryLocator(taskspace.ClassFinding, "api/auth", 1) + "：登录接口未校验 token 过期时间"},
		},
	)
	answer, err := ask(ctx, directory, second, "上次审查发现了什么？")
	if err != nil {
		return fmt.Errorf("重启后的进程：%w", err)
	}
	_, err = fmt.Fprintf(out, "进程 2：%s\n", answer)
	return err
}

// ask 模拟一个进程：自建存储和 Agent，结束时丢弃，只有目录留存。
func ask(ctx context.Context, directory string, model *mocks.ScriptedClient, prompt string) (string, error) {
	store, err := durable.NewFileStore(directory)
	if err != nil {
		return "", err
	}
	space, err := taskspace.New(store, taskspace.Config{})
	if err != nil {
		return "", err
	}
	dispatcher, err := governed(tstools.Tools(space))
	if err != nil {
		return "", err
	}
	runCtx := taskspace.WithTask(ctx, task)
	agent, err := builder.Build(runCtx, builder.Spec{
		Client: model, Tools: dispatcher.Tools(),
		Loop: builder.LoopConfig{MaxIterations: 5, Timeout: 30 * time.Second},
	})
	if err != nil {
		return "", err
	}
	result, err := agent.AsRunnable().Invoke(runCtx, prompt)
	if err != nil {
		return "", err
	}
	if model.Remaining() != 0 {
		return "", fmt.Errorf("模型脚本还剩 %d 条未用", model.Remaining())
	}
	return fmt.Sprint(result.Result), nil
}

// governed 让工作区工具经 Dispatcher 治理。读工具返回模型写过的内容，确认只读时仍标记为不可信来源。
func governed(list []interfaces.Tool) (*tools.Dispatcher, error) {
	registry := tools.NewRegistry()
	for _, t := range list {
		if err := registry.Register(t); err != nil {
			return nil, err
		}
	}
	read := tools.MetadataOverride{ReadOnly: true, ConcurrentSafe: true, UntrustedOutput: true, Danger: interfaces.DangerLow}
	return tools.NewDispatcher(registry, tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{
		constants.ToolWorkspaceList: read,
		constants.ToolWorkspaceRead: read,
	}})
}

func lastDigest(req *llm.CompletionRequest) (string, bool) {
	for i := len(req.Messages) - 1; i >= 0; i-- {
		if m := req.Messages[i]; strings.Contains(m.Content, `"class":"finding"`) {
			if match := digestPattern.FindStringSubmatch(m.Content); match != nil {
				return match[1], true
			}
		}
	}
	return "", false
}
