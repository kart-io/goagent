# support 组 P2/P3 修复明细

提交号为合入前 `p2/support` 分支上的哈希。

## 1. 逐条结果

### observability（16）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
| --- | --- | --- | --- | --- | --- |
| r2-01（01） | P2 | 已修 | 默认资源属性改为空，`Environment` 生效 | e7e08aec | expected "production" actual "development" |
| r2-02（04） | P2 | 已修（后续，v0.85.0） | 删除三个标签，另加 token 计数器 | – | 2000 条序列后进入 overflow；客服序列 expected 1 actual 0 |
| r2-03（02） | P2 | 已修 | 并发或重复 Shutdown 等首次完成并返回同一结果 | f5f4ebb9 | span 丢失，两次都返回 nil |
| r2-04 | P2 | 已修 | 导出前把 span 中的非法 UTF-8 换成 `?` | ebaddfe4 | `string field contains invalid UTF-8`，整批未收到 |
| r2-06（05） | P2 | 已修 | 追加属性前截断切片容量 | 7fc866aa | DATA RACE；调用方元素被改写 |
| r2-07（03） | P2 | 已修 | 采样沿用上游决定，采样率只管根 span | 7d95249e | 上游未采样，本地仍采样 |
| r2-08（10） | P3 | 已修 | 以错误结束的重放不计时 | 66097845 | Should be zero, but was 1 |
| r2-10（09 前半） | P3 | 已修 | 注册冲突时每次重抛原因 | 54cd8aac | 首次 panic 后 `GetMetrics` 返回 nil |
| r2-11（09 后半） | P3 | 已修 | 手动指标替换标签中的非法 UTF-8 | 9f7acab6 | `label value "查询\xff" is not valid UTF-8` panic |
| r2-12 | P3 | 已修 | 新增标签 `operation.type`，不改既有名称 | b00f9e86 | expected 1 actual 4 |
| r2-13（06） | P3 | 已修 | `RecordError(nil)` 直接返回 | 1d067780 | 空指针 panic |
| r2-14（07） | P3 | 已修 | Header 为 nil 时补空表 | 9d82be8c | assignment to entry in nil map |
| r2-15 | P3 | 已修 | 新增方法 `HTTPCarrier.Values`，读取重复 baggage 头 | 1242dd46 | expected 2 actual 1 |
| r2-17（11） | P3 | 改文档 | 示例结束每个 span，godoc 写明由调用方结束 | 9466a6e2 | Started=3 Ended=1 |
| r2-18 | P3 | 改文档 | 更正 README 中 `ServiceVersion` 默认值 | 8cab960b | 文档写 `1.0.0`，实际是模块版本 |
| R1-08 | P3 | 已修 | 两个耗时直方图改用秒级桶（0.01–120） | 354f3cf0 | bounds=[0 5 10…]，全部落在一个桶 |

r2-04 的测试直接用到 `go.opentelemetry.io/proto/otlp`，它在 `go.mod` 中改列为直接依赖（de0558a4），版本不变。

### utils（9）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
| --- | --- | --- | --- | --- | --- |
| r2-01 | P2 | 已修 | 缓存客户端的共享传输层不能再就地修改 | 45258718 | 乙未关闭证书校验却接受自签证书；乙的请求经过甲的代理 |
| r2-02 | P2 | 已修 | 正文为 `io.Reader` 或 multipart 时不重试 | dc328825 | 各次正文=["订单数据" ""]，err=nil |
| r2-03 | P2 | 已修 | 已收到响应后的本地失败不重发 | 7fed86e6 | 服务端已返回 200/303，PUT 仍执行 3 次 |
| r2-04 | P2 | 已修 | 负重试次数按 0 | a6dd9cb8 | 返回 (nil, nil)，请求未发送 |
| r2-05 | P3 | 已修 | `NewMultiCloser` 复制切片 | b2a9d529 | 一个连接关闭 0 次，另一个 2 次 |
| r2-06 | P3 | 已修 | 调试日志整段删除 query | 3892cf22 | 日志出现 APISECRET |
| r2-07 | P3 | 已修 | 同名请求头只留最新一条 | 5b978037 | 重建 200 次，新值 137 次、旧值 63 次 |
| r2-08 | P3 | 已修 | 负等待时间按 0（与 r2-04 同一提交） | a6dd9cb8 | invalid argument to Int63n panic |
| r2-09 | P3 | 已修 | 无法解析的 URL 整段脱敏 | dde8f745 | 日志含 invalid port ":S3cret" |

