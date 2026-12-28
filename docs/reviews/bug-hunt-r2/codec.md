# codec Bug 审核（第二轮）

## 结论

- 盲审数量：P0 0、P1 0、P2 4、P3 6，共 10 条，全部已复现；存疑 0 条。
- 对比后：成立 13 条（P2 4、P3 9）。第一轮 12 条中两轮一致 10、第一轮独有且成立 2、否定 0；第二轮新增 1（`codec-r2-07`）。定级调整见“与第一轮对比”。
- 最重要的三条（盲审时的判断）：
  1. `codec-r2-01`：`yaml.Unmarshal` 遇到 `!!binary` 会静默改变字节，传 `json.Strict` 也不报错。
  2. `codec-r2-02`：包注释写明按 YAML 1.2 解析，但前导零整数按八进制读取，`0100` 得到 64。
  3. `codec-r2-03`：`Convert` 静默丢弃嵌入结构体的字段。
- 影响范围：`yaml.Unmarshal`、`codec.ReadFile`、`codec.Convert` 在仓库非测试代码中没有调用方，P2 各条只影响直接使用这些公开 API 的外部调用方。仓库内 YAML 的唯一生产调用方是 `skills/parse.go:85` 的 `DecodeMapping`，只受 `codec-r2-07` 影响。默认 JSON 编解码未发现问题。
- 盲审隔离说明：
  - 未查看第一轮报告、项目纪要、提交记录和 claude-mem；会话中没有注入历史标题。
  - 为查契约搜索 `docs/design` 时，输出里有 `PHASE4_CLEANUP_ASSESSMENT.md:148` 一行（`rand.Text` 的使用位置）和其他设计文档中提到 codec 的行，均不涉及缺陷。
  - 全部发现复现之后、写报告之前，为核对格式看了本轮 `store.md` 的前 40 行，内容与 codec 无关。
- 复现测试（同目录 `overlay.json` 注入，输出在 `out.txt`）：
  - `/private/tmp/claude-501/s/907756126884/scratchpad/r2/codec/yaml_repro_test.go`
  - `/private/tmp/claude-501/s/907756126884/scratchpad/r2/codec/json_repro_test.go`
  - `/private/tmp/claude-501/s/907756126884/scratchpad/r2/codec/codec_repro_test.go`

在仓库根目录执行（测试断言的是预期行为，当前全部失败）：

```
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/codec/overlay.json -count=1 -run '^TestR2' ./codec/...
```

现有测试 `GOWORK=off go test ./codec/...` 全部通过。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| codec/codec.go | 85 | 是 | 无发现 |
| codec/convert.go | 53 | 是 | r2-03、r2-04、r2-10 |
| codec/json/json.go | 184 | 是 | r2-08、r2-09 |
| codec/yaml/yaml.go | 263 | 是 | r2-01、r2-02、r2-05、r2-06、r2-07 |
| codec/yaml/mapping.go | 178 | 是 | r2-07 |

测试文件已读，其中 `tags_test.go` 与 `yaml/fuzz_test.go` 只读了一部分。为核实另读了 yaml v3.0.6 的 `resolve.go`、`encode.go` 片段，以及 `skills/parse.go`、`llm/temperature.go`、`core/failure.go`、`memory/state_codec.go` 中调用 codec 的部分。

## 发现

### codec-r2-01 `yaml.Unmarshal` 静默改变 `!!binary` 的字节，Strict 也不报错

- 严重度：P2。证据级别：已复现（`TestR2BinaryScalarCorrupted`）。
- 位置：`codec/yaml/yaml.go:75`、`:84`。
- 路径：`yaml.Unmarshal`（46）→ `yamlToJSON`（59）→ `doc.Decode` 把 `!!binary` 解成任意字节的 `string`（75）→ `json.Marshal(v)` 不带调用方选项，按宽容规则把非法 UTF-8 换成 U+FFFD（84）→ `json.Unmarshal(doc, v, Strict)`（54）看到的已是合法 UTF-8。
- 触发条件：YAML 含 `!!binary`，且目标是 `string`/`any`（内容非 UTF-8），或目标是 `[]byte`。
- 预期：得到原字节，或报错。`Strict` 的注释写明非法 UTF-8 报错（`json.go:20`）。
- 实际：`/w==`（字节 `ff`）解到 string 得到 `"\uFFFD"`；`YWJjZA==`（`abcd`）解到 `[]byte` 时又做一次 base64 解码，得到 `69b71d`。两者都不报错。

