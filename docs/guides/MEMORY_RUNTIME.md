# Memory runtime and recovery

[简体中文](MEMORY_RUNTIME_CN.md) · [Memory API](../../memory/README.md)

Long-term memory supplies revocable context. Business inputs, accepted artifacts, approvals, effect receipts and execution budgets belong to the host's durable execution state. Forgetting memory does not erase those records or authorize a write to run again. Hosts that retain personal data in business artifacts must apply a separate retention and deletion policy there.

## Context selection

`memory.Config.ContextLayout == nil` preserves the previous selection and `Identity()` value. To opt into a pinned-record quota, pass `&memory.ContextLayout{CoreRunes: n}`. `CoreRunes` counts full pinned lines and separators inside the existing `RecallRunes` total. Zero excludes pinned records. Pinned records that do not fit cannot return through ordinary ranking; unused pinned space is available to other recalled records. This is a character quota, not a token or billing estimate.

`ExplainSnapshot(ctx, query)` returns a `Snapshot`, a `SnapshotExplanation`, and an error. The explanation describes reference selection and space allocation without including record bodies. `Snapshot` persists references; `Hydrate` filters those references against the current namespace, scope and content revisions. Hydration cannot select replacement memories. Bind namespaces from trusted tenant/user identities.

Builder now supports automatic recall for agents with no tools. Zero-tool agents share the unified execution loop with tool agents (K-01): they no longer commit the separate `plain-memory/1` or `plain-none/1` protocols, and new turns do not write `RecallMode`. A plain-chat turn started under either protocol before the upgrade and not yet finished is rejected on resume (`已开始的纯聊天轮次不能切换为统一循环`), so let such turns finish before upgrading. Completed requests replay without contacting the provider. Before a new physical request, including a recoverable same-turn retry, the builder hydrates the same references again so forgotten content is omitted. An already submitted provider request cannot be recalled.

New plain automatic recall cannot be combined with `RequestHook`. For native tool agents, the host must not copy or modify the automatic recall block in a hook: such changes can break durable intent validation. A new protocol turn with existing model/use records but missing recall records fails recovery instead of silently changing the request.

## Maintenance admission

`Config.Background == nil` retains previous maintenance behavior. Production hosts that need bounded paid maintenance should configure `BackgroundConfig` with:

- A durable `budget.Controller` using a stable window `RootKey`, positive `MaxModelRequests` and `MaxReservedTokens`, and the intended window deadline.
- Positive `MaxInputRunes`, `MaxOutputRunes`, `MaxOutputTokens` and `MaxDerivationsPerPass`.
- Conservative `EstimateChat` and `EstimateEmbedding` functions. `EstimatorVersion` must equal the budget's `TokenPolicyVersion`.
- `SingleRequestClients: true`, a host assertion that the underlying model and embedding clients neither retry nor split one call into several physical requests. Disable such behavior in provider wrappers before making this assertion.

Every physical maintenance request, including malformed-JSON repair and embedding, needs its own admission and evidence. The persisted namespace/scope request sequence prevents key reuse after restart. Unknown usage remains unknown. Maintenance strips foreground journal, lineage and budget bindings while preserving cancellation and deadlines. Online `Recall`/`Remember` embeddings need their own host admission; they cannot borrow this background window.

Community and reflection work records persist dirty/done progress, technical attempts, retry time, pause state and the blocked budget window. Each pass starts at most `MaxDerivationsPerPass` derivations per namespace/category. Technical failures use bounded backoff and pause after five attempts. Control-state settlement persists even when `MaxStateBytes` is exhausted; derived bodies and new business records still obey that limit. Oversized input pauses before a request. A new budget window releases budget blocking only: it does not reset technical failures. Reusing the same window after restart retains its spent quota.

After repairing a technical problem, a host may explicitly call `MarkDerivationsDirty` in the affected namespace. This registers both community and reflection work and clears their technical pause/attempt state. It preserves the budget blocking key and physical-request sequence. Ordinary input changes do not silently reset a paused derivation. Deletion and index cleanup remain eligible when model quota is exhausted; failed index updates remain queued for repair.

Workers sharing a store may have different community capabilities. A worker with `Graph` or `Communities` disabled leaves community progress and its queue registration pending for a capable worker. If no capable worker is deployed, that category remains pending without paid requests. `Run` waits its normal polling interval when no extraction jobs were taken; unsupported derivations do not trigger immediate retries. Deploy a capable worker to drain community work.

