# management 子目录 Bug 审核（第二轮）

范围：`management/` 的 a2a、adapters、httpapi、internal/managementtest、mcpserver、memstore、protocol、storetest，不含根包。

## 结论

- 盲审：P0 0 条，P1 2 条，P2 6 条，P3 5 条，共 13 条；其中已复现 11 条，已确认 2 条。存疑 1 条。
- 最重要的三条：
  1. `management-sub-r2-02`：审批已批准后，读审批记录瞬断一次，任务就永久停在 `waiting_approval`，既不能重新决定也不能恢复。
  2. `management-sub-r2-01`：图任务的可重试构建错误不会重试，任务直接 `failed`。
  3. `management-sub-r2-06`：按文档先 `task_respond` 再 `task_wait`，会得到“冲突”或被重复询问。
- 对比：第一轮 8 条全部成立，其中两轮一致 6 条、第一轮独有且成立 2 条；没有不成立或未定的。第一轮本目录没有存疑项。
- 第二轮新增 6 条：03、04、05、06、08、13。02 已由 `management` 根包的两轮报告登记（`management-02`、`management-r2-07`），不算新增。

### 规程偏差（如实记录）

- 开场执行过一次 `git log --oneline | head -3`，看到三条“复核第二轮……审核报告”的提交标题，不含本目录第一轮内容。
- 会话启动钩子自动注入了 claude-mem 历史标题（例如 “Detailed P1 Bug Findings for Management, MCP, and Media Modules”），只有标题、没有缺陷内容，已忽略。没有主动查询 claude-mem。
- `ls` 看到过 `docs/reviews/bug-hunt-r2/` 的文件名，未打开其他报告。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| a2a/handler.go | 455 | 是 | 08；07 的 A2A 表现 |
| adapters/archived.go | 321 | 是 | 无发现 |
| adapters/native.go | 265 | 是 | 02、10 |
| adapters/native_reconcile.go | 141 | 是 | 无发现 |
| adapters/graph.go | 143 | 是 | 01、03、04、05；存疑 1 条 |
| httpapi/handler.go | 380 | 是 | 12 |
| mcpserver/server.go | 385 | 是 | 06、11 |
| protocol/service.go | 276 | 是 | 07 |
| memstore/store.go | 280 | 是 | 无发现 |
| memstore/reconciliation.go | 50 | 是 | 无发现 |
| memstore/history.go | 6 | 是 | 无发现 |
| storetest/storetest.go | 198 | 是 | 09 |
| storetest/reconciliation.go | 136 | 是 | 无发现 |
| storetest/history.go | 109 | 是 | 无发现 |
| internal/managementtest/fixture.go | 120 | 是 | 无发现（测试夹具） |
| internal/managementtest/store.go | 8 | 是 | 无发现 |

## 发现

复现测试全文见文末附录。在仓库根目录运行（草稿目录 `D=/private/tmp/claude-501/s/907756126884/scratchpad/r2/management-sub`）：

```
GOWORK=off go test -overlay=$D/adapters.json  -run '^TestR2' ./management/adapters/ -v
GOWORK=off go test -overlay=$D/protocol.json  -run '^TestR2' ./management/protocol/ -v
GOWORK=off go test -overlay=$D/storetest.json -run '^TestR2' ./management/memstore/ -v
```

测试断言的是正确行为，因此失败即复现。对照用例 `TestR2GraphControl` 通过。

### management-sub-r2-01 图任务的可重试构建错误不重试，直接 failed

- 严重度 P1；已复现。位置：`management/adapters/graph.go:28-31`、`management/worker.go:867`。
- 触发：`BuildGraph` 返回 `nil, nil, &RetryableBuildError{…}`。
- 预期：按 `management/build_retry.go:7-14`，命令转 `blocked`（build_unavailable），稍后重试。
- 实际：`GraphFactory.Build` 出错时仍返回非 nil 的 `Runtime`，worker 的 `binding.Runtime == nil` 条件不成立。`NativeFactory` 出错时不带 Runtime，没有此问题。
- 输出（`TestR2GraphRetryableBuild`）：`state=failed error_kind=execution builds=1`，期望 `waiting_approval`。
- 修复方向：`err != nil` 时只返回 `mg.Binding{Cleanup: cleanup}, err`。

### management-sub-r2-02 读审批记录瞬断一次，已批准的原生任务永久卡住

- 严重度 P1；已复现。位置：`management/adapters/native.go:234-247`、`management/worker.go:1172-1177`。
- 触发：审批已决定，worker 续跑时 `ApprovalReader` 返回一次暂时性错误。
- 预期：暂时性错误可重试，或允许再次应用该决定。
- 实际：读取放在 `durable.Await` 的校验回调里，任何错误都算“输入被拒绝”。命令转 `conflict/validation_rejected`，任务回到 `waiting_approval`，但审批已是 `approved`：再次决定返回冲突，`ResumeTask` 要求走审批，只能取消任务。
- 输出（`TestR2NativeApprovalReaderTransient`）：`fault=1 task=waiting_approval kind= command=conflict/validation_rejected approval=approved effects=0 redecide=资源状态或幂等内容冲突 resume=审批等待必须通过审批决定处理`。
- 推断（未测）：worker 停机取消 ctx 时，读取返回的取消错误会走同一路径。
- 修复方向：把存储读取移出校验回调，读失败按普通可恢复错误返回；回调只比对内容。

