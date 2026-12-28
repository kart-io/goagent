# constants Bug 审核（第二轮）

## 结论

- 盲审：P0 0、P1 0、P2 0、P3 5（已复现 4、已确认 1），存疑 1（不计数）。
- 常量的值在使用处均正确，未发现单位、上限或持久化格式版本错误；5 条都是注释、README 与代码不一致或违反本目录自定规则。
- 最重要的两条：
  1. constants-r2-01：`DefaultModelResendAttempts` 的注释说被打断的模型回合默认共发 3 次，实际默认只发 1 次。
  2. constants-r2-02：`DefaultMemoryCommunityHubDegree` 的注释说从 12 条关系起算枢纽，实际要超过 12 条。

### 盲审独立性说明

- 阶段一有一次检索的排除条件没有生效，输出中带出了第一轮 `constants` 报告的数行及 `BUG_HUNT_REPORT.md` 的两行，内容是第一轮 constants-01（即本报告 constants-r2-01 的结论与修复方向）、两条“已排除”和一条关于 `CONSTANTS_MIGRATION` 第 102 行的移交。因此 **constants-r2-01 及该移交项不是独立发现**；其复现测试由本轮自行编写。未看到第一轮的其他编号。
- 上下文压缩后，钩子自动注入了一批 claude-mem 历史标题，其中没有 constants 的审核结论，未使用。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `a2a.go` | 10 | 是 | constants-r2-03 |
| `budget.go` | 14 | 是 | 无发现 |
| `cache.go` | 11 | 是 | 无发现 |
| `common.go` | 9 | 是 | 无发现 |
| `defaults.go` | 25 | 是 | 无发现 |
| `doc.go` | 11 | 是 | 无发现 |
| `durable.go` | 23 | 是 | 无发现 |
| `execution.go` | 18 | 是 | constants-r2-01 |
| `fields.go` | 25 | 是 | 无发现 |
| `http.go` | 40 | 是 | constants-r2-03、constants-r2-05 |
| `llm.go` | 111 | 是 | 无发现；1 条存疑 |
| `management.go` | 20 | 是 | 无发现 |
| `memory.go` | 91 | 是 | constants-r2-02 |
| `README.md` | 49 | 是 | constants-r2-04 |
| `README_CN.md` | 49 | 是 | constants-r2-04 |
| `revisions.go` | 12 | 是 | 无发现 |
| `session.go` | 35 | 是 | 无发现 |
| `skills.go` | 12 | 是 | 无发现 |
| `taskspace.go` | 5 | 是 | 无发现（README 漏列，见 constants-r2-04） |
| `tools.go` | 70 | 是 | 无发现 |
| `workflow.go` | 15 | 是 | 无发现 |

合计 655 行，全部通读。目录内没有测试文件。

## 发现

复现测试都在草稿目录 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/constants/`，经 `overlay.json` 挂入对应包，不写仓库。一次跑完：

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/constants/overlay.json -count=1 -run '^TestR2Constants' -v ./memory/ ./builder/ ./constants/
```

### constants-r2-01 注释称被打断的模型回合默认共发 3 次，实际默认只发 1 次

- 严重度：P3；证据级别：已复现；**非独立发现**（见上文说明）
- 位置：`constants/execution.go:5-10`；对照 `builder/config_options.go:107-111`、`builder/loop_hooks.go:617`、`builder/model_call.go:298-301`
- 触发条件：宿主按注释理解，不设置 `LoopConfig.InterruptedModelResends`，进程在回合落盘前崩溃后续跑。
- 实际与预期：注释写 “DefaultModelResendAttempts is the default total send count for interrupted model turns (2 resends via LoopConfig.InterruptedModelResends)”。该常量没有任何生产代码引用；`InterruptedModelResends` 零值原样传入，只有大于 0 才启用重发。默认情况下第二次调用就返回 `needs host attention`，不会重发。同一注释块对 `DefaultInboxWriteTimeout` 的“是 PersistTimeout 默认值”则属实，读者容易把两句当成同一种默认。
- 复现（`/private/tmp/claude-501/s/907756126884/scratchpad/r2/constants/resend_test.go`，借用 `builder/model_resend_test.go` 的夹具）：

