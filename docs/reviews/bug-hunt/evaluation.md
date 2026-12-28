# evaluation Bug 审核

## 结论

> 主会话复核（12-28-2026 22:43:55）：5 条均成立，定级不变，01–05 均已重跑复现（05 的校验失败路径为读码确认）。移交 `builder` 的一条不成立：参数校验列为 Dispatcher 的职责（`tools/README_CN.md:93`），直接放入 `Spec.Tools` 的裸工具不经 Dispatcher 治理是已记录的取舍（`docs/design/BARE_TOOL_CALL_GUARD.md`；该文档没有单独提到参数校验），不计入缺陷。

P0×0，P1×0，P2×2，P3×3，均已复现。没有存疑项。

1. **evaluation-01（P2）**：`BudgetClient` 的 `Budget.Temperature` 为 0 时，实际请求发出的是客户端默认温度 0.7，不报错。
2. **evaluation-02（P2）**：`Meter` 把 Provider 已改好的推理模型请求又改回 `max_tokens` 加 `temperature`，用 `gpt-5`、`o3` 等模型评测会全部失败。

`evaluation/` 是评测工具，不在线上路径，因此没有定到 P1。

## 逐文件记录

共 47 个文件，其中 `.go` 文件 27 个（产品 16，测试 11），全部通读。非 Go 文件中 `go.sum` 未读，`go.mod` 与 `requirements.lock` 只看了前 20 行。

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `evaluation/agentbench/cmd/run/main.go` | 79 | 是 | 无 |
| `evaluation/agentbench/cmd/stress/main.go` | 227 | 是 | 无 |
| `evaluation/agentbench/cmd/stress/main_test.go` | 136 | 是 | 无 |
| `evaluation/agentbench/lookup_case.go` | 119 | 是 | 无 |
| `evaluation/agentbench/lookup_case_test.go` | 120 | 是 | 无 |
| `evaluation/agentbench/meter.go` | 141 | 是 | evaluation-02、03 |
| `evaluation/agentbench/order_backend.go` | 52 | 是 | 无 |
| `evaluation/agentbench/order_backend_test.go` | 137 | 是 | 无 |
| `evaluation/agentbench/refund_test.go` | 153 | 是 | 无 |
| `evaluation/agentbench/run.go` | 283 | 是 | evaluation-04 |
| `evaluation/agentbench/run_test.go` | 216 | 是 | 无 |
| `evaluation/agentbench/suite.go` | 249 | 是 | evaluation-04 |
| `evaluation/agentbench/suite_test.go` | 164 | 是 | 无 |
| `evaluation/agentbench/tool_contract.go` | 83 | 是 | 无 |
| `evaluation/agentbench/tool_contract_test.go` | 119 | 是 | 无 |
| `evaluation/budget.go` | 93 | 是 | evaluation-01 |
| `evaluation/budget_test.go` | 39 | 是 | 无 |
| `evaluation/errors.go` | 6 | 是 | 无 |
| `evaluation/executionbench/cmd/run/main.go` | 94 | 是 | 无 |
| `evaluation/executionbench/probe.go` | 194 | 是 | 无 |
| `evaluation/executionbench/probe_test.go` | 143 | 是 | 无 |
| `evaluation/frameworkbench/cmd/runner/main.go` | 52 | 是 | 无 |
| `evaluation/frameworkbench/contract_test.go` | 76 | 是 | 无 |
| `evaluation/frameworkbench/runner.go` | 392 | 是 | 无 |
| `evaluation/hitlbench/cmd/run/main.go` | 293 | 是 | 无 |
| `evaluation/retrieval.go` | 90 | 是 | 无 |
| `evaluation/retrieval_test.go` | 21 | 是 | 无 |
| `evaluation/agentbench/BUSINESS_EVALUATION.md` | 33 | 是 | 无 |
| `evaluation/agentbench/README.md` | 168 | 是 | 无 |
| `evaluation/agentbench/testdata/cases.json` | 5 | 是 | 无 |
| `evaluation/agentbench/testdata/direct-cases.json` | 20 | 是 | 无 |
| `evaluation/agentbench/testdata/parameter-cases.json` | 19 | 是 | 无 |
| `evaluation/agentbench/testdata/refund-cases.json` | 26 | 是 | 无 |
| `evaluation/agentbench/testdata/refund-parameter-cases.json` | 80 | 按字段提取查看 | 无 |
| `evaluation/agentbench/testdata/tenant-order-cases.json` | 302 | 是 | 无 |
| `evaluation/frameworkbench/.gitignore` | 3 | 是 | 无 |
| `evaluation/frameworkbench/README.md` | 63 | 是 | 无 |
| `evaluation/frameworkbench/go.mod` | 48 | 前 20 行 | 无 |
| `evaluation/frameworkbench/go.sum` | 226 | 否 | 无 |
| `evaluation/frameworkbench/python_runner.py` | 234 | 是 | 无 |
| `evaluation/frameworkbench/requirements.lock` | 75 | 前 20 行 | 无 |
| `evaluation/frameworkbench/run_comparison.py` | 93 | 是 | evaluation-05 |
| `evaluation/frameworkbench/test_python_runner.py` | 33 | 是 | 无 |
| `evaluation/frameworkbench/test_statistics.py` | 26 | 是 | 无 |
| `evaluation/hitlbench/README.md` | 19 | 是 | 无 |
| `evaluation/testdata/reasoning_synthetic.json` | 5 | 是 | 无 |
| `evaluation/testdata/support_synthetic.json` | 19 | 是 | 无 |