### management-sub-r2-03 读审批记录瞬断一次，已批准的图任务永久 failed

- 严重度 P2；已复现。位置：`management/adapters/graph.go:88-91`。
- 触发同 02，换成图适配器。检查点仍在等待，但任务已进入终态，批准不会再执行。与 02 不同，失败是可见的，所以定 P2。
- 输出（`TestR2GraphApprovalReaderTransient`）：`fault=1 task=failed kind=execution command=applied/ approval=approved effects=0`。
- 修复方向：与 02 一并处理，读失败时保留待恢复状态。

### management-sub-r2-04 图审批的 ResumeHandler 拒绝一次后任务卡死

- 严重度 P2；已复现。位置：`management/adapters/graph.go:104-119`。
- 触发：批准后 `WithResumeHandler` 的回调返回错误。
- 预期：`workflow/resume.go:22-27` 写明宿主可以更正后用同一等待键重试。
- 实际：等待点标为 `Rejected`，但审批已是终态，管理层没有任何重试入口。
- 输出（`TestR2GraphResumeHandlerRejects`）：`task=waiting_approval command=conflict/validation_rejected approval=approved effects=0`，重新决定和恢复均被拒。
- 修复方向：审批等待被拒绝时重开一个待决定的审批，或允许重放已有决定。

### management-sub-r2-05 图审批的 BeforeApprove 拒绝使任务 failed

- 严重度 P2；已复现。位置：`management/adapters/graph.go:104-122`（只识别 `ResumeRejectedError`）。
- 触发：`WithBeforeApprove` 返回错误，得到 `workflow.ApprovalRejectedError`。
- 预期：`workflow/durable.go:77-81` 写明此时检查点不变、仍在等待。
- 输出（`TestR2GraphBeforeApproveRejects`）：`task=failed kind=execution command=applied/ approval=approved effects=0`。
- 修复方向：同时识别 `ApprovalRejectedError`，与 04 采用同一恢复办法。

### management-sub-r2-06 task_respond 后立即 task_wait，报冲突或重复询问

- 严重度 P2；已复现。位置：`management/mcpserver/server.go:336-366`。
- 触发：`task_respond` 已接纳回答、worker 尚未应用时调用 `task_wait`。
- 预期：继续等待命令应用。`docs/guides/PROTOCOL_ADAPTERS_CN.md` 写明 `task_respond` 异步、配合 `task_wait` 等结果。
- 实际：任务仍处于等待状态，审批类因找不到待决审批返回冲突；输入类再次索要已经给过的答案。
- 输出（`TestR2TaskWaitAfterRespond`，worker 0.3 秒后才启动）：
  - approval：`is_error=true needs_input=false content=[{"type":"text","text":"状态、修订或幂等内容冲突"}]`，最终状态 `succeeded`。
  - input：`is_error=false needs_input=true content=[]`，最终状态 `succeeded`。
- 修复方向：该等待点已有未应用的恢复命令时继续等待，不发起新的询问。

### management-sub-r2-07 回答已持久接纳且会执行，却向客户端报失败

- 严重度 P2；已复现。位置：`management/protocol/service.go:146-163`；`blocked` 来源 `management/worker.go:474-485`。
- 触发：提交回答时 Agent 停用，命令进入可恢复的 `blocked`。
- 实际：`WaitCommand` 把 `blocked` 当作冲突，A2A 返回“不支持的操作”；Agent 启用后该回答照常执行，任务成功。客户端会误以为没有提交。
- 输出（`TestR2ResponseAcceptedButReportedFailed`）：`A2A 返回=this operation is not supported；命令当时=blocked/agent_disabled；启用后任务=succeeded`。
- 修复方向：`blocked` 返回已接纳的当前任务，或返回带 `retryable` 的繁忙错误，与真正的 `conflict` 分开。

### management-sub-r2-08 取消已接纳，A2A 却答“不可取消”

- 严重度 P3；已复现（attention 状态由测试直接写入存储，其余走公开入口）。位置：`management/a2a/handler.go:244-262`、`management/task.go:105-135`。
- 触发：任务处于 `attention` 且已有未应用的恢复命令时，经 A2A 取消。
- 实际：管理层已置 `CancelRequested`，但状态仍是 `attention`，`Wait` 立即返回，于是答复不可取消。
- 输出（`TestR2CancelAttentionWithPendingResume`）：`A2A 返回=task cannot be canceled；state=attention cancel_requested=true`。
- 修复方向：`CancelRequested` 为真时返回当前任务快照，或继续等到终态。

### management-sub-r2-09 一致性套件测不出严重违约的 Store

- 严重度 P2；已复现。位置：`management/storetest/storetest.go`；依据 `management/README.md:16` 要求自行实现端口时用它验证。
- 测试用的 Store 同时违反五点：CAS 忽略期望修订、Delete 不删除、Get 不存在时返回空文档、List 忽略 `Visibility`、List 忽略 TaskID/SessionID/AgentID 过滤。两组套件仍全部通过。
- 输出（`TestR2BadStorePassesConformance`）：八个子测试全部 PASS；`过期修订 CAS 返回 <nil>（契约要求冲突）`。
- 后果：宿主据此上线会丢失更新，或把他人的任务列给无权用户。
- 另（已读码确认）：负 `Limit` 只断言有错误，不检查是 `ErrManagementInvalid`。
- 说明：`management/store.go:32` 只承诺检查 List 契约，套件没有违反这句话；问题在 README 的用途说明与实际覆盖不符。
- 修复方向：增加 CAS、Delete、Get、Visibility 与各过滤字段的用例，或在 README 写明未覆盖项。

