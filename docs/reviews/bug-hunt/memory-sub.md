# `memory/memeval` 与 `memory/memorytest` Bug 审核

## 结论

> 主会话复核（12-28-2026 22:36:41）：9 条均重跑复现并核对，定级不变。01、02、04–07、09 已对照源码；03、08 以重跑结果为准。02 的用例是“错误实现应被拦下却全部通过”，所以显示 PASS。存疑项未复核。

P0×0，P1×0，P2×4，P3×5，均已复现。另有 1 条存疑。

1. **memory-sub-01（P2）**：灌入时任务被静默丢弃（最常见的是数据达到 `MaxStateBytes`），`Memory.Ingest` 会无退避地空转，直到 ctx 取消，不报错。
2. **memory-sub-02（P2）**：`RunIndex` 没有测到 `memory.Index` 的几条明文契约，四种错误实现都能全绿通过，其中有的会让一个用户的写入或删除抹掉另一个用户的向量。
3. **memory-sub-03、04（P2）**：重复会话 ID 使后一个会话不被抽取；同名方案的成绩被静默平均成一行。

这两个包是评测工具与契约测试套件，不在线上路径，因此没有定到 P1。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `memory/memeval/dataset.go` | 262 | 是 | memory-sub-03、05、06 |
| `memory/memeval/run.go` | 218 | 是 | memory-sub-04、07 |
| `memory/memeval/score.go` | 266 | 是 | memory-sub-04、08 |
| `memory/memeval/system.go` | 322 | 是 | memory-sub-01、03，存疑 1 |
| `memory/memorytest/index.go` | 208 | 是 | memory-sub-02 |
| `memory/memorytest/memorytest.go` | 231 | 是 | memory-sub-09 |

## 发现

复现均用 `go test -overlay` 注入，完整代码见附录。

### memory-sub-01 任务被丢弃时 `Memory.Ingest` 空转不返回

- 严重度：P2
- 证据级别：已复现
- 位置：`memory/memeval/system.go:173-186`；丢弃语义见 `memory/job.go:74-76,119-122`
- 触发条件：`Enqueue` 丢弃任务并返回 nil。复现的是 `Configure` 返回的 `MaxStateBytes` 不够用。
- 实际：循环只在 `JobDone`、`JobFailed` 时退出，并忽略 `mem.Job` 的“是否找到”返回值。任务没有登记，`j` 是零值，`Attempts` 为 0，因此也不退避，一直空转并占住一个并发槽。
- 预期：任务不存在或为 `JobDropped` 时返回错误。
- 输出：
  - `MaxStateBytes: 1`：`耗时 5.026s，模型调用 0 次，err=context deadline exceeded`（5 秒是测试设的超时）。
  - 12 个会话，容量从 1000 到 9000 字节每隔 200 扫一次，每次超时 4 秒：`完成 27，循环到超时 14，报错 map[]`。没有一次以“容量不足”报错。
- 限定：默认上限 8 MiB，`scripts/memeval` 没有改它，普通评测数据不易写满。
- 只读代码、未复现：状态为 `JobDropped` 时同样不退出；后台预算使任务保持待处理且不增加 `Attempts` 时也会空转。
- 修复方向：循环中检查 found 与 `JobDropped`，都按灌入失败返回；保持待处理但无进展时退避。

### memory-sub-02 `RunIndex` 放过违反契约的索引实现

- 严重度：P2
- 证据级别：已复现
- 位置：`memory/memorytest/index.go`（`RunIndex` 全部用例）；契约在 `memory/index.go:20-24`
- 触发条件：第三方按文档用 `RunIndex` 验证自己的 `memory.Index`。
- 实际：下列四种实现都通过全部用例。
- 预期：契约写明“各方法都只作用于给定的精确命名空间”“Search 先过滤再取 k 个”，违反时应失败。

| 错误实现 | `RunIndex` | 直接检查 alice（应得 `[m1]`） | 缺少的用例 |
|---|---|---|---|
| 主键只有 ID，不含命名空间 | 通过 | `[]`，被 bob 的同 ID 写入覆盖 | 两个命名空间写同一 ID |
| `Delete` 忽略命名空间 | 通过 | `[]`，被 bob 的删除抹掉 | 同上，再删其中一个 |
| 先取全局前 k 个再过滤 | 通过 | `[]`，名额被 bob 占用 | 其他命名空间或维度有更高分向量，且 k 小于总数 |
| 用 `/` 连接命名空间 | 通过 | `["m1" "other"]`，混入 `["t/alice"]` 的数据 | `["a/b"]` 与 `["a","b"]` 并存 |

