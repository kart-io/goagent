# interfaces Bug 审核

范围：`interfaces/` 全部非测试 `.go` 文件（无子目录），10 个文件 1086 行。自基线 `093f5ff1` 起该目录未改动。

## 结论

> 主会话复核（12-28-2026 22:38:08）：2 条均已重跑复现并对照源码，成立，定级不变。移交 `tools` 的 1 条已重跑复现，补记为 `tools-12`。

P0 0 条、P1 0 条、P2 0 条、P3 2 条，均已复现。另移交 `tools` 1 条，建议 P2。

1. `interfaces-01`：`ToolMetadata.Remote` 的 godoc 称未经宿主确认时“低于 DangerHigh”的自报等级会被清除，实际只清除 `low`，自报 `medium` 被采信。它在 `tools` 侧的后果是绕过 `MaxRiskLevel=medium`，见“移交”。
2. `interfaces-02`：`Document.Clone` 自称深拷贝，嵌套的 `Metadata` 值仍与原文档共用。

身份与权限部分（`Narrow`、`BindAuthority`）未发现放宽路径，小范围穷举 9920 次比较全部通过，见“已排除”。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `interfaces/authority.go` | 381 | 是 | 无 |
| `interfaces/cache.go` | 54 | 是 | 无 |
| `interfaces/clock.go` | 18 | 是 | 无 |
| `interfaces/doc.go` | 14 | 是 | 无 |
| `interfaces/long_term_memory.go` | 78 | 是 | 无 |
| `interfaces/retrieval.go` | 26 | 是 | 无 |
| `interfaces/retrieval_source.go` | 10 | 是 | 无 |
| `interfaces/store.go` | 168 | 是 | interfaces-02 |
| `interfaces/token.go` | 53 | 是 | 无 |
| `interfaces/tool.go` | 284 | 是 | interfaces-01 |

## 发现

### interfaces-01 godoc 称自报的中危等级会被清除，实际被采信

- 严重度：P3（只计契约文字；执行侧后果移交 `tools`，不在此重复计数）
- 证据级别：已复现
- 位置：`interfaces/tool.go:64-66`
- 触发条件：本地工具自报 `Danger: medium`，宿主没有登记 `MetadataOverride`。
- 预期：godoc 写明没有覆盖项时“a Danger below DangerHigh is cleared”，即 `low` 与 `medium` 都清除。`tools/dispatcher.go:136` 的 `MetadataOverride` godoc 说法相同。
- 实际：`governedMetadata` 只清除 `DangerLow`（`tools/dispatcher.go:341`），`medium` 原样生效。`CHANGELOG.md:255` 与 `tools/metadata_trust_test.go:60` 表明保留中危是当时有意的实现，因此两处 godoc 与它们矛盾。
- 证据：附录 `TestIfaceHuntSelfReportedMedium`。
- 修复方向：先定 `tools` 侧行为（见移交）。若改为清除 `medium`，godoc 不用动；若保留，两处 godoc 改为只清除 `DangerLow`。

### interfaces-02 `Document.Clone` 不是深拷贝

- 严重度：P3
- 证据级别：已复现
- 位置：`interfaces/store.go:106-123`
- 触发条件：`Metadata` 含切片或 map。字段文档自己列出的常见键 `tags`（`store.go:84`）就常是切片。
- 预期：godoc 写明“creates a deep copy”，修改副本不影响原文档。
- 实际：只复制 `Metadata` 顶层，嵌套的切片与 map 共用底层数据。
- 影响：本仓库没有生产调用者。同级仓库 `goagent-contrib` 的 `MemoryVectorStore` 用它隔离库内文档与返回值（`retrieval/retrieval_memory_store.go:182,290`），调用方就地修改返回文档的嵌套元数据会改到库内数据；并发时还可能形成竞态。后两句是读码推断，没有运行 contrib 测试。
- 证据：附录 `TestIfaceHuntCloneNested`。
- 修复方向：递归复制 `map[string]any`、`[]any`、`[]string` 等常见 JSON 形状；或把 godoc 改为只复制 `Metadata` 顶层。

## 存疑

无。

## 已排除