### management-sub-r2-10 脱敏函数改嵌套值会改到真实调用参数

- 严重度 P3；参数被改已复现，后续调用失败为据契约推断。位置：`management/adapters/native.go:233`。
- 触发：`RedactApprovalArgs` 原地修改嵌套 map。`maps.Clone` 只复制第一层。
- 输出（`TestR2RedactNestedArgs`）：`expected: "6222"`，`actual: "***"`。
- 后果：`tools/pipeline.go:197-198` 写明 Dispatcher 发现参数被改会让调用失败，因此不会以错误参数执行，但该工具调用无法完成。
- 修复方向：传入深拷贝。

### management-sub-r2-11 人工输入轮数超限提示被改成“依赖暂不可用”

- 严重度 P3；已确认。位置：`management/mcpserver/server.go` 的 `invoke` → `handle` → `toolError`。
- 路径：旧协议下满 64 轮时 `invoke` 返回 `KindInvalidInput` 错误，提示改用 `task_get`；`handle` 见它不是 `jsonrpc.Error`，交给 `toolError`；后者没有匹配分支，落到默认文案“依赖暂不可用”。用户看不到真正的处理办法。
- 修复方向：为该错误单独保留文案。

### management-sub-r2-12 保存版本返回的 Location 是死链

- 严重度 P3；已复现。位置：`management/httpapi/handler.go:209-210`。
- `POST /v1/agents/{id}/versions` 返回 201 和 `…/versions/<id>`，但没有对应的 GET 路由。
- 输出（`TestR2VersionLocation`）：`GET Location -> 404`。
- 现有 `offline_regression_test.go:88` 锁定了这个值，修改时要一并调整。
- 修复方向：补单个版本的 GET 路由，或不返回该头。

### management-sub-r2-13 README 称审批等待带工具参数，实际默认不带

- 严重度 P3（文档漂移）；已确认。位置：`management/README.md:38`，对照 `management/adapters/native.go:29-32`。
- 代码默认只保存 `intent_hash`、`tool`、`reason`，配置 `RedactApprovalArgs` 后才写 `arguments`。照 README 做审批界面会拿不到参数。
- 修复方向：改 README，说明需要显式配置。

## 存疑

1. 图节点中断一律按 `input` 等待（`management/adapters/graph.go:49` 附近），忽略节点信息里的 `kind:"approval"`。如果宿主以为这是审批，拥有 `task.resume` 权限的人就能代替审批人。缺少的证据：没有找到图适配器承诺识别该字段的文档。最短验证：由维护者确认图节点的 `kind:"approval"` 是否应当生效。

## 已排除

- 图等待键包含步数、中断键包含 ID，重复访问同一节点不会相撞。
- 原生输入 `null` 变成空字符串：`native_input_test.go:43` 明确锁定。
- `BuildGraph` 返回 `nil, nil, nil`，或有审批节点却不设 `ResumeHandler`：属宿主违反 godoc。
- memstore 的 CAS 不校验新修订与旧修订的关系，提交后仍持有 Tx：属调用方误用。
- memstore 的读写都做拷贝，事务出错不替换原数据，没有返回值别名或部分提交。
- `attention` 映射为 A2A 的 `input-required`：文档写明的取舍。
- MCP 旧协议在无状态 HTTP 下不支持反向请求：文档写明。
- 每条恢复命令只带一个等待点输入；意图哈希与 epoch 已由 worker 核对。
- 业务错误与“未认证/无权限”不会在 MCP 错误映射里互相混淆。

## 移交

无。上面涉及 `management/worker.go`、`management/task.go` 的部分只是调用链证据。

## 与第一轮对比

### 第一轮逐条

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| management-sub-01 | 01 | 两轮一致 | `graph.go:28-31`、`worker.go:867`；两轮测试现象相同，均为 P1 |
| management-sub-02 | 10 | 两轮一致（定级不同） | 重跑第一轮测试：批准后工具执行 0 次，任务 `failed`。盲审把后续失败列为推断，现已证实；应采用第一轮的 P2 |
| management-sub-03 | 07 | 两轮一致（第一轮更全） | 根因同为 `WaitCommand` 把 `blocked`、`conflict` 都当冲突。重跑第一轮测试：校验立即拒绝时报冲突，300ms 后拒绝则再次索要输入；构建重试时报冲突，随后成功。第二轮补充了 Agent 停用和 A2A 的复现 |
| management-sub-04 | 09 | 两轮一致 | 两轮各自的违约 Store 都通过套件。第一轮多测了时间过滤与无租户查询，第二轮多测了 Get 不存在 |
| management-sub-05 | — | 第一轮独有·成立 | `graph.go:104-117` 对所有等待点置 `Rejected`；重跑第一轮测试：未回答的“乙”在适配器为 `rejected=true`，在检查点为 `false`。盲审看过这段代码，因 worker 只看被回答的等待点（`worker.go:1172`）判为影响极小而未列出。P3 合适 |
| management-sub-06 | 11 | 两轮一致 | `toolError` 默认分支；均为 P3 |
| management-sub-07 | 12 | 两轮一致 | GET 返回 404；均为 P3 |
| management-sub-08 | — | 第一轮独有·成立 | 自写测试（路径分量 300 字节）：`Validate=<nil> Build可重试=true 宿主Build启动=false`。确定性失败被 `archived.go:179` 标成可重试，发布时未拦住。盲审漏报。P3 合适 |