- 对照：用同一份代码的正确版本，`RunIndex` 通过且结果为 `["m1"]`。
- 修复方向：补上表中四类用例。

### memory-sub-03 重复的会话 ID 使后一个会话不被抽取

- 严重度：P2
- 证据级别：已复现；公开数据集中是否有重复 ID 未验证
- 位置：`memory/memeval/system.go:169`（以 `s.ID` 为任务键）；`memory/memeval/dataset.go:70-84`（不校验重复）
- 触发条件：同一 `Case` 有两个 ID 相同的会话。
- 实际：第二个会话写进了会话日志，但任务键已登记，`Enqueue` 不做事，随后查到的是第一个任务的 `JobDone`，于是当作成功。
- 预期：两个会话都抽取，或在加载、灌入时报错。
- 输出：先后说“住在上海”“搬到北京”，`抽取调用 1 次`，召回只有 `User lives in Shanghai`。
- 修复方向：任务键加上 `From/To`，或校验会话 ID 唯一。

### memory-sub-04 同名方案、跨 `Case` 的同名题目被合并统计

- 严重度：P2（同名方案）；跨 `Case` 同题目 ID 为 P3
- 证据级别：已复现
- 位置：`memory/memeval/score.go:95-142`（`Summarize`）、`:202-215`（`Compare`）；`run.go` 不检查方案名是否重复
- 触发条件：
  - 同时评测 `Recent{Runes: 5}` 与 `Recent{Runes: 4000}`，两者 `Name()` 都是 `recent`；
  - 或自建数据集中不同 `Case` 用了相同的题目 ID。
- 实际：两个方案被当成同一方案的重复轮次取平均，两两比较没有任何行。不同 `Case` 的同 ID 题目算作一题。
- 预期：分别统计，或拒绝重名。
- 输出：一个方案答对、一个答错，报告只有一行 `| recent | all | 1 | 50.0% |`，比较表为空；两个 `Case` 各一题时 `Questions` 为 1，应为 2。
- 限定：内置的 LOCOMO 加载器给题目 ID 加了 `Case` 前缀，不受后一种影响。
- 修复方向：`Runner.Run` 拒绝重名方案；分组键加上 `CaseID`。

### memory-sub-05 LOCOMO 一个字符串含多个证据时只取第一个

- 严重度：P3
- 证据级别：已复现（含真实 `locomo10.json`）
- 位置：`memory/memeval/dataset.go:161-166`
- 触发条件：`evidence` 元素形如 `"D8:6; D9:17"`、`"D9:1 D4:4 D4:6"` 或 `"D:11:26"`。
- 实际与预期：

| 题目 | 原始证据 | 实际 | 漏掉 |
|---|---|---|---|
| conv-26/37 | `D8:6; D9:17` | `session_8` | `session_9` |
| conv-49/31 | `D9:1 D4:4 D4:6` | `session_9` | `session_4` |
| conv-49/38 | `D22:1 D22:2 D9:10 D9:11` | `session_22` | `session_9` |
| conv-49/46 | `D21:18 D21:22 D11:15 D11:19` | `session_21` | `session_11` |

- 影响：只召回了漏掉的会话时，证据召回被误判为未命中。全集 1986 题中有 4 题。conv-43/18 的 `D:11:26` 另外产生不存在的 `session_`，因为命中按“任一相同”判断，不影响得分。
- 修复方向：用正则提取全部 `D<数字>:<数字>`。

### memory-sub-06 `Sample` 的保底名额会再得一个余数名额

- 严重度：P3
- 证据级别：已复现（含真实数据集）
- 位置：`memory/memeval/dataset.go:219-234`
- 触发条件：某题型的精确名额不足 1，且小数部分较大。
- 实际：名额已从 0 保底到 1，仍用原小数参与余数分配。LOCOMO 抽 20 题时 open-domain 精确名额 0.97，得到 2 题；adversarial 精确名额 4.49，只得 4 题。
- 预期：open-domain 1 题，adversarial 5 题。
- 输出：`Sample(20)=map[adversarial:4 multi-hop:3 open-domain:2 single-hop:8 temporal:3]`
- 限定：抽 200 题时没有出现。
- 修复方向：被保底的题型不再参与余数分配。