| 怀疑 | 排除理由 |
|---|---|
| `Narrow` 交集为空变成“全部允许” | 交集为空时保留原列表并全部拒绝（`authority.go:113-124`）；穷举 `nil`、空切片、含空名、重复名的允许与拒绝列表，结果恒等于两侧权限的交集 |
| 重新绑定放宽工具、风险或过期 | 穷举中凡 `BindAuthority` 接受的子作用域都不宽于父级，`Narrow` 的结果也都能绑定。三个维度分别穷举，代码中它们互不影响 |
| 未知风险等级（`bogus`、大小写不同的 `HIGH`）放宽上限 | `AllowsDanger` 对未知上限与未知等级都拒绝，`stricterDanger` 保留未知值 |
| 过期时刻边界 | 唯一的执行点用 `now >= expires` 判过期（`tools/dispatcher_admission.go:216`），与 `earlierUnix`、`scopeWithin` 把非正数当“无过期”的口径一致 |
| `ExpiresAtUnix` 为负数时不过期 | 全仓统一按非正数为未设置；父级有过期时，子级负值会被拒绝，已有测试 |
| 资源键冲突时子作用域得到父级的值 | `Narrow` 的 godoc 与测试写明保留父级值，不会超出父级 |
| 资源键空值可被删除或填充 | 空值等于未约束，与 writeback 的判断一致（`tools/writeback.go:289`），已有测试 |
| 委派链截断、改写，或切片别名造成兄弟委派互相覆盖 | `principalWithin` 要求父链为前缀；`Delegate` 先克隆再追加 |
| 绑定后修改原切片或读出的副本影响权限 | 绑定与读取两侧都克隆 |
| `BindAuthority` 失败返回 nil ctx，与“leaves ctx unchanged”不符 | 传入的 ctx 确实不变；返回 nil 有测试固定，不会带着放宽的权限继续 |
| 设了 `Authority` 但 Principal 无效时被静默忽略 | `execution.NewScope` 在构造时拒绝（`execution/scope.go:97`） |
| `DescribeTool` 遇到带类型的 nil 指针可能 panic | godoc 只承诺 `tool` 为 nil；Dispatcher 用 `nilTool` 另行拦截 |
| `HydrateRecall` 回放时已无可用条目仍返回非空摘要，与“empty when no refs were adopted”不符 | 摘要按日志记录的采用引用计算，供意图占位与污点保持稳定，`builder/memory_recall.go:83` 写明是有意设计 |
| `TokenUsage.Add` 溢出或漏字段 | 六个字段齐全；预算与管理侧累加另有带溢出检查的实现，不用此方法 |

## 移交

- `tools`（建议 P2，已复现）：未经宿主确认的自报 `medium` 能通过 `MaxRiskLevel=medium`。
  - 位置：`tools/dispatcher.go:339-343`、`tools/dispatcher_admission.go:222-229`。
  - 路径：`NewDispatcher` 用 `governedMetadata` 合并元数据，只清除自报 `low`；`Dispatcher.Invoke` → `authorize` → `checkAuthorityScope` 对空等级按高危裁决，对保留下来的 `medium` 直接放行。
  - 实际：同一个未登记的非只读工具，不声明等级或自报 `low` 时被拒绝，自报 `medium` 时执行。
  - 预期：两处 godoc 称该值会被清除；清除后按高危裁决，应拒绝。`CHANGELOG.md:159`（G-06）也写明未登记等级的非只读工具不再通过 `low/medium` 上限。
  - 成因：`governedMetadata` 的前提是“未声明按低危处理，所以只有自报低危是放宽声明”（`dispatcher.go:340`）。G-06 把设了上限时的空值改按高危裁决后，自报 `medium` 也成了放宽声明，这里没有跟着改。
  - 需先拍板：保留中危有 CHANGELOG 与测试记录（`tools/metadata_trust_test.go:60`），改为清除属于行为收紧。
  - 裸工具的 `bareMetadata` 复用同一函数（`tools/ungoverned.go:58`），读码看同样受影响，未单独复现。

## 附录：复现代码与输出

草稿目录：`/private/tmp/claude-501/s/187260844782/scratchpad/interfaces/`。

```
go test -overlay=<草稿目录>/o.json -run '^TestIfaceHunt' -v ./interfaces/ ./tools/
```

注入 `interfaces/iface_hunt_test.go`（含上述穷举测试 `TestIfaceHuntNarrowExhaustive`）：

