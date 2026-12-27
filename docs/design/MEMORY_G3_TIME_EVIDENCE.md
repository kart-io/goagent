# 长期记忆 G3：事件时间与带极性的证据

日期：2026-12-11；状态：第 7 版，六轮独立复审后定稿；G3a、G3b、G3d 已实施（见第 11 节与 CHANGELOG），RRF 名次融合（原 G3c）仍待基线数据。设计基线 `7dcc6112`（v0.68.0）。

本文来自对外部方案《GoAgent 记忆升级方案：吸收 Hindsight 的认知能力》的复审。外部方案只读了远程源码，本文的现状描述以本地代码为准。G1 存储原语见 [G1 存储](MEMORY_G1_STORAGE.md)，派生与级联见 [G2 派生](MEMORY_G2_DERIVATION.md)，删除治理见 [删除优先](MEMORY_GOVERNANCE.md)。

修订经过：
- 第 1 版经独立复审，72 分：1 项阻断、约 15 项重要。逐条处理见 9.1 节。
- 第 2 版的主要变化：
  - 按记录类型定义事件时间的回落规则，持续状态回落为无终点区间。
  - 写清每条写入路径上的事件时间赋值。
  - 给出时间过滤下向量候选数的处理。
  - G3d 补上依赖引用的存在性校验和级联改动清单。
  - G3d 之后禁止回滚（owner 2026-12-11 决定，不升状态版本号）。
  - RRF 和 observation 的巩固流程移出本文。
- 第 2 版经另一位独立复审，78 分：1 项阻断（G3d 引用校验的位置）、5 项重要。逐条处理见 9.2 节。
- 第 3 版的主要变化：
  - 引用校验只放在 `Remember` 入口，Worker 与反思沿用各自已有的版本比对。
  - 事件时间赋值表按 `applyDecisions` 的分支重写，补上否定、合并进计划记录、工具替换。
  - 事件时间保留对话时区，不再转成 UTC；召回块与检索工具展示事件时间。
  - 级联清单补上 `normalize`，整理阶段单独限定可接受的记录类型。
- 第 3 版经第三位独立复审，84 分：无阻断、4 项重要。逐条处理见 9.3 节。
- 第 4 版的主要变化：
  - 只有起点的事件时间，对 fact、skill 表示持续至今，不再一律当作时间点。
  - 继承事件时间时取目标回落后的起点，不照抄零值。
  - 擦除记录时清掉事件时间。
  - `Remember` 先判 ID 是否已存在，再校验引用。
- 第 4 版经第四位独立复审，84 分：1 项阻断（工具替换换类型时继承来的事件时间变义）、3 项重要。逐条处理见 9.4 节。
- 第 5 版的主要变化：
  - 存下来的区间不再依赖记录类型解释：没有终点一律表示持续至今，时间点写成终点等于起点。
  - 类型只在两处起作用：外部输入缺终点时怎么补，以及整体未知时怎么回落。两处查同一张表。
  - 继承事件时间时先把被继承记录的区间展开成明确值，再原样写入新记录。
  - 擦除的清空动作收进 `Record.erase()`。
- 第 5 版经第五位独立复审，88 分：无阻断、3 项重要。逐条处理见 9.5 节。
- 第 6 版的主要变化：
  - 工具替换只继承被取代记录明确写过的事件时间，不继承回落出来的起点。
  - 反思求并集时，没有终点的依据按它的起点计，反思的区间总是有界。
  - 抽取解析自己按文本粒度补终点，不与 `Remember` 的补全混在一起讲。
- 第 6 版经第六位独立复审，88 到 90 分：无阻断、3 项重要（都是措辞与测试写法）。逐条处理见 9.6 节。
- 第 7 版的主要变化：
  - 合并更新与工具替换一样，只继承明确写过的事件时间（owner 2026-12-11 决定）。
  - 写明工具替换只能换成 fact、skill，换成 episode 只有包内调用到得了。
  - 改正"`Text` 为空"的说法：条件是查询取不出二元组。

## 1. 范围

本文包含三个单元：
- **G3a**：事件时间字段与按时间过滤召回。
- **G3b**：Worker 抽取事件时间。
- **G3d**：带极性的证据与 `KindObservation` 的数据模型、写入校验和级联。不含巩固流程。

移出本文、各自另写设计的：
- **RRF 名次融合（原 G3c）**：先用 `scripts/memeval` 跑出现有排序的基线，有数据后再定。
- **observation 巩固流程**：触发时机、聚类、提示词、同源证据去重。依赖 G3a、G3b 的评测结果。

不做：
- Reflect Agent、Mental Model、Page、Cross-Encoder、token 计数器、数值置信度，见第 10 节。
- 兼容入口、feature flag、新旧双读、旧数据回填。

## 2. 现状（以代码为准）

### 2.1 记录上已有两个时间

| 字段 | Worker 抽取 | 手动 `Remember` | 反思 | 含义 |
|---|---|---|---|---|
| `ValidFrom` | 会话事件的 Time `p.at`（`memory/worker.go:560`） | 调用方给出，缺省等于 `CreatedAt`（`memory/memory.go:277`） | 未设，等于 `CreatedAt`（`memory/worker.go:855`） | 说这句话的时间 |
| `CreatedAt` | 处理时间 `now`（`memory/worker.go:560`） | 调用方给出，缺省 `m.now()`（`memory/memory.go:274`） | 反思提交时间 | 系统获知的时间 |

"获知时间"已经存在，就是 `CreatedAt`。缺的是对话里提到的事情发生在什么时候：用户今天说"去年三月换了工作"，`ValidFrom` 是今天，事件是去年三月。抽取提示只要求把相对时间换算成日期写进正文（`memory/worker.go:264`），日期没有结构化保存。

### 2.2 召回

`rankState`（`memory/recall_index.go:258`）先按有效性与 `Kinds` 过滤，再打分：

```
rel   = max(向量相似度, 查询 bigram 命中率)
score = W.Relevance·rel + W.Recency·recency(lastUsed) + W.Importance·Importance
```

- bigram 候选来自倒排索引，覆盖全部记录。向量候选来自 `Index.Search`，取 `recallK*4` 条（`memory/indexing.go:200`），`Index` 接口没有过滤参数（`memory/index.go:27`）。
- 查询取不出二元组时（`Text` 为空或只有一个字，`memory/recall_index.go:264`）不走候选，逐条打分。
- 只有 `Recall(ctx, Query)`（`memory/memory.go:516`）接收 `Query`。`Snapshot`、`RecallBlock`、`Retrieve` 只接收查询文本（`memory/recall.go:204`、`:422`、`:429`），整理阶段的相似检索构造自己的 `Query`（`memory/worker.go:343`）。

### 2.3 派生依赖与级联

