# mcp Bug 审核

## 结论

> 主会话复核（12-28-2026 22:36:41）：01–05 均重跑复现。02 由 P2 上调为 P1：照 README 的用法再次续接就会重复付款，与 a2a-02 同一口径。补记 06（P1），来自 a2a 审核的移交，主会话已写用例复现。存疑项未复核。

共 6 条：P0×0、P1×3、P2×2、P3×1，全部已复现；存疑 3 条。

1. mcp-01（P1）：远端 `structuredContent` 与人工输入回应里超过 2^53 的整数被静默改写，订单号、雪花 ID 会变成另一个值。
2. mcp-02（P1）：续接请求已被远端执行、响应丢失时，返回的错误仍带可再次续接的检查点，且不区分“未发送”与“结果不明”，宿主照文档再次续接会重复副作用。
3. mcp-03（P2）：`WithDurableInput` 的子操作键不含工具名与调用标识，同一操作内直接调用两次时，第二次不会发出，或报意图冲突。

本次改动仅此报告，未改产品代码，无其他文档影响。现有测试 `go test -count=1 ./mcp/...` 通过。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `mcp/remote/client.go` | 477 | 是 | mcp-01、02、03、04（经 `call`）、05 |
| `mcp/remote/input.go` | 141 | 是 | mcp-02、04（经 `Continue`） |

9 个测试文件与 `mcp/README.md`、`mcp/remote/README_CN.md` 也已读，用于确认约定。

复现测试在草稿目录 `/private/tmp/claude-501/s/187260844782/scratchpad/mcp/`（`zz_bughunt_test.go`、`zz_bughunt2_test.go`、`zz_bughunt3_test.go`、`zz_bughunt4_test.go`），以 `overlay.json` 注入 `mcp/remote`：

```
go test -overlay=/private/tmp/claude-501/s/187260844782/scratchpad/mcp/overlay.json -count=1 -v -run '^TestBH' ./mcp/remote/
```

文中的 `rawServer` 是测试内的本地 HTTP 服务，按旧协议 2025-11-25 应答，`tools/list` 与 `tools/call` 的结果为给定的原样 JSON。

## 发现

### mcp-01 结构化结果与人工输入回应中的大整数被改写

- 严重度：P1
- 证据级别：已复现
- 位置：`mcp/remote/client.go:385`（`CallTool` 的结果直接采用）、`client.go:414`（持久回读）、`client.go:430`（恢复值解码）、`client.go:280`（Schema 重新编码）
- 触发条件：
  - 远端返回的 `structuredContent` 含绝对值大于 2^53 且 float64 不能精确表示的整数；或
  - `WithDurableInput` 恢复时，宿主提供的 JSON 回应里有这样的整数。
- 实际：数字先变成 `float64` 再编码，值改变且无任何错误。前者让模型与后续工具拿到错误 ID，后者把错误 ID 发给远端。远端 Schema 里的 `maximum` 等边界同样被改写。
- 预期：值不变，或明确报错。`mcp/README.md` 声明返回完整的 `*mcp.CallToolResult`；仓库其他路径（工具参数、绑定、管理接口、`a2a/remote` 续接）都用 `json.UseNumber` 保留原值，本包的出站参数也有大整数回归测试。
- 根因：go-sdk v1.8.0 的 `CallToolResult.UnmarshalJSON`（`mcp/protocol.go:390-407`）与 `InputResponseMap.UnmarshalJSON`（同文件 143 行起）把 `any` 解成 `float64`；适配层没有补偿，也没有在文档中说明。

```go
func TestBH3BigIntDispatcher(t *testing.T) {
	ctx, s, _ := rawServer(t, oneTool, `{"content":[],"structuredContent":{"order_id":9007199254740993}}`)
	got, err := Tools(ctx, s)
	require.NoError(t, err)
	d, err := bhDispatcher(t, got...)
	require.NoError(t, err)
	out, err := d.Invoke(ctx, tools.ToolRequest{Name: "订单查询", Input: &interfaces.ToolInput{CallID: "c", Args: map[string]any{}}})
	require.NoError(t, err)
	b, err := json.Marshal(out.Result)
	require.NoError(t, err)
	require.Contains(t, string(b), "9007199254740993")
}
```