## 发现

审核时 HEAD 为 `f279717b`，`evaluation/`、`llm/`、`builder/` 相对基线 `093f5ff1` 没有新提交。Go 复现用 `go test -overlay` 注入，完整代码见附录。

### evaluation-01 `Budget.Temperature` 为 0 时被换成客户端默认温度

- 严重度：P2
- 证据级别：已复现
- 位置：`evaluation/budget.go:55`
- 触发条件：`Budget.Temperature` 为 0，传入的请求没有设置 `TemperatureSet`，底层客户端也没有显式配置温度 0。评测中用温度 0 降低随机性很常见。
- 实际：第 55 行只写 `request.Temperature`，没有同时写 `request.TemperatureSet = true`。Provider 把 0 当成“未设置”，回落到自己的配置，默认是 0.7。
- 预期：`budget.go:12` 写明 `Budget fixes the model, temperature, ...`；`llm/client.go:81` 写明 `TemperatureSet makes Temperature=0 explicitly override the client default`。CHANGELOG:2307 已修过同类问题，这里漏了。
- 输出：

```
Budget.Temperature=0.2 实际请求 temperature=0.2
Budget.Temperature=0 实际请求 temperature=0.7
--- FAIL: TestBHZeroTemperature
```

- 限定：仓库内没有产品代码使用 `BudgetClient`，影响的是外部调用方。`agentbench` 用的是 `Meter`，它直接写请求体，不受影响。
- 修复方向：在第 55 行后加 `request.TemperatureSet = true`，并补一条温度为 0 的回归测试。

### evaluation-02 `Meter` 使推理模型的评测请求被上游拒绝

- 严重度：P2
- 证据级别：已复现。上游是按仓库注释模拟的，没有请求真实 OpenAI 服务
- 位置：`evaluation/agentbench/meter.go:51-53`
- 触发条件：默认 `-provider openai`，模型为 `o1`、`o3`、`o4`、`gpt-5` 系列。`cmd/run`、`cmd/stress` 和 `RunWithExecutor` 都经过 `Meter`。
- 实际：Provider 对这些模型只发 `max_completion_tokens`，不发温度。`Meter` 位于 Provider 与上游之间，无条件写入 `max_tokens` 和 `temperature`，并删除 `max_completion_tokens`。
- 预期：`llm/providers/openai_reasoning_models.go:19` 写明这些模型“不接受 max_tokens，采样参数固定为默认值”，CHANGELOG:1456 也说明已为它们改写请求。目录 README 没有声明不支持推理模型。
- 输出（同一上游、同一 Provider，区别只在是否经过 `Meter`）：

