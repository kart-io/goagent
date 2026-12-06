---
name: durable-execution-and-workflows
description: Designs recoverable durable operations (core/durable), append-only session journals (core/session), and typed bounded workflow graphs (workflow, multiagent). Use when implementing resumable runs, human approvals, or multi-agent graphs.
---

# Durable Execution & Workflows

## Durable Execution (`core/durable` & `core/session`)

- `core/durable` records named sub-operations (`model/turn/N`, `tool/<CallID>`, `loop/*`) with input intent hashes; it never serializes Go closures.
- Use `session.DurableStore(sessionStore, sessionID)` to store durable snapshots and conversation events in the same append-only journal.
- Use typed `durable.Await` / `WaitFor[T]` for human approvals or external signals.
- Keep `operationVersion` / `inboxVersion` / `fileVersion` as code constants—they are storage schema versions, not release versions.

## Typed Workflows (`workflow` & `multiagent`)

- Build bounded graphs with `workflow.NewGraph[T]()` (`AddNode`, `AddRunnable`, `AddEdge`, `AddBranch`, `AddParallel`).
- Use `Compile` for in-memory `*core.StreamRunnable[T, T]` and `CompileDurable` for resumable `DurableGraph`.
- Reuse `multiagent` presets (`Sequential`, `Loop`, `RouterSupervisor`, `AdversarialReview`) before inventing ad-hoc orchestration loops.