```
"{\"content\":[],\"structuredContent\":{\"order_id\":9007199254740992}}" does not contain "9007199254740993"
--- FAIL: TestBH3BigIntDispatcher
```

恢复值为 `{"answer":{"action":"accept","content":{"order":9007199254740993}}}` 时，实际发给远端的续接请求（`TestBH4ResumeAnswerBigInt`，节选）：

```
"inputResponses":{"answer":{"action":"accept","content":{"order":9007199254740992}}},"requestState":"first"
```

Schema（`TestBHBigInt`）：远端的 `"maximum":9007199254740993` 经 `ArgsSchema()` 得到 `9007199254740992`。

- 影响边界：只涉及 `any` 字段。文本内容不受影响，服务端若同时以文本返回同一 JSON，文本里的值仍正确，两处会不一致。
- 修复方向：恢复值可以在本包内修，用 `json.UseNumber` 从原始 JSON 重建 `ElicitResult.Content`。`structuredContent` 与 Schema 在 SDK 内已丢失精度，须向上游反馈，或在传输层取原文重新解码；修复前应在 README 写明限制。

### mcp-02 续接结果不明时仍返回可再次续接的检查点

- 严重度：P1（复核时由 P2 上调）。需要网络故障，且远端不对 `requestState` 去重；宿主只要照 README 再次续接就会重复副作用。
- 证据级别：已复现
- 位置：`mcp/remote/client.go:366-371`
- 触发条件：使用 `WithInputHandler`；续接请求已到达远端并执行，响应在返回途中丢失（断线，或 ctx 在途中超时）。
- 实际：`Continue` 的任何非 `InputRequiredError` 错误都与旧 `pending` 合并返回。宿主按 `mcp/README.md` 的示例 `errors.As` 取出 `pending` 再 `Continue`，操作执行两次。错误中也没有 `durable.ErrEffectUnknown` 之类的标记。
- 预期：请求可能已发出时，不应返回与“尚未续接”相同的检查点，至少要能区分。文档只承诺轮数用尽、回调失败或取消时保留检查点，没有提到续接传输失败。

`TestBHContinueUnknownOutcome` 的服务端在收到续接后计数“付款”，然后中断第一次响应：

```go
_, err = got[0].Invoke(ctx, &interfaces.ToolInput{Args: map[string]any{}})
require.EqualValues(t, 1, effects.Load())
var pending *InputRequiredError
if errors.As(err, &pending) { // README 的用法
	_, err = pending.Continue(ctx, s, inputAnswer())
}
require.EqualValues(t, 1, effects.Load(), "付款次数")
```

```
首次返回: calling "tools/call": sending "tools/call": rejected by transport: Post "http://127.0.0.1:63389": EOF | MCP 工具 pay 等待宿主输入
ErrEffectUnknown: false
再次续接: <nil>
expected: int(1)
actual  : int32(2)
Messages: 付款次数
```

另已验证错误经 Dispatcher 返回后 `errors.As` 仍能取到 `*InputRequiredError`（`TestBH2PendingThroughDispatcher`，场景为首次调用等待输入）。

- 修复方向：`Continue` 在请求发出后失败时，不再把旧 `pending` 并入错误，或附上结果未知的分类错误，并在 README 写明此时不能直接再次续接。参数校验失败（未发送）可继续保留检查点。注意 SDK 会把 `client.Do` 的所有错误标为“rejected by transport”，不能据此认定未送达。

### mcp-03 持久输入的子操作键不区分工具与调用

- 严重度：P2。经 Dispatcher 调用时外层有 `tool/<CallID>` 键，不受影响。
- 证据级别：已复现
- 位置：`mcp/remote/client.go:403`（`mcp/call/%d`）、`client.go:435`（`mcp/input/%d`）
- 触发条件：工具启用 `WithDurableInput`，在同一个可等待的持久操作内被直接 `Invoke` 两次以上，例如一个本地可中断工具或步骤内部组合多个远端工具。
- 实际：每次调用都从 `mcp/call/0` 开始。
  - 同一工具、同样参数：第二次不发出，直接得到第一次的结果并报告成功。
  - 不同工具或参数：第二次返回 `ErrOperationIntentChanged`。