- `MergedFrom`、`ReflectedFrom` 是带版本的 `[]RecordRef`。`RecordRef` 只有 `ID`、`Incarnation`、`ContentRev`，没有命名空间（`memory/graph.go:42`）；state 按命名空间分开，引用只能指向同一命名空间内的记录。
- `depIndex`（`memory/cascade.go:489`）从这两个字段反查依赖方。
- `cascadeRecords`（`memory/cascade.go:148-195`）：
  - 选出派生记录的条件是 `len(MergedFrom)+len(ReflectedFrom) > 0`，并对两个字段检查 `dirty.hasRef`（`:165-166`）。
  - 依据被擦除：派生正文清空并擦除，原因 underived（`:172`）。
  - 反思的依据被回退：反思失效，原因 underived（`:182`）。
  - 派生由有效变为无效：`resetReflected` 复位其余依据情景的 `Reflected`（`:190`）。
- `erasedRef`、`rewoundRef` 在 `t.Records.m` 中找不到引用时返回 false。**现有代码不校验引用是否存在**，悬空引用永远不会触发级联。`Remember` 对调用方传入的 `MergedFrom`、`ReflectedFrom` 也不校验。

## 3. 总体结构

```mermaid
flowchart TD
    S[会话日志] -->|Worker 抽取| R["Record<br/>ValidFrom 说话时间<br/>CreatedAt 获知时间<br/>Occurred 事件时间（G3a）"]
    R -->|MergedFrom| R
    R -->|ReflectedFrom| F[reflection]
    R -->|"Evidence 带极性（G3d）"| O["observation（G3d）"]
    V[写入校验：引用须存在且版本一致（G3d）] -.-> F
    V -.-> O
    D[depIndex] -.反查.-> F
    D -.反查.-> O
    C[cascadeRecords] -->|擦除 / 回退| F
    C -->|擦除 / 回退| O
    Q["Query.Time（G3a）"] --> RS[rankState 过滤后打分]
    R --> RS
```

## 4. G3a：事件时间与时间过滤

### 4.1 数据模型

```go
// Interval 是闭区间 [From, To]。From 为零表示未知，此时 To 也须为零。
// From 非零而 To 为零表示从 From 起持续至今；时间点写成 To 等于 From。
type Interval struct {
	From time.Time `json:"from,omitzero"`
	To   time.Time `json:"to,omitzero"`
}

type Record struct {
	// ...
	// Occurred 是内容所述事情发生的时间；零值表示未知，按 4.2 的规则回落。
	Occurred Interval `json:"occurred,omitzero"`
}
```

- 取闭区间：日期粒度的结束日按当天最后一刻存，"2025 年"存为 `[2025-01-01 00:00, 2025-12-31 23:59:59.999999999]`。反思按依据情景求并集时，两端都是实际时间点，闭区间不需要再补一纳秒。
- 不加精度和时区字段。精度由区间宽度表达；时间保留写入时的时区，与 `ValidFrom` 的做法相同，比较按时刻进行。日期在哪个时区解析就在哪个时区展示，转成 UTC 会让东八区的"3 月 1 日"显示成 2 月 28 日。
- `validate()` 增加：`From` 为零时 `To` 须为零；`To` 非零时 `To >= From`。
- `Interval` 加 `IsZero()`（`From` 为零），`omitzero` 与 `span` 都用它。
- `recordKind.clone` 不需要改（值类型）；`size` 加两个时间的固定长度。
- Worker 提交不经过 `validate()`（`memory/worker.go:628` 直接 `createRecord`），区间合法由第 5 节的解析函数保证。
- **擦除时清零**：事件时间是从正文里抽出来的内容，要随正文一起擦掉。清空正文、关键词、实体的语句现在有三处：Forget（`memory/memory.go:686`）、级联擦除（`memory/cascade.go:178`）、旧数据导入（`memory/migrate.go:225`）。三处改为调用同一个 `Record.erase()`，它清空这三个字段和 `Occurred`，以后新增从正文派生的字段只改这一处。版本号与擦除标记的处理留在各调用点（Forget 与级联擦除把 `ContentRev` 加一并 `MarkErasure`，旧数据导入把版本设为 1）；旧数据导入的记录没有 `Occurred`，清零对它不起作用。依赖引用（`MergedFrom`、`ReflectedFrom`、G3d 的 `Evidence`）不是正文内容，擦除时保留，级联反查还要用。

存下来的非零区间自己说明含义，读它不需要知道记录类型。类型只在下面两个函数里起作用，两者查同一张表：

```go
// ongoing 标出没有终点时按持续至今处理的类型；其余类型按时间点处理。kinds 中每个类型都要有一行。
var ongoing = map[Kind]bool{KindFact: true, KindSkill: true, KindEpisode: false, KindReflection: false}

// normalizeOccurred 补全外部输入的区间：类型按时间点处理而 To 为零时，To 取 From。
func normalizeOccurred(k Kind, iv Interval) Interval

// occurred 返回记录的明确区间：Occurred 非零时原样返回，为零时是 normalizeOccurred(r.Kind, Interval{From: r.ValidFrom})。
func (r Record) occurred() Interval
```

- `normalizeOccurred` 在两处调用：`prepare` 与 `Update` 的 `Patch.Occurred`。在 `prepare` 里它排在补 `Kind` 默认值（`memory/memory.go:271-273`）之后、`validate()` 之前。经过 `prepare` 的有 `Remember` 和反思提交（`derive`，`memory/worker.go:737`）；反思写入的区间总是有界（4.3），补全对它不起作用。Worker 整理与失败教训直接 `createRecord`，不经过 `prepare`。调用方给 episode 只填起点，存下来是那一刻的时间点；要表达持续的 fact，只填起点即可。
- 抽取解析不调用它，自己补终点（第 5 节）。两处结果不同：`Remember` 收到的是时间值，已经看不出调用方只知道日期，只能把终点取成起点；解析拿到的是文本，只有日期时能补成当天的整天区间。调用方只知道 episode 发生在哪一天时，应自己传整天区间，这一点写进 `Record.Occurred` 的 godoc。
- 继承不经过 `normalizeOccurred`，写入的是已经明确的区间（4.3）。所以 episode 上也可能存有没有终点的区间，它就表示持续至今。这种记录现在只有包内直接调用 `remember(..., replaces)` 把只有起点的 fact 换成 episode 才会产生：`memory_replace` 的 `kind` 只允许 fact、skill（`memory/tools.go:98`）。对这样的记录用 `Patch.Occurred` 只给起点，会被补成时间点，这一点写进 `Patch.Occurred` 的 godoc。
- G3d 加入 `KindObservation` 时在表里加一行 `true`：observation 是巩固出的持续结论，与 fact 相同。巩固流程自己写入明确区间，这一行只影响手动写入且未给时间的 observation。

### 4.2 事件区间的回落

时间过滤使用记录的事件区间 `span(r)`，它由 `r.occurred()` 得出：起点是 `From`，终点是 `To`，`To` 为零时终点为 `+∞`。

`Occurred` 整体为零（未知）时按类型回落，这是读取时唯一看类型的地方：