```
不经 Meter: answer="42" err=<nil> 上游收到 max_tokens=null max_completion_tokens=128 temperature=null
经 Meter: success=false answer="" calls=1 err=模型请求失败 (openai/gpt-5): error, status code: 400, ... 上游收到 max_tokens=128 max_completion_tokens=null temperature=0.2
--- FAIL: TestBHReasoningModelRejectedByMeter
```

- 修复方向：请求原本带 `max_completion_tokens` 时改写这个字段，不换成 `max_tokens`；请求没有温度时不补写。其他执行器仍需统一温度，可只对推理模型跳过。

### evaluation-03 用量入账晚于转发，Token 阈值可能放过下一请求

- 严重度：P3
- 证据级别：已复现
- 位置：`evaluation/agentbench/meter.go:94-102`（入账在返回时的 defer）、`:123-128`（先转发）、`:68`（阈值检查）
- 触发条件：上游发出用量帧和 `[DONE]` 后没有立即结束响应，而客户端读到 `[DONE]` 就发起下一次请求。
- 实际：用量已经转发给客户端，但处理函数还没返回，尚未计入 `measurements`，下一请求因此通过检查。
- 预期：`meter.go:19` 写明“Token 阈值只阻止后续请求”。上一请求的用量已收到，后续请求应被拦住。README 声明的“最后一次请求可能超额”指单次请求自身超额，不包括再多发一次。
- 输出（阈值 100，首次请求已报 500 Token；每档 200 次，连跑两轮）：

| `[DONE]` 后上游停留 | 第一轮越过阈值 | 第二轮越过阈值 |
|---|---|---|
| 0 | 0/200 | 0/200 |
| 5 毫秒 | 18/200 | 11/200 |
| 1 秒 | 15/200 | 23/200 |

  越过时：`calls=2 total=1000 success=true`。

- 限定：阈值本身是软上限，`MaxCalls` 不受影响；客户端关闭流会让处理函数很快返回，所以只是偶发。最终 `Measurements` 仍完整。
- 修复方向：解析到用量就入账，再转发该行；同一请求出现多个用量帧时仍只计最后一个。

### evaluation-04 标准答案带首尾空白的题目永远判错

- 严重度：P3
- 证据级别：已复现
- 位置：`evaluation/agentbench/run.go:209,213`；校验放行处 `evaluation/agentbench/suite.go:44`
- 触发条件：自有题集的 `answer` 首尾有空格或换行，例如从多行文本导出的 `"已发货。\n"`。自带题集没有这种情况。
- 实际：模型答案去掉首尾空白后，与未处理的 `c.Answer` 比较，永远不相等。`DecodeSuite` 不报错，每次失败的 `error` 为空，看起来像模型答错。
- 预期：README:40 写明“最终输出去除首尾空白后严格匹配”，首尾空白不应影响判分；或者在导入时拒绝这种标签。
- 输出（直返工具，资料与答案逐字相同）：

```
evidence="订单 DEMO-1001 已发货。\n" answer="订单 DEMO-1001 已发货。\n" actual="订单 DEMO-1001 已发货。" success=false err=""
--- FAIL: TestBHAnswerWithTrailingNewline
```

- 修复方向：比较时对 `c.Answer` 也做 `TrimSpace`，或在 `ValidateSuite` 中报错。

### evaluation-05 对比脚本在任务超时时不保留失败记录