- 预期：两次独立调用各自执行。`WithDurableInput` 的文档没有“每个操作只能调用一次”的限制。

`TestBHKeyCollision` 在 `durable.Do`（`Resumable: true`）内连续调用两次：

```
第二次工具=查库存 远端请求数=1 err=<nil> intentChanged=false
第二次工具=下单 远端请求数=1 err=replay refused: operation intent or attempt policy changed intentChanged=true
```

- 未覆盖：没有用真实 `workflow` 图运行，只用 `durable.Do` 构造可等待操作。
- 修复方向：键中加入工具名与 `ToolInput.CallID`，并考虑已有持久记录的兼容；若只支持经 Dispatcher 调用，则在检测到重复进入时明确报错并写入文档。

### mcp-04 远端返回空的输入请求使宿主 panic

- 严重度：P2。Dispatcher 会恢复 panic；文档推荐的 `pending.Continue` 由宿主直接调用，没有保护。
- 证据级别：已复现
- 位置：`mcp/remote/input.go:82`、`mcp/remote/client.go:385`；空指针在 go-sdk v1.8.0 `mcp/protocol.go:106`
- 触发条件：远端的 `tools/call` 结果含 `"inputRequests":{"a":null}`。
- 实际：SDK 解码时对空指针取 `raw.Method`，panic 发生在调用方协程。宿主直接调用 `Continue` 或裸工具 `Invoke` 且自身没有 recover 时，进程退出。
- 预期：不可信远端的畸形响应应成为 error。

```go
ctx, s, _ := rawServer(t, oneTool, `{"content":[],"resultType":"input_required","requestState":"s","inputRequests":{"a":null}}`)
pending := &InputRequiredError{Name: "订单查询", Arguments: json.RawMessage(`{}`), RequestState: "s"}
defer func() { t.Log("recover:", recover()) }()
_, err := pending.Continue(ctx, s, nil)
```

```
TestBH2ContinuePanics:              recover: runtime error: invalid memory address or nil pointer dereference
TestBHNullInputRequest:             func (assert.PanicTestFunc) should not panic（裸工具 Invoke，栈经 client.go:385）
TestBHNullInputRequestDispatcher:   dispatcher: 工具 "订单查询" 发生 panic
```

- 修复方向：向上游反馈；修复前在 `call` 与 `Continue` 的 `CallTool` 外把 panic 转为错误。两处都要归为结果不明，因为远端可能已执行。

### mcp-05 非文本的错误结果丢失全部说明

- 严重度：P3
- 证据级别：已复现
- 位置：`mcp/remote/client.go:463-477`
- 触发条件：`isError: true`，说明只放在 `structuredContent` 或内嵌资源的文本里。
- 实际：Go error 与交给模型的拒绝结果都只有 “no error message”，且错误路径不返回原始结果，宿主也取不到远端的错误码。
- 预期：远端已给出说明时不应声称没有。

```
structuredContent {"code":"余额不足"}（TestBHStructuredError）:
{"result":{"error":"rejected","message":"MCP tool 订单查询 returned an error: no error message"},"success":false}

内嵌资源 text "余额不足"（TestBH3ResourceError）:
MCP tool 订单查询: no error message
```

- 修复方向：没有文本内容时，依次采用内嵌资源文本与 `structuredContent` 的 JSON。

### mcp-06 响应丢失的远端调用被记为结果已知的失败

- 严重度：P1（与 a2a-02 同类）
- 证据级别：已复现（主会话复核时补记）
- 位置：`mcp/remote/client.go:380-393`（`call`）、`client.go:403-409`（持久子操作）
- 触发条件：在持久运行中经 Dispatcher 调用远端工具，远端已执行，响应返回前连接断开；宿主设 `DurablePolicyOverride{MaxAttempts: 2, RetryFailed: true}`，没有设 `RetryInterrupted`。
- 实际：传输错误没有包装 `durable.ErrEffectUnknown`，被记为普通失败。默认工具重入时再次执行，付款从 1 次变成 2 次。启用 `WithDurableInput` 时内层子操作只允许一次尝试，不会重复执行，但记录类别仍是 `execution` 而不是结果未知。
- 预期：`docs/guides/EXECUTION_CONTRACT.md:188` 要求可能已生效的调用返回包装了 `ErrEffectUnknown` 的错误；`invokeDurable` 自己的注释也写明结果未知时交由宿主处理。