## Storage upgrade and rollback

The memory state writer now uses `/4`. It reads real `/2` and `/3` state and preserves derivation progress through cloning, incremental commits, compaction and scope operations. Old readers reject `/4`; mixed old/new writers are unsupported.

1. Stop agents and maintenance writers sharing the store. Back up the complete durable store and external index, and retain the deletion log for the rollback window.
2. Deploy the new reader/writer to every participating process. Resume existing execution with the same graph, member manifests, approval keys and budget roots.
3. Exercise recall and deletion, then run maintenance to reconcile derived indexes. Do not clear pending work or attention records to make an upgrade appear successful.
4. To roll back data, restore the compatible backup and replay deletions since that backup. Replacing only the binary cannot downgrade `/4`; restoring a backup without deletion replay can resurrect forgotten content.

Changing layout changes new memory identity. Do not change it inside an in-flight durable run. Background controller configuration is runtime admission policy and does not enter memory identity. Namespace/scope validation still applies to every restored snapshot.

## Capacity planning

All records, graph data and pending jobs of one namespace live in a single state that is decoded whole on every read (`StateCacheBytes` caches the decoded result). `MaxRecords` defaults to 0 (unlimited) and `MaxStateBytes` to 8 MiB; `TestStateBenchmarkReport` in `memory/README.md` measured a single graph-enabled namespace nearing that limit at about 5,000 records.

- Deployments that enable `Graph` (or `Communities`) should set `Retention.MaxRecords` explicitly, no higher than 4,000, so body, graph and completed jobs keep headroom. Beyond it the lowest-scored unpinned records are evicted.
- Raise `MaxStateBytes` only after evaluating `StateCacheBytes` and decode latency.
- Use one namespace per tenant or user; do not put a whole tenant's memory in one namespace.
- Recall with `Query.Time` over-fetches only `K*16` vector candidates; when more out-of-window records are more similar than that, in-window records can still be missed.

## Shared namespaces

`memory.WithSharedNamespaces` adds up to four read-only namespaces to recall. The host passes the current grants on every call; a restored snapshot reads only the intersection of its persisted read set and the current grants. Once a session has any turn that read a shared namespace, all later extraction jobs of that session (including compensation and aborted jobs) take user messages only, and `memory_save`, `memory_replace` and `memory_forget` are rejected in turns that read shared namespaces. Later turns of a session that read a shared namespace are covered too (the session is identified from the context and `Config.Sessions`). A member session created by multiagent handoff inherits the restriction from its delegating sessions when both use the same `Config.Sessions` store. In a graph, once a node has been granted a shared namespace, later nodes are restricted as well, including after a resume. Turns record `TurnStart.InputOrigin`; inputs delivered through multiagent handoff, `workflow.Adapt` and `tools.NewRunnableTool` are marked `session.InputOriginUpstream` automatically, a graph entry node that receives the user's own words can keep the graph caller's origin with `workflow.InheritInputOrigin`, hosts declare it with `session.WithInputOrigin`, and turns marked upstream are dropped from user-only extraction. The framework cannot detect upstream output a host feeds in as a plain user input without declaring it. A shared `Forget` deletes cache entries physically only through the `OnErase` of the instance that performed it, so under `EraseRequired` turns that read shared namespaces are not cached unless the host sets `ModelCache.AllowSharedRead` after configuring `OnErase` on every instance that can write them. Before rolling back to a version without this feature, let in-flight jobs of sessions that read shared namespaces finish. Capacity: each shared namespace is one more state read per recall (`TestSharedRecallBenchmark`, 2,000 records each: full recall p95 3.0ms hot / 19.1ms cold private-only vs 3.4ms / 47.7ms with 4 shared namespaces, one local run, order of magnitude only); keep to the 4-namespace limit and size each like a private namespace (see Capacity planning).

## Verification and evaluation

The Harness planning example demonstrates local source processing and durable waits. Integration coverage includes actual nonempty recall, forgetting between requests, separate online/background budgets, unknown write effects and real process restarts. These checks establish execution and recovery contracts. Model answer quality, parallel latency and layout savings require separate live trials; offline results do not establish those benefits.

For a layout comparison, copy one already formed memory snapshot into isolated stores for nil-layout and quota-layout runs. Use the same context cap and raw history for the no-memory baseline. Charge formation, foreground answering and an independent judge separately, count every retry at the physical boundary, and retain failed and unstarted trials in the preregistered denominator. References support traceability; their existence alone does not prove a conclusion.