- 严重度：P3
- 证据级别：已复现（超时）；已确认（其余两处校验失败）
- 位置：`evaluation/frameworkbench/run_comparison.py:75`；同类路径 `:82-84`
- 触发条件：单个任务超过固定的 120 秒，例如执行器卡死，或 `--samples` 很大。
- 实际：`subprocess.run` 抛出 `TimeoutExpired`，跳过后面写标准错误日志和 `failure.json` 的代码。已收集的标准错误丢失，输出目录看不出哪个任务失败。第 83、84 行的校验失败也在写入 `results.jsonl` 之前抛出，不写 `failure.json`，那一行数据也丢失。
- 预期：README:31 写明 `Invalid operations stop the benchmark; failures are retained`。
- 输出（只把 120 秒缩为 1 秒；假执行器先向标准错误写一行再睡眠）：

```
TimeoutExpired Command '[.../fake-runner.sh', '--framework', 'goagent', '--scenario', 'agent_tool', ...]' timed out after 1 seconds
{'manifest.json': 1813, 'results.jsonl': 0, 'schedule.json': 780}
```

  对照，执行器以退出码 1 结束时记录完整：

```
RuntimeError benchmark failed: {'repeat': 0, 'framework': 'goagent', 'scenario': 'agent_tool', 'exit_code': 1, ...}
{'0-goagent-agent_tool.stderr.log': 17, 'failure.json': 142, 'manifest.json': 1813, 'results.jsonl': 0, 'schedule.json': 780}
```

- 限定：脚本仍以异常停止，不会产出错误的汇总。
- 修复方向：捕获 `TimeoutExpired`，写出它携带的标准错误和 `failure.json` 后再抛出；第 82–84 行的失败走同一条记录路径。

## 存疑

无。

## 已排除

- **`ToolContract.CheckArguments` 不拒绝多余字段**：调用方 `examples/llm/minimax-verify/main.go` 经过 Dispatcher，执行前先按 Schema 校验。实测多传 `currency` 时报 `unexpected additional properties ["currency"]`，工具执行 0 次。
- **被框架拒绝的错误参数不计入评分**：`agentbench` 用 `Spec.Tools` 接入，没有 Dispatcher，无效参数会到达 `lookup` 并被记录。实测先错后对的三种情况都是 `tool_calls=2 arguments_passed=false`，符合 README:79。
- **`BudgetClient` 等锁时不响应 ctx、`Measurements` 会阻塞**：`budget.go:38` 与 CHANGELOG:2124 已声明整条流期间持锁。
- **`ScoreCitations` 把超出 int 的引用号合并成一个**：`retrieval.go:69-72` 把它们都当成 0，分母会偏小。需要答案中出现两个以上约 19 位的引用号，不按问题上报。
- **`ScoreRetrieval`、`ScoreCitations` 的除零与重复标签**：空标签报错，无引用时返回 0，重复项已去重。
- **`SummarizeSuite` 合并不同方案或漏计失败**：分组键包含框架、后端、直返与类别；失败留在分母；重复 ID 被 `ValidateSuite` 拒绝。
- **`cmd/stress` 并发执行丢结果或泄漏协程**：工作协程在关闭与取消路径都会退出，中断时非零退出。
- **`cmd/run` 有失败仍退出 0**：README:42 的退出码约定针对 `cmd/stress`。
- **首个文本时间混入推理内容**：只有文本事件带 `Delta`。
- **`hitlbench` 用 `==` 比较 `ErrApprovalRequired`**：`workflow` 直接返回该哨兵值，没有包装。
- **`GenerateSuite` 不可复现**：使用固定种子的独立随机源。
- **`frameworkbench` 汇总口径**：README:61 声明取各次中位数的中位数，实现一致。

## 移交

- `builder`：只用 `Spec.Tools`、不配置 Dispatcher 时，缺少必填项、类型错误或多余字段的参数都会直接进入工具的 `Invoke`（本次实测 `{}`、`{"order_id":9}` 均到达工具）。是否为有意设计未核实，本目录现有测试依赖这一行为。最短验证步骤：查 `builder` 对 `Spec.Tools` 的契约说明。

## 附录

### 运行方式与基线

```
go test -count=1 -v -overlay=<o.json> -run '^TestBH' ./evaluation ./evaluation/agentbench
```

