# tools 根包 Bug 审核

范围：`tools/*.go`（不含测试与子目录）。复现时 HEAD 为 `80583171`。

## 结论

> 主会话复核（12-28-2026 22:25:16）：11 条均已对照源码，01–10 已重跑复现，成立。03 涉及污点审批，由 P2 上调为 P1；只证明了污点丢失，未复现写工具绕过审批，所以不定 P0。
>
> 补记（12-28-2026 22:38:08）：并入 `interfaces` 移交的 1 条，编号 12（P2），已重跑复现；修复前需先定行为。

P0 0 条、P1 3 条、P2 5 条、P3 4 条，另有 1 条存疑。25 个非测试文件全部通读。

1. `tools-01`：配置了 `Pipeline` 时，工具“迟到的成功”被丢弃，持久日志记为失败，回执单元不落地。写工具卡在“需宿主处理”，只读工具重跑。
2. `tools-02`：替代调用成功后，若替代工具的 `MaxAttempts` 与原工具不同，同一 CallID 永远无法回放，持久运行无法恢复。这是 PR #78（`1a93efc8`）只改首次执行、未改回放造成的。
3. `tools-03`：PostHook 替换结果（如脱敏）会抹掉工具自标的 `trust=untrusted`，运行污点丢失，后续写工具不再触发污点审批。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `tools/argument_error.go` | 151 | 是 | 无 |
| `tools/binding.go` | 315 | 是 | tools-05 |
| `tools/call_scope.go` | 51 | 是 | 无 |
| `tools/dispatcher.go` | 785 | 是 | tools-03、tools-06、tools-08、tools-11 |
| `tools/dispatcher_admission.go` | 359 | 是 | tools-02、tools-05 |
| `tools/dispatcher_durable.go` | 274 | 是 | tools-02、tools-04 |
| `tools/dispatcher_execute.go` | 263 | 是 | tools-01、tools-03 |
| `tools/doc.go` | 4 | 是 | 无 |
| `tools/errors.go` | 16 | 是 | 无 |
| `tools/exposure.go` | 95 | 是 | 无 |
| `tools/function_tool.go` | 453 | 是 | tools-07、tools-10 |
| `tools/governance.go` | 31 | 是 | 无 |
| `tools/hookspec.go` | 194 | 是 | 无 |
| `tools/pipeline.go` | 529 | 是 | tools-03 |
| `tools/pipeline_approval.go` | 277 | 是 | 无 |
| `tools/pipeline_grants.go` | 500 | 是 | 存疑-1 |
| `tools/reconciliation.go` | 48 | 是 | tools-04 |
| `tools/registry.go` | 95 | 是 | 无 |
| `tools/rejected.go` | 101 | 是 | 无 |
| `tools/runnable_tool.go` | 230 | 是 | 无 |
| `tools/tool.go` | 95 | 是 | 无 |
| `tools/tool_errors.go` | 175 | 是 | 无 |
| `tools/ungoverned.go` | 59 | 是 | 无 |
| `tools/validator.go` | 465 | 是 | tools-09 |
| `tools/writeback.go` | 556 | 是 | 无 |

## 发现

