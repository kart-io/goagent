---
name: goagent-architecture-guardrails
description: Enforces GoAgent repository guardrails: 8-layer import boundaries, codec/json unification, error kernel, wall-clock guard, and clean-break API hygiene. Use before editing or reviewing any PR in goagent.
---

# GoAgent Architecture Guardrails

1. **8-Layer Import Hierarchy**: Verify with `bash scripts/verify_imports.sh` (`0 findings`). Never import higher layers from lower layers or add undeclared top-level packages without updating `scripts/apicheck/main.go`.
2. **Serialization**: Never import `encoding/json`, `encoding/json/v2`, or YAML libraries outside `codec/`; always use `codec/json` and `codec/yaml`.
3. **Error Kernel**: Use `github.com/kart-io/goagent/errors` (`Kind*` + behavioral interfaces `Fault`/`Public`/`Retryable`/`ModelVisible`). Do not recreate central error code tables.
4. **Wall-Clock Guard**: In `core/`, `builder/`, `tools/`, `workflow/`, and `cache/`, never call bare `time.Now()`. Use `internal/execscope.Now(ctx)` or injected `Clock`. Genuine wall-clock calls (lease expiration, monotonic timeouts) require `// wallclock: <reason>`.
5. **Version Strings**: Storage schema versions (`goagent-operation-v2`) stay hardcoded constants; client/service identity versions must use host config or `internal/execscope.BuildVersion()`, never fake `"1.0.0"`.
6. **Pre-Commit Verification**: Run `bash scripts/verify_imports.sh`, `go test ./scripts/apicheck/`, `go vet ./...`, `go test -race ./...`, `make fmt`, and `bash scripts/check_api_compat.sh`.