第一轮存疑项：无。

### 第二轮其余发现的查重

已在 `docs/reviews/BUG_HUNT_REPORT.md`、`docs/reviews/GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md`、`doc/项目纪要-costa.md` 及 management、workflow 两轮分报告中检索。

| 第二轮编号 | 归类 | 依据 |
|---|---|---|
| 02 | 已由根包登记 | 与 `management-02`、`management-r2-07` 是同一问题，那两份均定 P2。盲审定 P1，最终级别由汇总时统一，不应重复计数 |
| 03 | 第二轮新增 | `management-02` 只涉及原生适配器；图适配器是另一段代码，后果是任务 `failed` 而非卡住 |
| 04 | 第二轮新增 | 与 02 的卡死结果相同，但由宿主回调正常拒绝触发，不需要存储故障；修好 02 的读取不会修好它 |
| 05 | 第二轮新增 | `ApprovalRejectedError` 在上述文件中没有记录 |
| 06 | 第二轮新增 | 与 management-sub-03 现象相近，但路径不同：出错点是 `task_wait` 首次询问，不经过 `WaitCommand` |
| 08 | 第二轮新增 | 没有记录 |
| 13 | 第二轮新增 | 总审计 G-21 修复后默认不再保存参数，`management/README.md:38` 没有同步；代码行为是有意的，只有文档需要改 |

核实用的测试在 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/management-sub/p2/`，运行：

```
GOWORK=off go test -overlay=$D/p2/ad.json -run '^Test(Hunt|P2)' ./management/adapters/ -v
GOWORK=off go test -overlay=$D/p2/pr.json -run '^TestHunt' ./management/protocol/ -v
```

## 附录：复现测试全文

overlay 映射：`adapters_r2_test.go` → `management/adapters/r2_sub_test.go`；`protocol_r2_test.go` → `management/protocol/r2_sub_test.go`；`storetest_r2_test.go` → `management/memstore/r2_sub_test.go`。

### adapters_r2_test.go

```go
package adapters

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/builder"
	"github.com/kart-io/goagent/codec/json"
	"github.com/kart-io/goagent/constants"
	"github.com/kart-io/goagent/core/session"
	"github.com/kart-io/goagent/interfaces"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/memstore"
	"github.com/kart-io/goagent/testing/mocks"
	"github.com/kart-io/goagent/tools"
	"github.com/kart-io/goagent/workflow"
)

// r2Store 在事务外读取“已决定”的审批时返回一次暂时性存储错误，模拟数据库瞬断。
type r2Store struct {
	*memstore.Store
	armed atomic.Bool
	fired atomic.Int32
}

func (s *r2Store) Get(ctx context.Context, kind, tenant, id string) (mg.Document, error) {
	d, err := s.Store.Get(ctx, kind, tenant, id)
	if err == nil && kind == "approvals" && s.armed.Load() {
		var ap mg.Approval
		if json.Unmarshal(d.Data, &ap) == nil && ap.State != "pending" && s.armed.CompareAndSwap(true, false) {
			s.fired.Add(1)
			return mg.Document{}, errors.New("数据库连接瞬断")
		}
	}
	return d, err
}

type r2Env struct {
	s     *mg.Service
	store *r2Store
	actor mg.Actor
	task  mg.Task
}

func r2Start(t *testing.T, f mg.Factory) *r2Env {
	t.Helper()
	ctx := context.Background()
	st := &r2Store{Store: memstore.New()}
	logs := session.NewMemoryStore()
	s, err := mg.New(mg.Config{Store: st, Sessions: logs, HistoryReader: memstore.History{Sessions: logs}, Authorizer: mg.TenantAuthorizer{}, Factories: map[string]mg.Factory{"k": f}, UnlimitedRemoteTaskBudget: true, Limits: mg.Limits{BuildRetryDelay: 20 * time.Millisecond}})
	require.NoError(t, err)
	a := mg.Actor{TenantID: "租户", Subject: "张三"}
	ag, err := s.RegisterAgent(ctx, a, mg.RegisterAgentRequest{IdempotencyKey: "a", Name: "退款助手"})
	require.NoError(t, err)
	v, err := s.SaveVersion(ctx, a, mg.SaveVersionRequest{IdempotencyKey: "v", AgentID: ag.ID, Version: "v1", RunnerKind: "k", ImplementationVersion: "i1", Config: []byte(`{}`)})
	require.NoError(t, err)
	_, err = s.PublishVersion(ctx, a, mg.PublishRequest{IdempotencyKey: "p", AgentID: ag.ID, Version: v.Version, ExpectedRevision: ag.Revision})
	require.NoError(t, err)
	se, err := s.CreateSession(ctx, a, mg.CreateSessionRequest{IdempotencyKey: "s", AgentID: ag.ID})
	require.NoError(t, err)
	wctx, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- mg.NewWorker(s).Run(wctx) }()
	t.Cleanup(func() { cancel(); <-done })
	require.Eventually(t, func() bool { x, e := s.GetSession(ctx, a, se.ID); return e == nil && x.Status == "ready" }, 5*time.Second, 5*time.Millisecond)
	task, err := s.SubmitTask(ctx, a, mg.SubmitTaskRequest{IdempotencyKey: "t", SessionID: se.ID, Input: []byte(`"退款"`)})
	require.NoError(t, err)
	return &r2Env{s, st, a, task}
}