```
Strict 未报错，字节 0xff 变成 "�"
Strict 未报错，[]byte("abcd") 变成 69b71d
```

- 说明：`mapping_test.go:132` 只声明了文本内容的 `!!binary` 在旧入口保持兼容，不包含上述两种情况。
- 修复方向：`yamlToJSON` 中对解码后非 UTF-8 的 `!!binary` 报错；`[]byte` 目标需保留 base64 原文，与文本兼容行为有取舍，需先定规则。

### codec-r2-02 前导零整数按八进制读取，与“按 YAML 1.2 解析”不符

- 严重度：P2。证据级别：已复现（`TestR2LeadingZeroIsDecimalInYAML12`）。
- 位置：`codec/yaml/yaml.go:75`；契约在 `codec/yaml/yaml.go:1`（以及 `codec/strict_test.go:121`）。
- 路径：`yaml.Unmarshal` → `yamlToJSON` → `keepScalarText` 只处理时间戳和浮点数，整数原样留下（91–96）→ yaml v3 的 `resolve` 用 `strconv.ParseInt(plain, 0, 64)`，前导 0 视为八进制。该库注释说明这是为兼容 1.1 保留的行为。
- 触发条件：整数写成前导零形式且各位都小于 8。
- 预期：1.2 核心模式中 `0100` 是十进制 100。
- 实际：`0100` 得到 64，而 `0800` 得到 800，同一写法因数字不同而进制不同，均不报错。`DecodeMapping` 走同一转换，数字结果相同。
- 修复方向：在 `keepScalarText` 中把 `^[-+]?0[0-9]+$` 的 `!!int` 规整为十进制，或报错；若要保留 1.1 行为，则改包注释。

### codec-r2-03 `Convert` 静默丢弃嵌入结构体的字段

- 严重度：P2。证据级别：已复现（`TestR2ConvertDropsEmbeddedFields`）。
- 位置：`codec/convert.go:13`。
- 路径：`Convert`（12）→ `mapstructure.NewDecoder`，未设 `Squash`，嵌入结构体被当作名为类型名的普通字段；`ErrorUnused` 也未设，多余的键不报错。
- 触发条件：目标结构体含无标签的嵌入结构体。
- 预期：注释写明“按 json 标签转换”；JSON 规则会提升嵌入字段，相同数据经 `json.Unmarshal` 得到 `Name:"客服"`。
- 实际：返回 nil 错误，`Name` 为空。
- 修复方向：配置 `Squash: true`，并让 `hasDashField` 同时检查嵌入结构体；另需核对带显式 json 名的嵌入字段不被展平。

### codec-r2-04 `Convert` 整数溢出时静默得到错误值

- 严重度：P2。证据级别：已复现（`TestR2ConvertOverflowSilently`）。
- 位置：`codec/convert.go:16`。
- 路径：`Convert` → mapstructure 弱类型模式，数值直接 `SetInt`/`SetUint`，不检查范围。
- 触发条件：输入是 Go 数值（不是字符串），超出目标类型范围，或负数转无符号数。
- 预期：报错。注释只说明字符串数字、整数布尔等自动转换；同值的字符串 `"300"`、`"-1"` 会报错，JSON 也报错。
- 实际：

```
整数溢出未报错：{U:18446744073709551615 I8:44 U8:0}   // 输入 u:-1, i8:300, u8:256
```

- 说明：负数转无符号数会回绕，是 mapstructure 弱类型模式自己写明的行为，但本包没有告知调用方。
- 修复方向：在解码钩子中按目标类型检查范围。

### codec-r2-05 锚点横跨键与值时类型改变，或键名混入内部标记

- 严重度：P3。证据级别：已复现（`TestR2AnchorOnKeyChangesValueType`、`TestR2AliasKeyLeaksMarker`、`TestR2AliasBoolKeyRejected`）。
- 位置：`codec/yaml/yaml.go:99-101`、`:119`、`:124-127`。
- 原因：`keepScalarText` 直接改写锚点节点，别名与它共用同一节点；作为键的 `AliasNode` 不满足 `c.Kind == ScalarNode`，不会转为字符串；`restore` 只还原值，不还原键。
- 触发条件与实际：
  - `names: {&p 8080: web}`、`port: *p`：`port` 变成字符串 `"8080"`。
  - `id: &n 123456789012345678901`、`m: {*n : v}`：键变成 `"\x00number:<随机串>:123456789012345678901"`，每次解码都不同，不报错。
  - `id: &n true`、`m: {*n : v}`：报错 `object member name must be a string`，而直接写 `true:` 作键可以解码。