```go
package interfaces

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestIfaceHuntCloneNested(t *testing.T) {
	orig := &Document{ID: "合同-1", Metadata: map[string]any{
		"tags": []string{"公开"}, "acl": map[string]any{"部门": "法务"}}}
	c := orig.Clone()
	c.Metadata["tags"].([]string)[0] = "机密"
	c.Metadata["acl"].(map[string]any)["部门"] = "市场"
	t.Logf("原文档 Metadata = %v", orig.Metadata)
	if orig.Metadata["tags"].([]string)[0] != "公开" || orig.Metadata["acl"].(map[string]any)["部门"] != "法务" {
		t.Fatal("修改 Clone 结果改变了原文档")
	}
}

// 穷举小范围作用域：收窄结果不宽于任一输入；通过重新绑定的子作用域不宽于父级。
func TestIfaceHuntNarrowExhaustive(t *testing.T) {
	lists := [][]string{nil, {}, {""}, {"a"}, {"b"}, {"a", "b"}, {"a", "", "a"}}
	risks := []DangerLevel{"", DangerLow, DangerMedium, DangerCritical, "bogus", "HIGH"}
	exps := []int64{-1, 0, 1, 2}
	var tools []AuthorityScope
	for _, a := range lists {
		for _, d := range lists {
			tools = append(tools, AuthorityScope{AllowedTools: a, DeniedTools: d})
		}
	}
	bg, p := context.Background(), Principal{Subject: "张三"}
	bind := func(parent, child AuthorityScope) error {
		ctx, err := BindAuthority(bg, p, parent)
		require.NoError(t, err)
		_, err = BindAuthority(ctx, p, child)
		return err
	}
	names := []string{"", "a", "b", "c"}
	n := 0
	for _, x := range tools {
		for _, y := range tools {
			z := x.Narrow(y)
			require.NoError(t, bind(x, z), "%+v %+v", x, y)
			ok := bind(x, y) == nil
			for _, name := range names {
				n++
				require.Equal(t, x.AllowsTool(name) && y.AllowsTool(name), z.AllowsTool(name), "%+v %+v %q", x, y, name)
				if ok && y.AllowsTool(name) {
					require.True(t, x.AllowsTool(name), "%+v %+v %q", x, y, name)
				}
			}
		}
	}
	for _, a := range risks {
		for _, b := range risks {
			x, y := AuthorityScope{MaxRiskLevel: a}, AuthorityScope{MaxRiskLevel: b}
			z := x.Narrow(y)
			require.NoError(t, bind(x, z))
			ok := bind(x, y) == nil
			for _, l := range append(risks, DangerHigh) {
				n++
				require.Equal(t, x.AllowsDanger(l) && y.AllowsDanger(l), z.AllowsDanger(l), "%q %q %q", a, b, l)
				if ok && y.AllowsDanger(l) {
					require.True(t, x.AllowsDanger(l))
				}
			}
		}
	}
	live := func(e, now int64) bool { return !(e > 0 && now >= e) } // 与 checkAuthorityScope 相同
	for _, a := range exps {
		for _, b := range exps {
			x, y := AuthorityScope{ExpiresAtUnix: a}, AuthorityScope{ExpiresAtUnix: b}
			z := x.Narrow(y)
			require.NoError(t, bind(x, z))
			ok := bind(x, y) == nil
			for now := int64(0); now < 4; now++ {
				n++
				require.Equal(t, live(a, now) && live(b, now), live(z.ExpiresAtUnix, now))
				if ok && live(b, now) {
					require.True(t, live(a, now))
				}
			}
		}
	}
	t.Logf("比较 %d 次", n)
}
```

注入 `tools/iface_hunt_test.go`：

```go
package tools

import (
	"context"
	"testing"

	"github.com/kart-io/goagent/interfaces"
)

type ifaceHuntTool struct {
	interfaces.Tool
	danger interfaces.DangerLevel
}

func (t ifaceHuntTool) Descriptor() interfaces.ToolMetadata {
	return interfaces.ToolMetadata{Danger: t.danger}
}

func TestIfaceHuntSelfReportedMedium(t *testing.T) {
	for _, danger := range []interfaces.DangerLevel{"", interfaces.DangerLow, interfaces.DangerMedium} {
		t.Run("自报="+string(danger), func(t *testing.T) {
			ran := 0
			reg := NewRegistry()
			if err := reg.Register(ifaceHuntTool{NewBaseTool("delete_all", "清空订单", `{"type":"object"}`, func(context.Context, *interfaces.ToolInput) (*interfaces.ToolOutput, error) {
				ran++
				return &interfaces.ToolOutput{Success: true, Result: "已清空"}, nil
			}), danger}); err != nil {
				t.Fatal(err)
			}
			d, err := NewDispatcher(reg, DispatchConfig{})
			if err != nil {
				t.Fatal(err)
			}
			ctx, err := interfaces.BindAuthority(context.Background(), interfaces.Principal{Subject: "张三"}, interfaces.AuthorityScope{MaxRiskLevel: interfaces.DangerMedium})
			if err != nil {
				t.Fatal(err)
			}
			_, err = d.Invoke(ctx, ToolRequest{Name: "delete_all", Input: &interfaces.ToolInput{Args: map[string]any{}}})
			t.Logf("执行次数=%d err=%v", ran, err)
			if ran != 0 {
				t.Fatal("未经宿主确认的自报中危通过了 MaxRiskLevel=medium")
			}
		})
	}
}
```

输出：

```
=== RUN   TestIfaceHuntCloneNested
    iface_hunt_test.go:16: 原文档 Metadata = map[acl:map[部门:市场] tags:[机密]]
    iface_hunt_test.go:18: 修改 Clone 结果改变了原文档
--- FAIL: TestIfaceHuntCloneNested (0.00s)
=== RUN   TestIfaceHuntNarrowExhaustive
    iface_hunt_test.go:87: 比较 9920 次
--- PASS: TestIfaceHuntNarrowExhaustive (0.00s)
=== RUN   TestIfaceHuntSelfReportedMedium/自报=
    iface_hunt_test.go:39: 执行次数=0 err=工具 "delete_all" 被授权作用域拒绝：工具 "delete_all" 风险等级 "high" 超出授权上限 "medium"
=== RUN   TestIfaceHuntSelfReportedMedium/自报=low
    iface_hunt_test.go:39: 执行次数=0 err=工具 "delete_all" 被授权作用域拒绝：工具 "delete_all" 风险等级 "high" 超出授权上限 "medium"
=== RUN   TestIfaceHuntSelfReportedMedium/自报=medium
    iface_hunt_test.go:39: 执行次数=1 err=<nil>
    iface_hunt_test.go:41: 未经宿主确认的自报中危通过了 MaxRiskLevel=medium
--- FAIL: TestIfaceHuntSelfReportedMedium (0.00s)
```