### memory-sub-07 取消时丢掉已收集的组合错误

- 严重度：P3
- 证据级别：已复现
- 位置：`memory/memeval/run.go:105-107`
- 触发条件：某些组合已经失败，之后 ctx 被取消或超时。
- 实际：只返回 `ctx.Err()`。输出为 `err=context canceled`，此前的“配置错误”不见了。
- 预期：`Run` 的 godoc 写明返回的错误合并了所有失败组合。长评测中断后，用户看不到缺结果的真正原因。
- 修复方向：把 `ctx.Err()` 与 `errs` 一起 `errors.Join`。

### memory-sub-08 各轮题数不等时证据召回的权重不对

- 严重度：P3
- 证据级别：已复现
- 位置：`memory/memeval/score.go:158-177`，口径见 `Row` 的 godoc（`:80`）
- 触发条件：多轮评测中某一轮的组合失败，部分题目少了一轮结果。
- 实际：证据召回按“题×轮”计数，准确率则先按题平均。q1 两轮都命中、q2 仅一轮且未命中时，`Accuracy=0.500 EvidenceRecall=0.667`。
- 预期：以题目为单位，应为 0.5。
- 限定：各轮题数相同时两种算法结果一致；组合失败时 `Run` 也会返回错误。
- 修复方向：证据召回同样先按题取平均。

### memory-sub-09 `testPurgeInflight` 失败时泄漏写协程

- 严重度：P3
- 证据级别：已复现
- 位置：`memory/memorytest/memorytest.go:204-222`
- 触发条件：被测后端的 `Purge` 返回错误。
- 实际：`require.NoError` 直接结束测试协程，`stop` 没有置位，写协程继续无限写后端，干扰后续用例与临时目录清理。
- 预期：用例失败时写协程也停止。
- 输出：`用例结束时访问存储 1 次，1 秒后 108 次`。
- 只读代码、未复现：清空后后端若一直返回 `KindConflict`，`len(after) < 5` 永远成立，用例会挂到 `go test` 超时。
- 修复方向：用 `t.Cleanup` 或 `defer` 置位并等待协程；循环加次数或时间上限。

## 存疑

1. **提问日期之后的会话**：`Recent` 跳过晚于提问日期的会话（`system.go:70`），`Memory` 全部灌入（`system.go:160`）。把提问日期设在两个会话之间，实测 `recent sessions=[s1]`、`memory sessions=[s1 s2]`，两种方案看到的信息不同。LOCOMO 的提问日期取最后一个会话，不会触发；本机没有 LongMemEval 数据集，无法确认真实数据是否触发。

## 已排除

- F1、准确率、置信区间、符号检验除零或出现 NaN：分母为 0 的路径都有处理，或分组至少有一条结果。
- 并发运行的结果归属：结果带轮次与顺序号并在锁内追加，最后排序，没有串位。
- 失败组合漏计：godoc 声明了失败组合没有结果，同时返回错误。
- 多轮结果当作独立配对：设计文档写明按同一轮同一题配对。
- 判分模型回复含 yes 即算对：文档写明的规则。
- `RecallOnly` 时 `Correct` 为 false、`Stores` 不能与多轮同用：godoc 已声明。
- `Recent` 的字符预算：计算正确。
- `MemoryIndex` 与调用方共享向量：写入时归一化并复制，返回新切片；有读写锁保护。
- `testConcurrentWrites` 在非测试协程中用 `require`：不规范，但 `wg.Go` 仍会结束，不会挂起。

## 移交

无。`goagent-contrib` 的 pgvector 与 qdrant 索引只粗看了 memory-sub-02 涉及的语句，pgvector 主键含命名空间且先过滤再 `LIMIT`，qdrant 的点 ID 由命名空间与 ID 共同生成，没有看到同类错误；未运行。

## 未验证

- 没有真实 LongMemEval 数据集，memory-sub-03 与存疑 1 的真实触发频率未知。
- 没有用真实模型跑评测，也没有对这两个包跑 `-race`。