- 预期：标量键按原文转为字符串（87–88 行注释），值保持自己的类型。
- 不受影响：`DecodeMapping` 会先拒绝非字符串键。
- 修复方向：键是别名时替换为目标标量的字符串副本；改写键时复制节点，不动锚点原节点。

### codec-r2-06 经别名产生的重复键不报错

- 严重度：P3。证据级别：已复现（`TestR2DuplicateKeyViaAliasAccepted`）。
- 位置：`codec/yaml/yaml.go:57`（注释）、`:75`。
- 路径：yaml 库比较重复键时要求节点种类和文本都相同，`AliasNode` 与 `ScalarNode` 不会判为重复；解到 map 后只剩一个键，JSON 阶段的重复键检查无从发现。
- 触发条件：`a: &k x`、`*k : 1`、`x: 2`，传 `json.Strict`。
- 预期：报错（`json.go:20` 与 `yaml.go:57` 都写明重复键报错）。
- 实际：返回 `map[a:x x:2]`，丢掉值 `1`。`mapping.go:117-139` 已为 `DecodeMapping` 处理了同一情况，`Unmarshal` 没有。
- 修复方向：在共用路径上按解析后的键文本检查重复，注意合并键的覆盖不算重复。

### codec-r2-07 超出范围的数字变成字符串或 0

- 严重度：P3。证据级别：已复现（`TestR2OutOfRangeNumbers`）。
- 位置：`codec/yaml/yaml.go:143-151`、`:255-257`；契约在 `codec/yaml/mapping.go:16`。
- 触发条件与实际：
  - `DecodeMapping("a: 1e400")` 返回 `string("1e400")`；注释写明数字一律用 `json.Number`。
  - `yaml.Marshal(json.Number("1e400"))` 写出 `1e400`，再用 `UseNumber` 读回得到字符串，与字符串 `"1e400"` 的编码结果无法区分。
  - `1e-2000000` 读回为 `0`：`big.Rat.SetString` 拒绝过大的指数，`lossyNumberText` 于是返回“无损”。`1e-400` 则能保留原文。
- 说明：`yaml.go:141` 的内部注释写明溢出值沿用 yaml 处理，但与 `DecodeMapping` 的公开注释矛盾。
- 修复方向：匹配 YAML 数字语法但 `ParseFloat` 报范围错误、或 `Rat` 拒绝时，也按原文保留。

### codec-r2-08 `UseNumber` 与 v1 的 `Decoder.UseNumber` 不等价

- 严重度：P3。证据级别：已复现（`TestR2UseNumberDiffersFromV1`）。
- 位置：`codec/json/json.go:31-42`。
- 触发条件与实际：
  - 目标字段是命名空接口（`type T any`）：钩子只匹配 `*any`，数字仍解成 float64，`9007199254740993` 变成 `9007199254740992`，不报错。
  - 目标是装有非 nil 指针的 `any`：v1 写入指针目标；本包用 `Number` 替换接口值，指针目标不变。
- 预期：注释写明“等价于 v1 的 Decoder.UseNumber”。
- 影响：仓库 Go 源码中搜索不到命名空接口类型的声明，未见触发。
- 修复方向：接口已装有非 nil 指针时返回 `errors.ErrUnsupported`；命名空接口无法用现有钩子覆盖时，在注释中写明限制。

### codec-r2-09 `DecodeNext` 传入带钩子的选项时，调用方的 Strict 时长解析失效

- 严重度：P3。证据级别：已复现（`TestR2DecodeNextDropsCallerHooks`）。
- 位置：`codec/json/json.go:127-129`。
- 原因：`joinUnmarshalers` 只合并本次 `opts` 中的钩子，没有取 `dec.Options()` 里的钩子；v2 中后一个 `WithUnmarshalers` 整体替换前一个。
- 触发条件：外层 `Unmarshal(..., Strict)`，类型的 `UnmarshalJSONFrom` 内调用 `DecodeNext(dec, &raw, UseNumber)`。
- 预期：沿用 dec 上的选项，`"30s"` 可解码（125–126 行注释）；`Strict` 与 `UseNumber` 可以组合（154–155 行）。
- 实际：`unable to unmarshal JSON string into Go time.Duration within "/d"`。
- 影响：仓库内三处调用（`llm/temperature.go:93`、`core/failure.go:48`、`memory/state_codec.go:226`）都不传选项，未触发。
- 修复方向：合并钩子时加入 `dec.Options()` 中已有的钩子。

