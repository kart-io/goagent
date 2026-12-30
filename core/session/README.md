# core/session: Session Event Log

[English](README.md) | [中文](README_CN.md)

An append-only session log: the conversation the model sees, turn boundaries, and snapshots of durable operations are all recorded in the same log. For the design and trade-offs see [design document sections 6 and 16](../../docs/design/HARNESS_CORE_DESIGN.md).

```go
store, _ := session.NewFileStore(dir) // or session.NewMemoryStore()

agent, _ := builder.Build(ctx, builder.Spec{
    Loop:   builder.LoopConfig{MaxIterations: 10},
    Client: client,
    Tools:  tools,
    Identity: builder.IdentityConfig{
        SessionID: sessionID,
    },
    Context: builder.ContextConfig{
        SessionLog: store, // history is derived from the log; memory is no longer read
    },
})

// Durable run: durable operation snapshots are written to the same log
ctx = durable.WithJournal(durable.WithExecutionKey(ctx, runKey), session.DurableStore(store, sessionID))
```

The log is append-only and never compacted, so every snapshot write keeps the older ones. The setup above suits agent sessions. A durable graph that the host runs directly saves its whole state at every step; if the state grows with each round, the log grows with the square of the number of rounds. Give such graphs a separate `durable.Store` (`durable.FileStore` on a single host, contrib's `durable/pgstore` across instances), which keeps only the latest snapshot per ID. Once separated, `store.Fork` no longer carries the graph's progress. Graphs inside management tasks still use the session log, because forking and reconciliation depend on it.

## Events

Event identifiers all use `SessionEvent*` from `github.com/kart-io/goagent/constants`, for example `constants.SessionEventUserMessage` and `constants.SessionEventBoundarySnapshot`; the former `session.Type*` entry points have been removed. Event structures such as `session.Event` and `MessageData`, and the log behavior, remain in this package.

| Type | Content |
|---|---|
| `turn/start`, `turn/end` | A turn's input, answer, and usage; when the Builder's `Context.SessionState` is enabled, `turn/end` also carries the state (`session.LastState` takes the last one not undone); an interrupted turn is recorded as `aborted` when the next turn starts |
| `system/message`, `tool/definitions` | System prompts and tool definitions that differ from the previous ones; not part of the conversation, used for export |
| `user/message`, `assistant/message`, `tool/result` | One conversation message; `tool/result` carries the tool name and whether it succeeded |
| `history/rewrite` | A rewrite of existing history (compression, context added by hooks, etc.); `Surface` identifies the replaced range |
| `session/rewind` | Rewind: undoes all events within the range |
| `session/schema` | The session log format version, `{"version":1}`; written in the same `Append` as the session's first `turn/start`; hidden from `management` history |
| `request/manifest` | Per-step composition of one model request (segment source, message count, characters, estimated tokens; no content). Written only when `ContextConfig.RecordRequestManifest` is on; ignored by the session view but visible in management history (`HistoryVisible`); best-effort: a crash between a step's sync and its manifest write leaves that step without one after resume |
| `boundary/snapshot` | One snapshot write from `core/durable`, addressed by execution key |

`DeriveMessages(events)` is the single source of model history: it takes messages in order, `session/rewind` and aborted turns undo the events within their ranges, and `history/rewrite` replaces messages over the remaining events.

`turn/start` and the message events carry `taint`, the sources of untrusted content the run had when they were written. `Recorder.Sync` takes it as an argument, and `session.Taint(events)` returns the union over the events that have not been undone.

## How Recording Works

Before each model request, the Builder compares the conversation actually sent (excluding the system prompt and run context) with the result derived from the log: new messages are recorded one by one, and history rewritten by PreStep, compression, and so on is recorded as a single `history/rewrite`. Therefore every request can be rebuilt from `system + DeriveMessages + run context`, and recording is independent of the specific rewrite method.

- When the previous turn has not ended: if a durable run resumes with the same execution key, it continues that turn (replayed messages match those already recorded and are not duplicated); otherwise that turn is recorded as aborted and its messages do not enter history.
- Only one Agent should write messages to a session at a time; conversation appended by other writers makes the write return `session.ErrSessionConflict`. Durable operation snapshots may be written interleaved with it.
- Both plain streaming chat (`llm.Client`) and the native tool loop are supported; tool-less chat also supports history, durable replay, and Fork.

When a durable run replays the last completed turn with the same execution key and the original input, the Builder uses the history before that turn, appends no new turn or duplicate messages, and re-runs final output validation. Completed replay enables `durable.WithReplayOnly`: `Do` accepts only completed records whose intent and policy match, creates no new operations, and does not execute `run` or `Reconcile`; replay is rejected when the Agent scope changes, records are missing, or an incomplete record is encountered. Authorization and other host callbacks must still ensure on their own that they are read-only and idempotent.

New input, later turns, and sessions that were aborted or rewound use a new execution key. An old execution key cannot reactivate effects that were rewound.

## Storage

`Store` provides `Append` (compare-and-swap on the expected sequence number), `Read`, `List`, `Fork`, and `Lock(ctx, id, name) (lockCtx, unlock, err)`:

- `FileStore`: one JSONL file per session, each line holding all events of one `Append`; an incomplete line left by a crash during writing is ignored on read and truncated before the next append; appends are done inside a session-level flock and fsynced. When `AppendAll` or `Fork` took effect but a later step failed, the error matches `durable.ErrCommitIncomplete`: read again, because retrying as is reports `ErrSessionConflict` or `ErrSessionExists`.
- `MemoryStore`: in-process implementation, for tests.
- PostgreSQL / Lease-backed stores: [`durable/pgstore` in goagent-contrib](https://github.com/kart-io/goagent-contrib/tree/master/durable/pgstore) and `leasestore.SessionStore` implement `Lock` with leases, cancel `lockCtx` with `durable.ErrLeaseLost` upon lease loss, and verify the held lease token on `Append`/`AppendAll` (fencing both conversation events and boundary snapshots).

When implementing your own `Store`, verify the contract with `sessiontest.Run`, passing two instances on the same backend to simulate two processes; backends that implement `Lock` with leases additionally run the takeover, lease-loss cancellation, and conversation/snapshot fencing cases via `Options.Leases`.

Events have independent ownership: after `Append/AppendAll` returns, the caller may reuse the input `Data` and `Surface`; modifying the values returned by `Read` does not change the log or the source and branch of a `Fork`. Events returned by `Recorder.Append`, `OpenRecorder`, and `Recorder.Events` are likewise isolated from the recorder's internal state; modifying an existing return value does not constitute a log update. Custom Stores should keep the same conventions so that in-memory and file backends cannot produce different recovery results.

A first append that fails or crashes before it is fully written leaves an empty file, a partial header, or a header plus a partial batch. Such a session does not exist: `Read` returns `session.ErrSessionNotFound`, `List` omits it, and the ID can be the destination of a `Fork`. The next non-empty append rebuilds the full header, syncs the file and directory, and only then returns success. A complete but invalid header is still refused for both reads and appends, so corrupted data is never overwritten as an empty session.

`Rewind(ctx, store, id, to, expected)` does a compare-and-swap on the last sequence number the caller saw, and returns `session.ErrSessionConflict` if there were new writes in between. Undone events remain in the log; durable operation snapshots are not affected. `Fork` copies a prefix of a session into a new session.

`CheckSchema(events)` checks the raw events of a session (as returned by `OpenRecorder`, not the result of `Active` or `Derive`) against the current schema version and returns `session.ErrSessionSchema` when a `session/schema` event carries another version, or when the log has a `turn/start` but no `session/schema` event (a log from before schema versions). A log without `turn/start` passes, and event position does not matter. The Builder calls it on every path that opens a session, and the memory worker calls it before reading a log; nothing is migrated or backfilled, so use a new session ID or clear the old log. Code that appends `turn/start` itself must write `session.NewSchemaEvent()` in the same `Append`.

`Deleter` is an optional capability: `Delete(ctx, id)` removes a session and all of its events and succeeds when the session does not exist; sessions forked from it are independent copies and stay. `MemoryStore` and `FileStore` both implement it (`FileStore` also removes the session's lock files, except on Windows); the caller must make sure nothing still appends to the session. `sessiontest.Run` also checks a custom Store that implements `Deleter`.

`Validate(events)` checks a complete journal (as returned by `Read(ctx, id, 0)`) and returns the first violation wrapped in `session.ErrSessionInvalidLog`: sequence numbers start at 1 and are consecutive; known event types decode and message roles match the event type; `turn/start` and `turn/end` alternate, and an aborted `turn/end` undoes exactly its own turn; `Surface` appears only on `history/rewrite`, `session/rewind` and aborted `turn/end` and covers earlier events only; an aborted `turn/end` covers every later message of its turn and a rewind ends right before itself. `session/schema` must carry a positive integer version and no `Surface`. Unknown event types are accepted without a `Surface`. A prefix that ends inside a turn is valid. The Builder does not call it on every turn: its own writes are covered by tests, and a failed check on an existing log would leave the session unusable with no repair path. Hosts that hand-write or import events should call it at that entry point, as `management.ForkSession` does before copying a prefix; `sessiontest.Run` checks every log it reads back from a custom Store.

To fork from a point in a durable run and continue: after `store.Fork(ctx, src, dst, seq)`, resume on `dst` with the same execution key (`Identity.SessionID: dst`, `session.DurableStore(store, dst)`). Operations completed before the fork point are replayed and those after it run for real; the original session is unchanged. The fork point should be on a message event (such as the sequence number of a `tool/result`); if it falls between the start and completion of an operation, resuming that operation returns an error the host must handle, just as if the process had crashed there.

## Trajectory Export

```go
traj, _ := session.BuildTrajectory(events)
traj.WriteOpenAI(w)   // {"messages": [...], "tools": [...]}, OpenAI fine-tuning format
traj.WriteShareGPT(w) // {"conversations": [...], "system": "...", "tools": "..."}, LLaMA-Factory sharegpt format
traj.Stats            // call count and failure count per tool
```

What is exported is the conversation the model finally saw (after compression and rewinds). ShareGPT requires the user side and model side to alternate: multiple tool calls or results in the same turn are merged into a JSON array, and a user message immediately following tool results (input appended during the run) is attached after the observation. Text the assistant wrote beside tool calls and message images are left out of ShareGPT; use `WriteOpenAI` to keep them. `WriteOpenAI` writes images as `image_url` content parts and returns an error for an image that has only a `Ref` and no `URL`, so resolve references into `traj.Messages` first.

## Testing

```bash
go test ./core/session/... ./builder/ -run 'Session|Store|Derive|Export|Recorder|Conformance'
```
