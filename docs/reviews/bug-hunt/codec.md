# codec Bug 审核

- 范围：`codec/` 全部 5 个非测试文件（763 行）。11 个测试文件与 5 个 fuzz 语料已读，用于核对约定
- 环境：darwin/arm64，go1.27.5，`go.yaml.in/yaml/v3 v3.0.6`，`mapstructure/v2 v2.5.0`；`codec/` 自基线 `093f5ff1` 起未改动
- 复现方式：`go test -overlay=o.json -run '^TestRepro' -v ./codec/ ./codec/json/ ./codec/yaml/`；现有 `go test ./codec/...` 全部通过

## 结论

> 主会话复核（12-28-2026 22:41:49）：12 条均已重跑复现并对照源码，成立；定级不变。

P0×0、P1×0、P2×4、P3×8，全部已复现，无存疑。没有发现影响默认 JSON 编解码（指纹、幂等键、持久记录依赖的路径）的问题，也没有发现缓冲复用造成的数据串用。

最重要的三条：

1. `codec.Convert` 对数值越界不报错，`-1` 变成 `18446744073709551615`，`300` 变成 `44`（codec-01）。
2. YAML 别名作映射键时，内部随机标记 `\x00number:…` 泄漏到解码结果，连 `json.Strict` 也不报错（codec-03）。
3. YAML `!!binary` 解到 `[]byte` 得到另一段字节，解到字符串时非法 UTF-8 被静默替换（codec-04）。

可达范围：仓库内非测试代码没有调用 `codec.Convert`、`codec.ReadFile`、`yaml.Marshal`、`yaml.Unmarshal`（全仓搜索确认），01–06、09–11 只影响直接使用这些公开函数的外部调用方。唯一的内部 YAML 入口是 `skills/parse.go:85` 的 `DecodeMapping`，它拒绝非字符串键、二进制标量和别名重复键，不受 03–06 影响。因此没有定为 P1。

## 逐文件记录

| 文件 | 行数 | 是否通读 | 结果 |
|---|---|---|---|
| `codec/codec.go` | 85 | 是 | 无 |
| `codec/convert.go` | 53 | 是 | codec-01、02、11 |
| `codec/json/json.go` | 184 | 是 | codec-07、08、12 |
| `codec/yaml/yaml.go` | 263 | 是 | codec-03、04、05、06、09、10 |
| `codec/yaml/mapping.go` | 178 | 是 | 无 |

## 发现

### codec-01 `Convert` 数值越界时静默回绕（P2，已复现）

- 位置：`codec/convert.go:13-18`
- 触发条件：输入是数字（不是字符串），超出目标整数类型的范围。
- 实际：不报错，写入另一个合法值。

| 输入 | 目标字段 | 得到 |
|---|---|---|
| `-1` | `uint` | `18446744073709551615` |
| `300` | `int8` | `44` |
| `uint64(1)<<63` | `int` | `-9223372036854775808` |
| `1e30` | `int` | `9223372036854775807`（arm64，结果依赖平台） |

- 预期：返回错误。同样的值写成字符串 `"-1"`、`"300"` 会报错；经 `json.Unmarshal` 也报错。
- 证伪尝试：mapstructure 的文档声明了弱类型模式下“负数转为溢出的 uint”，但没有声明其余三种；`Convert` 的 godoc 只说“字符串数字、整数布尔等自动转换”，没有提到回绕。`3.9` 截断为 `3` 属于弱类型转换，不计入。
- 复现：

```go
type cfg struct {
	Retries uint `json:"retries"`
	Level   int8 `json:"level"`
	Max     int  `json:"max"`
}
for _, in := range []map[string]any{{"retries": -1}, {"level": 300}, {"max": uint64(1) << 63}, {"max": 1e30}} {
	var out cfg
	assert.Error(t, Convert(in, &out), "%v => %+v", in, out)
}
```

```
An error is expected but got nil.  map[retries:-1] => {Retries:18446744073709551615 Level:0 Max:0}
An error is expected but got nil.  map[level:300] => {Retries:0 Level:44 Max:0}
An error is expected but got nil.  map[max:9223372036854775808] => {Retries:0 Level:0 Max:-9223372036854775808}
An error is expected but got nil.  map[max:1e+30] => {Retries:0 Level:0 Max:9223372036854775807}
```

- 修复方向：在解码钩子中，源为数字、目标为整数时先做范围检查，越界返回错误。

### codec-02 `Convert` 不填充嵌入结构体的字段（P2，已复现）

