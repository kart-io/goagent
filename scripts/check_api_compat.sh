#!/usr/bin/env bash
# 比较基线版本与当前工作区的导出 API，稳定包出现不兼容变更即失败。
# 用法：scripts/check_api_compat.sh [BASE_REF]，BASE_REF 默认为最近的 tag。
# ALLOW_BREAKING=1 时只报告不失败（用于已声明破坏性变更的 PR）。
set -euo pipefail
cd "$(dirname "$0")/.."

APIDIFF="golang.org/x/exp/cmd/apidiff@v0.0.0-20261014143641-f0251eb4aa3e"
MODULE="$(go list -m)"
BASE="${1:-$(git describe --tags --abbrev=0)}"
STABLE="scripts/stable-packages.txt"

work="$(mktemp -d)"
trap 'git worktree remove --force "$work/base" >/dev/null 2>&1 || true; rm -rf "$work"' EXIT

git worktree add --quiet --detach "$work/base" "$BASE"
(cd "$work/base" && go run "$APIDIFF" -m -w "$work/base.exp" "$MODULE")
go run "$APIDIFF" -m -w "$work/head.exp" "$MODULE"
go run "$APIDIFF" -m -incompatible "$work/base.exp" "$work/head.exp" >"$work/diff.txt"

# 稳定包取基线与当前清单的并集，删清单行不能绕过检查；早于清单的基线只用当前清单。
packages() { sed -E '/^[[:space:]]*(#|$)/d' "$1" | sort -u; }
packages "$STABLE" >"$work/stable.txt"
: >"$work/breaking.txt"
if [ -f "$work/base/$STABLE" ]; then
  packages "$work/base/$STABLE" >"$work/base-stable.txt"
  comm -23 "$work/base-stable.txt" "$work/stable.txt" |
    sed 's|.*|- ./&: 移出稳定包清单，不再受兼容承诺保护|' >"$work/breaking.txt"
  cat "$work/base-stable.txt" >>"$work/stable.txt"
fi

# 行格式：- ./<包路径>.<标识符>: <变更>；根包为 - ./.<标识符>；整包删除为 - package <完整路径>: removed
awk -v list="$work/stable.txt" -v module="$MODULE" '
  BEGIN { while ((getline p < list) > 0) stable[p] = 1 }
  /^- \.\// {
    sym = substr($2, 3); sub(/:$/, "", sym)
    n = split(sym, parts, "/"); last = parts[n]; dot = index(last, ".")
    pkg = (n > 1 ? substr(sym, 1, length(sym) - length(last)) : "") substr(last, 1, dot - 1)
    if (pkg in stable) print
  }
  /^- package .*: removed$/ {
    pkg = $3; sub(/:$/, "", pkg)
    if (substr(pkg, length(module) + 2) in stable) print
  }' "$work/diff.txt" >>"$work/breaking.txt"

# apidiff 逐包比较，看不到传递暴露的实验类型变化、别名改指向与标准库类型互换，由 exposurecheck 补上。
# 登记表与源码不一致时直接失败，不受 ALLOW_BREAKING 影响。
root="$(pwd)"
if ! (cd scripts/exposurecheck && GOWORK=off go run . -head "$root" -base "$work/base" \
  -stable "$root/$STABLE" -registry "$root/scripts/api-exposure.txt") >>"$work/breaking.txt"; then
  echo "传递暴露登记与源码不一致，按 docs/API_STABILITY.md「传递暴露」更新 scripts/api-exposure.txt。" >&2
  exit 1
fi

if [ ! -s "$work/breaking.txt" ]; then
  echo "稳定包相对 $BASE 无不兼容 API 变更。"
  exit 0
fi
echo "稳定包相对 $BASE 的不兼容 API 变更："
cat "$work/breaking.txt"
if [ "${ALLOW_BREAKING:-0}" = "1" ]; then
  echo "ALLOW_BREAKING=1：已声明破坏性变更，仅报告。"
  exit 0
fi
echo "稳定包出现不兼容 API 变更（见 docs/API_STABILITY.md）：v1.0 前破坏性变更须一步到位、给 PR 加 breaking-change 标签并在 CHANGELOG 写迁移说明；v1.0 后不得在 v1 内破坏。" >&2
exit 1
