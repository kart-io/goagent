# 模型响应后钩子（ResponseHooks）设计

> 后续变更：v0.82 起零工具对话并入统一执行循环（K-01），ResponseHooks 对零工具 Agent 与普通 `llm.Client` 同样生效。下文“不覆盖纯文本路径”“`Build` 时报错”及 `readPlainModelTurnWithIntent` 的说法不再适用。

## 背景

488f235d 删除了 `core.Callback`。原先每个回调方法都返回 error，宿主可以在多个位置借它拒绝执行结果。删除之后，各位置的替代入口如下：

| 原回调 | 现在的入口 | 能否拒绝 |
|---|---|---|
| Agent `OnEnd` | `Output.OutputValidators`；`AsRunnable` 还会用 `StreamRunnable.WithFinalValidator` 再检查一次 | 能 |
| `StreamRunnable` 的 `OnEnd` | `StreamRunnable.WithFinalValidator` | 能 |
| `OnToolEnd` | `tools.Pipeline.Post`，`PostDecision.Replace` 可替换结果 | 能 |
| `OnLLMEnd` | 没有统一入口：工具调用回合只能逐个调用地走 `Pipeline.Pre`，最终回答走 `TurnStopping` | 部分 |
| `Runnable.WithCallbacks` | 在 `workflow.Graph` 中接一个返回 error 的 `RunnableFunc` 节点 | 能 |

缺口在 `OnLLMEnd` 原来的位置：模型每次成功响应后，宿主找不到一个统一的地方查看整个响应并拒绝它。下面这些检查目前要么做不到，要么得分两处写：

- 看工具调用回合的全貌：一次调了几个工具、组合是否合理、调用旁边的说明文字是否合规；
- 看 `ReasoningContent`、`ResponseModel` 这类既不进工具调用、也不进最终回答的字段；
- 让最终回答和工具调用回合共用同一套内容规则（敏感词、格式），不用在 `Pipeline.Pre` 和 `TurnStopping` 里各写一份。

## 目标与非目标

目标：

- 在原生工具循环里，每次模型成功响应后、框架消费这个响应之前，加一个只读的拒绝点；
- 声明、排序和失败策略复用现有的 `HookRule` 与 `tools.HookSpec`，插件也能贡献这个钩子。

非目标：

- 不改写响应。改写最终回答用中间件，替换工具结果用 `Pipeline.Post`。
- 不提供“拒绝后让模型重答”。最终回答要纠正，用 `TurnStopping` 续跑；单个工具调用要退回，用 `Pipeline.Pre` 返回反馈。理由见“未采用的方案”。
- 不覆盖纯文本路径，即没有工具、或客户端不是 `llm.ToolStreamClient` 的情况。纯文本路径的终态检查仍用 `OutputValidators`，适用范围与 PreStep、RequestHooks、TurnStopping 一致。
- 不覆盖不是由模型这一步产生的内容：`PreStepResult.Halt` 的答案、`ReturnDirectTools` 的工具结果，以及被 Redirect 取消的请求已经流出、又追加进历史的部分文本。前两类最终会交给 `OutputValidators` 检查；Redirect 的部分文本不经过任何拒绝点，这与现状相同。

## 接口

```go
// ModelResponse is one successful model response in the native tool loop.
// It is a copy: changes made by a hook are not applied. The response has
// passed the loop's own structural checks but may still be empty (when no
// re-ask is left) or contain tool calls that the step did not offer or whose
// arguments are invalid (when Loop.ToolErrorFeedback hands them back to the
// model).
type ModelResponse struct {
	// Step is the index of the model request within the turn.
	Step int
	// Final is the same as Step.Final.
	Final            bool
	Content          string
	ReasoningContent string
	ToolCalls        []llm.ToolCall
	FinishReason     string
	// ResponseModel is the model reported by the provider; empty means unreported.
	ResponseModel string
}

// ResponseHook runs after a model response is received and before the loop
// acts on it; returning an error aborts the run. It must be deterministic and
// free of side effects: it may run more than once for one response.
type ResponseHook func(ctx context.Context, resp *ModelResponse) error
```

不暴露 `Usage`：用量统一走 `UsageHook`，而且缓存命中的回合本来就不带用量。也不暴露 `ProviderState`：它是供应商私有的原始 JSON，钩子用不到，而且没法保证只读。也不暴露“是否来自缓存”：同一个钩子还要在缓存校验里执行（见“模型缓存”），那里命中与写入两条路径的取值固定，判定若依赖它，缓存校验与循环里的结论会不一致；缓存命中情况已经由 `model_cache_hit` 事件与 `model_cache_hits` 元数据提供。