```
默认工具          首次: 付款=1 ErrEffectUnknown=false err=... rejected by transport: Post "http://127.0.0.1:53906": EOF
默认工具          重入: 付款=2 err=<nil>
WithDurableInput  重入: 付款=1 err=operation "mcp/call/0" needs host attention (execution)
--- FAIL: TestMainLostReplyRetryFailed/默认工具
```

复现代码（注入为 `mcp/remote/zz_lost_test.go`）：

```go
package remote

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/tools"
)

// 远端已付款但响应丢失；宿主只允许重试“结果已知的失败”，没有允许重跑中断的调用。
func TestMainLostReplyRetryFailed(t *testing.T) {
	for _, c := range []struct {
		name string
		opts []Option
	}{{"默认工具", nil}, {"WithDurableInput", []Option{WithDurableInput("v1")}}} {
		t.Run(c.name, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var effects atomic.Int32
			srv := mcp.NewServer(&mcp.Implementation{Name: "付款", Version: "1"}, nil)
			srv.AddTool(&mcp.Tool{Name: "pay", InputSchema: map[string]any{"type": "object"}}, func(context.Context, *mcp.CallToolRequest) (*mcp.CallToolResult, error) {
				effects.Add(1)
				return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "已付款"}}}, nil
			})
			inner := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return srv }, &mcp.StreamableHTTPOptions{Stateless: true, JSONResponse: true})
			var dropped atomic.Bool
			h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				rec := httptest.NewRecorder()
				inner.ServeHTTP(rec, r)
				if effects.Load() == 1 && dropped.CompareAndSwap(false, true) {
					panic(http.ErrAbortHandler)
				}
				for k, v := range rec.Header() {
					w.Header()[k] = v
				}
				w.WriteHeader(rec.Code)
				_, _ = w.Write(rec.Body.Bytes())
			}))
			defer h.Close()
			s, err := Connect(ctx, &mcp.StreamableClientTransport{Endpoint: h.URL})
			require.NoError(t, err)
			defer s.Close()
			got, err := Tools(ctx, s, c.opts...)
			require.NoError(t, err)
			reg := tools.NewRegistry()
			require.NoError(t, reg.Register(got[0]))
			d, err := tools.NewDispatcher(reg, tools.DispatchConfig{MetadataOverrides: map[string]tools.MetadataOverride{
				"pay": {Danger: interfaces.DangerMedium, UntrustedOutput: true, DurablePolicy: &tools.DurablePolicyOverride{MaxAttempts: 2, RetryFailed: true}},
			}})
			require.NoError(t, err)
			store, err := durable.NewFileStore(t.TempDir())
			require.NoError(t, err)
			dctx := durable.WithJournal(durable.WithExecutionKey(ctx, "p"), store)
			req := tools.ToolRequest{Name: "pay", Input: &interfaces.ToolInput{CallID: "c", Args: map[string]any{}}}
			_, err = d.Invoke(dctx, req)
			require.Error(t, err)
			t.Logf("首次: 付款=%d ErrEffectUnknown=%v err=%v", effects.Load(), errors.Is(err, durable.ErrEffectUnknown), err)
			_, err = d.Invoke(dctx, req)
			t.Logf("重入: 付款=%d err=%v", effects.Load(), err)
			require.EqualValues(t, 1, effects.Load(), "付款次数")
		})
	}
}
```

- 修复方向：`CallTool` 的传输错误默认包装 `ErrEffectUnknown`，只有远端明确返回的协议拒绝才保留普通失败。SDK 把 `client.Do` 的所有错误都标为“rejected by transport”，不能据此认定未送达。与 a2a-02 一并处理。

## 存疑