func (e *r2Env) until(t *testing.T, ok func(mg.Task) bool) mg.Task {
	t.Helper()
	var x mg.Task
	require.Eventually(t, func() bool {
		var err error
		x, err = e.s.GetTask(context.Background(), e.actor, e.task.ID)
		return err == nil && ok(x)
	}, 5*time.Second, 5*time.Millisecond)
	return x
}

func (e *r2Env) approve(t *testing.T) (mg.Approval, mg.Command) {
	t.Helper()
	ctx := context.Background()
	p, err := e.s.ListApprovals(ctx, e.actor, mg.Query{TaskID: e.task.ID})
	require.NoError(t, err)
	require.Len(t, p.Items, 1)
	ap, err := e.s.DecideApproval(ctx, e.actor, mg.DecisionRequest{IdempotencyKey: "d", ApprovalID: p.Items[0].ID, ExpectedRevision: p.Items[0].Revision, Decision: "approve"})
	require.NoError(t, err)
	var c mg.Command
	require.Eventually(t, func() bool {
		c, err = e.s.GetCommand(ctx, e.actor, ap.CommandID)
		return err == nil && c.State != "pending" && c.State != "applying"
	}, 5*time.Second, 5*time.Millisecond)
	return ap, c
}

func r2Graph(t *testing.T, r mg.Resources, runs *atomic.Int32, opts ...workflow.DurableOption[string]) (*workflow.DurableGraph[string], func(context.Context) error, error) {
	g := workflow.NewGraph[string]()
	require.NoError(t, g.AddNode("pay", func(_ context.Context, s string) (string, error) { runs.Add(1); return s + "完成", nil }))
	require.NoError(t, g.AddEdge(constants.WorkflowStart, "pay"))
	require.NoError(t, g.AddEdge("pay", constants.WorkflowEnd))
	d, err := g.CompileDurable(context.Background(), workflow.DurableConfig{Store: r.Journal, Version: "v1", ApprovalNodes: []string{"pay"}}, opts...)
	return d, nil, err
}

func r2Initial(raw json.RawMessage) (s string, err error) { err = json.Unmarshal(raw, &s); return }
func r2Check(context.Context, mg.Version) error           { return nil }

func r2Accept(_ context.Context, _ string, s *workflow.GraphSnapshot[string], _ json.RawMessage) (string, error) {
	return s.State, nil
}

// 01：图构建的可重试错误应阻塞重试，实际直接 failed。
func TestR2GraphRetryableBuild(t *testing.T) {
	var builds, runs atomic.Int32
	e := r2Start(t, GraphFactory[string]{Check: r2Check, Initial: r2Initial, BuildGraph: func(_ context.Context, _ mg.Version, r mg.Resources) (*workflow.DurableGraph[string], func(context.Context) error, error) {
		if builds.Add(1) == 1 {
			return nil, nil, &mg.RetryableBuildError{Err: errors.New("模型配置服务暂不可用")}
		}
		return r2Graph(t, r, &runs, workflow.WithResumeHandler(r2Accept))
	}})
	x := e.until(t, func(x mg.Task) bool { return x.State.Terminal() || x.State == mg.WaitingApproval })
	t.Logf("state=%s error_kind=%s builds=%d", x.State, x.ErrorKind, builds.Load())
	require.Equal(t, mg.WaitingApproval, x.State, "可重试的构建失败应在稍后重试后到达审批点")
}

// 02：审批已决定后，读审批记录瞬断一次，任务永久停在 waiting_approval。
func TestR2NativeApprovalReaderTransient(t *testing.T) {
	var effects atomic.Int32
	model := mocks.NewScriptedClient(mocks.ToolCallReply("申请退款", mocks.ToolCall("c1", "refund", `{}`)), mocks.TextReply("回复", "已退款"))
	e := r2Start(t, NativeFactory{Check: r2Check, BuildAgent: func(_ context.Context, _ mg.Version, _ mg.Resources, ap tools.Approver) (builder.Spec, func(context.Context) error, error) {
		reg := tools.NewRegistry()
		if err := reg.Register(tools.NewBaseTool("refund", "退款", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
			effects.Add(1)
			return &interfaces.ToolOutput{Success: true, Result: "回执"}, nil
		})); err != nil {
			return builder.Spec{}, nil, err
		}
		d, err := tools.NewDispatcher(reg, tools.DispatchConfig{Pipeline: &tools.Pipeline{Approver: ap, Pre: []tools.PreRule{{Spec: tools.HookSpec{Name: "ask"}, Hook: func(context.Context, *tools.Call) (tools.PreDecision, error) {
			return tools.PreDecision{Kind: tools.PreAsk}, nil
		}}}}})
		if err != nil {
			return builder.Spec{}, nil, err
		}
		return builder.Spec{Client: model, Tools: d.Tools(), Loop: builder.LoopConfig{MaxIterations: 4}}, nil, nil
	}})
	e.until(t, func(x mg.Task) bool { return x.State == mg.WaitingApproval })
	r2Stuck(t, e, true, &effects)
}