`HooksConfig` 新增字段：

```go
ResponseHooks []HookRule[ResponseHook] `json:"-"`
```

`tools/hookspec.go` 新增阶段：

```go
// StagePostModel runs after a model response is received (builder.HooksConfig.ResponseHooks).
StagePostModel HookStage = "post_model"
```

阶段规则与 `StagePreModel` 相同：模式只能是 `HookEnforce`，失败策略只能是默认或 `FailOpen`。钩子是只读的，`HookSpec.Writes` 应留空。

## 执行位置

钩子插在 `builder/tool_events.go` 循环主体里的以下位置：

```mermaid
flowchart TD
  A[requestTurn 返回响应] --> B{被 Redirect 取消?}
  B -- 是 --> R[追加纠正后重新请求，不经钩子]
  B -- 否 --> C[累计 Usage 与 model_calls 元数据]
  C --> D{本步无可用工具、仍返回工具调用，且不能交还模型?}
  D -- 是 --> E[报错]
  D -- 否 --> F{空回答且还能重问?}
  F -- 是 --> G[追加重问提示，进入下一轮]
  F -- 否 --> H[ResponseHooks 按 Priority 顺序执行]
  H -- 任一返回错误 --> X[运行失败，返回该错误]
  H -- 全部通过 --> I{有工具调用?}
  I -- 否 --> J[handleFinalAnswer：Steer 唤醒、TurnStopping]
  I -- 是 --> K[executeToolBatch：prepareToolCalls、Pipeline.Pre]
```

选这个位置的理由：

- **在 Usage 累计之后**：被拒的响应已经真实发生并计费，用量统计不能漏掉。
- **在框架的结构检查之后**：越界工具调用该报错的已经报错，可重问的空回答已经重问。钩子仍可能看到两类响应：重问额度用完后的空回答（持久运行里这类回合在落盘校验时就已报错，到不了钩子）；`ToolErrorFeedback` 开启时，名字不在本步工具集里或参数不合法的调用。这些调用要到 `prepareToolCalls` 才转成反馈，而钩子放在那之前，是为了让拒绝先于任何工具动作。
- **在 `handleFinalAnswer` 与 `executeToolBatch` 之前**：被拒的响应不会进入对话历史，也不会触发工具、Steer 唤醒或 `TurnStopping`。

钩子对每个到达这个位置的响应都执行，包括 `TurnStopping` 续跑或 Steer 唤醒之后的响应、最终回合的 `ReturnDirectTools` 调用，以及缓存命中的回合。`TurnStopping` 只在最终回答、且收件箱里没有待处理 Steer 时才执行；即使记录了 `turn_stopping_skipped`，钩子也照样执行。

## 语义

- **只读**：钩子拿到的是副本，`ToolCalls` 用 `slices.Clone` 复制（`llm.ToolCall` 只有值字段）。钩子改了副本也不生效，所以不必像 `RequestHooks` 那样在 `FailOpen` 时恢复现场。
- **拒绝**：钩子返回非 nil 错误时，运行失败，原样返回这个错误，与 `RequestHook` 相同；后面的钩子不再执行。声明了 `FailOpen` 的钩子失败时会被跳过，并发出 `hook_fail_open` 事件；调用 ctx 已结束或钩子返回取消/超时类错误时不跳过。跳过判定由 `failOpenSkips` 统一，`runRule` 与缓存校验共用。
- **panic**：由 `callHook` 转成错误，按拒绝处理。
- **已流出的内容**：文本增量在模型流式返回时已经发给消费方，钩子拒绝时撤不回来。这和 `OutputValidators` 的约定一致：失败时不发布成功终态，也不回滚已经发生的效果。需要先检查再展示的宿主，应把内容缓冲到 `done` 事件之后再展示。
- **模型缓存**：被拒的响应不写入缓存，读到被拒的缓存条目也不复用。做法是把钩子并入 `readJournaledTurn` 的 `cacheable` 校验，`modelCacheEntry.store` 遇到 `cacheable` 失败就跳过写入，`lookup` 遇到 `cacheable` 失败会发出 `model_cache_invalid`，删除该条目，并按未命中处理，随后照常发出真实请求。这样，规则收紧之前已经缓存的响应也会被清掉；否则同样的输入会一直命中那条被拒的响应，宿主重试也走不出来。代价是被拒的缓存条目会多花一次真实调用，而真实响应若仍被拒，循环里会照常中止运行。具体约定：
  - `readJournaledTurn` 新增一个响应检查参数，由 `requestTurn` 按本步的 `round`、`final` 构造，钩子看到的 `Step`、`Final` 与循环里相同。同一条缓存条目在另一步被读到时按那一步的值判定，判定不同就按上面的规则删除。
  - 缓存校验里，钩子出错（含 panic，经 `callHook` 转成错误）只表示“不缓存”或“按未命中处理”，不中止运行，也不发 `hook_fail_open` 事件；声明了 `FailOpen` 的钩子出错按通过处理，与循环里跳过该钩子的结论一致。中止运行只发生在循环里的那一次执行。
  - `lookup` 时 ctx 已取消或超时，校验失败不删除条目，只按未命中处理：这时的失败不代表钩子拒绝。
  - 缓存校验先过 `cacheableTurn` 与 `validateDurableTurn(…, allowEmpty=false, feedback=false)`，所以空回答、`ToolErrorFeedback` 下的越界调用不会到达缓存校验里的钩子，只在循环里执行一次；反过来，缓存校验也会对随后在循环里报错（如“最终回答回合未提供工具”）的响应执行钩子。
  - 一个响应最多触发钩子两次：命中时 `lookup` 一次、循环一次（命中后不再 `store`）；未命中时 `store` 一次、循环一次。持久回放不经过缓存，只有循环里一次。这就是要求钩子确定、无副作用的原因。
  - 纯文本路径的 `readPlainModelTurnWithIntent` 有自己的 `cacheable`，不受影响。
