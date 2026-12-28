# `core` 根包及 flow、logging、middleware、observe、state、usage Bug 审核

审核范围：`core/*.go` 与上述六个子目录（不含 `core` 的其他子目录）。

## 结论

> 主会话复核（12-28-2026 22:26:03）：4 条均已重跑复现并对照源码，成立；定级不变。
>
> 补记（12-28-2026 22:41:49）：并入 `errors` 移交的 1 条，编号 05（P3），已重跑复现。

P0×0，P1×0，P2×1，P3×4，均已复现（含移交并入的 1 条）。没有存疑项。

1. **core-01（P2）**：状态单元的“深拷贝”对部分类型有损。宿主写入 `[]map[string]any` 或含 `any` 字段的结构体时，大整数 ID 在进程内就会变成另一个数，经参数绑定传给工具。
2. 其余三条影响小：流转生成器时混入零值、只有观察者时父子 span ID 相同、异步日志的时间是投递时刻。

重点检查的协程泄漏、panic 转换、异步观察者关闭与丢弃计数、用量合并，没有发现问题（见“已排除”）。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `core/doc.go` | 3 | 是 | 无 |
| `core/failure.go` | 81 | 是 | 无 |
| `core/generator.go` | 264 | 是 | core-02 |
| `core/panic_handler.go` | 73 | 是 | 无 |
| `core/runnable.go` | 81 | 是 | 无 |
| `core/stream_runnable.go` | 189 | 是 | 无 |
| `core/flow/adapter.go` | 104 | 是 | 无 |
| `core/flow/source.go` | 38 | 是 | 无 |
| `core/logging/logging.go` | 86 | 是 | 无 |
| `core/middleware/doc.go` | 3 | 是 | 无 |
| `core/middleware/middleware.go` | 496 | 是 | core-05 |
| `core/observe/async.go` | 148 | 是 | 无 |
| `core/observe/context.go` | 15 | 是 | 无 |
| `core/observe/event.go` | 439 | 是 | core-03 |
| `core/observe/log.go` | 178 | 是 | core-04 |
| `core/observe/trace.go` | 111 | 是 | 无 |
| `core/state/copy.go` | 61 | 是 | core-01 |
| `core/state/planes.go` | 400 | 是 | 无 |
| `core/usage/evidence.go` | 107 | 是 | 无 |
| `core/usage/identity.go` | 43 | 是 | 无 |
| `core/usage/reasoning.go` | 56 | 是 | 无 |

## 发现

复现均用 `go test -overlay` 注入，完整代码见附录。

### core-01 状态单元深拷贝有损：大整数变值、未导出字段清零

- 严重度：P2
- 证据级别：已复现（状态包内的取值错误）；传到工具参数的一段是读代码确认，未做端到端复现
- 位置：`core/state/copy.go:46-59`
- 触发条件：宿主用 `SetCell` 写入的值不是 `map[string]any`、`[]any` 或列出的基本类型，并且满足任一条：
  - 内部有 `any` 位置存放超过 2^53 的整数，例如 `[]map[string]any`、带 `any` 字段的结构体；
  - 结构体有未导出字段（`json:"-"` 字段同理，未单独测）；
  - 值不能 JSON 编码，例如含 NaN 的 `map[string]float64`。
- 实际：这些类型走 JSON 往返。`any` 位置的数字解码为 `float64`，未导出字段变零值，编码失败时直接返回原引用。都没有错误返回。
- 预期：`core/state/README_CN.md:71` 声明“读取方法返回深拷贝”。README 只对 `UnmarshalJSON` 恢复的值声明了数字为 `float64`，没有说进程内读写有损；`copy.go` 自己的注释也说要避免“大整数变成 float64”。编码失败返回浅拷贝只写在内部注释里。
- 影响路径：`SetCell`/`GetCell` → `tools/binding.go` 的 `bindInputs` 用 `args[b.Field] = cell.Value` 注入工具参数。权威 ID 会变成相邻的另一个数。
- 不受影响：同样的值直接放在 `map[string]any` 里是正确的。工具输出绑定与写回产生的单元用 `json.Number`，对照用例通过。所以只影响宿主自己写入的单元。
- 输出：

```text
map切片        expected: [{"id":9007199254740993}]   actual: [{"id":9.007199254740992e+15}]
结构体any字段  expected: Extra:9007199254740993      actual: Extra:9.007199254740992e+15
未导出字段     expected: note:"加急"                 actual: note:""
NaN时共享底层  expected: 1                           actual: 2   （改读取结果，原值跟着变）
--- PASS: 对照_map
--- PASS: 对照_jsonNumber
```

- 修复方向：对 map、slice、指针、结构体用反射逐层拷贝。若保留 JSON 往返，则 `SetCell` 应拒绝不能无损往返的值，并在 README 写明允许的类型。单独给解码加 `UseNumber` 不够，会把 `int64` 换成 `json.Number`。

