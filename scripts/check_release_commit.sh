#!/usr/bin/env bash
# 发布校验：TAG 指向的提交须在 origin/master 上，且有 CI（ci.yml）通过的 push 运行；手推的 tag 因此不能绕过 CI 发版。
# 用法：REPO=owner/name scripts/check_release_commit.sh TAG。在仓库内运行，需要完整历史与 gh。
set -euo pipefail

tag=${1:?缺少 TAG}
: "${REPO:?缺少 REPO}"

sha=$(git rev-parse --verify "refs/tags/${tag}^{commit}") || {
	echo "::error::找不到 tag ${tag}" >&2
	exit 1
}
git fetch -q --no-tags origin master
git merge-base --is-ancestor "$sha" FETCH_HEAD || {
	echo "::error::${tag} 指向的提交 ${sha} 不在 master 上，拒绝发布" >&2
	exit 1
}
count=$(gh api "repos/${REPO}/actions/workflows/ci.yml/runs?head_sha=${sha}&event=push&branch=master&status=success&per_page=1" --jq '.total_count')
[ "$count" -ge 1 ] || {
	echo "::error::${tag} 指向的提交 ${sha} 没有 CI 通过的 push 运行，拒绝发布；CI 未跑完时待其通过后重跑本作业" >&2
	exit 1
}
echo "${tag} -> ${sha}：在 master 上且 CI 已通过"
