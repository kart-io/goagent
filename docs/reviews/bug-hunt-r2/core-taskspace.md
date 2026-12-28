# core/taskspace Bug 审核（第二轮）

## 结论

- 盲审：P0×0、P1×0、P2×1、P3×2，三条都有失败的复现测试；存疑 0。
- 对比：两轮一致 2（01、02），第一轮独有·成立 1（第一轮 03），第一轮独有·不成立 0、未定 0，第二轮新增 1（03）。合并后共 4 条：P2×1、P3×3。
- 最重要的一条：租约被接管后，被拒绝的写入可能仍报告成功，`ExpectVersion` 的“恰有一个成功”被打破（01）。

盲审独立性：阶段一没有打开 `docs/reviews/` 下除 README 外的文件、项目纪要、git 记录或历史记忆。README 的进度表含其他目录的数量统计，本目录在表中只有“审核中”，不含发现内容。阶段一期间没有收到钩子注入的历史标题；盲审结果写入本报告之后，钩子注入过一批历史标题，未使用。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `core/taskspace/store.go` | 373 | 是 | 01、02、03 |
| `core/taskspace/taskspace.go` | 421 | 是 | 03 涉及 `checkPut` |

测试 `taskspace_test.go`、`taskspace_cancel_test.go` 也已通读。为核实读过 `core/durable/file_store.go`、`core/durable/runner.go`（Store/Scoped 契约）、`core/durable/leasestore/store.go`（锁、读写、作用域部分）与 `backend.go`、`core/internal/txnlog/txnlog.go`、`tools/taskspace/taskspace.go`、`docs/design/TASK_WORKSPACE.md`。

复现命令（在仓库根目录执行，预期前三个失败、`TestR2ListThenReadConsistent` 通过）：

```
GOWORK=off go test -race -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/core-taskspace/overlay.json -run '^TestR2' -v ./core/taskspace/
```

## 发现

### core-taskspace-r2-01 租约丢失、写入被拒时，若接管者写了相同内容，`Write` 仍返回成功

- 严重度：P2；证据：已复现
- 位置：`core/taskspace/store.go:304-313`
- 触发条件：
  1. 后端的锁会丢失（`leasestore`），写者 A 在加载之后、提交之前停顿到租约过期；
  2. 写者 B 接管锁，对同一条目写入相同正文、引用与 supersedes（如固定文字的“已领取”标记）；
  3. A 的 `SaveAll` 被令牌校验拒绝，返回 `durable.ErrLeaseLost`。
- 路径：`Write`（`store.go:212`）→ `SaveAll` 返回 `ErrLeaseLost`（`leasestore/store.go` 的 `saveAll`，原子拒绝，确定未写入）→ `store.go:308` 重读到 B 的条目 → `store.go:311` 只比较版本与 digest，两者都相等 → `store.go:312` 返回成功。digest 只含正文、引用与 supersedes，区分不了写者。
- 实际：A、B 都以 `ExpectVersion=0` 得到版本 1 的成功结果；A 的 WriteKey 不在账本里，`Recall` 查不到，之后按同键重试会得到 Conflict（带 `ExpectVersion`）或再写一版。
- 预期：`Put.ExpectVersion` 使写入以当前版本为条件，设计 §9 T2 要求并发以 0 写同一键时恰有一个成功；`ErrLeaseLost` 是确定未写入，应返回错误。
- 复现：`TestR2LeaseLostReportedAsSuccess`，使用真实的 `leasestore.Store` 和最小内存后端，在后端事务开始前让租约过期并由第二个实例写入。

```go
put := func(wk string) taskspace.Put {
	return taskspace.Put{Class: taskspace.ClassNote, Key: "lock/deploy", Body: "已领取", ExpectVersion: ver(0), WriteKey: wk}
}
be.onSave = func() { /* 使全部租约过期 */ _, errB = b.Write(ctx, put("call-B")) }
resA, errA := a.Write(ctx, put("call-A"))
```

```
A={Class:note Key:lock/deploy Version:1 Digest:cf1bf93a…} errA=<nil> errB=<nil> 账本含A=false 含B=true
Error: An error is expected but got nil.
Messages: expect_version=0 只能有一个成功
```

- 修复方向：`errors.Is(err, durable.ErrLeaseLost)` 时直接返回错误，不走重读；其他错误重读时，有 WriteKey 的以账本命中为准。无 WriteKey 的写入仍需能区分写者的标记，否则“结果未知且随后被接管”的情况依旧无法区分。

