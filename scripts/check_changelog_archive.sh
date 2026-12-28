#!/usr/bin/env bash
# 归档检查：CHANGELOG.md 新增的版本段，标题与各标题下的条目数须与该版本 tag 处一致；条目措辞可以更正。
# 归档 PR 晚于新条目合并时，git 会无冲突地把新条目并进已发布版本的段，下一版发布说明随之漏掉它们。
# 只查相对 BASE_REF 新增的版本段；tag 不存在（先写段后打 tag）或 tag 处没有条目（补记）时跳过。
# 用法：scripts/check_changelog_archive.sh BASE_REF。在仓库根目录运行，需要本地已有 tag。
set -euo pipefail

base=${1:?缺少 BASE_REF}

# section TEXT NAME：输出 "## [NAME]" 段的正文，去掉首尾空行。
section() {
	local body
	body=$(awk -v h="## [$2]" '/^## /{f = index($0, h) == 1; next} /^\[[^]]+\]: /{f = 0} f && (NF || seen){seen = 1; print}' <<<"$1")
	printf '%s' "$body"
}

# outline TEXT：只留标题与顶层列表项标记，用来发现条目增减而不管措辞。
outline() {
	awk '/^#/{print} /^[-*] /{print "- （条目）"}' <<<"$1"
}

old=$(git show "$base:CHANGELOG.md")
new=$(git show "HEAD:CHANGELOG.md")
rc=0
while IFS= read -r ver; do
	[ -n "$ver" ] || continue
	if grep -qF "## [$ver]" <<<"$old"; then continue; fi
	if ! git rev-parse -q --verify "refs/tags/v$ver" >/dev/null; then
		echo "[$ver] 尚无 tag，跳过"
		continue
	fi
	tagged=$(git show "v$ver:CHANGELOG.md")
	want=$(section "$tagged" "$ver")
	[ -n "$want" ] || want=$(section "$tagged" Unreleased)
	if [ -z "$want" ]; then
		echo "tag v$ver 处没有条目，跳过"
		continue
	fi
	got=$(section "$new" "$ver")
	if [ "$(outline "$got")" != "$(outline "$want")" ]; then
		echo "CHANGELOG.md 的 [$ver] 段与 tag v$ver 处的标题或条目数不一致。发版后新增的条目须移回 [Unreleased]，否则下一版发布说明会漏掉它们。差异（- 为 tag 处，+ 为当前）：" >&2
		diff -u <(printf '%s\n' "$want") <(printf '%s\n' "$got") >&2 || true
		rc=1
	fi
done < <(grep -oE '^## \[[0-9][^]]*\]' <<<"$new" | sed -E 's/^## \[(.*)\]$/\1/')
exit "$rc"