```go
package builder

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/kart-io/goagent/constants"
)

// 注释：DefaultModelResendAttempts 是被打断模型回合的默认总发送次数。
func TestR2ConstantsDefaultModelResend(t *testing.T) {
	f := newResendFixture(t, 10)
	model := &flakyModel{nativeEventModel: nativeModel(answerTurn("a", 1), answerTurn("b", 1), answerTurn("c", 1), answerTurn("d", 1))}
	agent, err := Build(context.Background(), Spec{Client: model, Identity: IdentityConfig{DurableScope: "resend"}})
	require.NoError(t, err)
	r := agent.AsRunnable()
	*f.crash = true
	for i := range constants.DefaultModelResendAttempts {
		_, err := r.Invoke(f.ctx, "q")
		t.Logf("第 %d 次调用：calls=%d err=%v", i+1, model.calls, err)
	}
	require.Equal(t, constants.DefaultModelResendAttempts, model.calls)
}
```

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/constants/overlay.json -count=1 -run '^TestR2ConstantsDefaultModelResend$' -v ./builder/
```

```text
第 1 次调用：calls=1 err=crash while saving turn
第 2 次调用：calls=1 err=operation "model/turn/0" needs host attention (ambiguous)
第 3 次调用：calls=1 err=operation "model/turn/0" needs host attention (ambiguous)
Error: Not equal: expected: 3  actual: 1
--- FAIL: TestR2ConstantsDefaultModelResend (0.06s)
```

- 修复方向：改注释，写明框架默认不重发，3 次对应 `InterruptedModelResends: 2`，由调用方显式设置。不建议改默认行为：重发会重复计费，应由宿主选择。

### constants-r2-02 枢纽阈值注释差一：恰有 12 条关系的实体不算枢纽

- 严重度：P3；证据级别：已复现
- 位置：`constants/memory.go:52-53`；对照 `memory/community.go:35`、`memory/community.go:45`、`docs/design/MEMORY_DESIGN.md:141`
- 触发条件：开启 `Config.Communities`，某实体的有效关系数恰为 12。
- 实际与预期：注释写 “the relation count **from which** an entity is a hub excluded from communities”，即 12 条起就排除；代码是 `degree[id] > 12`，13 条才排除。`memory/community.go:35` 的注释与设计文档都写“超过 12”，因此错在常量注释，不在行为。
- 复现（`/private/tmp/claude-501/s/907756126884/scratchpad/r2/constants/hub_test.go`，含 13 条关系的对照用例）：

```go
package memory

import (
	"fmt"
	"testing"

	"github.com/kart-io/goagent/constants"
)

// 注释：DefaultMemoryCommunityHubDegree 是“from which”（从该值起）算枢纽并排除出社区。
func TestR2ConstantsHubDegreeBoundary(t *testing.T) {
	var edges []Edge
	for i := range constants.DefaultMemoryCommunityHubDegree {
		edges = append(edges, Edge{ID: fmt.Sprint("e", i), Subject: "hub", Object: fmt.Sprintf("n%02d", i), Derivations: []Derivation{{}}})
	}
	for _, c := range detectCommunities([]string{"t"}, edges, map[string]string{}) {
		for _, m := range c.Members {
			if m == "hub" {
				t.Fatalf("实体恰有 %d 条关系，按常量注释应排除，实际仍在社区中，成员 %d 个", len(edges), len(c.Members))
			}
		}
	}
}

// 对照：多一条关系时确实被排除，说明夹具有效、界限在 12 与 13 之间。
func TestR2ConstantsHubDegreeAbove(t *testing.T) {
	var edges []Edge
	for i := range constants.DefaultMemoryCommunityHubDegree + 1 {
		edges = append(edges, Edge{ID: fmt.Sprint("e", i), Subject: "hub", Object: fmt.Sprintf("n%02d", i), Derivations: []Derivation{{}}})
	}
	if cs := detectCommunities([]string{"t"}, edges, map[string]string{}); len(cs) != 0 {
		t.Fatalf("13 条关系时仍有社区：%v", cs)
	}
}
```

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/constants/overlay.json -count=1 -run '^TestR2ConstantsHubDegree' -v ./memory/
```

```text
--- FAIL: TestR2ConstantsHubDegreeBoundary (0.00s)
    实体恰有 12 条关系，按常量注释应排除，实际仍在社区中，成员 13 个
--- PASS: TestR2ConstantsHubDegreeAbove (0.00s)
```