### core-taskspace-r2-02 宿主写入的系统条目占用 `MaxEntries` 名额

- 严重度：P3；证据：已复现
- 位置：`core/taskspace/store.go:251`
- 触发条件：设置 `MaxEntries`，宿主以 `System: true` 写入 `plan/approved`（计划获批的常规流程），之后模型新建条目。
- 路径：宿主 `Write` 跳过上限检查并写入清单（`store.go:286`）→ 模型 `Write` 以 `len(m.Entries)` 比较（`store.go:251`），其中包含系统条目 → `KindRejected`。
- 实际与预期：`MaxEntries: 1` 时写入 `plan/approved` 后，第一条 note 就被拒。`CHANGELOG.md:467` 写明“宿主写系统键不计入”；`Config` 的 godoc 只说宿主写入“不受影响”，没有说明会占用名额。
- 复现：`TestR2SystemEntryConsumesQuota`

```go
s := newSpace(t, newChecked(t), taskspace.Config{MaxEntries: 1})
s.Write(ctx, taskspace.Put{Class: taskspace.ClassPlan, Key: taskspace.KeyApproved, Body: "计划", System: true}) // 成功
s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "进度", Body: "第一条"})
```

```
Received unexpected error: 任务工作区已有 1 个条目，达到上限，不能再新建 note/进度
```

- 修复方向：计数时排除系统键条目（可由清单键与 `ClassSpec.SystemKeys` 判断）；若占用名额才是本意，则改正 CHANGELOG 与 godoc。

### core-taskspace-r2-03 `WriteKey` 含非法 UTF-8 时去重失效，重试重复写入

- 严重度：P3；证据：已复现
- 位置：`core/taskspace/store.go:277`、`:324`；`core/taskspace/taskspace.go:310`（`checkPut` 不校验 `WriteKey`）
- 触发条件：宿主直接调用 `Space.Write`，`WriteKey` 含非法 UTF-8 字节（如取自原始字节的键）。`workspace_write` 不受影响，它用的 `ChildKey` 是十六进制摘要。
- 路径：`json.Marshal` 按 v1 规则把非法字节换成 U+FFFD 存入账本 → 重试时 `item.WriteKey == writeKey` 用原始字节比较，不相等 → 按新写入执行。
- 实际与预期：同一 `Put` 写两次得到版本 1、2。`Put` 的 godoc 承诺键仍在账本中的写入返回先前结果；键与正文都校验 UTF-8，只有 `WriteKey` 静默失效。
- 复现：`TestR2InvalidUTF8WriteKey`，用 `WriteKey: "call-\xff"` 连写两次。

```
expected: taskspace.Result{Class:"note", Key:"k", Version:1, …}
actual  : taskspace.Result{Class:"note", Key:"k", Version:2, …}
```

- 修复方向：`checkPut` 与 `Recall` 对非法 UTF-8 的 `WriteKey` 返回 `KindInvalidInput`。

## 存疑

无。

## 已排除

