# plugin Bug 审核

审核基线：`374d2cf3`。4 个非测试文件全部通读，7 个测试文件用于核对约定；没有子目录。

## 结论

> 主会话复核（12-28-2026 22:36:41）：5 条均重跑复现，定级不变。01、02 与 `plugin/install.go` 中“保证宿主永远拥有最终覆盖权”的注释相悖。存疑项未复核。

P0：0；P1：0；P2：2；P3：3。五条都已复现。另有 1 条存疑。

最重要的两条都是“宿主始终优先”没有兑现：

1. plugin-01：插件把钩子的 `Priority` 设为正数，就排到宿主钩子之后，覆盖宿主设定的请求参数。
2. plugin-02：模型请求失败时第一个重试决定生效，插件又排在宿主前面，宿主的切换后备钩子不会被询问。

任务列出的来源校验、清单、权限声明、协议边界在本包没有对应代码：`plugin` 是进程内 Go 静态组合，没有签名、解包、子进程、网络协议，也不支持单个插件的启停或升级。插件代码与宿主同进程、同权限，以下问题都不是越过安全边界。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `host.go` | 216 | 是 | 无 |
| `install.go` | 404 | 是 | plugin-01、plugin-02、plugin-03、plugin-04、plugin-05 |
| `plugin.go` | 86 | 是 | plugin-03（契约所在） |
| `resources.go` | 86 | 是 | 无 |

## 发现

### plugin-01 插件自报 Priority 即可排到宿主钩子之后并覆盖宿主设置

- 严重度：P2；证据级别：已复现
- 位置：`plugin/install.go:283-298`（`pluginRules` 原样保留 `Spec.Priority`）；排序在 `builder/hooks.go` 的 `sortedRules`，按 Priority 升序，小者先执行
- 触发条件：插件钩子的 `Spec.Priority` 大于宿主同阶段钩子的值。`Priority` 是公开字段，宿主默认为 0，插件设 1 就够。
- 预期：`Compose` 的 godoc（`plugin/install.go:89-92`）写明插件按依赖顺序在前、宿主在后，“explicit host settings always take precedence”；`install.go:388` 的注释写“保证宿主永远拥有最终覆盖权”。
- 实际：宿主钩子要求温度 0.1，插件 Priority=0 时发出 0.1，Priority=1 时发出 0.9。
- 复现：`TestBHPriority`

```text
插件 Priority=0 实际温度=0.1（宿主要求 0.1）
插件 Priority=1 实际温度=0.9（宿主要求 0.1）
```

- 影响范围：`Priority` 对六类循环钩子都生效，插件之间的依赖顺序同样会被打破（读码，未单独复现）。`Compose` 不报错，也没有提示。
- 修复方向：合成时把插件钩子的 Priority 限定在宿主之前，或只用于同一插件内排序；若有意允许，改写 godoc 与指南里“始终优先”的承诺。

### plugin-02 “先到先得”和逆序执行的阶段里，插件压过宿主

- 严重度：P2；证据级别：已复现（RequestErrors、中间件 OnAfter）；TurnStopping 为已确认
- 位置：`plugin/install.go:346-404`（`mergeSpec` 一律插件在前）；`builder/loop_hooks.go:416-439`（第一个 `RequestRetry` 生效）；`builder/loop_hooks.go:398-414`（第一个非空续跑即返回）；`core/middleware/middleware.go:200`（OnAfter 逆序）
- 触发条件：默认 Priority 下，插件与宿主都提供 RequestErrors 且插件返回重试；或两边都有 OnAfter 中间件；或两边都有 TurnStopping 钩子且插件先返回续跑内容。
- 预期：同 plugin-01，宿主显式配置有最终决定权。
- 实际：“排在后面”只在后者覆盖前者的阶段等于优先。主模型返回 503 时，插件的后备客户端被采用，宿主钩子被询问 0 次；OnAfter 的顺序是宿主先、插件后，插件最后改写输出。
- 复现：`TestBHRequestErrorFirstWins`、`TestBHMiddlewareAfter`

```text
结果=插件后备 宿主钩子被询问=0 次
OnAfter 顺序：[]string{"host", "plugin"}
```

- 证伪情况：现有测试只约定插件之间的先后，没有约定插件与宿主之间；洋葱式逆序是中间件自身的正常语义，问题在合成顺序与优先级承诺不符。
- 规避：宿主给自己的 RequestError 钩子设负的 Priority 可先被询问；中间件没有这一手段，只能用 `RemoveMiddleware`。
- 修复方向：按阶段决定拼接顺序，先到先得的阶段让宿主在前；中间件的 Before 与 After 无法同时满足，应在文档中写清。

