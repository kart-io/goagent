#!/usr/bin/env bash
# 带 breaking-change 标签的 PR 会把 API 兼容检查降级为报告，须同时在 CHANGELOG.md 新增破坏性变更条目。
# 用法：scripts/check_breaking_changelog.sh BASE_REF。在仓库根目录运行。
set -euo pipefail

base=${1:?缺少 BASE_REF}
# 按 [Unreleased] 段内的标题数量判断：正文提及、修改旧标题、补记到已发布版本都不算新增条目。
count() {
	local log
	log="$(git show "$1:CHANGELOG.md")" || exit 1
	awk '/^## /{unreleased = /\[Unreleased\]/} unreleased && /^###(#)? +(破坏性变更|[Bb]reaking [Cc]hange)/{n++} END{print n+0}' <<<"$log"
}
before="$(count "$base")"
after="$(count HEAD)"
if ((after <= before)); then
	echo "PR 带 breaking-change 标签，但 CHANGELOG.md 没有新增“破坏性变更”标题的条目（含迁移步骤与原因），见 docs/API_STABILITY.md。" >&2
	exit 1
fi
