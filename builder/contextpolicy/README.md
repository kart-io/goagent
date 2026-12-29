# contextpolicy: Context Governance

[English](README.md) | [中文](README_CN.md)

`contextpolicy` keeps long agent conversations within the model context. `Offload` replaces oversized tool results with references that the model reads back page by page, `Compaction` replaces old conversation history with a summary, and `RecallTool` lets the model fetch original messages that were rewritten away. `ResultStore` holds the immutable evidence behind offloaded results. `builder.Build` installs `Offload` and `Compaction` as PreSteps with an identity via `Context.Offloads` and `Spec.Compaction`.

## Usage

```go
offload, err := contextpolicy.NewOffload(contextpolicy.OffloadConfig{
    Store:                contextpolicy.NewMemoryStore(), // durable runs: contextpolicy.NewDurableResultStore(store)
    MaxToolResultRunes:   8000,
    KeepRecentToolRounds: 2,
    ReadPageRunes:        1024,
})
if err != nil {
    return err
}
sessions := session.NewMemoryStore()
compaction, err := contextpolicy.NewCompaction(contextpolicy.CompactionConfig{
    MaxTokens:  100000,
    KeepTokens: 25000,
    Model:      summaryClient, // nil: omit old messages with a note instead of summarizing
})
if err != nil {
    return err
}
recall, err := contextpolicy.NewRecallTool(sessions)
if err != nil {
    return err
}
agent, err := builder.Build(ctx, builder.Spec{
    Loop:       builder.LoopConfig{MaxIterations: 10},
    Client:     client,
    Tools:      []interfaces.Tool{searchTool, offload, recall}, // offload is also the read_context_result tool
    // host confirms read-only; tools with side effects go through a Dispatcher
    ToolOverrides: map[string]tools.MetadataOverride{searchTool.Name(): {Danger: interfaces.DangerLow, ReadOnly: true, UntrustedOutput: true}, "read_context_result": {Danger: interfaces.DangerLow, ReadOnly: true, UntrustedOutput: true}, "recall_history": {Danger: interfaces.DangerLow, ReadOnly: true, UntrustedOutput: true}},
    Compaction: compaction,
    Context: builder.ContextConfig{
        Offloads:   []*contextpolicy.Offload{offload},
        SessionLog: sessions,
    },
})
```

When the host owns the run identity, it supplies the result scope and releases it:

```go
ctx = contextpolicy.WithResultScope(ctx, runKey)
// ... run the agent with ctx; resume it as often as needed ...
// Once the run will never resume, release its evidence:
return offload.Release(ctx)
```

## Key API

| Identifier | Description |
|---|---|
| `NewOffload(OffloadConfig)` | Validates the configuration and returns an `Offload`; it is both a PreStep component and the `read_context_result` tool |
| `Offload.Release(ctx)` | Deletes all evidence and the reference table of the current result scope |
| `Offload.Stats()` | Cumulative number of results this instance replaced with references |
| `NewCompaction(CompactionConfig)` | Validates the configuration, fills in defaults, and returns a `Compaction` |
| `NewRequestBudget(RequestBudgetConfig)` | Request-level token budget accounting and priority trimming across system, anchors, history, memory recall, retrieval evidence, and step `PromptContexts`; system, anchors, and every message of the current turn (from its opening input, including later Steer and retry messages) are never trimmed; each image counts as `constants.DefaultImageTokens` (1500) on top of `Estimate` (`ContextConfig.RequestBudget`) |
| `NewRecallTool(store)` / `NewRecallToolConfig(store, RecallConfig)` | `recall_history` tool reading the session log; must use the same store as `Context.SessionLog` |
| `ResultStore` | Evidence store interface: `PutIfAbsent`, `Get`, `Release`, `PruneReleased` |
| `NewMemoryStore()` | Concurrency-safe in-memory `ResultStore` |
| `NewDurableResultStore(durable.Store)` | `ResultStore` backed by a durable store |
| `WithResultScope(ctx, runKey)` / `ResultScope(ctx)` | Supplies / reads the trusted run ownership for evidence |
| `EstimateTokens(msg)` | Default estimate: one third of the UTF-8 byte count |
| `SummaryMessage(body)`, `IsSummary`, `SummaryBody`, `KeepUserMessages` | Builds / detects summary messages (`llm.KindSummary`) and helpers for custom `Keep` functions |
| `AnchorMessage(state.GoalAnchor)`, `IsAnchor` | Builds / detects a goal anchor message (`llm.KindAnchor`) that compaction always keeps verbatim |