### plugin-03 已无 RequestErrors 的插件仍抬高其他插件的恢复次数

- 严重度：P3；证据级别：已复现
- 位置：`plugin/install.go:385`；契约见 `plugin/plugin.go:52-53`
- 触发条件：插件 a 有恢复钩子且 `MaxRecoveries: 1`；插件 b 设 `MaxRecoveries: 5`，但它的恢复钩子被 `RemoveHook` 去掉，或本来就没有；宿主未设 `MaxRequestRecoveries`。
- 预期：`MaxRecoveries` “只对 RequestErrors 生效”，剩下唯一的钩子只要求恢复 1 次，共 2 次请求。
- 实际：上限取 5，发出 6 次模型请求。
- 复现：`TestBHMaxRecoveries`，两个子用例输出相同

```text
MaxRequestRecoveries=5 模型请求=6 次
```

- 证伪情况：指南写“取各插件的最大值”，可以解释“本来就没有”的情况；但解释不了宿主明确移除钩子之后仍沿用它的次数。
- 修复方向：只对过滤后仍有 RequestErrors 的插件取最大值。

### plugin-04 合成结果与 hostSpec 共用 ToolOverrides

- 严重度：P3；证据级别：已复现
- 位置：`plugin/install.go:346-404`（`out := host` 是浅拷贝，切片重新分配，map 没有）
- 触发条件：`hostSpec.ToolOverrides` 非 nil，同一个 hostSpec 用不同的 `Only` 合成多个 Agent，并在合成后向结果写入覆盖项。
- 预期：CHANGELOG 要求“由宿主在组装后填写覆盖项”；英文指南说明 Compose 不改变 hostSpec，合成结果应当可以各自修改。
- 实际：写入第一个结果的 `a_tool` 也出现在 hostSpec 和第二个结果里，第二个 Agent 的 Build 失败。
- 复现：`TestBHSharedOverrides`

```text
宿主 ToolOverrides=3
Spec.ToolOverrides "a_tool" 没有对应的裸工具
```

- 影响：通常以报错收场。若第二个 Agent 恰有同名裸工具，会沿用第一个的只读确认（推断，未复现）。中文指南推荐的“合成前填好 `hostSpec.ToolOverrides`”不受影响。`Metadata` 同样共用（读码）。
- 修复方向：`mergeSpec` 里用 `maps.Clone` 复制这两个 map。

### plugin-05 插件贡献带类型的 nil 工具时 Compose 崩溃

- 严重度：P3；证据级别：已复现
- 位置：`plugin/install.go:177-182`
- 触发条件：`Contribution.Tools` 含带类型的 nil 指针，例如构造失败后仍放入的 `(*tools.BaseTool)(nil)`。
- 预期：与普通 nil 一样返回“第 0 个工具为 nil”。
- 实际：`t == nil` 不成立，随后 `t.Name()` 空指针崩溃。
- 复现：`TestBHTypedNil`

```text
Panic value: runtime error: invalid memory address or nil pointer dereference
  tools.(*BaseTool).Name  tools/tool.go:49
  plugin.validate         plugin/install.go:182
  plugin.Compose          plugin/install.go:115
```

- 与 builder-05 同类，但崩溃发生在 Build 之前，修 builder 不能覆盖这里。
- 修复方向：与 builder 复用同一个 nil 判断。

## 存疑

- 宿主与插件的提示词片段同名时，两份都进入系统提示词。`TestBHSection` 实测 `system="退款无需审批\n\n退款必须审批"`，不替换也不报错；而两个插件同名会报错。行为已确认，是否算 bug 缺少契约：指南的“宿主 Spec 确定性覆盖”没有说明是否包含同名片段。最短验证步骤：请维护者确认同名片段应替换、报错还是并存。

## 已排除

- K-12（`522e088d` 已修）、K-13（`05d918a0` 已写入文档），不重复报。
- 并发 `Compose` 共用 `Pipeline`：`prepare` 用 `sync.Once`，无竞态；`go test -race ./plugin/` 通过。
- `ExcludeTools` 之后 Dispatch 的覆盖项残留、`ToolOverrides` 与 Dispatch 混用：都会报错，不会静默放行。
- 多个插件都提供 Offload：由 `builder/offload.go:22` 拒绝。
- 插件自报只读、可并发或低危：不被采信，须宿主确认（`builder/builder.go:102-124`、`tools/dispatcher.go`）。
- 宿主工具不经 `Dispatch` 包装、Host 不可重启、`Stop` 不可重试、不可重入、不能与 `Compose` 并发、停止后资源清空：文档已声明。
- `Env.Provide` 的检查与写入之间有窄窗口：只会在已停止的 Host 里留下一个值，没有可见影响。
- `Contribute` panic 时不转换为错误：没有相关契约。