| 类型 | 回落区间 | 理由 |
|---|---|---|
| `episode`、`reflection` | `[ValidFrom, ValidFrom]` | 情景就是那一刻发生的事。反思在提交时写入明确区间（4.3），零值只出现在失败教训上，教训产生于那一刻 |
| `fact`、`skill` | `[ValidFrom, +∞)` | 持续状态与做法从说起时一直成立，"住在上海"应能被之后的"去年住哪"命中，直到被取代 |
| `observation`（G3d） | `[ValidFrom, +∞)` | 持续结论，与 fact 相同 |

一次性的事实（"去年三月换了工作"）若只给了起点，会被当作从那时起持续成立，之后的任何时间窗口都会命中它；要表达时间点，把终点写成与起点相同。这一点写进 `Query.Time` 的 godoc，评测时单独统计（8.2）。

`+∞` 只在计算中出现，不存入记录。已失效记录不参与召回，所以被取代的事实不会因为无终点区间而命中。

### 4.3 各写入路径的赋值

| 路径 | 位置 | `Occurred` |
|---|---|---|
| Worker 新增（`opAdd`） | `record()`，`memory/worker.go:556` | G3a 为零；G3b 取候选给出的值 |
| 复核不通过降级为新增 | `record(d, d.c.Content)`，`:576` | 只用候选自己的值，不继承目标 |
| 合并更新已有记录（`opUpdate`） | `:599` 分支，与继承 `Pinned` 同处 | 候选给出时间就用候选的；没给就照抄**提交时**目标 `t.Records.m[d.target]` 的 `Occurred`：非零带走，为零保持零，新记录按自己的 `ValidFrom` 回落。不取 `occurred()`，理由见表后。只继承目标，不看其余展示记录 |
| 合并进本任务的计划记录（`opUpdate`，`planned >= 0`） | `:593` 分支 | 候选给出时间就替换计划记录的值；没给保持计划记录原值；若计划记录是持续类型（`fact`/`skill`）且已无终点，候选给出的有终点区间不覆盖它 |
| 否定旧记忆（`opInvalidate`，两个分支） | `:606`、`:619` | 只用候选自己的值。否定是一条新陈述，不继承被否定记录的时间 |
| 已包含（`opNoop`） | — | 不产生记录 |
| `mergeInto` | `memory/worker.go:668` | 不改。它只合并 `MergedFrom` 与来源 |
| 反思 | `reflect()`，`:855` | 依据情景 `occurred()` 的并集，原样写入：`From` 取最小，`To` 取最大；没有终点的依据按它的起点计入。反思的区间因此总是有界，不会因为一条没有终点的情景而命中之后的所有窗口 |
| 失败教训 | `:799` 的决定 | 零值，按 4.2 回落到 `ValidFrom` |
| `Remember` | `prepare`，`memory/memory.go:266` | 调用方给出，先 `normalizeOccurred` 再校验（4.1） |
| 工具写入 `memory_save` | `saveFromArgs`，`memory/tools.go:127` | 零值。工具本单元不加时间参数 |
| 工具替换 `memory_replace` | `remember(..., replaces)` 的 `write`，`memory/memory.go:326` 起，与继承 `Pinned` 同处 | 新记录的 `Occurred` 为零时照抄被取代记录的 `Occurred`：非零就带走，否则模型每替换一次就丢一次事件时间；为零就保持零。新旧记录的类型可以不同（`write` 不比较）：工具的 `kind` 只允许 fact、skill（`memory/tools.go:98`），所以工具能做到的是 episode、reflection 换成 fact、skill，或 fact 与 skill 互换；换成 episode 只有包内调用到得了。明确的区间不依赖类型，照抄后含义不变 |
| `Update` | `Patch` 新增 `Occurred *Interval` | 给出时先按记录的类型 `normalizeOccurred` 再替换；只增 `Revision`，不增 `ContentRev`（正文没变，向量不重建）。召回行带事件时间（4.4），所以已被引用的记录在 `Hydrate`（`memory/recall.go:359`、`:375`）时文本会跟着变，与改 `Pinned` 会改标签是同一种情况。已有反思的 `Occurred` 不随依据情景的修改重算 |
| Rewind 恢复旧记录 | `memory/memory.go:734-745` | 旧记录原值不变 |

`record()` 只负责把候选的值写进新记录，继承写在各自的分支里。Worker 的合并更新只在同类型记录之间发生（相似检索限定 `Kinds`，`memory/worker.go:343`；计划内比对跳过不同类型，`:437`），换类型的继承只出现在替换上。

合并更新与替换都只照抄明确的 `Occurred`，不取 `occurred()`。两者都可能是纠错，也可能是状态变了（"住上海"换成"住北京"；整理提示把 update 定义为"补充或更新"，`memory/worker.go:274-277`）。回落出来的起点只是旧记录被说起的时间，带给新记录等于说"住北京"从那时起就成立。代价是：没有事件时间的旧 fact 被补充或替换后，新记录的起点是补充那一刻，早于它的时间窗口不再命中这件事。G3b 之后新抽取的记录带明确时间，受影响的只有没带时间的记录。

### 4.4 展示

模型要看得到事件时间，时间过滤命中的记录才用得上。

- 召回行（`recordItem`，`memory/recall.go:177`）：`Occurred` 非零时在说话时间后加一段，如 `- [fact <id> 2026-12-11 10:00:00 事件 2025-03-01~2025-03-31] …`；终点等于起点、或两端落在同一天的整天区间只写一个值，没有终点写成 `2025-03-01~`。写法只看区间，不看类型。零值不加，现有记录的召回行不变。
- 检索工具结果（`searchItem`，`memory/tools.go:146`）：`Occurred` 非零时加 `occurred` 字段，格式同上。
- 格式：起点在 00:00:00、终点为零或某天最后一刻时写日期，否则写到分钟。用记录自带的时区。
- `checkRecallable`（`memory/tools.go:152`）按带最长事件时间段的行估算，工具写入的正文上限因此减少一个固定长度。替换时继承来的事件时间在估算时还不知道，所以按最长算。

### 4.5 查询

```go
type TimeBasis string

const (
	ByOccurred TimeBasis = "occurred" // 按 span(r)
	ByLearned  TimeBasis = "learned"  // 按 CreatedAt
)

// TimeFilter 选出事件区间与 [From, To] 相交的记录；From 为零表示不设下界，To 为零表示不设上界，两者不能都为零。
type TimeFilter struct {
	Basis TimeBasis
	From  time.Time
	To    time.Time
}

type Query struct {
	Text  string
	K     int
	Kinds []Kind
	Time  *TimeFilter
}
```