### testing（17）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
| --- | --- | --- | --- | --- | --- |
| r2-01（14） | P2 | 已修 | 回放返回记录的失败，不再重试；按状态与失败分类比较 | d78741fd | `diverged=true`，内部操作真实执行 1 次 |
| r2-02（01） | P2 | 已修 | `Turn` 新增 `Images` | 69786f73、c5f205e4 | operation intent or attempt policy changed |
| r2-03 | P3 | 已修 | 恢复输入来源 | bc7e9b8a | input_origin 由 upstream 变空 |
| r2-04（03） | P2 | 已修 | 契约检查工具调用的位置、ID 与参数 | d5863564 | 契约通过，但工具执行 0 次 |
| r2-05 | P2 | 已修 | 取消契约先停止读取，再检查泄漏 | 47ad56a5 | 忽略 ctx 的生产方未被发现 |
| r2-06（05） | P2 | 已修 | `MockStore` 改用内存存储，快照隔离 | 9cd1b353 | 已存的值被改写，actual ["香蕉"] |
| r2-07（06） | P2 | 已修 | 同上，支持元数据过滤 | 9cd1b353 | 未实现 MetadataWriter |
| r2-08（02） | P2 | 已修 | 流式保留结束原因、模型与用量明细 | 77a8a4ce | expected "length" actual "stop" |
| r2-09（04） | P2 | 已修 | 同 r2-06，命名空间不再混淆 | 9cd1b353 | `["华东/上海"]` 的数据被 `["华东","上海"]` 读到 |
| r2-10（07） | P2 | 已修 | 同 r2-06，错误分类与取消行为同真实存储 | 9cd1b353 | 取消的 Put 返回 nil |
| r2-11（08） | P3 | 已修 | 请求历史深拷贝，含图片 | ba0e75aa | expected "第一问" actual "第二问" |
| r2-12（09 部分） | P3 | 已修 | 匹配规则时不持有状态锁 | 4ec66841 | 调用未返回（死锁） |
| r2-13（09 部分） | P3 | 已修 | 先解锁再调用自定义函数 | 75bf50ed | 调用未返回（死锁） |
| r2-14（10、11） | P3 | 已修 | 函数响应写入回复；Reset 清除分块与自定义函数 | 4ef37e8e、95ae8a43 | 回复不含 `{"result":42}`；残留上个用例的内容 |
| r2-15（13） | P3 | 已修 | panictest 不再把已恢复并打印的 panic 判为崩溃 | b5f9cedd | 子进程未正常存活：<nil> |
| r2-16（15） | P3 | 改文档 | README 示例改为可编译的写法，已临时编译运行 | 497a4b04 | assignment mismatch: 1 variable but … returns 2 values |
| R1-12 | P3 | 已修 | 文本增量块补 `Content` | 00be2725 | expected "你好" actual "" |

r2-01 有一处遗留：操作声明了 `Reconcile` 时，回放仍会调用宿主的核对函数，README 已写明。

### devtools（2）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
| --- | --- | --- | --- | --- | --- |
| r2-01（01） | P3 | 已修 | Writer panic 后继续排空队列并计数 | 9c431d7d | expected Dropped 5 actual 0 |
| r2-02（02） | P3 | 已修 | 丢失的汇总事件按所带数量计入 | a63621b9 | expected Dropped 0x65 actual 0x2 |

### examples（7）

| 编号 | 级别 | 结果 | 改法 | 提交 | 修复前的失败证据 |
| --- | --- | --- | --- | --- | --- |
| r2-01 | P2 | 已修 | gemini-verify 的两个流式用例没有用量时判失败 | 4982f895 | 无任何用量却全部通过（期望报错，得到 nil） |
| r2-02（02） | P2 | 已修 | anthropic 六个示例共用 `newProvider` 与同一端点 | 6abcd540 | 设了网关，仍有 4 个请求 CONNECT api.anthropic.com |
| r2-03 | P3 | 已修 | 汇总失败并以非零码退出（与 r2-02 同一提交） | 6abcd540 | 全部请求 401，退出码 0 |
| r2-04 | P3 | 已修 | 审核输入严格解码，`approved` 必填 | d96c37e4 | `{}`、`null`、拼错字段都被当作“人工拒绝”，运行终结 |
| r2-05（03） | P3 | 已修 | 登记前要求订单号非空、金额大于 0 | e8b500a7 | `{"order_id":"A1"}` 直接得到“已退款” |
| R1-01 | P2 | 已修 | 登记比较金额，同一 ID 改金额时拒绝 | 2777a90a | 10 元之后的 800 元未等待审核，返回旧回执 |
| R1-04 | P3 | 已修 | 测试核对完整输出 | 2b515ff9 | 三种改错在旧测试下通过（第一轮报告）；新测试下连同另一种共 4 种全部失败 |

`ANTHROPIC_API_BASE_URL` 保留：删除它会让仍在设置它的人把网关密钥发往官方地址。它为空时，Provider 读 `ANTHROPIC_BASE_URL`。

### 新增（不计入 51）

`testing/replay` 用 `big.Rat` 比较数字，极端指数会被展开。已改为文本规范化比较（6b3433e5、53843985）。证据：单个 `1e-1000000` 约 12ms，十万个元素 30 秒未完成；`1e2000000` 与 `10e1999999` 还会误判为分歧。

## 2. 需拍板或推迟

**observability-r2-02：指标标签取值无上限。（已按 A 修复，v0.85.0）** `llm.tokens`、`memory.size`、`chain.steps` 把每次的数值当标签，序列数超过 SDK 上限后，新的 Agent 会并入 overflow。

| 选项 | 影响 |
| --- | --- |
| A. 删除三个标签，另加 token 计数器（建议） | 根治；使用这些标签的看板和告警要改 |
| B. 数值分桶后保留标签名 | 序列有上限；标签取值含义改变，精确值丢失 |
| C. 不改，只在文档警告 | 无兼容影响；问题仍在 |

建议 A：数值本来就该由指标值表达，span 里也有明细。它删除监控契约中的标签，按约定停手，未改代码。