func r2Stuck(t *testing.T, e *r2Env, arm bool, effects *atomic.Int32) {
	t.Helper()
	e.store.armed.Store(arm)
	ap, c := e.approve(t)
	time.Sleep(300 * time.Millisecond)
	x := e.until(t, func(mg.Task) bool { return true })
	now, err := e.s.GetApproval(context.Background(), e.actor, ap.ID)
	require.NoError(t, err)
	_, err = e.s.DecideApproval(context.Background(), e.actor, mg.DecisionRequest{IdempotencyKey: "d2", ApprovalID: ap.ID, ExpectedRevision: now.Revision, Decision: "approve"})
	_, resume := e.s.ResumeTask(context.Background(), e.actor, mg.ResumeTaskRequest{IdempotencyKey: "r2", TaskID: x.ID, ExpectedRevision: x.Revision, WaitID: ap.Wait.ID, Input: []byte(`"再试"`)})
	t.Logf("fault=%d task=%s kind=%s command=%s/%s approval=%s effects=%d redecide=%v resume=%v", e.store.fired.Load(), x.State, x.ErrorKind, c.State, c.ErrorKind, now.State, effects.Load(), err, resume)
	require.Equal(t, mg.Succeeded, x.State, "已批准的任务应继续执行，或允许再次应用决定")
}

func r2GraphCase(t *testing.T, arm bool, opts ...workflow.DurableOption[string]) {
	var runs atomic.Int32
	e := r2Start(t, GraphFactory[string]{Check: r2Check, Initial: r2Initial, BuildGraph: func(_ context.Context, _ mg.Version, r mg.Resources) (*workflow.DurableGraph[string], func(context.Context) error, error) {
		return r2Graph(t, r, &runs, opts...)
	}})
	e.until(t, func(x mg.Task) bool { return x.State == mg.WaitingApproval })
	r2Stuck(t, e, arm, &runs)
}

// 03：图的 ResumeHandler / BeforeApprove 首次拒绝、审批读取瞬断。
func TestR2GraphResumeHandlerRejects(t *testing.T) {
	var n atomic.Int32
	r2GraphCase(t, false, workflow.WithResumeHandler(func(ctx context.Context, id string, s *workflow.GraphSnapshot[string], in json.RawMessage) (string, error) {
		if n.Add(1) == 1 {
			return "", errors.New("额度尚未到账")
		}
		return s.State, nil
	}))
}

func TestR2GraphBeforeApproveRejects(t *testing.T) {
	var n atomic.Int32
	r2GraphCase(t, false, workflow.WithResumeHandler(r2Accept), workflow.WithBeforeApprove(func(context.Context, string, *workflow.GraphSnapshot[string]) error {
		if n.Add(1) == 1 {
			return errors.New("额度尚未到账")
		}
		return nil
	}))
}

func TestR2GraphApprovalReaderTransient(t *testing.T) {
	r2GraphCase(t, true, workflow.WithResumeHandler(r2Accept))
}

func TestR2GraphControl(t *testing.T) { r2GraphCase(t, false, workflow.WithResumeHandler(r2Accept)) }

// 脱敏函数修改嵌套参数。
func TestR2RedactNestedArgs(t *testing.T) {
	args := map[string]any{"card": map[string]any{"no": "6222"}}
	a := approver{r: mg.Resources{ApprovalReader: func(context.Context, string) (mg.Approval, error) { return mg.Approval{}, nil }}, redactArgs: func(_ string, m map[string]any) map[string]any {
		m["card"].(map[string]any)["no"] = "***"
		return m
	}}
	_, _ = a.Approve(context.Background(), tools.ApprovalRequest{Call: &tools.Call{Tool: "refund", CallID: "c1", Args: args}})
	require.Equal(t, "6222", args["card"].(map[string]any)["no"])
}
```

### protocol_r2_test.go

```go
package protocol_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	api "github.com/a2aproject/a2a-go/v2/a2a"
	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/codec/json"
	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/internal/managementtest"
	"github.com/kart-io/goagent/management/protocol"
)

// r2Waiting 让任务停在一个等待点，再停掉 worker，使后续命令稳定处于“已接纳、未应用”。
func r2Waiting(t *testing.T, ctx context.Context, f *managementtest.Fixture, kind string) (endpoints, protocol.TaskView, string) {
	se := f.ReadySession(t)
	f.Factory.RunFunc = func(_ context.Context, s mg.RunSpec) (mg.RunResult, error) {
		if v, ok := s.ResumeInputs["reply"]; ok {
			return mg.RunResult{Outcome: "completed", Output: []byte(v)}, nil
		}
		return mg.RunResult{Outcome: "waiting", Waits: []mg.WaitPoint{{ID: "wait", Kind: kind, Key: "reply", IntentHash: "h", Info: []byte(`{"message":"确认退款"}`)}}}, nil
	}
	w := f.StartWorker(t)
	e := serve(t, ctx, f, se.AgentID)
	out, err := e.a2a.SendMessage(ctx, message("run", "对话-1", "退款"))
	require.NoError(t, err)
	task := out.(*api.Task)
	v := view(t, task.Metadata["goagent"])
	require.NoError(t, w.Shutdown(ctx))
	return e, v, task.ContextID
}