- 修复方向：注释改为 “the relation count above which …”。

### constants-r2-03 三组导出常量的 godoc 是别处的说明

- 严重度：P3；证据级别：已确认（`go doc` 输出）
- 位置：`constants/http.go:31`、`constants/http.go:37`、`constants/a2a.go:3-5`
- 触发条件：用 `go doc` 或 pkg.go.dev 查这些常量。
- 实际与预期：
  - `HTTPSScheme`/`HTTPScheme` 的说明是 “A2AActionByGet is the action name for querying a task.”
  - `HTTPSSchemePort`/`HTTPSchemePort` 的说明是 “getProtByScheme returns the default port for a given scheme, or "80" if the scheme is unrecognized.”，讲的是 `a2a/remote/client.go` 的一个私有函数。
  - `A2AActionBy*` 的说明是整段包文档，没有讲动作含义。
- 不算风格问题的理由：公开 API 文档的内容是错的，不是措辞不佳。
- 复现：

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go doc ./constants HTTPSScheme
GOWORK=off go doc ./constants HTTPSSchemePort
GOWORK=off go doc ./constants A2AActionByGet
```

```text
const (
	HTTPSScheme = "https"
	HTTPScheme  = "http"
)
    A2AActionByGet is the action name for querying a task.

const (
	HTTPSSchemePort = "443"
	HTTPSchemePort  = "80"
)
    getProtByScheme returns the default port for a given scheme, or "80" if the
    scheme is unrecognized.

const (
	A2AActionByGet    = "get"
	A2AActionByCancel = "cancel"
	A2AActionBySend   = "send"
)
    Package constants holds the protocol values, field names and default
    parameters shared across goagent packages. It is a leaf package that imports
    only the standard library.
```

- 修复方向：把 A2A 动作说明移到 `a2a.go`，两组 URL 常量各写自己的说明。

### constants-r2-04 两份 README 的文件表漏列 `a2a.go` 与 `taskspace.go`

- 严重度：P3；证据级别：已复现
- 位置：`constants/README.md:7-25`、`constants/README_CN.md:7-25`
- 触发条件：按 README 查找 A2A 动作名或任务工作区默认值。
- 实际与预期：表中逐一列出了其余 17 个 Go 文件（含 `doc.go`），只缺这两个。
- 复现（`/private/tmp/claude-501/s/907756126884/scratchpad/r2/constants/docs_test.go`）：

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/constants/overlay.json -count=1 -run '^TestR2ConstantsReadmeFileTable$' -v ./constants/
```

```text
README.md 未列出 a2a.go
README.md 未列出 taskspace.go
README_CN.md 未列出 a2a.go
README_CN.md 未列出 taskspace.go
--- FAIL: TestR2ConstantsReadmeFileTable (0.00s)
```

- 修复方向：两份 README 各补两行。

### constants-r2-05 `ContentTypeOctetStream` 与 `HeaderUserAgent` 没有任何引用

- 严重度：P3；证据级别：已复现
- 位置：`constants/http.go:15`、`constants/http.go:22`；对照 `constants/README.md:49`、`constants/README_CN.md:49`
- 触发条件：无运行时影响。
- 实际与预期：README 规定“不预留没有调用方的常量：新增常量须同时有引用”。用 AST 扫描整个仓库（含测试、示例与嵌套模块），223 个常量中只有这两个零引用；`tools/http/api_tool.go:412` 需要 User-Agent 头名时用的是字面量。仓库外的使用者无法排除。
- 复现（`/private/tmp/claude-501/s/907756126884/scratchpad/r2/constants/docs_test.go`）：

```bash
cd /Users/costalong/code/go/src/github.com/kart-io/goagent
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/constants/overlay.json -count=1 -run '^TestR2ConstantsHaveCallers$' -v ./constants/
```

```text
共 223 个常量
../constants/http.go:15:2：ContentTypeOctetStream 无任何引用
../constants/http.go:22:2：HeaderUserAgent 无任何引用
--- FAIL: TestR2ConstantsHaveCallers (0.19s)
```

`docs_test.go` 全文：

