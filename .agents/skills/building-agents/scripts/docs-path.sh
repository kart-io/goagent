#!/usr/bin/env bash
set -euo pipefail
go list -m -f '{{.Dir}}/docs' github.com/kart-io/goagent