## Behavior Notes

- Limits are caller policy. In `CompactionConfig` and `RecallConfig`, 0 means unlimited (for `RecallConfig.CacheBytes`, no cache) and negative values are rejected. `CompactionConfig.MaxTokens` 0 never compacts proactively; `KeepTokens` 0 means `MaxTokens/4`, so it is required when `MaxTokens` is 0.
- `OffloadConfig.MaxToolResultRunes` must be positive. `ReadPageRunes` 0 returns the rest of the result in one page. Empty `ID`, `Version`, and `Namespace` default to `offload`, `v3`, and `results`; change `Namespace` when switching storage backends.
- `Offload.Reduce` depends only on the conversation and configuration, so repeated calls give byte-identical results. On the final request (`final` true) references are restored to the original text. `MaxFinalRestoreTokens` (0 = unlimited) caps the restored text: the most recent results are restored whole, older ones keep their head and tail with the middle replaced by an omission marker, because the model can no longer read references on that request. The budget must leave room for one marker per result.
- When a request fails because it exceeds the context in a non-durable run, the Builder forces one compaction (`Recover`, keeping only the most recent exchange) and retries. In durable runs (`durable.HasJournal(ctx)`), in-place message replacement on `RequestError` is intentionally skipped so replay intents remain deterministic; rely on proactive `PreStep` compaction (`MaxTokens` with headroom) and/or `RequestBudget` instead.
- Anchors and summaries are identified by `Message.Kind` (`llm.KindAnchor`, `llm.KindSummary`), not by text: `IsAnchor` and `IsSummary` accept only `user` messages with that Kind, so user text that starts with the anchor or summary prefix is treated as ordinary input. Build such messages with `AnchorMessage` and `SummaryMessage`; the prefix constants only render the text. `Kind` is stored in the session log and is not sent to providers. The default `Keep` skips `llm.KindSummary` messages when keeping user utterances.
- Goal anchor messages never enter the compacted span: they are kept verbatim regardless of `KeepTokens` and are not sent to the summary model. Without a summary model, the omission note lists each distinct tool error (`{"error":...,"message":...}` results) with tool name, argument keys, error code, and the first 200 characters of the message.
- `Identity()` of both components covers the ID, version, and limits and enters the durable journal; resuming an old run after a configuration change is rejected. Change `CompactionConfig.Version` when the behavior of `Keep` or `Annotate` changes.
- One `Offload` is shared concurrently by multiple executions, with reference tables separated by result scope. Temporary scopes of non-durable executions are not shared with nested Agents and are released when execution ends; scopes supplied via `WithResultScope` (including durable runs) are released by the host, and the run key must not be reused afterward.
- `ResultStore` never overwrites a logical key with different evidence. After `Release`, late reads and writes for that run key return `contextpolicy.ErrResultScopeReleased` until `PruneReleased` reclaims the tombstone; set its `olderThan` above the longest retry or recovery window and call it periodically.
- `NewDurableResultStore` gives per-run release only when the underlying store implements `durable.Scoped` (such as `durable.FileStore`); otherwise `Release` and `PruneReleased` return errors.
- `RecallTool` takes the session ID from the request context (`tools.WithSessionID`, filled in by the Builder by default), so only the current session can be read.
- `RecallTool` caches each session's log between calls and reads only events appended since the last call; it rereads the last cached event to detect a deleted or recreated session and rereads the whole log when it differs. `CacheBytes` caps the event data cached across all sessions, least recently used sessions are dropped first, and a session larger than the cap is not cached. Only event data counts toward the cap; event headers and decoded messages are also kept, so the cache uses more memory than `CacheBytes`. `NewRecallTool` caches up to `constants.RecallHistoryCacheBytes` (16 MiB); `NewRecallToolConfig` caches only when `CacheBytes` is set.

## See Also

- [Tool Context: Result Offloading and History Compaction](../../docs/guides/CONTEXT_POLICY.md)
- [Composable Orchestration: Context Result Offloading](../../docs/guides/COMPOSABLE_ORCHESTRATION.md#context-result-offloading)
- [Builder API Reference](../../docs/guides/BUILDER_API_REFERENCE.md)
