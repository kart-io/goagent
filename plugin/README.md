# plugin

Agent 能力包：在 Go 中静态组合工具、提示词片段、循环钩子、中间件与进程级资源，由 `Host` 管理启停，经 `Compose` 合成到 `builder.Spec`。

| 文件 | 内容 |
|---|---|
| `plugin.go` | `Plugin`、`Starter`、`Dependent`、`Contribution`（循环钩子用 `builder.HookRule` 声明） |
| `resources.go` | `Env`、`Resources`、`Lookup` |
| `host.go` | `Host`：依赖排序、启动回滚（插件 `Start` panic 转为 `PanicError` 后同样回滚）、停止 |
| `install.go` | `Compose`、`Only`、`Dispatch` |

使用方式与规则见 [插件指南](../docs/guides/PLUGIN_SYSTEM_GUIDE_CN.md)。
