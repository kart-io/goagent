# 依赖图

由 `go list` 从基线 `2068f6a5`（v0.89.0 之后的 master）的非测试代码得到，不含第三方依赖，也不含 `testing`、`scripts`、`cmd`、`examples`。[ARCHITECTURE.md](ARCHITECTURE.md) 的依赖图已按同一份 `go list` 输出重绘，二者一致。

## 主要依赖

箭头表示“导入”。为便于阅读，省略了第 0、1 层的基础包，它们几乎被所有包使用。

```mermaid
flowchart TD
    subgraph L2["第 2 层"]
        llm["llm"]
        store["store"]
        revision["revision"]
        harness["harness"]
        core_durable["core/durable"]
        core_middleware["core/middleware"]
        core_session["core/session"]
        core_budget["core/budget"]
        core_observe["core/observe"]
    end
    subgraph L3["第 3 层"]
        core["core"]
    end
    subgraph L4["第 4 层"]
        tools["tools"]
        workflow["workflow"]
        memory["memory"]
        observability["observability"]
    end
    subgraph L5["第 5 层"]
        builder["builder"]
        a2a["a2a"]
        mcp["mcp"]
        devtools["devtools"]
    end
    subgraph L6["第 6 层"]
        execution["execution"]
        multiagent["multiagent"]
        plugin["plugin"]
        evaluation["evaluation"]
    end
    subgraph L7["第 7 层"]
        management["management"]
    end
    core_budget --> core_durable
    core_durable --> core_session
    core_observe --> core_durable
    core_session --> core_durable
    core_session --> llm
    memory --> core_budget
    memory --> core_durable
    memory --> core_session
    memory --> llm
    memory --> store
    observability --> core_observe
    tools --> core_budget
    tools --> core_durable
    tools --> core_observe
    tools --> harness
    tools --> core
    workflow --> core_budget
    workflow --> core_durable
    workflow --> core_observe
    workflow --> core_session
    workflow --> core
    a2a --> core_durable
    a2a --> tools
    builder --> core_budget
    builder --> core_durable
    builder --> core_middleware
    builder --> core_observe
    builder --> core_session
    builder --> llm
    builder --> core
    builder --> tools
    devtools --> core_observe
    devtools --> core
    devtools --> workflow
    mcp --> core_durable
    mcp --> tools
    evaluation --> core_budget
    evaluation --> core_durable
    evaluation --> llm
    evaluation --> tools
    evaluation --> workflow
    evaluation --> builder
    execution --> core_budget
    execution --> core_durable
    execution --> core_observe
    execution --> core_session
    execution --> llm
    execution --> tools
    execution --> builder
    multiagent --> core_budget
    multiagent --> core_durable
    multiagent --> core_session
    multiagent --> core
    multiagent --> tools
    multiagent --> workflow
    multiagent --> builder
    plugin --> core_middleware
    plugin --> tools
    plugin --> builder
    management --> core_budget
    management --> core_durable
    management --> core_observe
    management --> core_session
    management --> llm
    management --> revision
    management --> tools
    management --> workflow
    management --> builder
    management --> execution
```

`core/durable` 与 `core/session` 在图上互相指向，是因为按目录合并了子包：`core/session` 导入 `core/durable`，反方向的导入来自子包 `core/durable/leasestore`。两者之间没有包级循环，Go 编译器也不允许出现。

## 完整列表

节点按 `scripts/apicheck` 的分层前缀合并。