| 候选 | 排除依据 |
|---|---|
| 列举到的条目随后读不到或版本更旧 | `SaveAll` 在提交文件 rename 后才应用，读者 `Load` 先 `Recover`，有待应用的提交时等 `.txn.lock`。`TestR2ListThenReadConsistent` 用两个 `FileStore` 实例写 40 次、第三个实例边列边读，`-race` 通过，Seq 与版本总数都是 40 |
| 事务日志截断或损坏后静默丢数据 | 临时文件在 rename 前 fsync，未 rename 的不生效；提交文件损坏时 `applyTxn` 返回错误，不会被当成“不存在” |
| `load` 把恢复过程中的 ENOENT 当成条目不存在，用空清单覆盖 | 需要 `PruneRemoved` 删掉写入中的临时文件；`file_store.go:266-270` 写明 `olderThan` 必须长于最长的快照写入 |
| 视图放宽、进入保留区或兄弟实例 | 逐项推演 `canWrite`、`isChildPrefix`、`keepsNested` 与多次收窄，没有找到越权组合；根视图可写 `x/agents/…` 是设计 §6 的“保留前缀相对各级可写前缀” |
| 账本命中先于视图检查，返回无权写的结果 | `store.go:240-241` 注明的取舍；`Recall` 自身检查写视图 |
| 命中账本但内容不同仍返回旧结果 | `Put` 的 godoc 写明 `WriteKey` 标识同一次逻辑写入 |
| 账本被挤出后重复写入 | `Config` 的 godoc 与设计 §5.3 写明 |
| 不可变条目同内容重写不登记账本 | 重跑仍因内容相同成功，版本不变 |
| 提交失败且重读也失败时返回原错误，但之后可能前滚生效 | 结果确实未知，`store.go:305` 注明交给调用方重试；有 WriteKey 时账本判重 |
| `List` 排序 `int(a.Seq - b.Seq)` 溢出 | 32 位平台上需超过 2^31 次写入 |
| 版本号精度 | 全程以 `int64` 编解码，不经 `float64` |
| 键碰撞、任务名越出目录 | 条目 ID 为 `class/sha256(key)`，作用域目录为任务名的摘要 |
| 句柄泄漏 | 两把锁都由 defer 释放，加锁中途失败时已得的锁也释放；`flock.Close` 关闭文件。每个 ID 的 `.lock` 文件保留是 `FileStore` 注明的取舍，`Release` 会整目录删除 |
| 释放后读写 | 返回 `ErrScopeRemoved`，既有测试覆盖；墓碑回收后可重用是 `PruneRemoved` 的契约 |
| 工作区条目不保存污点 | 由 `workspace_read`、`workspace_list` 恒定标为不可信输出（设计 §5.5），不依赖存储内标记 |
| `ChildPrefix` 接受含控制字符的名称，之后写入必被 `CheckKey` 拒绝 | godoc 只要求非空且不含 `/`；失败是显式的 |

## 移交

- `tools/taskspace/taskspace.go:271-285`（tools-sub）：`reject` 按 `KindConflict` 判断业务拒绝，而 `durable.ErrLeaseLost` 与 `durable.ErrScopeRemoved` 也是 `KindConflict`（`core/durable/errors.go`），存储层故障因此会变成“模型可纠正的拒绝”，不作为错误上报。只读过代码，未复现。
- `docs/design/TASK_WORKSPACE.md:195` 仍写“不另设提交超时”，代码自 D-12 起使用 5 秒的 `DurableCompletionSaveTimeout`（`store.go:301`，`CHANGELOG.md:109`）。文档过时，代码是有意修改。

## 与第一轮对比

第一轮报告：[core-taskspace.md](../bug-hunt/core-taskspace.md)。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| 01（P3） | 01（P2） | 两轮一致 | 两轮用不同的后端实现各自复现，位置与根因相同（`store.go:304-313`）。严重度取 P2：触发要三个条件同时成立，属边界条件；但后果是两个执行者都认为认领成功，会各自执行后续动作，不算“影响很小” |
| 02（P3） | 02（P3） | 两轮一致 | `store.go:251` 用 `len(m.Entries)`，与 `CHANGELOG.md:467` 不符，本轮复现输出相同 |
| 03（P3） | 无 | 第一轮独有·成立 | `CheckKey` 的 godoc 写“without control characters”，`taskspace.go:303` 只判断 `r < 0x20` 与 `0x7f`。本轮 `TestR2Phase2C1Control` 实测 U+0080、U+0085、U+009B、U+009F 均为 `unicode.IsControl` 却都通过，补上了第一轮只推断的 U+009B。维持 P3。盲审通读时没有注意到这处缺口 |
| 移交 1（tools-sub-15，P2） | 移交第 1 条 | 两轮一致 | 两轮独立得出；第二轮 [tools-sub.md](tools-sub.md) 已复现到日志一步 |
| 移交 2（文档过期） | 移交第 2 条 | 两轮一致 | `TASK_WORKSPACE.md:195` 与 `store.go:301` 不符 |
| 无 | 03（P3） | 第二轮新增 | 已在 `BUG_HUNT_REPORT.md`、合并审计与项目纪要中查重，没有 `WriteKey` 的同类记录；core-session-03、core-budget-04 是其他包的同类根因 |

第一轮存疑项：无。第一轮“已排除”各项与本轮结论没有冲突。

与合并审计的关系：`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md:1423` 把“回退读取未检查 `WriteKey` 会返回错误结果”列为已排除，理由是“读码未见可触发的路径”。01 的复现给出了可触发的路径，该条应更正。

核实 03 的命令与输出：