### core-02 `FromChannel` 把增量事件当成数据，混入零值

- 严重度：P3（公开 API，仓库内没有生产调用方）
- 证据级别：已复现
- 位置：`core/generator.go` 的 `FromChannel`（128-139 行）
- 触发条件：把会发增量事件的 `Runnable.Stream` 通道传给 `FromChannel`。
- 实际与预期：`StreamChunk` 的注释（`core/runnable.go:25`）规定 `Data` 仅在 `Done` 且无错时是最终结果。`FromChannel` 不看 `Event`，每个事件块都产出一个零值，`Collect` 的结果因此多出空元素。预期只得到最终结果。
- 输出：

```text
expected: []string{"你好"}
actual  : []string{"", "", "你好"}
```

- 修复方向：跳过 `Event != nil && !Done && Error == nil` 的块。不能改成只取 `Done` 块，因为 `ToChannel` 与现有测试的数据块都不设 `Done`。

### core-03 未配置 tracer 时，事件的父 span 指向自己

- 严重度：P3
- 证据级别：已复现
- 位置：`core/observe/event.go` 的 `startEnabled`（393-401 行）
- 触发条件：ctx 有观察者、没有 `WithTracer`，同时带有宿主的有效 span（例如 HTTP 中间件建立的）。
- 实际与预期：此时用 noop tracer，它返回的 `SpanContext` 就是宿主的那个。事件的 `SpanID` 与 `ParentSpanID` 都填成宿主 span ID。按这两个字段还原调用树的消费者会得到自环。预期没有新建 span 时不把自己写成父级。
- 输出：

```text
host=56678a5db872117c span=56678a5db872117c parent=56678a5db872117c
```

- 修复方向：仅当 `current.SpanID() != parent.SpanID()` 时填写 `ParentSpanID`。

### core-04 经 `AsyncObserver` 写日志时，时间是投递时刻

- 严重度：P3
- 证据级别：已复现
- 位置：`core/observe/log.go:129`
- 触发条件：`NewLogObserver` 放在 `AsyncObserver` 之后且队列有积压；日志器暴露 `Handler()`（`*slog.Logger` 等）。
- 实际与预期：记录时间取处理时的 `execscope.Now(ctx)`，`eventAttrs` 也不输出 `e.At`，事件的发生时间因此丢失。积压时日志与 trace、其他日志对不上。预期用 `e.At`。
- 输出（sink 阻塞 300ms）：

```text
Max difference between ...22:24:25.780267 and ...22:24:26.082381 allowed is 100ms, but difference was -302.114ms
```

- 修复方向：`slog.NewRecord` 用 `e.At`，为零时再取当前时间。不暴露 `Handler()` 的日志器无法指定时间，需另加属性。

### core-05 日志中间件只脱敏第一个地址，其余地址的密钥写入日志

- 严重度：P3
- 证据级别：已复现（脱敏函数的输出）；写入日志一步为读码确认
- 位置：`core/middleware/middleware.go:376-390`（`LoggingMiddleware.OnError`）
- 触发条件：错误由 `errors.Join` 合并了两个以上 `*url.Error`
- 实际：`RedactURLError` 只处理第一个，第二个地址的 query 原样输出，如 `key=SECOND`。
- 预期：该方法的 godoc 写明会去除错误中地址的凭据、query 与 fragment。
- 修复方向：随 errors-03 修正 `RedactURLError`，逐个分支脱敏。
- 复现与输出：见 [errors.md](errors.md)。

## 存疑

无。

## 已排除

- **`OnAfter` 出错时外层中间件收不到通知**：与 `OnBefore` 不对称，但 `docs/api/MIDDLEWARE_API.md:63` 已写明只调用该中间件的 `OnError` 后中止。
- **`OnError` 吞掉错误后继续执行**：README 与 `MIDDLEWARE_API.md:61-62` 已声明，并有测试。
- **`TimingMiddleware` 原地写请求 `Metadata` 造成竞态**：Builder 每次执行新建 map 再复制（`builder/configurable_agent.go`），不共享。
- **ctx 取消时错误终止块可能不发送**：契约声明终止块尽力发送，以 `ctx.Err()` 为准。
- **`FromChannel` 提前退出后生产者阻塞**：契约要求调用方取消 ctx。
- **`ToChannel` 取消时不发错误块**：godoc 已声明。
- **最终校验器 panic 时返回非零结果**：同时返回了错误，调用方不应使用该结果。
- **`flow` 中同一错误被 `errors.Join` 两次**：只是文本重复，不影响错误分类。
- **`AsyncObserver` 丢弃计数与 `Close`**：最后一个事件之后的丢弃只能从 `Dropped()` 看到，godoc 已声明；其余路径核对无误。
- **`AsyncObserver` 包装日志观察者后重复记录**：`hasLogObserver` 会检查它的 sink。
- **noop span 误结束宿主 span**：noop 返回的是包装后的非记录 span。
- **`SetCell` 用版本 0 覆盖正版本**：README 只承诺拒绝“低于已存版本的正版本号”。
- **`UnmarshalJSON` 后游标后退、数字变 `float64`**：README 已声明。
- **`usage.Merge` 重复投递与来源优先级**：与 README 声明一致，nil 路径核对无误。