```go
package constants

import (
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestR2ConstantsReadmeFileTable(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, readme := range []string{"README.md", "README_CN.md"} {
		b, err := os.ReadFile(readme)
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range files {
			if !strings.HasSuffix(f, "_test.go") && !strings.Contains(string(b), f) {
				t.Errorf("%s 未列出 %s", readme, f)
			}
		}
	}
}

// 统计仓库内（含测试、示例与嵌套模块）对每个导出常量的选择器或包内引用。
func TestR2ConstantsHaveCallers(t *testing.T) {
	names, used := map[string]token.Pos{}, map[string]bool{}
	fset := token.NewFileSet()
	err := filepath.WalkDir("..", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if n := d.Name(); n != ".." && (strings.HasPrefix(n, ".") || n == "vendor" || n == "node_modules") {
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(p, ".go") {
			return nil
		}
		f, err := parser.ParseFile(fset, p, nil, 0)
		if err != nil {
			return nil
		}
		own := filepath.Dir(p) == filepath.Join("..", "constants")
		decl := map[*ast.Ident]bool{}
		if own {
			for _, dd := range f.Decls {
				if g, ok := dd.(*ast.GenDecl); ok && g.Tok == token.CONST {
					for _, s := range g.Specs {
						for _, n := range s.(*ast.ValueSpec).Names {
							decl[n], names[n.Name] = true, n.Pos()
						}
					}
				}
			}
		}
		ast.Inspect(f, func(n ast.Node) bool {
			if s, ok := n.(*ast.SelectorExpr); ok {
				used[s.Sel.Name] = true
			}
			if id, ok := n.(*ast.Ident); ok && own && !decl[id] {
				used[id.Name] = true
			}
			return true
		})
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("共 %d 个常量", len(names))
	for n, pos := range names {
		if !used[n] {
			t.Errorf("%s：%s 无任何引用", fset.Position(pos), n)
		}
	}
}
```

- 修复方向：`HeaderUserAgent` 可让 `api_tool.go` 改用；`ContentTypeOctetStream` 删除属破坏性变更，须按 README 写 `CHANGELOG.md` 并登记 `scripts/apicheck/retired_api.go`，也可保留并注明是公开协议值。

## 存疑

- `constants/llm.go` 的默认模型名（如 `llama2`、`moonshot-v1-8k`、`gpt-4-turbo-preview`、`deepseek-embedding`、`imagen-3.0-generate-002`）是否仍可用：本轮不联网，无法判断。`docs/guides/LLM_PROVIDERS.md` 已写明默认模型只是兜底，生产应显式指定。最短验证：用各家密钥请求 `/models`，核对名字是否存在。

## 已排除

- `DefaultMaxAttempts` 按“总次数”使用：`llm/internal/common/base.go:251` 传 `DefaultMaxAttempts-1` 次重试，与含义一致。
- 暂时性错误退避：`builder/loop_hooks.go:147` 从 500ms 翻倍、封顶 8s，与注释和 README 一致；`MaxModelRetryAfter`、`DefaultInboxWriteTimeout` 的用法也一致。
- `DefaultMaxAgentCalls`、`DefaultMiddlewareCacheCapacity` 没有作为框架默认值生效：`doc.go` 与迁移文档写明这类是旧默认值，留给调用方显式传入。
- `DefaultMemory*` 的上限、相似度、反思阈值（达到 3.0 触发）、重试次数、状态大小：逐一核对 `memory` 使用处，除 constants-r2-02 外一致。
- `MemoryTombstoneRetention` 固定 24 小时而 `RetireGrace` 可配置：两者没有写明约束，也没找到能出错的路径，不报。
- management 的 0 取默认、`DefaultManagementMaxRequestBytes`（1 MiB）、技能与 spill 的限额、`RecallHistoryCacheBytes`（16 MiB）、`DefaultImageTokens`（1500）、`DefaultTimingWindow`、`DefaultTaskspaceLedgerSize`：注释、文档与使用处一致。
- `CalculatorMaxNesting`：覆盖括号、一元负号与 `^`，能防止解析器栈溢出。
- `HTTPSSchemePort`/`HTTPSchemePort` 的端口映射正确，错的只是注释。
- 9 个 Provider、环境变量名、默认地址与默认模型：与 README 和 `docs/guides/LLM_PROVIDERS*.md` 的表一致。
- 字段名、会话事件名、中断原因：没有同一命名空间内的重复值冲突。
- 持久化格式版本号不在本目录，与 README 的规则一致。
- 文档中引用的 `constants.X` 全部存在。