```
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/core-taskspace/overlay2.json -run '^TestR2Phase2' -v ./core/taskspace/
Error: An error is expected but got nil.   Messages: "a\u0080b"
Error: An error is expected but got nil.   Messages: "a\u0085b"
Error: An error is expected but got nil.   Messages: "a\u009bb"
Error: An error is expected but got nil.   Messages: "a\u009fb"
--- FAIL: TestR2Phase2C1Control
```

## 附录：复现测试源码

草稿目录可能被清理，源码留存于此。各存为一个文件，用 `-overlay` 映射为 `core/taskspace/` 下的 `_test.go` 即可运行。

### r2_test.go

```go
package taskspace_test

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/core/durable/leasestore"
	"github.com/kart-io/goagent/core/taskspace"
)

// 宿主的系统条目占用了 MaxEntries 名额。
func TestR2SystemEntryConsumesQuota(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{MaxEntries: 1})
	ctx := taskCtx("quota")
	_, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassPlan, Key: taskspace.KeyApproved, Body: "计划", System: true})
	require.NoError(t, err)
	_, err = s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: "进度", Body: "第一条"})
	require.NoError(t, err, "宿主系统键不计入上限，首条普通条目应可写")
}

// WriteKey 含非法 UTF-8 时账本不命中，重试重复写入。
func TestR2InvalidUTF8WriteKey(t *testing.T) {
	s := newSpace(t, newChecked(t), taskspace.Config{})
	ctx := taskCtx("wk")
	p := taskspace.Put{Class: taskspace.ClassNote, Key: "k", Body: "同一次写入", WriteKey: "call-\xff"}
	first, err := s.Write(ctx, p)
	require.NoError(t, err)
	again, err := s.Write(ctx, p)
	require.NoError(t, err)
	require.Equal(t, first, again)
}

// 最小内存后端，语义取自 leasestore/mem_test.go；onSave 在事务开始前调用一次。
type r2Lease struct {
	token string
	exp   time.Time
}
type r2Backend struct {
	leasestore.Backend
	mu     sync.Mutex
	leases map[[2]string]r2Lease
	snaps  map[[2]string][]byte
	onSave func()
}

func (m *r2Backend) AcquireLease(_ context.Context, l leasestore.Lease, _ string, ttl time.Duration) (bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	k := [2]string{l.NS, l.ID}
	if c, ok := m.leases[k]; ok && time.Now().Before(c.exp) {
		return false, nil
	}
	m.leases[k] = r2Lease{l.Token, time.Now().Add(ttl)}
	return true, nil
}
func (m *r2Backend) ReleaseLease(_ context.Context, l leasestore.Lease) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if k := [2]string{l.NS, l.ID}; m.leases[k].token == l.Token {
		delete(m.leases, k)
	}
	return nil
}
func (m *r2Backend) RenewLeases(context.Context, []leasestore.Lease, time.Duration) ([]leasestore.Lease, error) {
	return nil, nil
}
func (m *r2Backend) DeleteExpiredLeases(context.Context, time.Duration) error { return nil }
func (m *r2Backend) LoadSnapshot(_ context.Context, ns, id string) ([]byte, bool, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	d, ok := m.snaps[[2]string{ns, id}]
	return d, ok, nil
}
func (m *r2Backend) SaveSnapshots(_ context.Context, ns string, ws []leasestore.SnapshotWrite, _ time.Duration) error {
	m.mu.Lock()
	f := m.onSave
	m.onSave = nil
	m.mu.Unlock()
	if f != nil {
		f()
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	for _, w := range ws {
		if m.leases[[2]string{ns, w.Lease.ID}].token != w.Lease.Token {
			return durable.ErrLeaseLost
		}
	}
	for _, w := range ws {
		m.snaps[[2]string{ns, w.Lease.ID}] = w.Data
	}
	return nil
}

// A 在提交前租约过期并被 B 接管，B 以相同正文抢占成功；A 的写入被后端拒绝，却仍报告成功。
func TestR2LeaseLostReportedAsSuccess(t *testing.T) {
	be := &r2Backend{leases: map[[2]string]r2Lease{}, snaps: map[[2]string][]byte{}}
	open := func() taskspace.Space {
		st, err := leasestore.New(leasestore.Config{Backend: be})
		require.NoError(t, err)
		t.Cleanup(func() { require.NoError(t, st.Close(context.Background())) })
		return newSpace(t, st, taskspace.Config{})
	}
	a, b := open(), open()
	ctx := taskCtx("claim")
	put := func(wk string) taskspace.Put {
		return taskspace.Put{Class: taskspace.ClassNote, Key: "lock/deploy", Body: "已领取", ExpectVersion: ver(0), WriteKey: wk}
	}
	var errB error
	be.onSave = func() {
		be.mu.Lock()
		for k, l := range be.leases {
			l.exp = time.Time{}
			be.leases[k] = l
		}
		be.mu.Unlock()
		_, errB = b.Write(ctx, put("call-B"))
	}
	resA, errA := a.Write(ctx, put("call-A"))
	_, foundA, err := a.Recall(ctx, taskspace.ClassNote, "lock/deploy", "call-A")
	require.NoError(t, err)
	_, foundB, err := a.Recall(ctx, taskspace.ClassNote, "lock/deploy", "call-B")
	require.NoError(t, err)
	t.Logf("A=%+v errA=%v errB=%v 账本含A=%v 含B=%v", resA, errA, errB, foundA, foundB)
	require.NoError(t, errB)
	require.Error(t, errA, "expect_version=0 只能有一个成功")
}

// 证伪用：两个 FileStore 实例并发写读，列举到的版本随后必能读到。
func TestR2ListThenReadConsistent(t *testing.T) {
	dir := t.TempDir()
	open := func() taskspace.Space {
		fs, err := durable.NewFileStore(dir)
		require.NoError(t, err)
		return newSpace(t, fs, taskspace.Config{})
	}
	ctx := taskCtx("c")
	var wg sync.WaitGroup
	for w := range 2 {
		s := open()
		wg.Go(func() {
			for i := range 20 {
				_, err := s.Write(ctx, taskspace.Put{Class: taskspace.ClassNote, Key: fmt.Sprintf("k%d", i%3), Body: fmt.Sprint(w, i)})
				if err != nil {
					t.Error(err)
				}
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	r := open()
	for run := true; run; {
		select {
		case <-done:
			run = false
		default:
		}
		list, err := r.List(ctx, "", "")
		require.NoError(t, err)
		for _, it := range list {
			e, err := r.Read(ctx, it.Class, it.Key)
			require.NoError(t, err)
			require.GreaterOrEqual(t, e.Version, it.Version)
		}
	}
	list, err := r.List(ctx, "", "")
	require.NoError(t, err)
	require.Len(t, list, 3)
	require.Equal(t, int64(40), list[2].Seq)
	require.Equal(t, int64(40), list[0].Version+list[1].Version+list[2].Version)
}
```