// B：task_respond 已接纳审批，应用前 task_wait 应等待，实际报“状态冲突”。
func TestR2TaskWaitAfterRespond(t *testing.T) {
	for _, kind := range []string{"approval", "input"} {
		t.Run(kind, func(t *testing.T) {
			ctx := testContext(t)
			f := managementtest.NewFixture(t)
			e, v, _ := r2Waiting(t, ctx, f, kind)
			resp := map[string]any{"message_id": "m2", "expected_revision": v.Revision, "wait_id": "wait", "input": "同意"}
			if kind == "approval" {
				resp = map[string]any{"message_id": "m2", "expected_revision": v.Revision, "approval_id": v.Approvals[0].ID, "approval_revision": v.Approvals[0].Revision, "decision": "approve"}
			}
			accepted := call(t, ctx, e.mcp, "task_respond", map[string]any{"task_id": v.ID, "response": resp})
			require.False(t, accepted.IsError, fmt.Sprint(accepted.Content))
			// 0.3 秒后 worker 才空出来处理命令。
			go func() { time.Sleep(300 * time.Millisecond); f.StartWorker(t) }()
			r, err := e.mcp.CallTool(ctx, &mcp.CallToolParams{Name: "task_wait", Arguments: map[string]any{"task_id": v.ID}})
			require.NoError(t, err)
			raw, _ := json.Marshal(r.Content)
			t.Logf("is_error=%v needs_input=%v content=%s", r.IsError, r.NeedsInput(), raw)
			time.Sleep(600 * time.Millisecond)
			final, err := f.Service.GetTask(ctx, f.Actor, v.ID)
			require.NoError(t, err)
			t.Logf("最终状态=%s", final.State)
			require.False(t, r.IsError, "已提交的审批在应用前不应让 task_wait 报冲突")
			require.False(t, r.NeedsInput(), "已回答的等待不应再次索要输入")
		})
	}
}

// D：Agent 停用时提交回答，命令已持久接纳并会在启用后执行，A2A 却报失败。
func TestR2ResponseAcceptedButReportedFailed(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	e, v, contextID := r2Waiting(t, ctx, f, "input")
	task, err := f.Service.GetTask(ctx, f.Actor, v.ID)
	require.NoError(t, err)
	ag, err := f.Service.GetAgent(ctx, f.Actor, task.AgentID)
	require.NoError(t, err)
	ag, err = f.Service.SetAgentEnabled(ctx, f.Actor, mg.SetEnabledRequest{IdempotencyKey: "off", AgentID: ag.ID, ExpectedRevision: ag.Revision, Enabled: false})
	require.NoError(t, err)
	f.StartWorker(t)
	req := message("reply", contextID, map[string]any{"expected_revision": v.Revision, "wait_id": "wait", "input": "同意"})
	req.Message.TaskID = api.TaskID(v.ID)
	_, sendErr := e.a2a.SendMessage(ctx, req)
	docs, err := f.Store.List(ctx, "commands", mg.Selection{TenantID: f.Actor.TenantID, Query: mg.Query{TaskID: v.ID, Statuses: []string{"blocked", "pending"}}, Visibility: mg.Visibility{All: true}})
	require.NoError(t, err)
	require.Len(t, docs, 1)
	var cmd mg.Command
	require.NoError(t, json.Unmarshal(docs[0].Data, &cmd))
	_, err = f.Service.SetAgentEnabled(ctx, f.Actor, mg.SetEnabledRequest{IdempotencyKey: "on", AgentID: ag.ID, ExpectedRevision: ag.Revision, Enabled: true})
	require.NoError(t, err)
	require.Eventually(t, func() bool { x, e := f.Service.GetTask(ctx, f.Actor, v.ID); return e == nil && x.State == mg.Succeeded }, 5*time.Second, 5*time.Millisecond)
	t.Logf("A2A 返回=%v；命令当时=%s/%s；启用后任务=succeeded", sendErr, cmd.State, cmd.ErrorKind)
	require.NoError(t, sendErr, "已持久接纳且仍会执行的回答不应报为失败")
}

// C：attention 任务已有恢复命令时，取消已持久接纳，A2A 却答“不可取消”。
func TestR2CancelAttentionWithPendingResume(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	e, v, _ := r2Waiting(t, ctx, f, "input")
	d, err := f.Store.Get(ctx, "tasks", f.Actor.TenantID, v.ID)
	require.NoError(t, err)
	var task mg.Task
	require.NoError(t, json.Unmarshal(d.Data, &task))
	// 模拟需核对的任务，然后走公开入口接纳恢复命令（worker 停着，命令保持 pending）。
	task.State, task.RecoveryNeeded = mg.Attention, true
	require.NoError(t, f.Store.Put(ctx, "tasks", task))
	_, err = f.Service.ResumeTask(ctx, f.Actor, mg.ResumeTaskRequest{IdempotencyKey: "r", TaskID: v.ID, ExpectedRevision: task.Revision, WaitID: "wait", Input: []byte(`"同意"`)})
	require.NoError(t, err)
	_, cancelErr := e.a2a.CancelTask(ctx, &api.CancelTaskRequest{ID: api.TaskID(v.ID)})
	now, err := f.Service.GetTask(ctx, f.Actor, v.ID)
	require.NoError(t, err)
	t.Logf("A2A 返回=%v；state=%s cancel_requested=%v", cancelErr, now.State, now.CancelRequested)
	require.NoError(t, cancelErr)
}