| 层 | 包 | 直接依赖 |
|----|----|----------|
| 1 | `cache` | `codec`、`errors`、`interfaces` |
| 1 | `core/internal` | `errors` |
| 1 | `core/state` | `codec`、`errors`、`internal` |
| 1 | `core/usage` | `errors`、`interfaces` |
| 1 | `internal` | `errors`、`interfaces` |
| 1 | `skills` | `codec`、`constants`、`errors` |
| 1 | `tools/toolargs` | `codec`、`errors` |
| 1 | `utils` | `errors` |
| 2 | `core/budget` | `codec`、`constants`、`errors`、`interfaces`、`core/usage`、`internal`、`core/durable` |
| 2 | `core/durable` | `codec`、`constants`、`errors`、`interfaces`、`core/internal`、`internal`、`core/state`、`core/session` |
| 2 | `core/middleware` | `constants`、`core/logging`、`errors`、`interfaces`、`core/state`、`internal` |
| 2 | `core/observe` | `core/logging`、`errors`、`interfaces`、`core/usage`、`internal`、`core/durable` |
| 2 | `core/session` | `codec`、`constants`、`errors`、`interfaces`、`core/internal`、`internal`、`core/durable`、`llm` |
| 2 | `core/taskspace` | `codec`、`constants`、`errors`、`interfaces`、`core/durable` |
| 2 | `harness` | `internal` |
| 2 | `llm` | `codec`、`constants`、`errors`、`interfaces`、`core/usage`、`internal`、`utils` |
| 2 | `media` | `codec`、`constants`、`errors`、`llm` |
| 2 | `revision` | `codec`、`constants`、`skills` |
| 2 | `store` | `errors`、`interfaces`、`internal` |
| 3 | `core` | `codec`、`errors`、`interfaces`、`internal` |
| 4 | `memory` | `codec`、`constants`、`errors`、`interfaces`、`core/usage`、`internal`、`core/budget`、`core/durable`、`core/session`、`llm`、`store` |
| 4 | `observability` | `errors`、`internal`、`core/usage`、`core/observe` |
| 4 | `tools` | `codec`、`constants`、`core/logging`、`errors`、`interfaces`、`cache`、`core/state`、`internal`、`skills`、`tools/toolargs`、`utils`、`core/budget`、`core/durable`、`core/observe`、`core/taskspace`、`harness`、`core` |
| 4 | `workflow` | `codec`、`constants`、`errors`、`core/state`、`core/usage`、`internal`、`core/budget`、`core/durable`、`core/observe`、`core/session`、`core` |
| 5 | `a2a` | `codec`、`constants`、`errors`、`interfaces`、`core/durable`、`tools` |
| 5 | `builder` | `codec`、`constants`、`core/logging`、`errors`、`interfaces`、`core/state`、`core/usage`、`internal`、`tools/toolargs`、`core/budget`、`core/durable`、`core/middleware`、`core/observe`、`core/session`、`llm`、`core`、`tools` |
| 5 | `devtools` | `codec`、`errors`、`core/observe`、`core`、`workflow` |
| 5 | `mcp` | `codec`、`errors`、`interfaces`、`internal`、`core/durable`、`tools` |
| 6 | `evaluation` | `codec`、`constants`、`errors`、`interfaces`、`core/usage`、`core/budget`、`core/durable`、`llm`、`tools`、`workflow`、`builder` |
| 6 | `execution` | `core/logging`、`errors`、`interfaces`、`internal`、`core/budget`、`core/durable`、`core/observe`、`core/session`、`llm`、`tools`、`builder` |
| 6 | `multiagent` | `codec`、`constants`、`errors`、`interfaces`、`core/state`、`internal`、`core/budget`、`core/durable`、`core/session`、`core`、`tools`、`workflow`、`builder` |
| 6 | `plugin` | `errors`、`interfaces`、`core/middleware`、`tools`、`builder` |
| 7 | `management` | `codec`、`constants`、`errors`、`interfaces`、`internal`、`skills`、`core/budget`、`core/durable`、`core/observe`、`core/session`、`llm`、`revision`、`tools`、`workflow`、`builder`、`execution` |

## 值得注意的依赖

- `workflow` 不依赖 `tools`，所以图节点不会自动获得工具治理。
- `tools → skills` 来自子包 `tools/skill`。
- `tools → core/taskspace` 来自子包 `tools/taskspace`；`core/taskspace` 只依赖 `core/durable`，不依赖 `core/state`。
- `harness/env` 导入 `internal/dirsync` 与 `internal/processgroup`，不是无内部依赖的叶子包。
- `builder` 的非测试代码不依赖 `memory`，长期记忆由宿主接入。

## 仓库之间

| 仓库 | 依赖 goagent 的方式 |
|------|---------------------|
| goagent-harness | `go.mod` 锁定 v0.89.1 |
| goagent-contrib | 每个模块各自声明版本，基线时点均锁定 v0.89.0，仓库内没有 go.work |
| goagent-examples | `go.mod` 锁定 v0.89.0 |

goagent 不能反向导入前两者，由 `scripts/apicheck` 检查。

## 重新生成

```bash
go list -f '{{$p := .ImportPath}}{{range .Imports}}{{$p}} {{.}}{{"\n"}}{{end}}' ./... | grep ' github.com/kart-io/goagent'
```

以上命令输出逐包的原始依赖；本文按 `scripts/apicheck/main.go` 的 `layers` 前缀合并。