- 过滤放在 `rankState` 的 `score` 里，与有效性、`Kinds` 同一处，在打分之前。
- `Basis` 非法、上下界都为零、`From > To` 时 `Recall` 返回 `KindInvalidInput`。
- **向量候选数**：`Index.Search` 不能过滤，时间窗口窄时 `recallK*4` 条候选可能大多落在窗口外。有 `Time` 时改取 `recallK*16` 条。bigram 候选覆盖全部记录，不受影响；向量命中而 bigram 不命中的记录仍可能漏掉，这一点写进 `Query.Time` 的 godoc。不为此给 `Index` 接口加过滤参数：它由宿主实现，加参数等于要求所有实现支持时间元数据。
- 只给 `Time` 不给 `Text` 时逐条打分，与现在查询取不出二元组时的行为相同，代价随记录数线性增长。
- `Snapshot`、`RecallBlock`、`Retrieve`、整理检索不带时间过滤，行为不变。记忆工具（`memory/tools.go:22-26`）本单元不加时间参数，查询和写入都不加，有评测数据后再定。

## 5. G3b：抽取事件时间

- `candidate` 增加 `occurred_from`、`occurred_to`，格式 `2006-01-02` 或 `2006-01-02 15:04`。
- 提示要求：只在对话明确给出、或可由对话时间换算时填写；fact、skill 是持续状态时只填开始，是一次性的事时把结束填成与开始相同；episode 只填开始即可；不确定就不填。抽取提示只让模型产出 fact、episode、skill（`memory/worker.go:262`），但候选过滤按全部类型放行（`:335`），模型自行输出的 reflection 也会写入，下面的规则对它同样适用。
- 解析函数产出完整区间或零值，不经过 `normalizeOccurred`。缺 `occurred_to` 时查 4.1 的 `ongoing` 表：fact、skill 保持没有终点；episode、reflection 由解析函数补终点，`occurred_from` 只有日期补成当天最后一刻，带时分取与起点相同。
- fact、skill 的 `occurred_to` 只在与 `occurred_from` 同一天时保留，跨天的终点丢弃、按没有终点处理。评测里模型常给持续状态填上所在那一周的起止（11.1），合并后的长记录会被那一周以外的窗口排除；真正有起止的状态因此只留下起点，结束要靠后续的否定或更新表达。episode、reflection 的终点照常保留。
- 解析用 `p.at.Location()`，不转 UTC。`p.at` 是会话事件的 `Time`（`turnTime`，`memory/worker.go:883`），提示里展示给模型的对话时间就是它（`:241`），模型按它换算相对时间，解析用同一时区才对得上。宿主写事件时用什么时区，日期就按什么时区解释。只有日期的 `occurred_to` 存为当天最后一刻，所以起止写同一个日期得到的是当天的整天区间。
- 解析失败、非字符串类型（`null` 视作未填）、只有 `to` 没有 `from`、`to` 早于 `from`：该候选的 `Occurred` 置零，候选照常写入。解析函数因此只产出合法区间或零值。
- 各整理分支的取舍见 4.3。

## 6. G3d：带极性的证据与 observation 的数据模型

### 6.1 数据模型

```go
// KindObservation 是由多条记录巩固出的结论，Evidence 列出依据。
const KindObservation Kind = "observation"

type Polarity string

const (
	Supports    Polarity = "supports"
	Contradicts Polarity = "contradicts"
)

type Evidence struct {
	Ref      RecordRef `json:"ref"`
	Polarity Polarity  `json:"polarity"`
}

type Record struct {
	// ...
	Evidence []Evidence `json:"evidence,omitempty"`
}
```

- 极性只保留支持和反驳。"限定适用范围"没有产出方，等巩固流程设计时再定。
- 不存原文摘录、摘录哈希、字符偏移，不给数值置信度，见第 10 节。
- `validate()`：`Evidence` 只允许出现在 `KindObservation` 上，`KindObservation` 至少有一条证据，极性须合法。
- observation 的 `Occurred` 由巩固流程定义。

### 6.2 依赖引用的写入校验

校验只放在 `Remember` 入口：`remember` 的 `write` 里（`memory/memory.go:326` 起）。顺序是：替换目标的现有检查（不存在、已失效，`:328-335`），判 ID 是否已存在（已存在返回 `KindConflict`），校验引用，最后建记录。前两步都在引用校验之前，重试时它们返回的冲突不会被输入错误盖掉。`createRecord`（`memory/memory.go:285`）判重的同时就写入了，所以要在它之前先用 `t.Records.Get(r.ID)` 单独判一次；"已擦除"的判断复用 `erased`（`memory/cascade.go:43`）。`Remember` 约定提交结果未知时用同一 ID 重试、得到 `KindConflict` 即上次已提交（`memory/memory.go:296`）；引用校验在前会让重试返回输入错误，盖掉这个信号。新记录的 `MergedFrom`、`ReflectedFrom`、`Evidence` 中每个引用，都要在 `t.Records` 里找到记录，`refOf(cur)` 与引用相等，且记录未被擦除；否则返回 `KindInvalidInput`。

- 只有这里的引用来自调用方，是不可信输入。不同命名空间的记录在本命名空间的 state 里不存在，因此被拒绝，不需要给 `RecordRef` 加命名空间。
- 不要求被引用的记录有效：`MergedFrom` 指向的本来就是被取代的记录。
- `MergedFrom`、`ReflectedFrom` 现在有同样的问题，一并修。
- `prepare`（`memory/memory.go:280`）克隆 `Evidence`；同一行上 `MergedFrom`、`ReflectedFrom` 现在也没克隆，一并补。

其余路径不加校验，理由：

| 路径 | 引用的来源 | 现有保证 |
|---|---|---|
| Worker 整理 | `d.shown`，计划时读到的记录 | 复核 `d1`（`memory/worker.go:538-543`）在提交事务内逐条比对 `refOf`，不一致就降级为新增、不合并 |
| 反思 | 锁外读到的情景（`:818`） | `then` 在提交事务内比对 `Incarnation`、`Revision`（`:866`），不一致返回 `errNoChange` 或 `errDerivationChanged`，这次反思放弃。并发修改是预期情形，不能当成输入错误 |
| `Update`、Rewind 恢复、Prune | 记录已有的引用 | 依据被改写后引用变旧是 6.4 写明的局限，校验会误拒正常写入 |
| 旧数据导入 `importLegacy`（`memory/migrate.go:132`） | 无 | 旧记录没有这三个字段 |

巩固流程将来产出 observation 时，按反思的做法在自己的 `then` 里比对版本，由巩固文档定义。

### 6.3 级联改动清单