- **持久运行**：钩子结果不写入日志。恢复时模型回合从日志回放，钩子在回放的响应上重新执行，所以钩子必须是确定的、没有副作用的，这与 `RequestHooks` 的要求相同。`validateDurableTurn` 在回合落盘前已经通过，因此被拒的运行恢复后会得到同样的拒绝；宿主放宽规则后再恢复，运行可以继续。钩子集合不进入 `hookIntent`，增删钩子不会让恢复因意图变更而失败，需要宿主通过 `workflow.DurableConfig.Version` 管理，这也与 `RequestHooks` 相同。
- **会话日志**：被拒的响应没有追加到 `loop.messages`，因此不会写入会话日志。
- **与 `OutputValidators` 的关系**：钩子看的是模型原始响应，`OutputValidators` 看的是中间件处理后的 `AgentOutput`。同一个最终回答会先后各检查一次；中间件改写过的话，两者看到的内容不同。

## 构建期校验与插件

- `validateHooks` 加入 `hookSpecsOf(tools.StagePostModel, b.config.ResponseHooks)`：名字跨阶段唯一，钩子不能为 nil，模式和失败策略须受该阶段支持；
- `validateLoopCapabilities` 的列表加入 `{"ResponseHook", len(b.config.ResponseHooks) > 0}`，纯文本路径在 `Build` 时报 `INVALID_CONFIG`；
- `config_snapshot.go` 加入 `copy.ResponseHooks = sortedRules(config.ResponseHooks)`，按 Priority 稳定排序；
- `plugin.Contribution` 新增 `ResponseHooks`；`plugin/install.go` 的 `hookRules`、`addHookNames`、`mergeSpec`（`filterRules(pluginRules(...))` 与 `slices.Concat`）同步加入。名字照例改写为 `plugin/<插件名>/<Name>`，`RemoveHook` 能命中它。漏掉 `addHookNames` 的话，`RemoveHook` 会把合法的名字报成 NotFound。

## 未采用的方案

1. **钩子返回决定，支持“拒绝并要求重答”**（类似 `TurnStopping` 的 `continueWith`）。最终回答的纠正已经由 `TurnStopping` 负责，它有额度（`Blocked`），还要求续跑后至少剩一步可以带工具；工具调用回合的纠正交给 `Pipeline.Pre` 返回反馈。再加一个重答通道，就得重新定义它和这两者之间的额度、顺序和持久回放，复杂度和需求不相称。等有实际场景，再另行设计。
2. **允许改写响应**。改写会让日志里的模型回合和实际执行的内容对不上，回放时还得另外记录改写结果；而改写最终回答已经可以用中间件做。
3. **结果写入日志（`journaled`）**。钩子只返回 error，没有可以回放的结果；要求确定性也与 `RequestHooks` 的约定一致。
4. **被拒后只在文档里提醒宿主清缓存**。这会把一个必然出现的问题推给每个宿主，并入 `cacheable` 的代价更小。

## 影响面