### codec-r2-10 `Convert` 对部分输入仍会给 `json:"-"` 字段赋值

- 严重度：P3。证据级别：已复现（`TestR2ConvertAssignsDashField`）。
- 位置：`codec/convert.go:27`。
- 原因：`dropDashKey` 只处理键类型为 string 的 map；`map[any]any` 与 `*map[string]any` 直接放行。
- 预期：`json:"-"` 的字段不赋值（11 行注释）。
- 实际：两种输入中键 `"-"` 的值都写进了字段。
- 修复方向：先解开指针，并对接口类型的键按其动态值比较。

## 存疑

无。

## 已排除

| 怀疑点 | 排除依据 |
|---|---|
| `Encode` 的缓冲池在并发、嵌套调用或 panic 后串改数据 | 16 个协程各 2000 次，含嵌套 `Encode` 与 panic，`-race` 下逐字节与 v1 一致 |
| `RawMessage` 编解码与 v1 不一致，或与输入共用内存 | 12 种输入（非法 UTF-8、重复键、空值、多值等）与 v1 `RawMessage` 对照无差异；改写输入后结果不变 |
| YAML 字符串往返改变（CR、U+0085、U+2028、BOM、前后空白、长键） | 37 个片段的 1–3 段组合、10 个片段的 4–5 段组合、6000 个随机长串，均以键、值、嵌套形式往返，无差异；另对两个现有模糊测试各跑 60 秒，无失败 |
| 深层嵌套出错 | 9990 层嵌套切片往返正确，约 27ms |
| 尾随数据、多文档 | JSON 与 YAML 均报错；`...` 后的内容也会被拒绝 |
| 空文件、`null` 文档保留原值 | `yaml.go:45`、`codec.go:68` 写明，`strict_test.go:87` 有测试 |
| 可精确表示的数字丢失写法（`1.0`、`1E5`、`-0`） | `yaml.go:108` 写明不处理；`-0` 读回为 0，数值相等 |
| `yaml.Unmarshal` 解析大指数很慢 | 属实：1000 行 `1e-1000000`（约 17KB）耗时约 11.7 秒。但 `mapping.go:15-22` 写明不可信输入用 `DecodeMapping`，由它限制指数开销，`Unmarshal` 有意不变 |
| `Convert` 不解析 `"30s"`、RFC 3339 时间 | 会报错，不是静默错误；注释未承诺 |
| `Convert` 把字符串按原字节写入 `[]byte`、小数截断为整数 | mapstructure 弱类型转换的行为，注释写明转换是弱类型的 |

## 移交

无。

## 与第一轮对比

对比第一轮分报告 `docs/reviews/bug-hunt/codec.md`。阶段一的发现正文保持原样，更正只写在本节。