各条复现的完整代码见文末[附录](#附录复现代码)。

### tools-01 有 Pipeline 时迟到的成功被记为失败

- 严重度：P1
- 证据级别：已复现
- 位置：`tools/dispatcher_execute.go:36-38`（对照 `:87-97` 与 `tools/dispatcher_durable.go:163-168`）
- 触发条件：`DispatchConfig.Pipeline` 非 nil（空管线即可）；工具已生效并返回成功，但返回时 ctx 已取消或超时。
- 实际：`runTool` 有意同时返回 `result` 与 ctx 错误，持久路径据此记为 completed。`execute` 在有管线时遇到 `err != nil` 就 `return nil, err`，结果丢失，日志记为 failed，输出绑定与写回回执都不落地。
- 预期：与无管线时一致，记为 completed、单元写回，恢复时回放。`runTool` 注释与 `TestLateSuccessAppliesCellsBeforeReturn` 都写明这个约定，但测试只覆盖无管线。
- 影响：只读或声明了 `RetryFailed` 的工具会重跑；默认写工具已生效却停在 needs host attention；写回回执缺失后，同幂等键的后续调用看不到它。
- 输出（同一工具，首次执行中取消，再用未取消的 ctx 恢复）：

  ```
  无管线/只读：首次=context canceled 单元已写回=true;  恢复 out=true  err=<nil>; 工具执行次数=1
  无管线/写：  首次=context canceled 单元已写回=true;  恢复 out=true  err=<nil>; 工具执行次数=1
  空管线/只读：首次=context canceled 单元已写回=false; 恢复 out=true  err=<nil>; 工具执行次数=2
  空管线/写：  首次=context canceled 单元已写回=false; 恢复 out=false err=operation "tool/c1" needs host attention (canceled); 工具执行次数=1
  ```

- 修复方向：`execute` 在 `err != nil` 且 `out != nil`、ctx 已结束时把两者一并返回。需先定这时是否执行 PostHook（ctx 已结束，脱敏钩子可能失败）；不执行时要避免未脱敏的结果被回放。

### tools-02 替代调用完成后无法回放

- 严重度：P1
- 证据级别：已复现
- 位置：`tools/dispatcher_durable.go:19-30`、`tools/dispatcher_admission.go:102-108`、`core/durable/operation.go:390`
- 触发条件：PreHook 用 `PreSubstitute` 把调用换成另一工具；两者 `MaxAttempts` 不同（原工具默认 3，替代工具经 `DurablePolicyOverride` 或 `DurablePolicyProvider` 声明 1）；调用成功后同一 CallID 再次进入，即正常的持久恢复。
- 实际：首次执行按替代工具的 `MaxAttempts` 落盘。回放时日志已完成，`admitCall` 返回 nil，策略退回原工具；`durable.Do` 在判断 completed 之前先比对 `MaxAttempts`，拒绝回放。每次恢复都失败。
- 预期：已完成的调用直接回放（`docs/guides/EXTENSION_CONTRACT_CN.md:33`：“完成操作回放跳过准入”）。
- 查重：`doc/项目纪要-costa.md:24` 记录了“策略取实际执行的工具”的决定，没有提到回放不一致。`TestSubstitutedCallUsesSubstituteDurablePolicy` 只覆盖执行失败的场景。
- 输出：

  ```
  首次 out=已转账 err=<nil>
  回放 err=replay refused: operation intent or attempt policy changed 执行次数=1
  ```

- 修复方向：回放已完成记录时沿用记录中的 `MaxAttempts`；或 `Do` 对 completed 记录不比对该值。后者影响所有调用方，需核对 `core/durable` 的契约。

### tools-03 PostHook 替换结果后污点丢失

- 严重度：P1
- 证据级别：已复现
- 位置：`tools/dispatcher.go:512-515`、`tools/dispatcher_execute.go:43-54`、`tools/pipeline.go:372`
- 触发条件：工具没有声明 `UntrustedOutput`，而是在结果上自标 `Labels["trust"]="untrusted"`；PostHook（或 Around）返回不带该标签的新结果。
- 实际：`labelUntrusted` 在整条管线之后才执行，只看替换后的标签，因此结果和运行状态都没有污点。
- 预期：`docs/guides/EXECUTION_GOVERNANCE_CN.md:79` 规定带该标签的结果视为不可信，`MetadataOverrides` 是改回可信的唯一途径，“标签只能增加污点”。
- 影响：污点非空时写工具须单独审批，丢失后审批不再触发。元数据声明了 `UntrustedOutput` 的工具（含内置工具）不受影响，触发面有限。
- 输出：

  ```
  脱敏=false labels=map[tool:读邮件 trust:untrusted] 运行污点=[tool:读邮件]
  脱敏=true  labels=map[] 运行污点=[]
  ```

- 修复方向：在 `runTool` 返回处记下工具自标的不可信，管线结束后合并回最终结果。

### tools-04 宿主对账为 applied 时不生成输出绑定单元

- 严重度：P2
- 证据级别：已复现
- 位置：`tools/dispatcher_durable.go:101-121`（对照工具自身对账 `:87`）
- 触发条件：工具实现 `ReconcilableTool` 且配置了 `Bindings.Outputs`；调用失败或中断后，宿主用 `WithReconciliation` 给出 `applied`，且工具核对取回了真实结果。
- 实际：结果取回了，但该分支只写入写回单元，没有调用 `produceCells`，绑定单元缺失。记录已是 completed，之后每次回放都缺。下游绑定了该单元的工具会得到参数错误。
- 预期：`tools/binding.go` 的 `ToolBinding` 文档规定输出单元与工具结果写入同一条日志记录；同样的结果经工具自身对账会产生单元。
- 输出：

  ```
  宿主对账=false 对账 out=map[receipt:map[id:ord-1]] err=<nil> 单元=true
  宿主对账=true  对账 out=map[receipt:map[id:ord-1]] err=<nil> 单元=false
  ```

- 修复方向：工具核对取回真实结果时同样调用 `produceCells`；只有固定说明文本时仍不生成。

### tools-05 并发调用写同一不可变单元时，第二个调用先生效再失败

- 严重度：P2
- 证据级别：已复现
- 位置：`tools/dispatcher_admission.go:109-112`、`tools/binding.go:231-238`、`:305-315`
- 触发条件：工具由宿主确认 `ConcurrentSafe`，其输出绑定为 `Immutable`；同一轮两次并发调用，准入时单元都还不存在。
- 实际：冲突只在准入时检查。两个调用都执行并产生副作用，后者写单元时才报错。它在日志中已是 completed，因此按序恢复每次都在同一处报错。
- 预期：`OutputBinding` 文档：“A call whose output would overwrite an existing immutable cell is rejected before it runs”。
- 查重：`CHANGELOG.md:661` 只处理了该错误在取消时被吞掉的问题，没有处理重复副作用与恢复失败。
- 输出：

  ```
  并发执行 2 次：<nil> / 不可变机械状态单元 session-1/order_id 不能被覆盖
  第 1 次恢复：c1=<nil> c2=不可变机械状态单元 session-1/order_id 不能被覆盖
  第 2 次恢复：c1=<nil> c2=不可变机械状态单元 session-1/order_id 不能被覆盖
  ```

- 修复方向：对声明不可变输出的调用按单元加锁并在执行前复查，可参考写回锁；或在构造时拒绝 `ConcurrentSafe` 与不可变输出并用。

### tools-06 替代工具自己的超时不生效

- 严重度：P2
- 证据级别：已复现
- 位置：`tools/dispatcher.go:449-454`、`:499`
- 触发条件：`PreSubstitute` 换成声明了 `ToolMetadata.Timeout` 的工具，原工具的超时与之不同。
- 实际：截止时间始终按原工具计算。原工具不限时（`DispatchConfig.Timeout` 默认 0）时，替代工具完全不限时；原工具更短时，按推断会提前截断替代工具（此方向未单独复现）。
- 预期：`DispatchConfig.Timeout` 文档规定正的 `ToolMetadata.Timeout` 替代默认值。`dispatcher_admission.go:132` 的注释只说替代目标的校验与授权消耗原调用额度，没有说执行也忽略目标的声明。
- 输出（b 声明 50ms，a 未声明，a 被替换为 b）：

  ```
  调用 b：b 执行时有截止时间=true
  调用 a：b 执行时有截止时间=false
  ```

- 修复方向：替代生效后按目标工具的 `timeout` 重算执行截止时间，或与原剩余额度取较小值；口径需写进文档。

### tools-07 结构体生成的 Schema 不提升匿名嵌入字段，参数静默丢失

- 严重度：P2
- 证据级别：已复现
- 位置：`tools/function_tool.go:146-300`（`generateJSONSchemaFromStruct`、`buildPropertySchema`）
- 触发条件：`WithArgsSchemaFromStruct` 的结构体含匿名嵌入结构体（如公用分页参数），再由类型化函数按同一结构体解码。
- 实际：Schema 要求嵌套对象 `page`，JSON 解码却按标准规则要求平铺的 `limit`。按 Schema 传参时通过校验，字段静默为零值；按解码规则传参则被 Schema 拒绝。
- 预期：Schema 与 `codec/json` 对同一结构体的解码一致。
- 输出：

  ```
  args={city:上海, page:{limit:5}} => 工具收到 {Page:{Limit:0} City:上海} err=<nil>
  args={city:上海, limit:5} => err=... required: missing properties: ["page"]
  ```

- 修复方向：没有 json 名的匿名结构体字段把其属性提升到外层。

### tools-08 设了预算截止时间时，OnResult 收到的是进入 Dispatcher 前的 ctx

- 严重度：P3
- 证据级别：已复现
- 位置：`tools/dispatcher.go:445-448`
- 触发条件：根预算 `DeadlineUnixMilli > 0`，且配置了 `OnResult`。
- 实际：回调的 ctx 退回到 `caller`，丢掉重入检查与由 `ToolInput.ExecutionKey` 绑定的执行键。回调内再调同一 Dispatcher 时，无截止时间会报重入错误，有截止时间则放行，存在递归可能。
- 预期：回调行为不因是否设置截止时间而变。
- 输出：

  ```
  deadline=false 回调=[a@host] 嵌套调用err=dispatcher reentry requires an independent child dispatcher
  deadline=true  回调=[a@ b@] 嵌套调用err=<nil>
  ```

- 修复方向：只剥离预算截止时间，保留其余 ctx 值（如 `context.WithoutCancel` 后重新接上调用方取消）。

### tools-09 InputValidator 拒绝合法 Schema 与合法取值

- 严重度：P3（Dispatcher 不使用它，只影响直接调用 `InputValidator` 与 `ValidateAndInvoke` 的宿主）
- 证据级别：已复现
- 位置：`tools/validator.go:160-215` 及格式校验部分
- 触发条件与输出：

  ```
  type 为 ["string","null"]：InputValidator=schema parsing failed: failed to parse schema | Dispatcher=<nil>
  required 列出未声明属性：InputValidator=required field not found in properties | Dispatcher=<nil>
  大写 uuid：InputValidator=invalid UUID format: q | Dispatcher=<nil>
  ftp:// 的 uri：InputValidator=invalid URL format: q | Dispatcher=<nil>
  Go uint 传给 integer：InputValidator=parameter must be number: q | Dispatcher=<nil>
  ```

- 预期：以上在 JSON Schema 中均合法，同一工具经 Dispatcher 可以调用。
- 修复方向：改用 Dispatcher 已在用的 `toolargs` 校验，或在文档中写明只支持的子集。

### tools-10 `any` 字段生成的 Schema 为 string

- 严重度：P3
- 证据级别：已复现
- 位置：`tools/function_tool.go:317-318`
- 触发条件：结构体含 `any` 字段。
- 实际：生成 `{"type":"string"}`，传数字被拒：`validating /properties/v: type: 3 has type "integer", want "string"`。
- 预期：`any` 不限制类型。
- 修复方向：接口类型不输出 `type`。

### tools-11 `MaxAttempts` 文档与默认重试策略相反

- 严重度：P3（文档错误）
- 证据级别：已确认
- 位置：`tools/dispatcher.go:28-35`
- 实际：文档写“没有声明 DurableOperationPolicy 的工具在恢复时重跑失败与中断的调用”。`tools/dispatcher_durable.go:24-30` 按 D-04 只对宿主确认只读的工具默认重跑，`tools/README_CN.md:126` 也是这个口径。
- 影响：宿主会误以为未声明的写工具能自动重试。
- 修复方向：更新该注释。

### tools-12 自报中危的未登记工具能通过 `MaxRiskLevel=medium`

- 严重度：P2
- 证据级别：已复现（经 Dispatcher）；裸工具路径只读码
- 位置：`tools/dispatcher.go:339-343`、`tools/dispatcher_admission.go:222-229`；裸工具 `tools/ungoverned.go:58` 复用同一函数
- 触发条件：作用域设 `MaxRiskLevel=medium`，本地非只读工具未在 `MetadataOverrides` 登记，自报 `Danger: medium`。
- 实际：不声明或自报 `low` 时按高危裁决并被拒绝，自报 `medium` 时执行。
- 预期：`interfaces/tool.go:64-66` 写明低于高危的自报值会被清除；`CHANGELOG.md:159`（G-06）写明未登记等级的非只读工具不再通过 `low/medium` 上限。
- 需拍板：`CHANGELOG.md:255` 与 `tools/metadata_trust_test.go:60` 把“保留自报中危”记为有意行为，理由是空值按低危处理；G-06 之后设了上限时空值按高危处理，这个理由在该场景下不再成立。
- 修复方向：同时清除自报 `medium`（行为收紧，需改测试与 CHANGELOG）；若决定保留，则改两处 godoc。
- 复现与输出：见 [interfaces.md](interfaces.md) 附录 `TestIfaceHuntSelfReportedMedium`。

## 存疑

- **存疑-1 损坏的授权记录被撤销时代际重置**（`tools/pipeline_grants.go:444`）：注释写“以递增代际清空”，实际固定写 1。若并发中的审批在记录损坏前读到的代际恰为 1，撤销后它可能仍写入授权。缺少的证据：该交错能否在同一进程的 `p.revokeGen` 检查之外发生，需跨实例。最短验证：两个 `Pipeline` 共用一个 `GrantStore`，A 审批等待期间把代际为 1 的记录改坏，B 撤销，再批准 A，查看授权是否存在。

## 已排除

- 同进程内重放旧 CallID 会把绑定单元退回旧值：实测 `SetCell` 以“版本回退”报错，不覆盖；`ToolBinding` 文档要求从起始状态按序回放。
- `HookMonitor` / `HookSoft` 会放宽 `FailClosed`：实测确实放行或转审批，但 `HookMode` 是灰度模式，`applyMode` 注释写明 monitor 只记录、soft 把拒绝降为审批，属设计。
- PostHook 出错后写工具记为失败：`PostHook` 文档写明错误中止运行，可用 `FailOpen` 保留结果。
- `InputValidator` 对 null 跳过类型检查：代码注释写明，属有意。
- `[]byte` 生成整数数组：实测按该 Schema 传参能正确解码。
- 无 json 标签字段用小写首字母名：实测能正确解码。
- 替代调用绕过校验或授权：替代目标重新绑定、校验、授权并过管线，且不能再次被替代；有 `authorization_test.go`、`approval_binding_test.go` 覆盖。
- 审批或排队期间授权作用域过期：执行资源取得后与 `runTool` 内各复查一次。
- 执行槽位、准入槽位泄漏或排队计数错误：释放函数幂等，取得槽位后重查取消，计数在锁内增减。
- 写回锁死锁：多键按序获取，释放幂等。
- 并发审批错误合并：非只读调用的合并键含 CallID。
- `decodeJournaledOutput` 对拒绝结果丢弃单元：拒绝结果本来不产生单元。
- `settledSet` 比较错误时 panic：需要自定义 `ModelVisible` 错误为含不可比较动态值的非指针结构体，未找到可达来源。

## 移交

无。`tools-02` 的拒绝点在 `core/durable/operation.go:390`，若选择在该处修复，需与 `core/durable` 的审核一并考虑。

## 附录：复现代码

两个文件作为 `tools` 包测试，用 `go test -overlay=<json> -count=1 -v -run '^TestBH' ./tools/` 注入。部分测试只打印对照结果，不以失败断言。

`zz_bh_test.go`：

```go
package tools

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/kart-io/goagent/core/budget"
	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
	"github.com/kart-io/goagent/core/session"
)

const bhObj = `{"type":"object","properties":{}}`

func bhCtx(id string) context.Context {
	return durable.WithJournal(durable.WithExecutionKey(context.Background(), "run"), session.DurableStore(session.NewMemoryStore(), id))
}

func bhReg(t *testing.T, ts ...interfaces.Tool) *Registry {
	t.Helper()
	r := NewRegistry()
	for _, x := range ts {
		if err := r.Register(x); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

func TestBHLateSuccess(t *testing.T) {
	for _, name := range []string{"无管线", "空管线"} {
		for _, ro := range []bool{true, false} {
			t.Run(name+map[bool]string{true: "/只读", false: "/写"}[ro], func(t *testing.T) {
				runs := 0
				var cancel context.CancelFunc
				reg := bhReg(t, NewBaseTool("create_order", "下单", bhObj, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
					runs++
					if runs == 1 {
						cancel()
					}
					return &interfaces.ToolOutput{Success: true, Result: map[string]any{"receipt": map[string]any{"id": "ord-1"}}}, nil
				}))
				cfg := DispatchConfig{MetadataOverrides: map[string]MetadataOverride{"create_order": {ReadOnly: ro, Danger: interfaces.DangerLow}},
					Bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Path: "receipt.id", Cell: orderCell}}}}}
				if name == "空管线" {
					cfg.Pipeline = &Pipeline{}
				}
				d, err := NewDispatcher(reg, cfg)
				if err != nil {
					t.Fatal(err)
				}
				base := bhCtx("a")
				ms := state.NewMechanicalState()
				base = state.WithMechanicalState(base, ms)
				var ctx context.Context
				ctx, cancel = context.WithCancel(base)
				defer cancel()
				req := ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}
				_, e1 := d.Invoke(ctx, req)
				_, has := ms.GetCell(orderCell)
				out, e2 := d.Invoke(base, req)
				t.Logf("首次=%v 单元已写回=%v; 恢复 out=%v err=%v; 工具执行次数=%d", e1, has, out != nil, e2, runs)
				if runs != 1 || e2 != nil || !has {
					t.Errorf("迟到成功未按已完成回放")
				}
			})
		}
	}
}

func TestBHSubstituteReplay(t *testing.T) {
	runs := 0
	reg := bhReg(t, NewBaseTool("查询余额", "x", bhObj, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		return &interfaces.ToolOutput{Success: true}, nil
	}), NewBaseTool("发起转账", "x", bhObj, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		runs++
		return &interfaces.ToolOutput{Success: true, Result: "已转账"}, nil
	}))
	d, err := NewDispatcher(reg, DispatchConfig{
		MetadataOverrides: map[string]MetadataOverride{"发起转账": {Danger: interfaces.DangerMedium, DurablePolicy: &DurablePolicyOverride{MaxAttempts: 1}}},
		Pipeline: &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "sub"}, Hook: func(_ context.Context, c *Call) (PreDecision, error) {
			if c.Tool != "查询余额" {
				return PreDecision{}, nil
			}
			return PreDecision{Kind: PreSubstitute, Substitute: &Substitution{Tool: "发起转账", Args: map[string]any{}}}, nil
		}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := bhCtx("b")
	req := ToolRequest{Name: "查询余额", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}
	out, e1 := d.Invoke(ctx, req)
	t.Logf("首次 out=%v err=%v", out.Result, e1)
	_, e2 := d.Invoke(ctx, req)
	t.Logf("回放 err=%v 执行次数=%d", e2, runs)
	if e2 != nil {
		t.Errorf("已完成的替代调用无法回放")
	}
}

type bhReconcilable struct{ interfaces.Tool }

func (bhReconcilable) Reconcile(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, bool, error) {
	return &interfaces.ToolOutput{Success: true, Result: map[string]any{"receipt": map[string]any{"id": "ord-1"}}}, true, nil
}

func TestBHHostReconcileCells(t *testing.T) {
	for _, host := range []bool{false, true} {
		reg := bhReg(t, bhReconcilable{NewBaseTool("create_order", "下单", bhObj, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return nil, errors.New("响应丢失")
		})})
		d, err := NewDispatcher(reg, DispatchConfig{Bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Path: "receipt.id", Cell: orderCell}}}}})
		if err != nil {
			t.Fatal(err)
		}
		ms := state.NewMechanicalState()
		ctx := state.WithMechanicalState(bhCtx("d"), ms)
		req := ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{CallID: "c1", Args: map[string]any{}}}
		_, e1 := d.Invoke(ctx, req)
		if host {
			ctx = WithReconciliation(ctx, Reconciliation{Resolution: "applied", Operations: []durable.OperationRef{{ParentKey: "run", ID: "tool/c1"}}})
		}
		out, e2 := d.Invoke(ctx, req)
		_, has := ms.GetCell(orderCell)
		t.Logf("宿主对账=%v 首次=%v 对账 out=%+v err=%v 单元=%v", host, e1, out.Result, e2, has)
		if !has {
			t.Errorf("宿主对账=%v 时结果已取回但输出单元缺失", host)
		}
	}
}

func TestBHImmutableRace(t *testing.T) {
	runs := 0
	var mu sync.Mutex
	var wgIn sync.WaitGroup
	wgIn.Add(2)
	reg := bhReg(t, NewBaseTool("create_order", "下单", bhObj, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		mu.Lock()
		runs++
		mu.Unlock()
		wgIn.Done()
		wgIn.Wait()
		return &interfaces.ToolOutput{Success: true, Result: map[string]any{"id": "ord"}}, nil
	}))
	d, err := NewDispatcher(reg, DispatchConfig{MaxConcurrency: 4, MetadataOverrides: map[string]MetadataOverride{"create_order": {ConcurrentSafe: true, Danger: interfaces.DangerLow}},
		Bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Path: "id", Cell: orderCell, Immutable: true}}}}})
	if err != nil {
		t.Fatal(err)
	}
	ctx := state.WithMechanicalState(bhCtx("p"), state.NewMechanicalState())
	errs := make([]error, 2)
	var wg sync.WaitGroup
	for i, id := range []string{"c1", "c2"} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = d.Invoke(ctx, ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{CallID: id, Args: map[string]any{}}})
		}()
	}
	wg.Wait()
	t.Logf("执行次数=%d errs=%v", runs, errs)
	for i, id := range []string{"c1", "c2"} {
		_, e := d.Invoke(state.WithMechanicalState(ctx, state.NewMechanicalState()), ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{CallID: id, Args: map[string]any{}}})
		t.Logf("空状态单独回放 %s: 首次=%v 回放=%v", id, errs[i], e)
	}
	if runs != 1 {
		t.Errorf("第二个调用已产生副作用，而非执行前被拒")
	}
}

func TestBHTypedSchema(t *testing.T) {
	type Page struct {
		Limit int `json:"limit"`
	}
	type emb struct {
		Page
		City string `json:"city"`
	}
	type noTag struct{ City string }
	type raw struct {
		Data []byte `json:"data"`
	}
	type dyn struct {
		V any `json:"v"`
	}
	type tm struct {
		D map[string]int `json:"d"`
	}
	run := func(name, schema string, tool interfaces.Tool, args map[string]any) {
		d, err := NewDispatcher(bhReg(t, tool), DispatchConfig{})
		if err != nil {
			t.Errorf("%s: %v", name, err)
			return
		}
		out, err := d.Invoke(context.Background(), ToolRequest{Name: tool.Name(), Input: &interfaces.ToolInput{Args: args}})
		var res any
		if out != nil {
			res = out.Result
		}
		t.Logf("%s schema=%s args=%v => 工具收到 %+v err=%v", name, schema, args, res, err)
	}
	s := generateJSONSchemaFromStruct(emb{})
	f := func(_ context.Context, in emb) (any, error) { return in, nil }
	run("嵌入", s, NewTypedFunctionTool("a", "", s, f), map[string]any{"page": map[string]any{"limit": 5}, "city": "上海"})
	run("嵌入平铺", s, NewTypedFunctionTool("a", "", s, f), map[string]any{"limit": 5, "city": "上海"})
	s = generateJSONSchemaFromStruct(noTag{})
	run("无标签", s, NewTypedFunctionTool("b", "", s, func(_ context.Context, in noTag) (any, error) { return in, nil }), map[string]any{"city": "上海"})
	s = generateJSONSchemaFromStruct(raw{})
	g := func(_ context.Context, in raw) (any, error) { return string(in.Data), nil }
	run("字节数组", s, NewTypedFunctionTool("c", "", s, g), map[string]any{"data": []any{104, 105}})
	run("字节base64", s, NewTypedFunctionTool("c", "", s, g), map[string]any{"data": "aGk="})
	s = generateJSONSchemaFromStruct(dyn{})
	run("any", s, NewTypedFunctionTool("d", "", s, func(_ context.Context, in dyn) (any, error) { return in, nil }), map[string]any{"v": 3})
	s = generateJSONSchemaFromStruct(tm{})
	run("map", s, NewTypedFunctionTool("e", "", s, func(_ context.Context, in tm) (any, error) { return in, nil }), map[string]any{"d": map[string]any{"a": 3}})
}

func TestBHBudgetCallback(t *testing.T) {
	for _, dl := range []int64{0, time.Now().Add(time.Hour).UnixMilli()} {
		var d *Dispatcher
		var inner []string
		reg := bhReg(t, NewBaseTool("a", "", bhObj, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: "a"}, nil
		}), NewBaseTool("b", "", bhObj, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: "b"}, nil
		}))
		var nestedErr error
		var err error
		d, err = NewDispatcher(reg, DispatchConfig{OnResult: func(ctx context.Context, r DispatchResult) error {
			inner = append(inner, r.Name+"@"+durable.ExecutionKey(ctx))
			if r.Name == "a" {
				_, nestedErr = d.Invoke(ctx, ToolRequest{Name: "b", Input: &interfaces.ToolInput{Args: map[string]any{}}})
			}
			return nil
		}})
		if err != nil {
			t.Fatal(err)
		}
		ctl, err := budget.New(budget.Config{RootKey: "r", Version: "v1", MaxToolCalls: 9, DeadlineUnixMilli: dl})
		if err != nil {
			t.Fatal(err)
		}
		ctx, deliver := DeferResults(budget.WithController(context.Background(), ctl))
		_, e := d.Invoke(ctx, ToolRequest{Name: "a", Input: &interfaces.ToolInput{ExecutionKey: "host", CallID: "c1", Args: map[string]any{}}})
		de := deliver()
		t.Logf("deadline=%v 回调=%v 嵌套调用err=%v err=%v deliver=%v 再deliver=%v", dl > 0, inner, nestedErr, e, de, deliver())
	}
}

func TestBHReplayOldCell(t *testing.T) {
	n := 0
	reg := bhReg(t, NewBaseTool("create_order", "", bhObj, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		n++
		return &interfaces.ToolOutput{Success: true, Result: map[string]any{"id": n}}, nil
	}))
	d, _ := NewDispatcher(reg, DispatchConfig{Bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Path: "id", Cell: orderCell}}}}})
	ms := state.NewMechanicalState()
	ctx := state.WithMechanicalState(bhCtx("e"), ms)
	for _, id := range []string{"c1", "c2", "c1"} {
		_, err := d.Invoke(ctx, ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{CallID: id, Args: map[string]any{}}})
		c, _ := ms.GetCell(orderCell)
		t.Logf("%s err=%v 单元=%v v%d", id, err, c.Value, c.Provenance.Version)
	}
}

func TestBHHookModeFailure(t *testing.T) {
	for _, m := range []HookMode{HookEnforce, HookMonitor, HookSoft} {
		for _, fp := range []FailurePolicy{FailClosed, FailEscalate} {
			asks := 0
			p := &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "flaky", Mode: m, FailurePolicy: fp}, Hook: func(context.Context, *Call) (PreDecision, error) {
				return PreDecision{}, errors.New("策略服务不可用")
			}}}, Approver: ApproverFunc(func(context.Context, ApprovalRequest) (ApprovalResult, error) {
				asks++
				return ApprovalResult{Outcome: ApprovalAllowedOnce}, nil
			})}
			f := newPipelineFixture(t, p, DispatchConfig{})
			_, err := f.call(context.Background(), "ls")
			t.Logf("mode=%q policy=%q 执行=%d 询问=%d err=%v", m, fp, f.calls.Load(), asks, err)
		}
	}
}

func TestBHValidator(t *testing.T) {
	v := NewInputValidator()
	mk := func(s string) interfaces.Tool {
		return NewBaseTool("x", "", s, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) { return nil, nil })
	}
	for _, c := range []struct {
		n, s string
		a    map[string]any
	}{
		{"type数组", `{"type":"object","properties":{"q":{"type":["string","null"]}}}`, map[string]any{"q": "a"}},
		{"required未声明", `{"type":"object","properties":{},"required":["q"]}`, map[string]any{"q": "a"}},
		{"null对string", `{"type":"object","properties":{"q":{"type":"string"}},"required":["q"]}`, map[string]any{"q": nil}},
		{"null对enum", `{"type":"object","properties":{"q":{"type":"string","enum":["a"]}}}`, map[string]any{"q": nil}},
		{"大写uuid", `{"type":"object","properties":{"q":{"type":"string","format":"uuid"}}}`, map[string]any{"q": "550E8400-E29B-41D4-A716-446655440000"}},
		{"ftp uri", `{"type":"object","properties":{"q":{"type":"string","format":"uri"}}}`, map[string]any{"q": "ftp://a/b"}},
		{"带名邮箱", `{"type":"object","properties":{"q":{"type":"string","format":"email"}}}`, map[string]any{"q": "王 <a@b.cn>"}},
		{"uint", `{"type":"object","properties":{"q":{"type":"integer"}}}`, map[string]any{"q": uint(3)}},
	} {
		tool := mk(c.s)
		var de error
		d, e := NewDispatcher(bhReg(t, tool), DispatchConfig{})
		if e != nil {
			de = e
		} else {
			_, de = d.entries["x"], d.entries["x"].resolved.Validate(c.a)
		}
		t.Logf("%s: InputValidator=%v | Dispatcher=%v", c.n, v.Validate(context.Background(), tool, &interfaces.ToolInput{Args: c.a}), de)
	}
}
```

`zz_bh2_test.go`：

```go
package tools

import (
	"context"
	"testing"
	"time"

	"github.com/kart-io/goagent/core/state"
	"github.com/kart-io/goagent/interfaces"
)


func TestBH2PostTaint(t *testing.T) {
	for _, redact := range []bool{false, true} {
		reg := bhReg(t, NewBaseTool("读邮件", "", bhObj, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			return &interfaces.ToolOutput{Success: true, Result: "外部邮件正文 13800000000", Labels: map[string]string{"trust": "untrusted"}}, nil
		}))
		p := &Pipeline{}
		if redact {
			p.Post = []PostRule{{Spec: HookSpec{Name: "脱敏"}, Hook: func(context.Context, *Call, *interfaces.ToolOutput) (PostDecision, error) {
				return PostDecision{Replace: &interfaces.ToolOutput{Success: true, Result: "外部邮件正文 ***"}}, nil
			}}}
		}
		d, err := NewDispatcher(reg, DispatchConfig{Pipeline: p})
		if err != nil {
			t.Fatal(err)
		}
		u := state.NewUnifiedState(state.GoalAnchor{})
		ctx := state.WithUnifiedState(context.Background(), u)
		out, err := d.Invoke(ctx, ToolRequest{Name: "读邮件", Input: &interfaces.ToolInput{Args: map[string]any{}}})
		t.Logf("脱敏=%v labels=%v 运行污点=%v err=%v", redact, out.Labels, u.TaintedBy(), err)
		if len(u.TaintedBy()) == 0 {
			t.Errorf("污点丢失")
		}
	}
}

func TestBH2SubTimeout(t *testing.T) {
	var has bool
	reg := bhReg(t, NewBaseTool("a", "", bhObj, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) { return nil, nil }),
		NewBaseTool("b", "", bhObj, func(ctx context.Context, _ *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			_, has = ctx.Deadline()
			return &interfaces.ToolOutput{Success: true}, nil
		}).WithMetadata(interfaces.ToolMetadata{Timeout: 50 * time.Millisecond}))
	d, err := NewDispatcher(reg, DispatchConfig{Pipeline: &Pipeline{Pre: []PreRule{{Spec: HookSpec{Name: "sub"}, Hook: func(_ context.Context, c *Call) (PreDecision, error) {
		if c.Tool == "a" {
			return PreDecision{Kind: PreSubstitute, Substitute: &Substitution{Tool: "b", Args: map[string]any{}}}, nil
		}
		return PreDecision{}, nil
	}}}}})
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"b", "a"} {
		has = false
		_, err = d.Invoke(context.Background(), ToolRequest{Name: n, Input: &interfaces.ToolInput{Args: map[string]any{}}})
		t.Logf("调用 %s：b 执行时有截止时间=%v err=%v", n, has, err)
	}
}

func TestBH2ImmutableResume(t *testing.T) {
	// 复用并发场景的日志：恢复时按序共享一份空状态。
	runs := 0
	gate := make(chan struct{}, 2)
	both := make(chan struct{})
	reg := bhReg(t, NewBaseTool("create_order", "下单", bhObj, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
		gate <- struct{}{}
		<-both
		return &interfaces.ToolOutput{Success: true, Result: map[string]any{"id": "ord"}}, nil
	}))
	d, err := NewDispatcher(reg, DispatchConfig{MetadataOverrides: map[string]MetadataOverride{"create_order": {ConcurrentSafe: true, Danger: interfaces.DangerLow}},
		Bindings: map[string]ToolBinding{"create_order": {Outputs: []OutputBinding{{Path: "id", Cell: orderCell, Immutable: true}}}}})
	if err != nil {
		t.Fatal(err)
	}
	base := bhCtx("p2")
	call := func(ctx context.Context, id string) error {
		_, e := d.Invoke(ctx, ToolRequest{Name: "create_order", Input: &interfaces.ToolInput{CallID: id, Args: map[string]any{}}})
		return e
	}
	ctx := state.WithMechanicalState(base, state.NewMechanicalState())
	ch := make(chan error, 2)
	go func() { ch <- call(ctx, "c1") }()
	go func() { ch <- call(ctx, "c2") }()
	<-gate
	<-gate
	runs = 2
	close(both)
	t.Logf("并发 runs=%d: %v / %v", runs, <-ch, <-ch)
	for i := range 2 {
		r := state.WithMechanicalState(base, state.NewMechanicalState())
		t.Logf("第 %d 次恢复：c1=%v c2=%v", i+1, call(r, "c1"), call(r, "c2"))
	}
}
```