1. **外发身份变化后持久等待无法恢复（行为已复现，是否有意待确认）**。启用 `WithPrincipalPropagation` 与 `WithDurableInput` 后，`_meta` 里的 Principal 计入 `mcp/call/N` 的意图（`client.go:399`）。等待期间角色从 `ops` 变为 `dev` 再恢复，已完成的首次调用拒绝回放；之后换回 `ops` 也无法恢复：

   ```
   角色变化后恢复: replay refused: operation intent or attempt policy changed
   原角色恢复: operation "tool/c" needs host attention (execution)
   ```

   纪要 12-28-2026 19:46:27 已把“外发身份计入持久发送意图”定为 `a2a/remote` 的口径，`mcp/remote` 的文档没有对应说明，故不列为发现。最短验证步骤：由维护者确认该口径是否也适用于 MCP，以及一次身份不符的恢复是否应当永久作废等待。
2. **空参数发出 `"arguments":null`**。直接 `Invoke` 且 `ToolInput.Args` 为 nil 时，带类型的空 map 绕过 SDK 的空值保护，请求体为 `"arguments":null`（`TestBHNilArgs`）。经 Dispatcher 会先被拒绝，go-sdk 服务端也接受。缺少的证据是其他 SDK 的服务端是否拒绝；最短验证步骤是用 TypeScript SDK 的本地服务调用一次。
3. **订阅失败时连接未关闭**。读码可见 SDK `client.go` 的 `Connect` 在 `subscriptions/listen` 失败时直接返回，不调用 `cs.Close()`；宿主经 `ConnectWithOptions` 设置了列表变更处理器时可到达，此时拿不到会话，stdio 子进程可能遗留。未运行验证。最短验证步骤：本地 stdio 服务声明 `tools.listChanged` 并拒绝该请求，检查子进程是否退出。

## 已排除

- 远端自报的只读、危险等级放宽治理：`Descriptor` 只报 `Remote`（加本地设置的持久输入字段），不读取远端注解；未登记的远端工具按高危、非只读、不可信处理。
- 正常结果与拒绝结果缺少不可信标记：均由 `tools.Dispatcher` 的 `labelUntrusted` 统一标记，且持久回放也经过。默认错误走 Go error，不把远端原文交给模型。
- 资源与提示词缺少标记：本包不适配资源和提示词，只处理工具；工具结果中的内嵌资源随整个结果标记。
- 工具描述与 Schema 未标记：属实，但文档没有承诺，宿主可在 `Tools` 返回后审查；按规程不算 bug。
- 共用连接串用身份：Principal 按每次调用的 ctx 取得，工具无可变状态。40 个并发调用、有状态与无状态两种服务在 `-race` 下无串用（`TestBH2TimeoutThenReuseAndConcurrent`）。
- 过滤后的检查点恢复时泄漏完整身份：`PrincipalFiltered` 与 `PropagatePrincipal` 两个标记共同决定，恢复后的后续轮次仍不外发，现有测试覆盖首轮。
- 单次调用超时后连接不可用：HTTP 下超时后同一会话可继续调用（同上测试）。
- 建立连接用的 ctx 取消后会话失效：HTTP 新旧协议下仍可列出工具（`TestBHConnectCtxCanceled`）。
- 适配层自动重发：`call` 与持久子操作（`MaxAttempts: 1`）都不重发。SDK 仅在 401/403 且完成授权后重发，此时服务端已拒绝首次请求。
- `{"tools":[null]}` 使 `Tools` panic：SDK 已过滤空条目；`content:[null]` 由 SDK 返回错误。
- 工具列表变更后的旧引用：文档声明列表是调用 `Tools` 时的快照。
- 响应大小不限：文档声明限制在 SDK 传输层配置。
- 默认声明 form elicitation 却没有处理器：`mcp/README.md` 已说明，旧协议须由宿主传入 `ElicitationHandler`。
- 自定义 `Capabilities` 压掉 sampling：SDK 按处理器自动补上 sampling 能力。
- 链路追踪信息改变持久意图：只写入克隆后的出站请求，现有测试覆盖。

## 移交

- go-sdk v1.8.0（外部依赖）：mcp-01、mcp-04 的根因与存疑 3 都在 SDK，建议向上游反馈。
- 仓库其他目录：无。