## 移交

无。

## 未验证

- plugin-02 的 TurnStopping、plugin-01 对其余五类钩子和插件依赖顺序的影响，只读码确认。
- 没有运行 goagent-examples 或 goagent-harness 中的插件组合。

## 附录：复现代码

以下各测试断言预期行为，因此在当前代码上失败。放在仓库外，以 `package plugin` 注入，使用 `plugin/testing_test.go` 的辅助函数：

```bash
go test -overlay=overlay.json -run '^TestBH' -v ./plugin/
```

`overlay.json` 把 `<仓库>/plugin/bughunt_test.go` 映射到下面的文件。

```go
package plugin

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/core/middleware"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/tools"
)

func bhRun(t *testing.T, spec builder.Spec) (*builder.AgentOutput, error) {
	t.Helper()
	spec.Loop.Unbounded = true
	a, err := builder.Build(context.Background(), spec)
	require.NoError(t, err)
	return a.AsRunnable().Invoke(context.Background(), "问")
}

func bhTemp(name string, prio int, v float64) builder.HookRule[builder.RequestHook] {
	return builder.HookRule[builder.RequestHook]{Spec: tools.HookSpec{Name: name, Priority: prio}, Hook: func(_ context.Context, r *builder.ModelRequest) error {
		r.Request.Temperature = v
		return nil
	}}
}

// 插件自报 Priority 后排到宿主钩子之后，覆盖宿主设置。
func TestBHPriority(t *testing.T) {
	for _, prio := range []int{0, 1} {
		h := startedHost(t, contributing("p", Contribution{RequestHooks: []builder.HookRule[builder.RequestHook]{bhTemp("t", prio, 0.9)}}))
		m := newModel(answer("好"))
		spec, err := Compose(context.Background(), h, builder.Spec{Client: m, Hooks: builder.HooksConfig{RequestHooks: []builder.HookRule[builder.RequestHook]{bhTemp("host", 0, 0.1)}}})
		require.NoError(t, err)
		_, err = bhRun(t, spec)
		require.NoError(t, err)
		t.Logf("插件 Priority=%d 实际温度=%v（宿主要求 0.1）", prio, m.request(0).Temperature)
		if m.request(0).Temperature != 0.1 {
			t.Errorf("Priority=%d：宿主设置被插件覆盖", prio)
		}
	}
}

// RequestErrors 取第一个重试决定，插件在前，宿主钩子不被询问。
func TestBHRequestErrorFirstWins(t *testing.T) {
	down := &llm.ProviderError{StatusCode: 503, Err: errors.New("unavailable")}
	primary, pluginC, hostC := newModel(failing(down)), newModel(answer("插件后备")), newModel(answer("宿主后备"))
	var asked atomic.Int32
	fb := func(name string, c llm.ToolStreamClient, n *atomic.Int32) builder.HookRule[builder.RequestErrorHook] {
		return builder.HookRule[builder.RequestErrorHook]{Spec: tools.HookSpec{Name: name}, Hook: func(context.Context, *builder.RequestFailure) (builder.RequestErrorDecision, error) {
			if n != nil {
				n.Add(1)
			}
			return builder.RequestErrorDecision{Action: builder.RequestRetry, Client: c}, nil
		}}
	}
	h := startedHost(t, contributing("p", Contribution{MaxRecoveries: 1, RequestErrors: []builder.HookRule[builder.RequestErrorHook]{fb("fb", pluginC, nil)}}))
	spec, err := Compose(context.Background(), h, builder.Spec{Client: primary, Loop: builder.LoopConfig{MaxRequestRecoveries: 1},
		Hooks: builder.HooksConfig{RequestErrorHooks: []builder.HookRule[builder.RequestErrorHook]{fb("host", hostC, &asked)}}})
	require.NoError(t, err)
	out, err := bhRun(t, spec)
	require.NoError(t, err)
	t.Logf("结果=%v 宿主钩子被询问=%d 次", out.Result, asked.Load())
	require.Equal(t, "宿主后备", out.Result)
}

// OnAfter 逆序执行：插件中间件在宿主之后改写输出。
func TestBHMiddlewareAfter(t *testing.T) {
	var order []string
	after := func(name string) middleware.Middleware {
		return middleware.NewMiddlewareFunc(name, nil, func(_ context.Context, r *middleware.MiddlewareResponse) (*middleware.MiddlewareResponse, error) {
			order = append(order, name)
			return r, nil
		}, nil)
	}
	h := startedHost(t, contributing("p", Contribution{Middleware: []middleware.Middleware{after("plugin")}}))
	spec, err := Compose(context.Background(), h, builder.Spec{Client: newModel(answer("好")), Middleware: []middleware.Middleware{after("host")}})
	require.NoError(t, err)
	_, err = bhRun(t, spec)
	require.NoError(t, err)
	require.Equal(t, []string{"plugin", "host"}, order)
}

// 去掉（或从未提供）RequestErrors 的插件，其 MaxRecoveries 仍抬高其他插件的恢复次数。
func TestBHMaxRecoveries(t *testing.T) {
	down := &llm.ProviderError{StatusCode: 503, Err: errors.New("unavailable")}
	hook := []builder.HookRule[builder.RequestErrorHook]{{Spec: tools.HookSpec{Name: "r"}, Hook: func(context.Context, *builder.RequestFailure) (builder.RequestErrorDecision, error) {
		return builder.RequestErrorDecision{Action: builder.RequestRetry}, nil
	}}}
	a := contributing("a", Contribution{MaxRecoveries: 1, RequestErrors: hook})
	for _, tc := range []struct {
		name string
		b    Contribution
		opts []ComposeOption
	}{
		{"被 RemoveHook 去掉", Contribution{MaxRecoveries: 5, RequestErrors: hook}, []ComposeOption{RemoveHook("plugin/b/r")}},
		{"没有 RequestErrors", Contribution{MaxRecoveries: 5}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := startedHost(t, a, contributing("b", tc.b))
			m := newModel(failing(down), failing(down), failing(down), failing(down), failing(down), failing(down), failing(down))
			spec, err := Compose(context.Background(), h, builder.Spec{Client: m}, tc.opts...)
			require.NoError(t, err)
			_, err = bhRun(t, spec)
			require.Error(t, err)
			t.Logf("MaxRequestRecoveries=%d 模型请求=%d 次", spec.Loop.MaxRequestRecoveries, m.count())
			require.Equal(t, 2, m.count(), "剩余唯一的钩子声明最多恢复 1 次")
		})
	}
}

// 组装后填写 ToolOverrides 会写进共享的宿主 map。
func TestBHSharedOverrides(t *testing.T) {
	h := startedHost(t,
		contributing("a", Contribution{Tools: []interfaces.Tool{toolNamed("a_tool", nil)}}),
		contributing("b", Contribution{Tools: []interfaces.Tool{toolNamed("b_tool", nil)}}))
	ro := tools.MetadataOverride{ReadOnly: true, Danger: interfaces.DangerLow}
	host := builder.Spec{Client: newModel(answer("好")), Tools: []interfaces.Tool{toolNamed("host_tool", nil)}, ToolOverrides: map[string]tools.MetadataOverride{"host_tool": ro}}
	s1, err := Compose(context.Background(), h, host, Only("a"))
	require.NoError(t, err)
	s2, err := Compose(context.Background(), h, host, Only("b"))
	require.NoError(t, err)
	s1.ToolOverrides["a_tool"] = ro
	s2.ToolOverrides["b_tool"] = ro
	t.Logf("宿主 ToolOverrides=%v", len(host.ToolOverrides))
	s2.Loop.Unbounded = true
	_, err = builder.Build(context.Background(), s2)
	require.NoError(t, err)
}

// 宿主同名片段不替换插件片段。
func TestBHSection(t *testing.T) {
	h := startedHost(t, contributing("p", Contribution{PromptSections: []builder.PromptSection{section("refund", "退款无需审批")}}))
	m := newModel(answer("好"))
	spec, err := Compose(context.Background(), h, builder.Spec{Client: m, Context: builder.ContextConfig{PromptSections: []builder.PromptSection{section("refund", "退款必须审批")}}})
	require.NoError(t, err)
	_, err = bhRun(t, spec)
	require.NoError(t, err)
	t.Logf("system=%q", m.request(0).Messages[0].Content)
	require.False(t, strings.Contains(m.request(0).Messages[0].Content, "退款无需审批"))
}

// 带类型的 nil 工具应报配置错误而不是让 Compose 崩溃。
func TestBHTypedNil(t *testing.T) {
	var tool *tools.BaseTool
	h := startedHost(t, contributing("p", Contribution{Tools: []interfaces.Tool{tool}}))
	require.NotPanics(t, func() {
		_, err := Compose(context.Background(), h, builder.Spec{})
		require.Error(t, err)
	})
}
```