- 位置：`codec/convert.go:13-18`（未设置 `Squash`）
- 触发条件：目标结构体含没有 json 标签的嵌入结构体。
- 实际：嵌入结构体的字段保持零值，不报错。
- 预期：godoc 写明“按 json 标签转换”，JSON 会把嵌入字段提升到外层。
- 复现：

```go
type ReproBase struct{ ID string `json:"id"` }
type cfg struct {
	ReproBase
	Name string `json:"name"`
}
in := map[string]any{"id": "订单-7", "name": "客服"}
var viaJSON, out cfg
data, _ := json.Marshal(in)
json.Unmarshal(data, &viaJSON)
Convert(in, &out)
assert.Equal(t, viaJSON, out)
```

```
expected: codec.cfg{ReproBase:codec.ReproBase{ID:"订单-7"}, Name:"客服"}
actual  : codec.cfg{ReproBase:codec.ReproBase{ID:""}, Name:"客服"}
```

- 修复方向：设置 `Squash: true`，并核对带 json 名称的嵌入字段仍按 JSON 规则嵌套。

### codec-03 别名作映射键时，内部随机标记泄漏到结果（P2，已复现）

- 位置：`codec/yaml/yaml.go:98-103`、`122-138`
- 触发条件：`yaml.Unmarshal` 的输入中，映射键是指向非字符串标量的别名，且涉及 float64 表示不了的数字。
- 路径：`Unmarshal`（46）→ `yamlToJSON`（59）→ `keepScalarText` 只处理 `ScalarNode` 键，别名键不处理 → `keep` 把数字改写为标记字符串（119）→ `restore` 有两处遗漏：
  - 只还原 `map` 的值，不还原键。别名键指向该数字时，键变成标记。
  - 只识别 `map[string]any`。别名键指向整数时，yaml 产出 `map[any]any`，其中的值全部不还原。
- 实际：返回成功，数据含 `\x00number:<随机串>:<数字>`，且每次运行都不同。
- 预期：键为数字原文，值为数字。
- 复现：

```go
var v any
Unmarshal([]byte("rate: &k 0.1234567890123456789\nm:\n  *k : v\n"), &v, json.Strict, json.UseNumber)
Unmarshal([]byte("n: &k 1\nm:\n  *k : 12345678901234567890123\n"), &v, json.Strict, json.UseNumber)
```

```
"m":{"\x00number:RCLQXLIQ27YN7CR5L5UGHEBSX2:0.1234567890123456789":"v"}
"m":{"1":"\x00number:JYD7BQOLFBI3XMJ7HDOMPTQITV:12345678901234567890123"}
```

- 修复方向：在 `keepScalarText` 中把指向标量的别名键替换为独立的 `!!str` 标量节点。这样键总是字符串，`map[any]any` 不再出现，也同时修好 codec-05 与 codec-06 的一部分。

### codec-04 `!!binary` 解码得到错误内容（P2，已复现）

- 位置：`codec/yaml/yaml.go:73-84`
- 触发条件：`yaml.Unmarshal` 的输入含 `!!binary` 标量。
- 路径：yaml 先把 base64 解为原始字节并放入 Go 字符串，`json.Marshal(v)`（84）再把它当文本编码。
  - 目标为 `[]byte`：JSON 阶段把原始字节再做一次 base64 解码。原始字节恰好是合法 base64 时，静默得到另一段字节；否则报错。
  - 目标为 `string`：非法 UTF-8 被替换为 U+FFFD。这一步发生在 `Strict` 生效之前，所以 `Strict` 的“非法 UTF-8 报错”不起作用。
- 证伪尝试：`mapping_test.go:132-134` 有意保留 `!!binary` 到文本的兼容，但只覆盖内容为 UTF-8 且目标为字符串的情况。`mapping.go:94-95` 的注释承认共享路径会替换字节，因此只在 `DecodeMapping` 中拒绝；`Unmarshal` 的 godoc 没有声明这一限制。
- 复现：

```go
var b struct{ Key []byte `json:"key"` }
Unmarshal([]byte("key: !!binary dGVzdA==\n"), &b, json.Strict) // base64("test")
var s struct{ Key string `json:"key"` }
Unmarshal([]byte("key: !!binary /w==\n"), &s, json.Strict)     // 0xff
```

```
静默得到 "\xb5\xeb-"   （期望 "test"，err 为 nil）
静默得到 "\uFFFD"      （err 为 nil）
```

- 修复方向：内容不是合法 UTF-8 时报错；`[]byte` 目标需要在 JSON 阶段保留 base64 原文，或像 `DecodeMapping` 一样拒绝 `!!binary`。

### codec-05 带锚点的标量键使别名值变成字符串（P3，已复现）