| 位置 | 改动 |
|---|---|
| `depIndex.get`（`memory/cascade.go:489`） | `slices.Concat` 加入 `Evidence` 的 `Ref` |
| `cascadeRecords` 的派生条件（`memory/cascade.go:165-166`） | 长度判断与 `dirty.hasRef` 加入 `Evidence` |
| `cascadeRecords` 的擦除分支（`:172`） | 任一证据被擦除：正文清空、擦除，与 `MergedFrom` 相同。不分极性，反驳类证据被擦除也一样 |
| `cascadeRecords` 的回退分支（`:182`） | 有效 observation 的任一证据被回退：失效（underived），由巩固流程重新生成 |
| `resetReflected`（`:190`） | 不改。它只处理 `ReflectedFrom` 中的情景；observation 的重新巩固由巩固流程自己的标记驱动 |
| 向量索引删除 | 不改。级联擦除的记录已进入 `out.records`，沿用 `dropIndex` |
| `kinds`（`memory/record.go:28`）、`ongoing`（4.1） | 加入 `KindObservation`；`ongoing` 中为 `true` |
| `cascadeRecords` 与 `Record` 字段的注释（`memory/cascade.go:148-149`、`memory/record.go:71-74`） | 同步写上 `Evidence` |
| `Retention.TTL`（`memory/memory.go:37`） | 默认不设，与 `reflection` 相同 |
| 召回标签（`memory/recall.go:178`）、`ContextLayout`、`Prune` 淘汰顺序（`memory/memory.go:876`） | 无需改动。标签就是 `string(r.Kind)`，其余两处不按类型区分 |
| `recordKind` 的 `clone`、`normalize`、`size`（`memory/state_tx.go:229-245`） | 加入 `Evidence`：深拷贝、空切片规整为 nil（缓存与解码结果要一致）、长度 |
| 整理 `planMemories`（`memory/worker.go:335`） | 现在按 `kinds` 过滤候选。`kinds` 加入 observation 后，模型输出 `"kind":"observation"` 会通过过滤，再因没有证据在提交时失败。改为按单独的列表过滤：`fact`、`episode`、`reflection`、`skill`，即现有行为 |

### 6.4 局限

以下行为与现有反思一致，本文不改：
- 依据被 `Update` 改了正文（`ContentRev` 变化）时，observation 不失效。
- 依据因 TTL 过期或容量淘汰失效（`ReasonExpired`）时，observation 不失效。

级联不区分极性：一条反驳类证据被擦除或回退，observation 也整体擦除或失效。结论是看过全部证据后得出的，少了任何一条都要重新巩固。

## 7. 不兼容变更与回滚

| 变更 | 影响 |
|---|---|
| `Record` 新增 `Occurred`、`Evidence`；`Patch` 新增 `Occurred`；`Query` 新增 `Time` | 加字段，不影响现有调用方 |
| `validate()` 新增区间与证据的规则 | 传入非法区间或证据的写入被拒绝 |
| `Remember` 的依赖引用校验（6.2） | 调用方传入悬空、版本不符或已擦除的 `MergedFrom`、`ReflectedFrom`、`Evidence` 将被拒绝 |
| 召回行与检索工具结果展示事件时间（4.4） | 带事件时间的记录，召回行变长、工具结果多一个 `occurred` 字段；解析召回行格式的调用方需处理 |
| `checkRecallable` 按带事件时间的行估算 | 工具写入的正文上限减少一个固定长度 |
| `memory_replace` 继承被取代记录的事件时间 | 被取代记录带事件时间时，替换后的记录不再丢失它 |
| `Patch.Occurred` 只增 `Revision` | 已被引用的记录改事件时间后，`Hydrate` 仍采用原引用，召回行文本随之变化 |
| `Remember`、`Update` 对 episode、reflection 补全终点 | 这两类记录只给起点时存为时间点 |
| 新增 `KindObservation` | 按 `Kind` 分支的调用方需处理新值 |
| 抽取 JSON 新增 `occurred_from`、`occurred_to` | 自定义 `Instructions` 给出记忆示例的可同步补充 |
| 有 `Time` 时向量候选数为 `recallK*16` | 向量后端的单次查询量增大 |

**状态编码不升版本号**。gob 按字段名匹配，新字段读旧数据为零值（[G1 存储](MEMORY_G1_STORAGE.md) 3.4 节）。回滚的后果：

- **G3a、G3b 之后回滚**：旧程序写回 state 时丢弃全部 `Occurred`，不只是回滚期间写入的。丢的是可重新抽取的时间信息，不涉及删除保证，可以回滚。
- **G3d 之后禁止回滚**（owner 2026-12-11 决定）。旧程序的级联不认 `Evidence`，在旧程序下 Forget 一条证据，依赖它的 observation 正文会残留；旧程序的 `validate()` 不认 `KindObservation`，涉及该记录的 `Update`、`Prune` 会报错。代码不拦截旧程序读取新数据，这条约束靠发布说明执行：G3d 的 `CHANGELOG.md` 条目写明升级后不得回滚，需要回滚时先从升级前的备份恢复 state。

每一项写入 `CHANGELOG.md`。

## 8. 拆分与验证

| 单元 | 改动文件 | 前置 |
|---|---|---|
| G3a | `record.go`、`memory.go`（`Patch`、`Query`、`Recall` 校验、替换继承）、`recall_index.go`、`indexing.go`、`worker.go`（反思赋值）、`state_tx.go`、`recall.go` 与 `tools.go`（展示）、`cascade.go` 与 `migrate.go`（改用 `erase()`） | — |
| G3b | `worker.go` | G3a 合并 |
| G3d | `record.go`、`memory.go`、`cascade.go`、`state_tx.go`、`recall.go`、`worker.go`（整理的类型列表） | G3a 合并 |

每个单元一个 PR，审核、修复、合并后再做下一个。G3a 单独合并时，Worker 写入的 `Occurred` 都是零值，G3a 只验证过滤逻辑与回落规则，端到端效果在 G3b 验收。

每个单元合并前执行 `bash scripts/verify_imports.sh`、`go vet ./...`、`go test -race ./memory/...`。memory 包禁止直接调用 `time.Now`（`scripts/apicheck/clock_guard.go`），新代码用 `m.now()`；序列化走 `codec/json`。

### 8.1 G3a