// G：保存版本返回的 Location 没有对应的 GET 路由。
func TestR2VersionLocation(t *testing.T) {
	ctx := testContext(t)
	f := managementtest.NewFixture(t)
	ag, _ := f.Register(t)
	e := serve(t, ctx, f, ag.ID)
	h := e.http
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, h.URL+"/v1/agents/"+ag.ID+"/versions", strings.NewReader(`{"version":"v2","runner_kind":"offline","implementation_version":"impl-v2","config":{}}`))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Idempotency-Key", "v2")
	r, err := http.DefaultClient.Do(req)
	require.NoError(t, err)
	r.Body.Close()
	require.Equal(t, http.StatusCreated, r.StatusCode)
	loc := r.Header.Get("Location")
	r, err = http.Get(h.URL + loc)
	require.NoError(t, err)
	r.Body.Close()
	t.Logf("GET Location -> %d", r.StatusCode)
	require.Equal(t, http.StatusOK, r.StatusCode)
}
```

### storetest_r2_test.go

```go
package memstore_test

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	mg "github.com/kart-io/goagent/management"
	"github.com/kart-io/goagent/management/memstore"
	"github.com/kart-io/goagent/management/storetest"
)

// badStore 故意违约：CAS 忽略期望修订（丢失更新），Delete 忽略期望修订且不删除，
// Get 不存在时返回空文档，查询忽略 Visibility 与 TaskID 过滤。
type badStore struct{ mg.Store }

type badTx struct{ mg.Tx }

func (b badStore) Get(ctx context.Context, kind, tenant, id string) (mg.Document, error) {
	d, err := b.Store.Get(ctx, kind, tenant, id)
	if err != nil {
		return mg.Document{}, nil
	}
	return d, nil
}

func (b badStore) List(ctx context.Context, kind string, sel mg.Selection) ([]mg.Document, error) {
	sel.Visibility = mg.Visibility{All: true}
	sel.Query.TaskID, sel.Query.SessionID, sel.Query.AgentID = "", "", ""
	return b.Store.List(ctx, kind, sel)
}

func (b badStore) WithinTx(ctx context.Context, fn func(mg.Tx) error) error {
	return b.Store.WithinTx(ctx, func(tx mg.Tx) error { return fn(badTx{tx}) })
}

func (b badTx) CAS(ctx context.Context, d mg.Document, _ int64) error {
	cur, err := b.Tx.Get(ctx, d.Kind, d.TenantID, d.ID)
	if err != nil {
		return err
	}
	return b.Tx.CAS(ctx, d, cur.Revision)
}

func (badTx) Delete(context.Context, string, string, string, int64) error { return nil }

func TestR2BadStorePassesConformance(t *testing.T) {
	open := func(*testing.T) mg.Store { return badStore{memstore.New()} }
	storetest.RunListConformance(t, open)
	storetest.RunInsertConformance(t, open)
	// 证明它确实违约：过期修订的 CAS 成功。
	ctx := context.Background()
	st := open(t)
	d := mg.Document{Kind: "agents", TenantID: "租户", ID: "a", Revision: 1, Data: []byte(`{"id":"a","tenant_id":"租户","revision":1}`)}
	require.NoError(t, st.WithinTx(ctx, func(tx mg.Tx) error { return tx.Insert(ctx, d) }))
	d.Revision, d.Data = 2, []byte(`{"id":"a","tenant_id":"租户","revision":2}`)
	require.NoError(t, st.WithinTx(ctx, func(tx mg.Tx) error { return tx.CAS(ctx, d, 1) }))
	err := st.WithinTx(ctx, func(tx mg.Tx) error { return tx.CAS(ctx, d, 1) })
	t.Logf("两组一致性测试均通过；过期修订 CAS 返回 %v（契约要求冲突）", err)
	require.ErrorIs(t, err, mg.ErrManagementConflict)
}
```

## 主会话复核

- 重跑五份 overlay（`adapters`、`protocol`、`storetest`、`p2/ad`、`p2/pr`），结果与报告一致；对照用例 `TestR2GraphControl` 通过。
- 已对读源码：01 的 `GraphFactory.Build` 出错时仍带 `Runtime`，违反 `management/build_retry.go` 的“只适用于没有 Runtime 的情形”，`worker.go` 因此不重试；03 的读取错误直接作为 `Run` 错误返回；05 只识别 `ResumeRejectedError`，漏掉 `ApprovalRejectedError`；06 的 `task_wait` 遇等待状态立即询问，不看是否已有未应用的回答；13 与 G-21 之后的默认行为不符。
- 盲审 02 与根包 `management-02`/`management-r2-07` 是同一问题，按 P2 计在 `management`，本目录不计数。
- 统一口径后合计 14 条：第一轮 8 条全部成立（两轮一致 6：01、02、03、04、06、07；独有 2：05、08），新增 6 条（r2-03、04、05、06、08、13）。严重度 P1×1（r2-01）、P2×7（第一轮 02、03、04，r2-03、04、05、06）、P3×6（第一轮 05、06、07、08，r2-08、13）。
- 更正 r2-06 的依据：`docs/guides/PROTOCOL_ADAPTERS_CN.md:77` 只写 `task_respond` 异步提交，并没有写“配合 `task_wait` 等结果”。成立的依据改为同文件 `:75`（`task_wait` 等到完成或人工输入）：该输入已经提交，重复索要或报冲突都不符合这个说明。严重度不变。
- 补记（来自 revision 移交）：management-sub-08 另有两个已复现的触发条件——声明超过 2000 个技能，以及归档中有仅大小写不同的文件名（macOS 默认文件系统上物化报 `file exists`）。同一问题，不另计数。复现：`/private/tmp/claude-501/s/907756126884/scratchpad/r2/revision/adapters_test.go`。