| 第一轮编号 | 第二轮编号 | 归类 | 核实依据 |
|---|---|---|---|
| codec-01（P2） | r2-04（P2） | 两轮一致 | `convert.go:13-18` 未做范围检查，`TestR2ConvertOverflowSilently` 复现。维持 P2 |
| codec-02（P2） | r2-03（P2） | 两轮一致 | 未设 `Squash`，`TestR2ConvertDropsEmbeddedFields` 复现。维持 P2 |
| codec-03（P2） | r2-05 的标记泄漏部分（P3） | 两轮一致 | `restore`（`yaml.go:122-138`）不还原键，也不处理 `map[any]any`。后一种是第一轮多出的表现，盲审漏掉，已用 `TestP2AliasIntKeyLeaksMarkerInValues` 复现：值变成 `"\x00number:…"`。取 P2：返回成功，但键或值已损坏 |
| codec-04（P2） | r2-01（P2） | 两轮一致 | `yaml.go:75`、`:84`，`TestR2BinaryScalarCorrupted` 复现。维持 P2 |
| codec-05（P3） | r2-05 的锚点改类型部分（P3） | 两轮一致 | `yaml.go:99-101` 就地改写锚点节点，`TestR2AnchorOnKeyChangesValueType` 复现。本轮另补充：别名键指向布尔值时直接报错（`TestR2AliasBoolKeyRejected`） |
| codec-06（P3） | r2-06（P3） | 两轮一致 | `TestR2DuplicateKeyViaAliasAccepted` 复现 |
| codec-07（P3） | r2-09（P3） | 两轮一致 | `json.go:127-129` 只合并 `opts` 内的钩子。第一轮的反向组合（外层 `UseNumber`、传入 `Strict`）静默丢精度，已用 `TestP2DecodeNextLosesUseNumber` 复现 |
| codec-08（P3） | 无 | 第一轮独有·成立 | `Strict` 的时长钩子把所有字符串交给 `time.ParseDuration`。`TestP2StrictReadsBackDurations` 复现：`,string` 字段和 `map[time.Duration]int` 的编码结果，默认规则能读回，`Strict` 报 `missing unit in duration`。仓库内搜索不到这两种用法，维持 P3 |
| codec-09（P3） | r2-02（P2） | 两轮一致 | `TestR2LeadingZeroIsDecimalInYAML12` 复现。取 P3：底层库写明按 1.1 支持 `0777`，问题主要是包注释和 CHANGELOG 没有说明例外。更正盲审“影响范围”：`DecodeMapping` 走同一转换，`skills/parse.go:85` 也受本条影响，不只受 r2-07 影响 |
| codec-10（P3） | 无 | 第一轮独有·成立 | `stringNode`（`yaml.go:200-210`）只对制表符、`<<` 和布尔词加引号。`TestP2SexagesimalStringQuoted` 复现：输出 `a: 12:30:45`、`b: 1:30`；本机 PyYAML 6.0.3 读成 `45045`、`90`，与 `CHANGELOG.md:1972` 的“不会误读”矛盾。维持 P3 |
| codec-11（P3） | r2-10（P3） | 两轮一致 | `TestR2ConvertAssignsDashField` 复现 |
| codec-12（P3） | r2-08（P3） | 两轮一致 | `any` 中预置指针的情况相同，`TestR2UseNumberDiffersFromV1` 复现。本轮另补充：命名空接口类型不匹配钩子，数字静默丢精度 |
| 无（第一轮把 `1e400` 列为已排除） | r2-07（P3） | 第二轮新增 | 第一轮的排除理由是 `yaml.go:141` 写明溢出沿用 yaml 处理。这只能解释 `Unmarshal`；`DecodeMapping` 的公开注释（`mapping.go:16`）写明数字一律用 `json.Number`，实际返回字符串，仍不符。`1e-2000000` 变成 `0` 不属于溢出，该注释没有覆盖，第一轮也未提到 |

第一轮没有存疑项和移交项。

阶段二核实用的测试在 `/private/tmp/claude-501/s/907756126884/scratchpad/r2/codec/p2/`，运行命令（断言预期行为，4 个用例当前全部失败）：

```
GOWORK=off go test -overlay=/private/tmp/claude-501/s/907756126884/scratchpad/r2/codec/p2/overlay.json -count=1 -run '^TestP2' ./codec/json ./codec/yaml
```

其他补充：阶段二已把 `codec/tags_test.go`、`codec/yaml/fuzz_test.go` 读完，没有未读完的文件；`git diff 093f5ff1 HEAD -- '*.go'` 为空，两轮审核的是同一份代码。

### 查重

在 `docs/reviews/BUG_HUNT_REPORT.md`、`GOAGENT_ARCHITECTURE_AND_CODE_AUDIT_MERGED.md` 与 `doc/项目纪要-costa.md` 中按 `codec`、`yaml`、`UseNumber`、八进制检索，没有找到把 r2-07 记为推迟或取舍的条目。

## 主会话复核

- 两组复现测试全部重跑，14 个用例均失败（即复现），输出与报告一致。
- 已对读 `yaml.go:122-160` 与 `mapping.go:15-23`：`restore` 不还原键；`lossyNumberText` 在 `ParseFloat` 或 `Rat` 失败时都按“无损”返回，r2-07 的根因属实，与 `mapping.go:16` 的公开约定不符，同意计入。
- 同意定级：r2-02 取 P3，r2-05 的标记泄漏部分取 P2。
- 统一口径：成立 13 条（P2×4、P3×9），两轮一致 10，第一轮独有成立 2，否定 0，新增 1。第一轮 03、05 同对应本轮 r2-05，按第一轮编号计两条。