## 移交

- `docs/guides/CONSTANTS_MIGRATION.md:102`、`CONSTANTS_MIGRATION_CN.md:102` 称 `DefaultModelResendAttempts` 会参与持久操作策略校验。实际参与校验的是 `InterruptedModelResends + 1`（`builder/model_call.go:300`），该常量无生产引用。与 constants-r2-01 同源，应一并修正（非独立发现）。

## 与第一轮对比

本节在上文盲审写完后追加，盲审原文未改；对盲审的更正只写在这里。

**对比后的数量**：第一轮 3 条全部成立（P3×3），没有不成立或未定的。本轮经得起核实的新增为 0 条：constants-r2-05 撤回，constants-r2-03、constants-r2-04 是第一轮 constants-03 的拆分。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| constants-01（P3） | constants-r2-01 | 两轮一致（本轮非独立） | 本轮另写测试复现：默认配置下 3 次调用只发 1 次请求。第一轮引用的 `TestInterruptedModelResendsZeroMeansOneSend`、`TestModelResendStopsAtAttemptLimit` 重跑通过。`docs/guides/LLM_PROVIDERS_CN.md:131` 写明默认 0，可定为注释错 |
| constants-02（P3） | constants-r2-02 | 两轮一致 | 两轮各自复现：12 条不排除，13 条排除。第一轮写的位置 `constants/memory.go:54-55` 应为 `:52-53` |
| constants-03（P3），godoc 部分 | constants-r2-03 | 两轮一致 | `go doc` 三组输出与第一轮所列相同 |
| constants-03（P3），README 文件表缺两行 | constants-r2-04 | 两轮一致 | 测试复现，两份 README 都缺 `a2a.go`、`taskspace.go` |
| constants-03（P3），README 第 34 行 | 无 | 第一轮独有·成立 | 本轮漏掉。`errors/` 下没有 `codes.go`、`sentinels.go`、`llm.go`；`CHANGELOG.md` 的 0.68.0 表写明 68 个 `Code*` 与哨兵已移出，`errors/README_CN.md:18` 也说明哨兵已下沉。补充：`constants/doc.go:5-7` 仍说 “Error codes … live in the errors package”，同样过期，应一并改 |
| 已排除项“`HeaderUserAgent` 没有任何引用” | constants-r2-05 | 第二轮新增，核实后**撤回**，不计数 | 零引用属实，但不构成违规：README 的规则约束的是“新增常量”，两个常量都早于该规则；`72881f76` 只删除主模块与全部下游都无引用的常量并保留了它们，`scripts/apicheck` 的测试还把 `ContentTypeOctetStream` 列为“仍保留的常量”。第一轮的排除成立。`HeaderUserAgent` 在下游是否真有引用，本轮没有核实 |

**查重**：`BUG_HUNT_REPORT.md:164`、`:168`、`:441-443` 已收录第一轮三条及移交项；`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md` 与 `doc/项目纪要-costa.md` 中没有相关的推迟或取舍记录。

**第一轮存疑**：第一轮没有存疑项。

**本轮存疑的进展**：`ImagenDefaultModel` 已由 [media.md](media.md) 的对比部分定为成立（media-06，P1，依据官方弃用表），不在此重复计数；其余默认模型名仍存疑。

**移交项**：`CONSTANTS_MIGRATION` 第 102 行两轮一致（本轮非独立），核实成立：`builder/model_call.go:300` 用的是 `InterruptedModelResends + 1`。

## 主会话复核

- 复现测试全部重跑，结果与报告一致；已对读 `constants/execution.go:5-10`、`constants/memory.go:50-55`。
- 同意撤回 r2-05：两个常量无引用不影响行为，且清理时有意保留。
- 统一口径（按第一轮编号）：成立 3 条（P3×3），两轮一致 3（其中 01 因检索泄漏不是独立发现；03 对应 r2-03、r2-04，README 失效文件名部分为盲审漏报），第一轮独有成立 0，否定 0，新增 0。
- 迁移文档第 102 行与 01 同源，随 01 一并更正，不另计。