| 位置 | 改动 |
|---|---|
| `tools/hookspec.go` | 新增 `StagePostModel`，`stageRules` 加对应条目 |
| `builder/loop_hooks.go` | 新增 `ModelResponse`、`ResponseHook`、`checkResponse` |
| `builder/config_options.go` | `HooksConfig.ResponseHooks` |
| `builder/hooks.go`、`builder/capabilities.go`、`builder/config_snapshot.go` | 校验、能力检查、排序 |
| `builder/tool_events.go` | 在上图位置调用 |
| `builder/durable_turn.go`、`builder/loop_hooks.go`（`requestTurn`） | `readJournaledTurn` 新增响应检查参数并入 `cacheable`；`requestTurn` 按 `round`、`final` 构造并传入 |
| `builder/model_cache.go` | `lookup` 在 ctx 已取消时不删除条目 |
| `plugin/plugin.go` | `Contribution.ResponseHooks` |
| `plugin/install.go` | 校验的 `hookRules`、`checkRemovals` 的 `addHookNames`、`mergeSpec` 的局部变量、`filterRules(pluginRules(...))` 与 `slices.Concat` |
| 测试 | 最终回答被拒；工具调用回合被拒，且工具没有执行；`FailOpen` 跳过；panic 转成错误；改副本不生效；按 Priority 排序；纯文本路径 `Build` 报错；钩子为 nil 或模式非法时报错；持久运行恢复后在回放的响应上重新执行；被拒响应不写缓存，已有的被拒缓存条目被删除并改发真实请求；缓存校验里钩子 panic 或出错只表示不缓存、不中止运行；`FailOpen` 钩子出错时响应照常写缓存；ctx 取消时不删除缓存条目；可重问的空回答不到达钩子，重问额度用完后的空回答到达钩子；`ToolErrorFeedback` 下未提供的工具调用到达钩子；最终回合的 `ReturnDirectTools` 调用到达钩子；`TurnStopping` 续跑后的第二个响应也执行钩子；插件贡献、`RemoveHook` 命中、`Only` 排除 |
| 文档 | `README`、`builder/README`、`docs/api/CORE_API.md`、`docs/guides/EXTENSION_CONTRACT`、`BUILDER_API_REFERENCE`、`EXECUTION_ACCEPTANCE`（中英版）；CHANGELOG 新增条目，并在第 29 行回调删除的迁移说明里补上拒绝结果的替代入口 |

全部是新增 API，不破坏现有调用方。

## 同批文档修正

下列位置还在描述已经删除的完成回调，这次一并改正：

- godoc：`core/stream_runnable.go:47`、`builder/events.go:42`；`plugin.Contribution` 的注释称“持久运行的意图由全部钩子的 Name@Version 组成”，实际只有 `PreStep` 与 `ToolFilters` 进入 `hookIntent`，一并改正；
- `docs/guides/` 中英两版：`QUICKSTART`（第 5 行）、`PRIORITY_CAPABILITIES`（第 52 行）、`EXECUTION_CONTRACT`（第 20、181 行；第 181 行“回调可改写输出，因此再次验收”的论断要改成“中间件可改写输出”）、`EXECUTION_ACCEPTANCE`（第 9、23 行）、`NATIVE_ORCHESTRATION`（第 179 行）；
- `workflow/README` 中英两版第 118 行：`workflow` 包里已经没有图完成回调，“全部选中节点及图完成回调成功”改为“全部选中节点成功”；
- `docs/design/DESIGN_OVERVIEW.md`（owner 同意本次修改）：第 7 行删去完成回调；第 8 行的扩展点列表补上 `ResponseHooks`；全文的 builder `With*` 选项都已不存在，改为 `Spec` 字段（如 `Hooks.PreStep`、`Context.SessionLog`、`Loop.MaxIterations`、`Identity.AgentID`）；
- `docs/design/FLOW_DIAGRAMS.md`（owner 同意本次修改）：原生工具循环流程图在 `requestTurn` 之后补 `ResponseHooks` 节点，拒绝时以错误结束；`With*` 选项同样改为 `Spec` 字段。

不改的位置：

- `llm/stream_client.go:101` 的 `OnComplete`：这是流式客户端现有的回调，没有过时；
- `DispatchConfig.OnResult`（`FLOW_DIAGRAMS` 第 99 行、`DESIGN_OVERVIEW` 并发一节）：现有的工具结果回调，没有过时；
- CHANGELOG 的历史条目：保留原文；
- `docs/design` 下其它已有文档。