## 附录：复现代码

注入为 `memory/memeval/zz_bh_test.go`：

```go
package memeval

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/session"
	agentErrors "github.com/kart-io/goagent/errors"
	"github.com/kart-io/goagent/llm"
	"github.com/kart-io/goagent/memory"
)

func TestBHEvidence(t *testing.T) {
	const f = `[{"sample_id":"c","conversation":{"speaker_a":"A","speaker_b":"B"},"qa":[
	 {"question":"q0","answer":"x","evidence":["D8:6; D9:17"],"category":1},
	 {"question":"q1","answer":"x","evidence":["D9:1 D4:4 D4:6"],"category":3},
	 {"question":"q2","answer":"x","evidence":["D1:14","D:11:26"],"category":1}]}]`
	cases, err := LoadLoCoMo(strings.NewReader(f))
	require.NoError(t, err)
	for _, q := range cases[0].Questions {
		t.Logf("%s evidence=%q", q.ID, q.Evidence)
	}
	require.Equal(t, []string{"session_8", "session_9"}, cases[0].Questions[0].Evidence)
}

// 真实 locomo10.json。
func TestBHEvidenceReal(t *testing.T) {
	f, err := os.Open(os.Getenv("LOCOMO"))
	require.NoError(t, err)
	defer f.Close()
	cases, err := LoadLoCoMo(f)
	require.NoError(t, err)
	want := map[string]bool{"conv-26/37": true, "conv-42/88": true, "conv-43/18": true, "conv-49/31": true, "conv-49/38": true, "conv-49/46": true}
	for _, c := range cases {
		for _, q := range c.Questions {
			if want[q.ID] {
				t.Logf("%s abstain=%v evidence=%q", q.ID, q.Abstain, q.Evidence)
			}
		}
	}
	for _, n := range []int{20, 200} {
		got := map[string]int{}
		for _, c := range Sample(cases, n) {
			for _, q := range c.Questions {
				got[q.Type]++
			}
		}
		t.Logf("Sample(%d)=%v", n, got)
	}
}

func TestBHSampleQuota(t *testing.T) {
	var c Case
	for typ, n := range map[string]int{"multi-hop": 282, "temporal": 321, "open-domain": 96, "single-hop": 841, "adversarial": 446} {
		for range n {
			c.Questions = append(c.Questions, Question{Type: typ})
		}
	}
	got := map[string]int{}
	for _, q := range Sample([]Case{c}, 20)[0].Questions {
		got[q.Type]++
	}
	// 精确名额 2.84 3.23 0.97 8.47 4.49
	require.Equal(t, map[string]int{"multi-hop": 3, "temporal": 3, "open-domain": 1, "single-hop": 8, "adversarial": 5}, got)
}

func extract(calls *int) fakeModel {
	return fakeModel{reply: func(system, user string) string {
		if !strings.Contains(system, "抽取") {
			return `{"op":"add","target":""}`
		}
		*calls++
		for _, w := range []string{"Beijing", "Shanghai"} {
			if strings.Contains(user, w) {
				return `{"memories":[{"kind":"fact","content":"User lives in ` + w + `","importance":0.9}]}`
			}
		}
		return `{"memories":[]}`
	}}
}

func TestBHStateFullSpins(t *testing.T) {
	cases, err := LoadLongMemEval(strings.NewReader(longMemEvalFixture))
	require.NoError(t, err)
	calls := 0
	sys := &Memory{Label: "m", Dir: t.TempDir(), Configure: func(s session.Store) memory.Config {
		return memory.Config{Sessions: s, Model: extract(&calls), MaxStateBytes: 1}
	}}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	start := time.Now()
	_, err = sys.Ingest(ctx, cases[0])
	t.Logf("耗时 %s，模型调用 %d 次，err=%v", time.Since(start).Round(time.Millisecond), calls, err)
	require.NoError(t, ctx.Err(), "应报告任务被丢弃，而不是一直循环到 ctx 结束")
}

func TestBHDuplicateSessionID(t *testing.T) {
	d := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
	c := Case{ID: "c", Sessions: []Session{
		{ID: "s", Date: d, Turns: []llm.Message{llm.UserMessage("I live in Shanghai.")}},
		{ID: "s", Date: d.AddDate(0, 1, 0), Turns: []llm.Message{llm.UserMessage("I moved to Beijing.")}},
	}}
	calls := 0
	sys := &Memory{Label: "m", Dir: t.TempDir(), Configure: func(s session.Store) memory.Config {
		return memory.Config{Sessions: s, Model: extract(&calls)}
	}}
	r, err := sys.Ingest(context.Background(), c)
	require.NoError(t, err)
	got, err := r.Context(context.Background(), Question{Text: "User lives in Beijing Shanghai"})
	require.NoError(t, err)
	t.Logf("抽取调用 %d 次，上下文：%s", calls, got.Text)
	require.Equal(t, 2, calls, "两个会话都应抽取")
}

func TestBHSameName(t *testing.T) {
	yes := fakeModel{reply: func(_, u string) string {
		if strings.Contains(u, "Please answer yes") {
			if strings.Contains(u, "Model Response: Beijing") {
				return "yes"
			}
			return "no"
		}
		if c, _, _ := strings.Cut(u, "当前日期"); strings.Contains(c, "Beijing") {
			return "Beijing"
		}
		return "not mentioned"
	}}
	cases, err := LoadLongMemEval(strings.NewReader(longMemEvalFixture))
	require.NoError(t, err)
	res, err := Runner{Systems: []System{Recent{Runes: 5}, Recent{Runes: 4000}}, Answerer: yes, Judge: yes}.Run(context.Background(), cases[:1])
	require.NoError(t, err)
	t.Log("\n" + Report(res))
	require.Len(t, Compare(res), 1, "两个方案应有一行两两比较")
}

func TestBHSameQuestionIDAcrossCases(t *testing.T) {
	res := []Result{
		{Run: 1, System: "a", CaseID: "c1", QuestionID: "1", Correct: true}, {Run: 1, System: "a", CaseID: "c2", QuestionID: "1"},
	}
	require.Equal(t, 2, Summarize(res)[0].Questions)
}

func TestBHRecallAveraging(t *testing.T) {
	e := []string{"s"}
	rows := Summarize([]Result{
		{Run: 1, System: "a", QuestionID: "q1", Evidence: e, EvidenceHit: true, Correct: true},
		{Run: 2, System: "a", QuestionID: "q1", Evidence: e, EvidenceHit: true, Correct: true},
		{Run: 1, System: "a", QuestionID: "q2", Evidence: e},
	})
	t.Logf("Accuracy=%.3f EvidenceRecall=%.3f", rows[0].Accuracy, rows[0].EvidenceRecall)
	require.InDelta(t, 0.5, rows[0].EvidenceRecall, 1e-9)
}

type sysFunc struct {
	name   string
	ingest func(context.Context) error
}

func (s sysFunc) Name() string { return s.name }
func (s sysFunc) Ingest(ctx context.Context, _ Case) (Retriever, error) {
	return nil, s.ingest(ctx)
}

func TestBHCancelDropsErrors(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	_, err := Runner{Systems: []System{
		sysFunc{"bad", func(context.Context) error { return agentErrors.New(agentErrors.KindInvalidInput, "配置错误") }},
	}, Progress: nil}.Run(ctx, []Case{{ID: "c1"}})
	require.ErrorContains(t, err, "配置错误")
	// 同一失败，之后另一组合运行中被取消（Concurrency 2，两者都已开始）。
	failed := make(chan struct{})
	_, err = Runner{Concurrency: 2, Systems: []System{
		sysFunc{"bad", func(context.Context) error { close(failed); return agentErrors.New(agentErrors.KindInvalidInput, "配置错误") }},
		sysFunc{"slow", func(ctx context.Context) error {
			<-failed
			time.Sleep(50 * time.Millisecond)
			cancel()
			return ctx.Err()
		}},
	}}.Run(ctx, []Case{{ID: "c1"}})
	t.Logf("err=%v", err)
	require.ErrorContains(t, err, "配置错误")
}

func TestBHFutureSessions(t *testing.T) {
	cases, err := LoadLongMemEval(strings.NewReader(longMemEvalFixture))
	require.NoError(t, err)
	c := cases[0]
	q := c.Questions[0]
	q.Date = time.Date(2023, 3, 1, 0, 0, 0, 0, time.UTC) // 早于 s2
	calls := 0
	for _, sys := range []System{Recent{}, &Memory{Label: "memory", Dir: t.TempDir(), Configure: func(s session.Store) memory.Config {
		return memory.Config{Sessions: s, Model: extract(&calls)}
	}}} {
		r, err := sys.Ingest(context.Background(), c)
		require.NoError(t, err)
		got, err := r.Context(context.Background(), q)
		require.NoError(t, err)
		t.Logf("%s sessions=%v", sys.Name(), got.Sessions)
	}
}

// 扫描不同容量：12 个会话，每个抽出一条记忆，统计正常完成、报错、循环到超时各多少。
func TestBHStateFullSweep(t *testing.T) {
	day := time.Date(2023, 1, 1, 0, 0, 0, 0, time.UTC)
	c := Case{ID: "c"}
	for i := range 12 {
		c.Sessions = append(c.Sessions, Session{ID: fmt.Sprintf("s%d", i), Date: day.AddDate(0, 0, i), Turns: []llm.Message{llm.UserMessage(fmt.Sprintf("note %d", i))}})
	}
	n := 0
	model := fakeModel{reply: func(system, _ string) string {
		if !strings.Contains(system, "抽取") {
			return `{"op":"add","target":""}`
		}
		n++
		return fmt.Sprintf(`{"memories":[{"kind":"fact","content":"item%d alpha%d beta%d","importance":0.9}]}`, n, n, n)
	}}
	var ok, spin int
	fails := map[string]int{}
	for limit := 1000; limit <= 9000; limit += 200 {
		sys := &Memory{Label: "m", Dir: t.TempDir(), Configure: func(s session.Store) memory.Config {
			return memory.Config{Sessions: s, Model: model, MaxStateBytes: limit}
		}}
		ctx, cancel := context.WithTimeout(context.Background(), 4*time.Second)
		_, err := sys.Ingest(ctx, c)
		switch {
		case err == nil:
			ok++
		case errors.Is(err, context.DeadlineExceeded):
			spin++
		default:
			fails[err.Error()]++
		}
		cancel()
	}
	t.Logf("完成 %d，循环到超时 %d，报错 %v", ok, spin, fails)
}
```