### c1_test.go

```go
package taskspace_test

import (
	"testing"
	"unicode"

	"github.com/stretchr/testify/assert"

	"github.com/kart-io/goagent/core/taskspace"
)

// 核实第一轮 core-taskspace-03：C1 控制字符（U+0080–U+009F）应被拒绝。
func TestR2Phase2C1Control(t *testing.T) {
	for _, key := range []string{"a\u0080b", "a\u0085b", "a\u009bb", "a\u009fb"} {
		assert.True(t, unicode.IsControl([]rune(key)[1]))
		assert.Error(t, taskspace.CheckKey(key), "%q", key)
	}
}
```

## 主会话复核

- 重跑两份 overlay 的测试，结果与报告一致：4 个缺陷用例失败，对照 `TestR2ListThenReadConsistent` 在 `-race` 下通过。
- 已对读源码：`store.go:304-313` 重读后只比较版本与 digest，不看 `WriteKey`，也不区分 `ErrLeaseLost`（01）；`:251` 用 `len(m.Entries)`，与 `CHANGELOG.md:467` 不符（02）；`taskspace.go:303` 只排除 `r < 0x20` 与 `0x7f`（第一轮 03）；`checkPut` 不校验 `WriteKey` 的编码（r2-03）。
- 01 采纳 P2（第一轮为 P3）：条件苛刻，但两个写者都以 `ExpectVersion=0` 得到成功，违反“恰有一个成功”。
- 两处文档与事实不符，本轮只记录未修改：`docs/design/TASK_WORKSPACE.md:195` 仍写“不另设提交超时”，`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md:1423` 的排除结论已被 01 推翻。
- 统一口径：成立 4 条（P2×1、P3×3），两轮一致 2，第一轮独有成立 1，否定 0，新增 1。