表驱动测试：
- **回落规则**：四种 Kind 在 `Occurred` 为零时的事件区间。fact 零值时被晚于 `ValidFrom` 的窗口命中，被早于它的窗口排除；episode 零值时只被包含 `ValidFrom` 的窗口命中。
- **区间不看类型**：直接放进 state 的 episode 没有终点时，被起点之后的窗口命中；fact 终点等于起点时只被包含该时刻的窗口命中。
- **输入补全**：`Remember` 与 `Patch.Occurred` 对 episode、reflection 只给起点时存为终点等于起点，对 fact、skill 保持没有终点；给出完整区间时四种类型都原样保存。
- **类型表完整**：`kinds` 中每个类型在 `ongoing` 里都有一行。
- **相交判断**：区间与窗口不相交、端点相等（点落在窗口边界上）、窗口只有上界或只有下界。
- **按获知时间**：晚到事实（`Occurred` 在去年、`CreatedAt` 在今天）在两种依据下分别命中或不命中。
- **只给 `Time` 不给 `Text`**。
- **非法查询**：`Basis` 非法、上下界都为零、`From > To`，返回 `KindInvalidInput`。
- **非法写入**：`To < From`、`From` 为零而 `To` 非零，`Remember` 与 `Update` 均被拒绝。
- **与其他过滤同时生效**：失效记录、`Kinds` 不符的记录不因时间命中而返回。
- **两条打分路径**：有 bigram 索引与无索引的结果一致。
- **向量候选**：桩索引返回的前 `recallK*4` 条都在窗口外、其后有窗口内记录时，有 `Time` 能召回；记录该场景下仍可能漏召的边界。
- **写入路径**：`Update` 只改别的字段时 `Occurred` 不变；`Patch.Occurred` 替换后 `ContentRev` 不变；Rewind 恢复的旧记录保留原值；`memory_replace` 照抄被取代记录的明确区间；被取代记录没有事件时间时新记录也为零，不被早于替换时刻的窗口命中。
- **换类型替换**：`memory_replace` 把带时间点的 episode 换成 fact，新记录仍是时间点，不被之后的窗口命中。直接调用包内的 `remember(..., replaces)` 把只有起点的 fact 换成 episode，新记录没有终点，被之后的窗口命中（工具到不了这个方向）。
- **擦除**：Forget 与级联擦除后记录的 `Occurred` 为零。
- **引用后改时间**：记录被引用后用 `Patch.Occurred` 修改，`Hydrate` 仍采用该引用，召回行显示新时间。
- **反思**：依据情景有的带 `Occurred`、有的为零时，并集按 `occurred()` 计算；全部为零时并集为各自 `ValidFrom` 的范围；有一条依据没有终点时按它的起点计入，反思的区间有界。反思进行中依据情景被 `Patch.Occurred` 修改，提交时的版本比对（`memory/worker.go:866`）不通过，这次反思放弃。
- **展示**：零值不加事件时间段；时间点、同一天的整天区间、跨天区间、带时分的区间、没有终点的区间各自的召回行与工具结果；非 UTC 时区的日期经 state 编解码后展示不变；`checkRecallable` 拒绝刚好超出新上限的正文。
- **旧数据**：旧 state 夹具解码后 `Occurred` 为零，过滤按回落规则生效。
- **大小**：`size` 计入新字段。

### 8.2 G3b

- 模型桩返回带时间、只有日期、带时分、只有 `to`、`to < from`、格式错误的候选，各自得到预期的 `Occurred`。
- fact、skill 跨天的 `occurred_to` 被丢弃，同一天内的保留；episode、reflection 跨天的终点保留。
- 起止是同一个日期时存为当天的整天区间。缺 `occurred_to` 时：fact、skill 没有终点；episode、reflection 只有日期得到整天区间，带时分得到时间点。
- 会话事件时间在东八区时，日期按东八区解析并保留时区；只有日期的 `occurred_to` 为当天最后一刻。
- 整理分支逐个覆盖：合并更新时候选带时间、不带时间（照抄提交时目标的 `Occurred`；目标为零时新记录也为零，不被早于合并时刻的窗口命中）、目标的 `Occurred` 在计划后被 `Update` 改过（复核只比 `ContentRev`，仍通过，继承提交时的新值）；合并进计划记录时带与不带时间；否定旧记忆（两个分支，均不继承）；降级为新增（不继承）。
- `scripts/memeval` 的 LOCOMO `temporal` 题与 G3a 前的基线对比，固定提交、模型、嵌入、数据集，至少 3 次；结果写入本文实施记录。另外统计一类误命中：fact 只有起点、而题目问的时间窗口晚于该事件，用来判断"缺终点即持续至今"的代价。

### 8.3 G3d

- **重试判重**：ID 已存在且引用已失配时，`Remember` 返回 `KindConflict` 而不是 `KindInvalidInput`。
- **引用校验**：`Remember` 传入悬空引用、版本不符、已擦除、指向其他命名空间（同 ID 在本命名空间不存在），三个字段分别覆盖；引用已失效但未擦除的记录可以写入；同一依据同时出现在 `MergedFrom` 与 `Evidence`。
- **不误拒**：反思期间依据情景被并发修改，反思仍然安静放弃、任务不报错；Worker 整理、`Update`、Rewind、Prune 在依据已被改写的 state 上照常成功。
- **类型限定**：模型抽取输出 `observation` 时候选被丢弃，任务成功；`memory_save` 传 `observation` 被拒绝（工具不能传证据，由 `validate()` 的"至少一条证据"拒绝，`tools.go` 不用改）。
- **擦除**：证据被 Forget，observation 正文清空、原因 underived、向量索引删除。
- **回退**：证据被 Rewind，observation 失效；其他依赖不受影响。
- **局限确认**：证据被 `Update` 改正文、被 TTL 过期时，observation 保持有效（与反思一致，测试锁定当前行为）。
- **随机依赖图**：记录、合并、反思、证据混合，随机顺序执行 Forget、Rewind、Prune、Purge 后检查：没有引用已擦除记录而仍有正文的派生；`depIndex` 与全量扫描结果一致。
- **validate**：非 observation 带 `Evidence`、observation 无证据、极性非法，均被拒绝。
- **拷贝与规整**：修改 clone 出的 `Evidence` 不影响 state 中的记录；`Remember` 返回后改调用方的切片不影响已写入的记录；空 `Evidence` 切片写入后与解码结果一致。

## 9. 复审意见的处理

### 9.1 第 1 版

| 意见 | 处理 |
|---|---|
| 阻断：跨命名空间证据校验没有机制，悬空引用不触发级联 | 6.2：校验三个依赖字段的存在性与版本，`MergedFrom`、`ReflectedFrom` 一并修（位置在第 3 版改为 `Remember` 入口） |
| G1 3.4 节"不升版本号"与 G2 升到 `/4` 的先例不同 | G2 升版本号是因为关系的结构与有效性规则变了；本文只加字段，按 3.4 节不升。G3d 的回滚风险由第 7 节的禁止回滚约束承担（owner 决定） |
| reflection 的事件时间无意义 | 4.3：反思写入依据情景的并集 |
| fact 作为时间点会被过滤掉 | 4.2：fact、skill 没有终点时持续至今 |
| `Patch` 无法修正事件时间；`Remember` 未写 | 4.3：`Patch` 加 `Occurred`；`Remember` 透传并校验 |
| 合并更新漏了降级路径和目标被改 | 4.3：取提交时的目标值；降级不继承 |
| 向量候选在过滤前截断 | 4.5：有 `Time` 时取 `recallK*16`，残余风险写入 godoc，测试覆盖 |
| 查询文本为空时全表扫描 | 4.5：与现有行为一致，写明 |
| `Retrieve`、`RecallBlock`、整理检索是否带时间 | 4.5：不带，写明 |
| （第 2 版自查）半开区间下"截至某日"要写成次日零点，抽取与反思求并集都容易差一 | 4.1：改为闭区间，结束日存当天最后一刻 |
| `Interval` 无校验 | 4.1：`validate()` 增加区间规则 |
| 回滚风险描述不完整 | 第 7 节按单元分开写，G3d 禁止回滚 |
| `resetReflected`、级联条件、`dirty.hasRef` 漏改 | 6.3 列出全部改动点 |
| `ContentRev` 变化不使 observation 失效 | 6.4：与反思一致，写为局限并用测试锁定 |
| `KindObservation` 对 TTL、`ContextLayout`、`Prune`、召回标签的影响 | 6.3：TTL 默认不设，其余无需改动 |
| 缺少的测试用例 | 8.1–8.3 补齐 |
| `Qualifies` 无产出方 | 删除 |
| RRF、巩固流程篇幅过大且缺数据 | 移出本文，见第 1 节 |
| 待定问题 1–3 | 1：G3a 不暴露工具时间参数；2：部分证据被回退时整体失效，由巩固流程重新生成；3：反思暂不改用 `Evidence` |

