# parsers 输出解析系统

本模块是 goagent 框架的 LLM 输出解析库，提供灵活的输出格式解析能力，支持 JSON、ReAct、结构化文本等多种格式。

## 目录

- [架构设计](#架构设计)
- [核心接口](#核心接口)
- [解析器类型](#解析器类型)
- [ReAct 解析器](#react-解析器)
- [使用方法](#使用方法)
- [API 参考](#api-参考)
- [代码结构](#代码结构)

## 架构设计

### 解析器体系

```mermaid
graph TB
    subgraph "解析器接口"
        Interface[OutputParser<T>]
    end

    subgraph "基础实现"
        Base[BaseOutputParser<T>]
    end

    subgraph "具体解析器"
        JSON[JSONOutputParser]
        Struct[StructuredOutputParser]
        List[ListOutputParser]
        Enum[EnumOutputParser]
        Bool[BooleanOutputParser]
        Regex[RegexOutputParser]
        ReAct[ReActOutputParser]
        Chain[ChainOutputParser]
    end

    Interface --> Base
    Base --> JSON
    Base --> Struct
    Base --> List
    Base --> Enum
    Base --> Bool
    Base --> Regex
    Base --> ReAct
    Interface --> Chain

    style Interface fill:#e1f5ff
    style Chain fill:#e8f5e9
```

### 解析流程

```mermaid
sequenceDiagram
    participant LLM as LLM
    participant Parser as 解析器
    participant App as 应用

    LLM->>Parser: 原始文本输出
    Parser->>Parser: 提取目标格式
    Parser->>Parser: 反序列化/解析
    alt 解析成功
        Parser-->>App: 结构化数据
    else 解析失败
        Parser-->>App: 错误信息
    end
```

## 核心接口

### OutputParser[T any]

泛型输出解析器接口：

```go
type OutputParser[T any] interface {
    // 解析文本输出
    Parse(ctx context.Context, text string) (T, error)

    // 获取格式化指令
    GetFormatInstructions() string

    // 获取输出类型描述
    GetType() string
}
```

`BaseOutputParser[T]` 供嵌入：提供 `GetType`，其 `Parse` 返回 `KindInternal` 错误、`GetFormatInstructions` 返回空串，需由嵌入方重写。

## 解析器类型

### 1. JSONOutputParser[T any]

从 LLM 输出中智能提取和解析 JSON：

```go
type JSONOutputParser[T any] struct {
    strict bool  // 严格模式
}
```

**特性**：
- 支持 markdown 代码块提取
- 智能括号匹配
- 严格/宽松模式切换
- 大文本内存优化

**提取策略**：
1. 尝试提取 ```json ... ``` 代码块
2. 依次尝试每个 `{` 或 `[`，取第一段配平且合法的顶层 JSON；前置文本里的 `{name}`、未闭合的 `[` 会被跳过（未能取出合法 JSON 的起点最多尝试 16 个）
3. 片段解码不进目标类型时（如引用标记 `[1]`），继续尝试后面的顶层片段，不会拆出片段内部的子对象；目标类型为 `any`、`[]any` 时 `[1]` 本身就能解码，会被直接返回
4. 没有合法片段时：严格模式要求括号配对，宽松模式从第一个括号取到文本末尾

```go
// 创建严格模式解析器
parser := NewJSONOutputParser[MyStruct](true)

// 创建宽松模式解析器
parser := NewJSONOutputParser[MyStruct](false)
```

### 2. StructuredOutputParser[T any]

解析自定义格式的结构化文本：

```go
type FieldSchema struct {
    Name        string // 字段名称
    Type        string // 字段类型
    Description string // 字段描述
    Required    bool   // 是否必需
}
```

**支持的格式**：
- `field_name: value`
- `field_name:value`
- `**field_name**: value` (markdown 加粗)

字段名须位于行首，允许缩进、列表或引用前缀（`- `、`* `、`1. `、`2) `、`> `）以及 `**field_name:**` 写法，`id` 不会命中 `paid: ...`。同一行并列多个字段（`a: 1, b: 2`）不支持。

```go
schema := map[string]FieldSchema{
    "task": {Name: "task", Type: "string", Required: true},
    "result": {Name: "result", Type: "string", Required: true},
}
parser := NewStructuredOutputParser[MyOutput](schema)
```

### 3. ListOutputParser

解析列表格式的输出：

```go
// 创建换行分隔的列表解析器
parser := NewListOutputParser("\n")

// 创建逗号分隔的列表解析器
parser := NewListOutputParser(", ")
```

**自动处理**：
- 移除编号前缀：`1.`, `-`, `*`, `•`
- 自动 trim 空行

### 4. EnumOutputParser

限制输出为预定义的枚举值：

```go
parser := NewEnumOutputParser(
    []string{"yes", "no", "maybe"},
    false,  // 不区分大小写
)
```

### 5. BooleanOutputParser

解析是/否、真/假等布尔值：

```go
parser := NewBooleanOutputParser()
```

**支持的值**：
- True: `yes`, `true`, `y`, `1`, `是`, `对`, `correct`
- False: `no`, `false`, `n`, `0`, `否`, `错`, `incorrect`

### 6. RegexOutputParser

使用正则表达式提取多个字段：

```go
parser := NewRegexOutputParser(map[string]string{
    "email": `([a-zA-Z0-9._%+-]+@[a-zA-Z0-9.-]+\.[a-zA-Z]{2,})`,
    "phone": `(\d{3}-\d{3}-\d{4})`,
})
```

### 7. ChainOutputParser[T any]

尝试多个解析器直到成功（降级策略）：

```go
parser := NewChainOutputParser[MyStruct](
    NewJSONOutputParser[MyStruct](true),   // 首先尝试严格 JSON
    NewJSONOutputParser[MyStruct](false),  // 然后尝试宽松 JSON
    NewStructuredOutputParser[MyStruct](schema), // 最后尝试结构化文本
)
```

## ReAct 解析器

### ReActOutput 结构

```go
type ReActOutput struct {
    FinalAnswer string                 // 最终答案
    Thought     string                 // 思考推理
    Action      string                 // 工具名称
    ActionInput map[string]interface{} // 工具输入
}
```

### ReActOutputParser

专门解析 ReAct 模式的 LLM 输出：

```go
parser := NewReActOutputParser()
```

**支持的格式**：
```
Thought: <推理内容>
Action: <工具名称>
Action Input: <JSON格式输入>
Observation: <工具执行结果>
...循环...
Final Answer: <最终答案>
```

`Action Input` 的 JSON 可以跨多行，解析器按括号配平取完整对象；不是合法 JSON 时取该行文本，放入 `{"input": ...}`。

**特殊方法**：

```go
// 验证解析结果：有 FinalAnswer，或同时有 Action 与 ActionInput
err := parser.Validate(output)

// 对同一文本最多调用 maxRetries 次 Parse，返回第一次成功的结果
output, err := parser.ParseWithRetry(ctx, text, 3)
```

`ReActOutputParser` 只提供 `Parse`、`ParseWithRetry`、`Validate`、`GetFormatInstructions`。

## 使用方法

### 基础使用

```go
// 1. 创建解析器
parser := NewJSONOutputParser[MyStruct](false)

// 2. 获取格式指令（用于 prompt）
formatInstructions := parser.GetFormatInstructions()
prompt := "请返回 JSON 格式的结果。\n" + formatInstructions

// 3. 调用 LLM
output := callLLM(prompt)

// 4. 解析输出
result, err := parser.Parse(ctx, output)
```

### 链式降级

```go
// 多层降级：严格JSON → 宽松JSON → 结构化文本
parser := NewChainOutputParser[MyStruct](
    NewJSONOutputParser[MyStruct](true),
    NewJSONOutputParser[MyStruct](false),
    NewStructuredOutputParser[MyStruct](schema),
)

result, err := parser.Parse(ctx, llmOutput)
```

### 解析 ReAct 格式输出

```go
parser := NewReActOutputParser()

// 获取格式指令
instructions := parser.GetFormatInstructions()

// 解析输出
output, err := parser.Parse(ctx, agentOutput)
if err != nil {
    // 处理解析错误
}

// 验证结果
if err = parser.Validate(output); err != nil {
    // 处理验证错误
}

// 使用结果
if output.FinalAnswer != "" {
    // Agent 已完成
    finalResult := output.FinalAnswer
} else {
    // 继续迭代
    toolName := output.Action
    toolInput := output.ActionInput
}
```

## API 参考

### 工厂函数

```go
// 基础解析器
NewBaseOutputParser[T any]() *BaseOutputParser[T]

// JSON 解析器
NewJSONOutputParser[T any](strict bool) *JSONOutputParser[T]

// 结构化解析器
NewStructuredOutputParser[T any](schema map[string]FieldSchema) *StructuredOutputParser[T]

// 列表解析器
NewListOutputParser(separator string) *ListOutputParser

// 枚举解析器
NewEnumOutputParser(allowedValues []string, caseSensitive bool) *EnumOutputParser

// 布尔解析器
NewBooleanOutputParser() *BooleanOutputParser

// 正则解析器
NewRegexOutputParser(patterns map[string]string) *RegexOutputParser

// 链式解析器
NewChainOutputParser[T any](parsers ...OutputParser[T]) *ChainOutputParser[T]

// ReAct 解析器
NewReActOutputParser() *ReActOutputParser
```

### 通用方法

```go
// 解析文本
Parse(ctx context.Context, text string) (T, error)

// 获取格式指令
GetFormatInstructions() string

// 获取类型描述
GetType() string
```

### ReAct 特有方法

```go
// 带重试解析
ParseWithRetry(ctx context.Context, text string, maxRetries int) (*ReActOutput, error)

// 验证结果
Validate(parsed *ReActOutput) error
```

### 错误变量

解析错误是本包 `parsers` 中的哨兵，用 `errors.Is` 判断：`ErrParseFailed`（`KindInternal`）、`ErrInvalidFormat`、`ErrMissingField`、`ErrTypeConversion`（均为 `KindInvalidInput`）、`ErrNoParsers`（`KindInvalidConfig`）。

返回的错误常把哨兵包在另一个 Kind 的外层错误里（例如 `ErrInvalidFormat` 包在 `KindInternal` 中），`errors.KindOf` 读到的是外层 Kind。判断具体原因用 `errors.Is`，不要按 Kind 判断。

## 代码结构

```text
parsers/
├── output_parser.go       # 核心解析器接口和实现
│   ├── OutputParser[T] 接口
│   ├── BaseOutputParser[T]
│   ├── JSONOutputParser[T]
│   ├── StructuredOutputParser[T]
│   ├── ListOutputParser
│   ├── EnumOutputParser
│   ├── BooleanOutputParser
│   ├── RegexOutputParser
│   └── ChainOutputParser[T]
├── parser_react.go        # ReAct 解析器
└── *_test.go              # 测试
```

## 常量定义

### ReAct 标记符

ReAct 标记位于 `constants` 包（`constants/parsers.go`）：

```go
const (
    MarkerThought     = "Thought:"
    MarkerAction      = "Action:"
    MarkerActionInput = "Action Input:"
    MarkerObservation = "Observation:"
    MarkerFinalAnswer = "Final Answer:"
)
```

## 性能优化

- **内存效率**：大文本中的小 JSON 自动 clone
- **低分配**：使用 `strings.Index()` 单次查找
- **并发友好**：所有解析器无状态

## 扩展阅读

- [llm](../llm/) - LLM 集成
- [core](../core/) - 核心执行引擎