现有测试均通过：`go test -count=1 -race ./evaluation/...`；`frameworkbench` 的 `env -u GOROOT GOPROXY=off go test ./...`；`python3 -m unittest test_statistics`。

未验证：没有请求任何真实模型服务；没有运行 `test_python_runner.py`、`hitlbench`、`executionbench` 的命令入口，也没有运行真实的跨框架对比。

### evaluation-01（包 `evaluation`）

```go
func TestBHZeroTemperature(t *testing.T) {
	var got string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]json.RawMessage
		_ = json.Unmarshal(data, &body)
		got = string(body["temperature"])
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"42\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer up.Close()
	p, err := providers.NewOpenAIWithOptions(llm.WithAPIKey("k"), llm.WithBaseURL(up.URL), llm.WithModel("other"))
	require.NoError(t, err)
	for _, want := range []float64{0.2, 0} {
		c := &BudgetClient{Client: p, Budget: Budget{Model: "demo", Temperature: want, MaxCalls: 1, MaxOutputTokens: 16}}
		_, err = llm.Chat(context.Background(), c, []llm.Message{llm.UserMessage("你好")})
		require.NoError(t, err)
		t.Logf("Budget.Temperature=%v 实际请求 temperature=%s", want, got)
	}
	require.Equal(t, "0", got)
}
```

### evaluation-02（包 `agentbench`，`testConfig` 来自现有 `run_test.go`）

```go
// 上游按 OpenAI 推理模型的规则拒绝 max_tokens 与 temperature。
func reasoningUpstream(last *atomic.Value) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data, _ := io.ReadAll(r.Body)
		var body map[string]json.RawMessage
		_ = json.Unmarshal(data, &body)
		seen := fmt.Sprintf("max_tokens=%s max_completion_tokens=%s temperature=%s", body["max_tokens"], body["max_completion_tokens"], body["temperature"])
		last.Store(seen)
		if body["max_tokens"] != nil || body["temperature"] != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(400)
			fmt.Fprint(w, `{"error":{"message":"Unsupported parameter: 'max_tokens' is not supported with this model. Use 'max_completion_tokens' instead.","type":"invalid_request_error","code":"unsupported_parameter"}}`)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"42\"},\"finish_reason\":\"stop\"}]}\n\ndata: {\"choices\":[],\"usage\":{\"prompt_tokens\":3,\"completion_tokens\":2,\"total_tokens\":5}}\n\ndata: [DONE]\n\n")
	}))
}

func TestBHReasoningModelRejectedByMeter(t *testing.T) {
	var last atomic.Value
	up := reasoningUpstream(&last)
	defer up.Close()
	cfg := testConfig(up.URL)
	cfg.Budget.Model = "gpt-5"
	c := Case{ID: "sum", Question: "17+25 等于多少", Answer: "42"}
	// 对照：同一 Provider 不经过 Meter，直接请求同一上游。
	var direct string
	err := runGoAgent(context.Background(), up.URL, cfg, c, &lookup{}, func(string) {}, func(s string) { direct = s })
	t.Logf("不经 Meter: answer=%q err=%v 上游收到 %v", direct, err, last.Load())
	require.NoError(t, err)
	res := Run(context.Background(), c, cfg)
	t.Logf("经 Meter: success=%t answer=%q calls=%d err=%s 上游收到 %v", res.Success, res.Answer, res.Measurements.Calls, res.Error, last.Load())
	require.True(t, res.Success)
}
```

### evaluation-03（包 `agentbench`）