## 移交

无。

## 附录：复现代码

运行方式：把三个文件分别映射为 `core/state/zz_hunt_test.go`、`core/zz_hunt_test.go`、`core/observe/zz_hunt_test.go`，再执行
`go test -overlay=<json> -count=1 -v -run '^TestHunt' ./core ./core/state ./core/observe`。

```go
package state

import (
	"encoding/json"
	"math"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type huntOrder struct {
	ID    int64
	Extra any
	note  string
}

func huntCell(t *testing.T, v any) any {
	t.Helper()
	m := NewUnifiedState(GoalAnchor{}).Mechanical
	require.NoError(t, m.SetCell(StateCell{Scope: "order", Key: "k", Value: v,
		Provenance: Provenance{ProducerTool: "lookup", CallID: "c1", Version: 1}}))
	c, ok := m.GetCell(CellRef{Scope: "order", Key: "k"})
	require.True(t, ok)
	return c.Value
}

func TestHuntCellCopy(t *testing.T) {
	const id = int64(9007199254740993)
	t.Run("对照_map", func(t *testing.T) {
		assert.Equal(t, map[string]any{"id": id}, huntCell(t, map[string]any{"id": id}))
	})
	t.Run("对照_jsonNumber", func(t *testing.T) {
		v := map[string]any{"id": json.Number("9007199254740993"), "l": []any{json.Number("1.50")}}
		assert.Equal(t, v, huntCell(t, v))
	})
	t.Run("map切片", func(t *testing.T) {
		v := []map[string]any{{"id": id}}
		assert.Equal(t, v, huntCell(t, v))
	})
	t.Run("结构体any字段", func(t *testing.T) {
		v := huntOrder{ID: id, Extra: id}
		assert.Equal(t, v, huntCell(t, v))
	})
	t.Run("未导出字段", func(t *testing.T) {
		v := huntOrder{ID: 1, note: "加急"}
		assert.Equal(t, v, huntCell(t, v))
	})
	t.Run("NaN时共享底层", func(t *testing.T) {
		v := map[string]float64{"a": math.NaN(), "b": 1}
		got := huntCell(t, v).(map[string]float64)
		got["b"] = 2
		assert.Equal(t, 1.0, v["b"])
	})
}
```

```go
package core

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHuntFromChannelEvent(t *testing.T) {
	r := NewStreamRunnable(StreamModeTokens, func(_ context.Context, _ int, emit func(StreamChunk[string]) error) error {
		for _, d := range []string{"你", "好"} {
			if err := emit(StreamChunk[string]{Event: &StreamEvent{Type: "token", Delta: d}}); err != nil {
				return err
			}
		}
		return emit(StreamChunk[string]{Data: "你好", Done: true})
	})
	ch, err := r.Stream(context.Background(), 0)
	require.NoError(t, err)
	got, err := Collect(FromChannel(ch))
	require.NoError(t, err)
	require.Equal(t, []string{"你好"}, got)
}
```

```go
package observe

import (
	"bytes"
	"context"
	"encoding/json"
	"log/slog"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func TestHuntSelfParent(t *testing.T) {
	tp := sdktrace.NewTracerProvider()
	ctx, host := tp.Tracer("host").Start(context.Background(), "http")
	defer host.End()
	var got []Event
	ctx = WithObserver(ctx, ObserverFunc(func(_ context.Context, e Event) { got = append(got, e) }))
	_, end := Start(ctx, Event{Type: "tool", Path: "charge"})
	end(nil, false)
	t.Logf("host=%s span=%s parent=%s", host.SpanContext().SpanID(), got[0].SpanID, got[0].ParentSpanID)
	require.NotEqual(t, got[0].SpanID, got[0].ParentSpanID)
}

func TestHuntLogTime(t *testing.T) {
	var buf bytes.Buffer
	log := NewLogObserver(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug})))
	gate := make(chan struct{})
	var at time.Time
	a, err := NewAsyncObserver(ObserverFunc(func(ctx context.Context, e Event) { <-gate; at = e.At; log.Observe(ctx, e) }), 8, 1)
	require.NoError(t, err)
	Emit(WithObserver(context.Background(), a), Event{Type: "tool_start"})
	time.Sleep(300 * time.Millisecond)
	close(gate)
	require.NoError(t, a.Close(context.Background()))
	var rec struct{ Time time.Time }
	require.NoError(t, json.Unmarshal(buf.Bytes(), &rec))
	t.Log(buf.String())
	require.WithinDuration(t, at, rec.Time, 100*time.Millisecond)
}
```