### 9.2 第 2 版

| 意见 | 处理 |
|---|---|
| 阻断：在 `mutate` 内统一校验引用，与 `derive` 的执行顺序冲突，会把反思的并发放弃变成报错 | 6.2：校验只放在 `Remember` 入口。`derive` 先建记录、再跑 `then`、最后级联（`memory/worker.go:754-766`）：校验放在 `then` 之前会把并发修改变成硬错误，放在级联之后被擦除记录的 `ContentRev` 已经加一（`memory/cascade.go:179`） |
| 建议在 `Remember`、`derive`、Worker 提交三处都调用校验 | 只采纳 `Remember` 一处。另两处的引用已由 `d1` 复核和反思的 `then` 在同一事务内比对过，再查一遍只能发现代码自身的错误，这类错误由 8.3 的随机依赖图测试覆盖 |
| `kinds` 加入 observation 后整理阶段会接受模型输出的 observation | 6.3：整理按单独的类型列表过滤 |
| 级联清单漏了 `recordKind.normalize` | 6.3 补上 |
| 赋值表漏了否定、合并进计划记录、`mergeInto`；"唯一赋值点"说法不对 | 4.3 按 `applyDecisions` 的分支重写 |
| 多条展示记录合并时建议取区间并集 | 未采纳。被取代的只有目标一条，其余展示记录继续有效并保留各自的时间，新记录只继承目标的 |
| 反思并集要按回落后的区间算 | 4.3：按 `occurred()` 计算 |
| `memory_replace` 丢事件时间 | 4.3：未给时间时继承被取代记录的值 |
| 召回块与工具结果不展示事件时间 | 4.4 |
| `prepare` 不克隆 `Evidence` | 6.2 |
| 事件时间的时区来源不清 | 4.1、第 5 节：保留对话时区，不转 UTC |
| 级联注释要同步 | 6.3 |
| `memory_save` 传 observation 缺测试 | 8.3 |
| 反驳类证据被擦除时整体失效偏保守 | 6.4 写明并给出理由 |

### 9.3 第 3 版

| 意见 | 处理 |
|---|---|
| 继承零值事件时间会丢掉 fact、skill 的回落起点 | 第 4 至 6 版按目标的 `ValidFrom` 展开后继承；第 7 版撤回，零值不继承，丢起点作为代价写在 4.3（9.6） |
| （第 4 版自查）上一条的写法要求"只有起点"对 fact 表示持续至今，而第 3 版把它一律当时间点；第 5 节"持续状态只填开始"也因此落空 | 第 4 版改为 `To` 为零的含义随类型而定；第 5 版撤回，改为区间不依赖类型（9.4） |
| `Patch.Occurred` 不增 `ContentRev`，已引用记录的召回行会变 | 4.3 写明，8.1 加测试。不改为增 `ContentRev`，那样要重建向量 |
| 引用校验在判重之前，破坏重试判重 | 6.2：先判 ID，再校验引用 |
| 擦除路径不清事件时间 | 4.1：Forget 与级联擦除同处清零 |
| Worker 路径不经过 `validate()` | 4.1、第 5 节：由解析函数保证 |
| 三处行号偏差 | 改正两处；`:799` 经核对无误 |
| 6.3 有几行实际无需改动 | 改写为"无需改动" |
| `Interval` 缺 `IsZero` | 4.1 |
| `importLegacy` 未列入 6.2 | 补一行 |

### 9.4 第 4 版

| 意见 | 处理 |
|---|---|
| 阻断：`memory_replace` 新旧类型不同时，继承来的"只有起点"区间含义被改写 | 采纳复审推荐的方案：存下来的区间不依赖类型解释（4.1），8.1 加两个方向的测试。继承的取值在第 6 版又改过，见 9.5。没有采用"只在类型相同时继承"，那样区间含义仍依赖类型，每个读写点都要带着类型 |
| observation 在回落表里没有行 | 4.2 加一行，与 fact 相同；4.1 的 `ongoing` 表要求每个类型都有一行，8.1 加断言。复审建议默认按时间点，未采纳：observation 是持续结论 |
| 抽取提示对所有类型都说"持续状态只填开始"，与 episode、reflection 的规则相悖；起止同一天是整天区间，缺测试 | 第 5 节：提示按类型措辞，缺结束时间按 `ongoing` 表补；8.2 加测试 |
| fact 漏填结束时间会命中之后所有窗口 | 接受。4.2 写明并进 godoc，8.2 单独统计 |
| 擦除的清空语句有三处重复 | 4.1：收进 `Record.erase()` |
| 6.2 里有一段修订史 | 移到 9.2 |
| 第 7 节漏了 `Patch.Occurred` 改变已引用记录的召回行 | 第 7 节补上 |
| 8.3 应注明 `memory_save` 传 observation 靠 `validate()` 拒绝 | 8.3 注明 |
| 先判 ID 的实现要注意 `createRecord` 判重时就写入 | 6.2 写明先单独判一次，并复用 `erased` |

### 9.5 第 5 版

| 意见 | 处理 |
|---|---|
| `memory_replace` 继承回落出来的起点，状态变更时会把新事实的起点提前到旧记录被说起的时间 | 4.3：只照抄明确的 `Occurred`，零值不继承；8.1 的测试相应改写。合并更新在第 7 版改为同样处理（9.6） |
| `Remember` 与抽取解析对"episode 只知道日期"存成不同区间 | 4.1 写明原因；第 5 节改为解析函数自己补终点，不经过 `normalizeOccurred` |
| 9.4 说"抽取提示不产出 reflection"，但候选过滤会放行 | 第 5 节写明两者，reflection 的补终点规则保留；9.4 删去该句 |
| 反思并集遇到没有终点的依据会永久没有终点 | 4.3：没有终点的依据按起点计入 |
| 改依据情景的事件时间后，已有反思不重算；反思进行中被改缺测试 | 4.3 的 `Update` 行写明；8.1 加测试 |
| `normalizeOccurred` 与 `Kind` 默认值的先后没写 | 4.1 |
| 6.2 的顺序没写替换目标检查的位置 | 6.2 |
| `Patch.Occurred` 作用在没有终点的 episode 上会补成时间点 | 4.1：写进 godoc |
| `erase()` 的范围、`Evidence` 擦除时是否清空 | 4.1：只清正文派生的字段，依赖引用保留 |
| 两处行号偏差 | 改正 |
| 去掉 `normalizeOccurred`、输入一律按持续至今 | 未采纳，复审也倾向保留：调用方给 episode 只填起点不应得到持续至今 |