- 位置：`codec/yaml/yaml.go:99-101`
- 触发条件：非字符串标量键带锚点，别处把它当值引用。
- 实际：键节点被就地改为 `!!str`，别名指向同一节点，因此值也变成字符串。
- 预期：`port` 是数字 8080，能解到整数字段。
- 复现：输入 `"ports:\n  &p 8080: web\nport: *p\n"`。解到 `any` 时 `port` 为 `string("8080")`，应为 `json.Number("8080")`；解到 `Port int` 时报错：

```
json: cannot unmarshal JSON string into Go int within "/port"
```

- 修复方向：键需要改标签时复制节点，不改原节点。

### codec-06 经别名形成的重复键不报错（P3，已复现）

- 位置：`codec/yaml/yaml.go:57-58`（注释“重复键由 yaml 解析报错”）、`75`
- 触发条件：一个键直接书写，另一个键是解析到相同文本的别名。
- 实际：yaml 只比较节点种类与 `Value`，检查不到；后者覆盖前者。重复键在进入 JSON 前已经合并，`Strict` 也发现不了。
- 预期：`json.Strict` 的约定是重复键报错。`DecodeMapping` 已正确拒绝同样的输入。
- 复现：`Unmarshal([]byte("x: &k name\nname: 1\n*k : 2\n"), &v, json.Strict)`

```
An error is expected but got nil.  map[name:2 x:name]
```

- 修复方向：转换前按解析后的键文本查重。

### codec-07 `DecodeNext` 传入 opts 时丢掉 Decoder 上的解码钩子（P3，已复现）

- 位置：`codec/json/json.go:127-129`
- 触发条件：`Decoder` 与 `opts` 各带一个钩子选项（`Strict` 与 `UseNumber`）。
- 实际：v2 中后一个 `WithUnmarshalers` 整体替换前一个。`joinUnmarshalers` 只合并 `opts` 内部的钩子，没有合并 `dec` 上已有的。
- 预期：godoc 写明“沿用 dec 上的选项（opts 优先）”，两者并不冲突，应同时生效。
- 可达范围：仓库内三处 `DecodeNext` 调用都不传 `opts`，目前只影响外部的 `UnmarshalJSONFrom` 实现。
- 复现：`DecodeNext(NewDecoder(r, A), &s, B)`，输入 `{"t":"30s","x":9007199254740993}`

```
A=UseNumber B=Strict： X 为 float64 9.007199254740992e+15，精度静默丢失，err 为 nil
A=Strict B=UseNumber： json: unable to unmarshal JSON string into Go time.Duration within "/t"
```

- 修复方向：用 `jsonv2.GetOption(dec.Options(), jsonv2.WithUnmarshalers)` 取出已有钩子一并合并。

### codec-08 `Strict` 无法读回本包编码的部分时长（P3，已复现）

- 位置：`codec/json/json.go:170-184`
- 触发条件：`time.Duration` 字段带 `,string` 标签，或作为 map 键。
- 实际：两者都编码为整数字符串 `"1000000000"`。`Strict` 的钩子把所有字符串都交给 `time.ParseDuration`，因此报错；默认规则能正常读回。
- 预期：godoc 说 `Strict`“另接受”时长字符串，是在原有格式之外增加，不应拒绝原有格式。
- 可达范围：仓库内没有这两种用法。
- 复现：

```
{"d":"1000000000"}  默认=nil  Strict=… within "/d": time: missing unit in duration "1000000000"
{"1000000000":1}    默认=nil  Strict=… within "/1000000000": time: missing unit in duration "1000000000"
```

- 修复方向：字符串是纯整数时按纳秒解析。

### codec-09 `0755` 按八进制解析，与声明的 YAML 1.2 不符（P3，已复现）

- 位置：`codec/yaml/yaml.go:1`（包注释“按 YAML 1.2 解析”）、`75`
- 触发条件：以 `0` 开头且只含 0–7 的整数。
- 实际：`mode: 0755` 得到 `493`，`010` 得到 `8`；而 `08` 得到 `8`，`010` 与 `08` 成为同一个值。
- 预期：YAML 1.2 核心模式中 `0755` 是十进制 `755`，八进制写作 `0o755`。
- 证伪尝试：yaml.v3 的 README 声明按 YAML 1.1 支持 `0777`，属于底层库的已知行为；但本包注释与 CHANGELOG 都声明 YAML 1.2，没有说明这一例外。
- 修复方向：在 `keepScalarText` 中处理前导零整数，或在包注释中写明例外。

### codec-10 编码未给 YAML 1.1 六十进制形式的字符串加引号（P3，已复现）