注入为 `memory/memorytest/zz_bh_test.go`：

```go
package memorytest

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/core/durable"
	"github.com/kart-io/goagent/memory"
)

type row struct {
	ns  []string
	id  string
	vec []float32
}

// wrongIndex 每次只开一个错误，其余行为正确；单协程使用。
type wrongIndex struct {
	mode string
	rows []row
}

func (x *wrongIndex) same(a, b []string) bool {
	if x.mode == "斜杠拼接命名空间" {
		return strings.Join(a, "/") == strings.Join(b, "/")
	}
	return slices.Equal(a, b)
}

func (x *wrongIndex) Upsert(_ context.Context, ns []string, id string, v []float32) error {
	if err := memory.ValidateNamespace(ns); err != nil {
		return err
	}
	if _, err := memory.NormalizeVector(v); err != nil {
		return err
	}
	x.rows = slices.DeleteFunc(x.rows, func(r row) bool {
		return r.id == id && (x.mode == "主键只有ID" || x.same(r.ns, ns))
	})
	x.rows = append(x.rows, row{slices.Clone(ns), id, slices.Clone(v)})
	return nil
}

func (x *wrongIndex) Delete(_ context.Context, ns []string, id string) error {
	x.rows = slices.DeleteFunc(x.rows, func(r row) bool {
		return r.id == id && (x.mode == "Delete忽略命名空间" || x.same(r.ns, ns))
	})
	return nil
}

func (x *wrongIndex) IDs(_ context.Context, ns []string) ([]string, error) {
	var out []string
	for _, r := range x.rows {
		if x.same(r.ns, ns) {
			out = append(out, r.id)
		}
	}
	return out, nil
}

func (x *wrongIndex) Clear(_ context.Context, ns []string) error {
	x.rows = slices.DeleteFunc(x.rows, func(r row) bool { return x.same(r.ns, ns) })
	return nil
}

func (x *wrongIndex) Search(ctx context.Context, ns []string, v []float32, k int) ([]memory.Hit, error) {
	if k <= 0 {
		return nil, nil
	}
	if _, err := memory.NormalizeVector(v); err != nil {
		return nil, err
	}
	match := func(r row) bool { return x.same(r.ns, ns) && len(r.vec) == len(v) }
	type cand struct {
		r row
		s float64
	}
	var cs []cand
	q, _ := memory.NormalizeVector(v)
	for _, r := range x.rows {
		if x.mode != "先取k再过滤" && !match(r) {
			continue
		}
		u, _ := memory.NormalizeVector(r.vec)
		s := 0.0
		for i := range min(len(u), len(q)) {
			s += u[i] * q[i]
		}
		cs = append(cs, cand{r, s})
	}
	slices.SortFunc(cs, func(a, b cand) int {
		if a.s != b.s {
			if a.s > b.s {
				return -1
			}
			return 1
		}
		return strings.Compare(a.r.id, b.r.id)
	})
	var out []memory.Hit
	for _, c := range cs[:min(k, len(cs))] {
		if match(c.r) {
			out = append(out, memory.Hit{ID: c.r.id, Score: c.s})
		}
	}
	return out, nil
}

func TestBHWrongIndexPasses(t *testing.T) {
	ctx := context.Background()
	alice, bob := []string{"t", "alice"}, []string{"t", "bob"}
	v := []float32{1, 0}
	checks := map[string]func(x memory.Index) []string{
		"正确实现": func(memory.Index) []string { return []string{"m1"} },
		"主键只有ID": func(x memory.Index) []string {
			_ = x.Upsert(ctx, alice, "m1", v)
			_ = x.Upsert(ctx, bob, "m1", v)
			ids, _ := x.IDs(ctx, alice)
			return ids
		},
		"Delete忽略命名空间": func(x memory.Index) []string {
			_ = x.Upsert(ctx, alice, "m1", v)
			_ = x.Upsert(ctx, bob, "m1", v)
			_ = x.Delete(ctx, bob, "m1")
			ids, _ := x.IDs(ctx, alice)
			return ids
		},
		"先取k再过滤": func(x memory.Index) []string {
			_ = x.Upsert(ctx, bob, "a", v)
			_ = x.Upsert(ctx, alice, "m1", v)
			hits, _ := x.Search(ctx, alice, v, 1)
			return hitIDs(hits)
		},
		"斜杠拼接命名空间": func(x memory.Index) []string {
			_ = x.Upsert(ctx, alice, "m1", v)
			_ = x.Upsert(ctx, []string{"t/alice"}, "other", v)
			ids, _ := x.IDs(ctx, alice)
			return ids
		},
	}
	for mode, check := range checks {
		t.Run(mode, func(t *testing.T) {
			ok := t.Run("RunIndex", func(t *testing.T) {
				RunIndex(t, func(*testing.T) memory.Index { return &wrongIndex{mode: mode} })
			})
			t.Logf("RunIndex 通过=%v；alice 应得 [m1]，实得 %q", ok, check(&wrongIndex{mode: mode}))
		})
	}
}

type failSaveAll struct{ *durable.FileStore }

func (failSaveAll) SaveAll(context.Context, ...durable.Write) error { return errors.New("后端故障") }

type countLock struct {
	*durable.FileStore
	n *atomic.Int64
}

func (c countLock) Scope(name string) durable.Store {
	c.n.Add(1)
	return c.FileStore.Scope(name)
}

func TestBHPurgeInflightLeak(t *testing.T) {
	dir := t.TempDir()
	sa, err := durable.NewFileStore(dir)
	require.NoError(t, err)
	sb, err := durable.NewFileStore(dir)
	require.NoError(t, err)
	var n atomic.Int64
	t.Run("用例", func(t *testing.T) {
		ctx := memory.WithNamespace(context.Background(), "t1", "alice")
		testPurgeInflight(t, ctx, newMemory(t, failSaveAll{sa}), newMemory(t, countLock{sb, &n}))
	})
	at := n.Load()
	time.Sleep(time.Second)
	t.Logf("用例结束时访问存储 %d 次，1 秒后 %d 次", at, n.Load())
}
```

运行：`LOCOMO=<locomo10.json 路径> go test -overlay=<json> -run '^TestBH' -v ./memory/memeval/ ./memory/memorytest/`。真实数据集用例需要该变量，其余不需要。