```go
// 上游在 [DONE] 后不关连接时，已上报的用量能否挡住下一请求。
func tokenStopOverruns(t *testing.T, linger time.Duration) int {
	over := 0
	const n = 200
	for i := 0; i < n; i++ {
		var reqs atomic.Int32
		up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reqs.Add(1)
			data, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "text/event-stream")
			if strings.Contains(string(data), `"role":"tool"`) {
				fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"content\":\"30\"},\"finish_reason\":\"stop\"}]}\n\n")
			} else {
				fmt.Fprint(w, "data: {\"choices\":[{\"index\":0,\"delta\":{\"tool_calls\":[{\"index\":0,\"id\":\"c1\",\"type\":\"function\",\"function\":{\"name\":\"lookup\",\"arguments\":\"{}\"}}]},\"finish_reason\":\"tool_calls\"}]}\n\n")
			}
			fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":300,\"completion_tokens\":200,\"total_tokens\":500}}\n\ndata: [DONE]\n\n")
			w.(http.Flusher).Flush()
			if linger > 0 {
				select {
				case <-r.Context().Done():
				case <-time.After(linger):
				}
			}
		}))
		cfg := testConfig(up.URL) // ObservedTokens=100，首个请求已报 500
		res := Run(context.Background(), Case{ID: "refund", Question: "退款天数", Answer: "30", Evidence: "30 天"}, cfg)
		if res.Measurements.Calls > 1 {
			over++
			if over == 1 {
				t.Logf("首次越过: calls=%d total=%d success=%t", res.Measurements.Calls, res.Measurements.Usage.TotalTokens, res.Success)
			}
		}
		up.Close()
	}
	t.Logf("[DONE] 后停留 %v：越过阈值 %d/%d", linger, over, n)
	return over
}

func TestBHTokenStopAfterDone(t *testing.T) {
	for _, linger := range []time.Duration{0, 5 * time.Millisecond, time.Second} {
		if tokenStopOverruns(t, linger) > 0 {
			t.Errorf("停留 %v 时阈值失效", linger)
		}
	}
}
```

### evaluation-04（包 `agentbench`，`fakeModel` 来自现有 `run_test.go`）

```go
func TestBHAnswerWithTrailingNewline(t *testing.T) {
	up := fakeModel(t)
	defer up.Close()
	text := "订单 DEMO-1001 已发货。\n"
	cases, err := DecodeSuite([]byte(`[{"id":"ship","category":"订单直返","question":"原样返回订单状态","evidence":"订单 DEMO-1001 已发货。\n","answer":"订单 DEMO-1001 已发货。\n","direct_eligible":true}]`))
	require.NoError(t, err, "题集校验放行")
	cfg := testConfig(up.URL)
	cfg.DirectTools = true
	res := Run(context.Background(), cases[0].Case, cfg)
	t.Logf("evidence=%q answer=%q actual=%q success=%t err=%q", text, cases[0].Answer, res.Answer, res.Success, res.Error)
	require.True(t, res.Success)
}
```

### evaluation-05

用法：`python3 timeout_repro.py <输出目录> <假执行器>`。假执行器内容为 `echo "goroutine 卡在 stream_64" >&2; exec sleep 30`，对照组为 `echo "contract failure" >&2; exit 1`。

```python
"""只把 120 秒超时缩成 1 秒，其余走原脚本。"""
import subprocess,sys,random
sys.dont_write_bytecode=True
from pathlib import Path
sys.path.insert(0,"/Users/costalong/code/go/src/github.com/kart-io/goagent/evaluation/frameworkbench")
import run_comparison as rc
orig=subprocess.run
def run(cmd,**kw):
    if kw.get("timeout")==120: kw["timeout"]=1
    return orig(cmd,**kw)
rc.subprocess.run=run
out=Path(sys.argv[1])
for seed in range(100):
    jobs=[f for f in ("goagent","eino") for _ in range(4)]+[f for f in ("langchain","openai_agents","google_adk") for _ in range(2)]+["langgraph"]*2
    random.Random(seed).shuffle(jobs)
    if jobs[0]=="goagent":break
sys.argv=["x","--out",str(out),"--go-runner",sys.argv[2],"--repeats","1","--seed",str(seed)]
try: rc.main()
except Exception as e: print(type(e).__name__,e)
print({p.name:p.stat().st_size for p in sorted(out.iterdir())})
```