- 位置：`codec/yaml/yaml.go:200-218`
- 触发条件：字符串形如 `12:30:45`、`1:30`、`190:20:30.15`。
- 实际：输出 `at: 12:30:45`，不加引号。PyYAML 6.0.3 对 `a: 12:30:45`、`b: 1:30` 的读取结果是 `{'a': 45045, 'b': 90}`。
- 预期：CHANGELOG（1972 行）声明“PyYAML、`yaml.v2` 等 YAML 1.1 读取方不会误读”。本包读回不受影响。
- 复现：

```
expected: "at: \"12:30:45\"\n"
actual  : "at: 12:30:45\n"
```

- 修复方向：`stringNode` 对匹配六十进制数字形式的字符串加双引号（yaml.v3 直接编码 Go 字符串时已有同类处理，构造节点时不经过它）。

### codec-11 `Convert` 对部分 map 类型仍会给 `json:"-"` 字段赋值（P3，已复现）

- 位置：`codec/convert.go:27`
- 触发条件：输入是 `map[any]any`（键的种类是 Interface）或 `*map[string]any`（种类是 Pointer），且含键 `-`。
- 实际：`dropDashKey` 直接放行，mapstructure 把值写入 `json:"-"` 字段。
- 预期：godoc 写明“`json:"-"` 的字段不赋值”。
- 复现：对 `struct{ Secret string "json:\"-\"" }` 分别传入 `map[any]any{"-": "x"}` 与 `&map[string]any{"-": "x"}`

```
Should be empty, but was x   map[interface {}]interface {}
Should be empty, but was x   *map[string]interface {}
```

- 修复方向：先解引用指针；键种类为 Interface 时按其实际值比较。

### codec-12 `UseNumber` 不写入 `any` 中预置的指针（P3，已复现）

- 位置：`codec/json/json.go:32-42`
- 触发条件：目标 `any` 预先装有非 nil 指针，输入是数字。
- 实际：`var n int; var a any = &n`，解码 `5` 后 `n` 仍为 0，`a` 被替换为 `json.Number`。v1 `Decoder.UseNumber` 得到 `n=5`，`a` 仍为 `*int`。
- 预期：godoc 写明“等价于 v1 的 Decoder.UseNumber”。
- 复现输出：`ours n=0 a=json.Number <nil>; v1 n=5 a=*int <nil>`
- 修复方向：`*v` 是非 nil 指针时返回 `errors.ErrUnsupported`，交回默认规则。

## 存疑

无。

## 已排除

- **`Encode` 编码器池串用数据**：16 个协程各 3000 次、内容长短交替且 `MarshalJSON` 内部重入 `Encode`，在 `-race` 下通过。出错时不写出，超过 64 KiB 的缓冲区不回池。
- **`UseNumber` 与 v1 在普通输入上不一致**：15 万个随机输入（重复键、`-0`、`1e400`、非法 UTF-8、已有值合并）× 4 种目标，与 v1 `Decoder.UseNumber` 对比无差异，仅预置指针不同（codec-12）。
- **YAML 编码后读不回**：约 224 万个随机嵌套值（控制字符、U+2028、BOM、制表符、长键、多行文本）往返一致。
- **`DecodeMapping` 用短输入放大计算量**：16 万位小数约 22 ms，`1e-170000` 不到 1 ms；别名展开、循环与指数均先计入预算。
- **`Unmarshal` 没有 `DecodeMapping` 的预算**：两个入口的分工已在 `DecodeMapping` 的 godoc 中写明，不可信输入应走后者。
- **`1e400`、超过 64 位的十六进制整数读成字符串**：`yaml.go:141` 声明溢出值沿用 yaml 原有处理。
- **YAML 数字经 float64 丢精度**：除 codec-03 的别名键外，超出精度的数字都按原文传递。
- **YAML 中仅大小写不同的键**：默认规则下 `name: x` 加 `NAME: y` 得到 `x`，JSON 得到 `y`，原因是键在中间步骤排序。输入本身有歧义，`Strict` 会报错，不计为 bug。
- **`null` 文档不清空目标**：测试 `TestDecodeMergesIntoDefaults` 确认是有意设计。
- **带 BOM 的 `.json` 文件读取失败**：明确报错，与 v1 一致。
- **`Compact`、`Valid`、HTML 转义、非法 UTF-8**：默认行为与 v1 相同，由现有测试与 fuzz 目标守护。

## 移交

无。

## 未验证

- 没有运行仓库自带的 `-fuzz` 目标：发现失败时会向仓库内 `testdata/` 写文件。只跑了种子与已有语料，另用草稿目录中的随机测试代替。
- 没有在 amd64 上运行；codec-01 中 `1e30` 转 `int` 的结果依赖平台。
