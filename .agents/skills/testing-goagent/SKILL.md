---
name: testing-goagent
description: Writes deterministic, race-safe GoAgent tests using testing/agenttest, testing/mocks.ScriptedClient, FakeClock, and contract test suites. Use when adding unit, integration, or driver tests.
---

# Testing GoAgent

## Default Test Harness (`testing/agenttest`)

Prefer `agenttest.New(t, ...)` over manual Store/Scope/Dispatcher boilerplate:

```go
h := agenttest.New(t, agenttest.WithDurable())
h.Freeze()
disp := h.NewDispatcher(tools.DispatchConfig{}, myTool)
agent := h.BuildAgent(builder.Spec{Loop: builder.LoopConfig{MaxIterations: 10}, Client: mocks.NewScriptedClient(...), Tools: disp.Tools()}, "my-agent")
out, err := agent.AsRunnable().Invoke(h.Context(), "prompt")
```

- Control time deterministically with `h.Freeze()` and `h.Travel(d)`—avoid `time.Sleep` for TTL, budget deadlines, or timestamp assertions.
- Assert observations with `h.AssertEventType(...)` / `h.AssertNothingReported()`.
- For `cache.SimpleCache` TTL tests, pass `cache.WithClock(h.Clock().Now)`.

## Contract Test Suites

When implementing or modifying storage or LLM adapters, run the corresponding contract suite:
- Durable stores: `core/durable/storetest`
- Session stores: `core/session/sessiontest`
- Caches: `cache/cachetest`
- Streaming LLM clients: `testing/llmtest.RunToolStreamClientContract`