### 9.6 第 6 版

| 意见 | 处理 |
|---|---|
| `memory_replace` 的 `kind` 只允许 fact、skill，"fact 换成 episode"工具到不了，文档却多处以它为例 | 4.1、4.3 写明哪些方向工具可达；8.1 的该方向测试改为直接调包内函数，另保留工具可达的方向 |
| "`normalizeOccurred` 只用于 `Remember` 与 `Patch`"不准：反思提交也经过 `prepare`，失败教训不经过 | 4.1 改写 |
| "`Text` 为空时逐条打分"不准：条件是查询取不出二元组 | 2.2、4.5 改写 |
| 合并更新也可能是状态变更，继承回落起点会重现工具替换上的问题；复审建议写成已接受的风险 | owner 决定不接受这个风险：合并更新也只照抄明确的 `Occurred`（4.3），8.2 的测试相应改写 |
| `erase()` 一句里"`ContentRev` 加一留在各调用点"对旧数据导入不成立 | 4.1 改写 |
| 四处行号或文件归属偏差 | 改正：`worker.go:241`、`recall.go:359`、`cascade.go:148-149`、Rewind 恢复在 `memory.go:734-745` |
| 引用校验里"已擦除"的判断有冗余，擦除后 `ContentRev` 已变 | 保留，复审认为无害 |

## 10. 外部方案中不采纳的内容

- `LearnedAt` 与 `CreatedAt` 相同；`TimePrecision`、`Timezone` 由区间与时间自带的时区代替；`TimeRange.Basis=valid` 与 `ValidFrom` 重复。
- `EvidenceSet` 表与反向索引由现有 `depIndex` 承担；`QuoteHash`、`Span` 的偏移无法定义，且 Forget 后无法保证擦除；数值置信度没有校准数据。
- 兼容入口、feature flag、双读、回填违反零兼容层原则；Reflect Agent、Mental Model、Page、Cross-Encoder、`Reranker`、`TokenCounter` 没有需求或评测依据。

## 11. 实施记录

### 11.1 G3b 评测（2026-12-12）

条件：LOCOMO（`locomo10.json`）分层抽样 200 题，每版每方案 3 轮，每轮重新灌入并抽取记忆；对话与判定模型 DeepSeek（`-chat deepseek`），嵌入 `gemini-embedding-001`；基线为提交 `7dcc6112`（G3a 之前），对照为 G3b 分支。命令：

```bash
memeval -format locomo -data locomo10.json -sample 200 -repeats 1 -concurrency 8 \
  -chat deepseek -embed gemini:gemini-embedding-001 -systems <memory|graph>
```

范围：评测里的问答不传时间窗口，测到的只是"召回文本里多出事件时间"对回答的影响。时间过滤的端到端效果，以及 8.2 要求的"fact 只有起点、题目窗口晚于该事件"的误命中统计，这次都没有测，留到记忆工具加时间参数的单元。

准确率为三轮合计，括号内是各轮数值；胜负按"同一题同一轮两版判定不同"配对计数，p 值为双侧符号检验，未做多重比较校正。

memory 方案：

| 题型 | 题数 | 基线 | G3b | G3b 胜/负 | p |
|---|---:|---|---|---:|---:|
| adversarial | 45 | 92.6%（98/91/89） | 88.1%（89/84/91） | 4/10 | 0.180 |
| multi-hop | 28 | 21.4%（21/18/25） | 34.5%（50/25/29） | 16/5 | 0.027 |
| open-domain | 10 | 43.3%（30/40/60） | 40.0%（40/40/40） | 3/4 | 1.000 |
| single-hop | 85 | 36.9%（35/39/36） | 36.5%（39/32/39） | 39/40 | 1.000 |
| temporal | 32 | 51.0%（53/50/50） | 55.2%（62/53/50） | 13/9 | 0.523 |
| 全部 | 200 | 49.8%（50/50/50） | 51.0%（56/46/51） | 75/68 | 0.616 |

graph 方案：

| 题型 | 题数 | 基线 | G3b | G3b 胜/负 | p |
|---|---:|---|---|---:|---:|
| adversarial | 45 | 86.7%（87/84/89） | 88.9%（87/93/87） | 6/3 | 0.508 |
| multi-hop | 28 | 29.8%（29/29/32） | 32.1%（25/39/32） | 9/7 | 0.804 |
| open-domain | 10 | 56.7%（60/50/60） | 40.0%（50/30/40） | 0/5 | 0.062 |
| single-hop | 85 | 43.5%（44/46/41） | 45.1%（46/44/46） | 33/29 | 0.704 |
| temporal | 32 | 68.8%（72/69/66） | 68.8%（69/62/75） | 13/13 | 1.000 |
| 全部 | 200 | 56.0%（56/56/56） | 56.7%（56/56/57） | 61/57 | 0.783 |

两种方案的总体与 temporal 题准确率，G3b 与基线都没有显著差异。唯一 p<0.05 的是 memory 方案的 multi-hop，28 题、未校正，不能当作结论。

召回侧有一处差异。memory 方案下 G3b 的证据会话命中率从 95.7% 降到 89.2%（配对 11 胜 41 负，p<0.0001），召回文本平均从 3086 字符降到 2591 字符；graph 方案命中率 91.8% 对 92.0%（27 对 26），召回文本反而从 1918 升到 2311 字符。用两版各灌入一次 conv-50 后导出存储对比：

| | 基线 | G3b |
|---|---:|---:|
| 记录数 / 有效 | 135 / 80 | 134 / 78 |
| 覆盖会话数 | 30 | 30 |
| 每条记录平均来源会话数 | 4.34 | 4.23 |
| 有效记录内容平均字符 | 153 | 108 |
| 内容长度 p50 / p90 / 最大 | 104 / 248 / 1653 | 72 / 173 / 960 |
| 带事件时间的有效记录 | 0 | 48 |

两版没有丢会话，记录数与来源数接近，差别在 G3b 的记录内容更短。这是一段对话各一次的样本，命中率下降的原因没有坐实。

同一份导出里，G3b 带事件时间的 8 条 fact 有 3 条是多次合并出的长记录（来源 23 到 28 个会话），却带着一周的起止区间，例如 `2023-10-23` 至 `2023-10-29`；提示要求 fact、skill 只填开始时间，模型没有照做。本次评测不做时间过滤，结果不受影响；按时间过滤时，这类记录会被这一周以外的窗口排除。评测之后解析改为丢弃 fact、skill 跨天的终点（第 5 节），上面的数据是改动之前跑的。
