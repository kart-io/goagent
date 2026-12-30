# GitHub Workflows

This directory contains GitHub Actions workflows for CI/CD automation.

## Workflows

### 🔄 CI (`ci.yml`)

**Trigger**: Push to `master`/`develop`, Pull Requests

**Purpose**: Continuous Integration

**Actions**:
- Verify import layering compliance
- Run the full test suite with race detection (the only full run on a PR)
- Check coverage gates from `scripts/coverage-gates.txt`; on PRs, post the gate table as a comment
- Check formatting and run linters (golangci-lint)
- Build and run the offline host example
- Upload coverage to Codecov when the `CODECOV_TOKEN` secret is configured

**Usage**: Automatically runs on every push and PR

---

### 🏷️ Auto Tag (`auto-tag.yml`)

**Trigger**:
- `workflow_run`: workflow "CI" completed (only `push` to `master`, conclusion `success`, same repository)
- Manual dispatch (`master` only), see "Release gating" below

**Purpose**: Tag a commit that CI has already verified. A release never depends on CI results arriving afterwards.

**Actions**:
- `gate` job: decide whether to release and which SHA (see "Release gating")
- `auto-tag` job: analyze commits since last tag, calculate the bump, generate the tag message, create and push the tag, dispatch the release workflow, push the `CHANGELOG.md` archive branch

**Supported Commit Types**:
- `feat:` → MINOR version bump (v1.0.0 → v1.1.0)
- `fix:`, `perf:`, `refactor:` → PATCH version bump (v1.0.0 → v1.0.1)
- `feat!:` or `BREAKING CHANGE:` → MAJOR version bump (v1.0.0 → v2.0.0); MINOR while the version is 0.x. From v2 on, the module path in `go.mod` must already end in the matching `/vN`; otherwise the job fails before tagging, because Go cannot use such a version
- `docs:`, `test:`, `chore:`, `ci:`, `style:`, `build:` → no release
- Non-conventional titles on the `master` first-parent line, such as merge commits → no release, unless no commit gave a bump and the commit added entries to `[Unreleased]` in `CHANGELOG.md`: a new `### 破坏性变更` or `### Breaking change` heading, or a new entry under one, gives the breaking level, a new entry under `### 新增` or `### Added` gives MINOR, any other new entry gives PATCH. Archiving a released section only moves entries out, so it does not release
- When the commits alone give MINOR or PATCH but a commit since the last tag added a `### 破坏性变更` or `### Breaking change` heading, or an entry under one, to `[Unreleased]`, the bump is raised to the breaking level (MAJOR, or MINOR while 0.x). Other headings, such as `### 行为变更`, do not raise it.
- Only stable tags (`vX.Y.Z`) count as releases and as the base for the next version. A pre-release tag such as `v1.0.0-rc.1` does neither.

**Usage (Automatic)**:
```bash
# Commits following conventional commit format automatically trigger releases
git commit -m "feat(llm): add Claude 3.5 Sonnet support"
git push origin master
# → CI runs; once it succeeds on that commit, auto-tag creates v1.1.0 (if current version is v1.0.0)
```

**Usage (Manual)**:
```bash
# Navigate to Actions → Auto Tag and Release → Run workflow
# Select version bump type: auto, major, minor, or patch
# Optional `sha`: a master commit whose CI push run succeeded (default: latest such commit)
```

---

### 🚀 Release (`release.yml`)

**Trigger**: Push tags matching `v*.*.*` (usually triggered by auto-tag workflow)

**Purpose**: Automated release creation

**Actions**:
- Verify that the tagged commit is on `master` and has a successful CI push run (`scripts/check_release_commit.sh`); otherwise fail before testing or creating a release
- Run full test suite
- Verify import layering
- Check that the core packages compile
- Create GitHub Release with release notes (GoAgent is a library: no binaries or checksums are attached)
- Ask proxy.golang.org to fetch the module (best effort, `continue-on-error`)

**Usage (Automatic)**:
The auto-tag workflow dispatches this for the new tag (pushes made with `GITHUB_TOKEN` do not trigger it by themselves). The job only runs on a tag ref and re-runs the full test suite with `-race` as a second gate.

**Usage (Manual - Advanced)**:
```bash
# Create and push a tag manually
git tag -a v1.2.3 -m "Release v1.2.3"
git push origin v1.2.3
```

**Pre-releases**:
```bash
# Alpha release (manual only)
git tag -a v1.3.0-alpha.1 -m "Alpha release v1.3.0-alpha.1"
git push origin v1.3.0-alpha.1

# Beta release (manual only)
git tag -a v1.3.0-beta.1 -m "Beta release v1.3.0-beta.1"
git push origin v1.3.0-beta.1

# Release candidate (manual only)
git tag -a v1.3.0-rc.1 -m "Release candidate v1.3.0-rc.1"
git push origin v1.3.0-rc.1
```

---

### 🔍 Pull Request (`pr.yml`)

**Trigger**: Pull Request events

**Purpose**: PR validation and feedback

**Actions**:
- Check stable-package API compatibility against the target branch, so only changes made by the PR count; the `breaking-change` label turns failures into a report, and labeling re-runs only this check
- Fail a `breaking-change`-labeled PR that adds no `破坏性变更` / `Breaking change` heading to `CHANGELOG.md`
- Run security scanner (Gosec)

Tests, coverage, import layering, formatting and lint run in `ci.yml`, which also triggers on PRs.

**Coverage Report Example** (posted by `ci.yml`; rows come from `scripts/coverage-gates.txt`):
```
## 📊 Test Coverage Report

| 范围 | 覆盖率 | 门槛 | 结果 |
|---|---|---|---|
| `整体` | 86.2% | 84% | 通过 |
| `builder` | 91.4% | 89% | 通过 |
| `testing/mocks` | 28.0% | 不计入整体 | — |
```

---

### 🌙 Nightly (`nightly.yml`)

**Trigger**: Daily at 2 AM UTC, or manual dispatch

**Purpose**: Nightly builds and monitoring

**Actions**:
- Run full test suite
- Execute benchmarks
- Check for dependency updates
- Upload artifacts (benchmark results, test report)
- Open an issue on failure and close it on success (`master` runs only)

**Manual Trigger**:
Go to Actions → Nightly Build → Run workflow

---

## Quick Reference

### Recommended Release Workflow (Automatic)

**For most releases, use the automatic workflow:**

1. **Follow Conventional Commit format**:
   ```bash
   # New feature
   git commit -m "feat(llm): add Claude 3.5 Sonnet support"

   # Bug fix
   git commit -m "fix(retry): handle crypto/rand failure"

   # Breaking change
   git commit -m "feat(core)!: redesign middleware system

   BREAKING CHANGE: Middleware signature changed"
   ```

2. **Push to master**:
   ```bash
   git push origin master
   ```

3. **Automatic release**:
   - Auto-tag workflow analyzes commits
   - Creates appropriate version tag (v1.x.x)
   - Release workflow re-runs the tests and creates the GitHub Release

4. **Monitor**:
   - Check [Actions](https://github.com/kart-io/goagent/actions)
   - Verify [Release](https://github.com/kart-io/goagent/releases)

### Manual Release (Advanced)

**Only use this for special cases (hotfixes, pre-releases, etc.)**:

1. **Update CHANGELOG.md** (optional):
   ```bash
   vim CHANGELOG.md
   ```

2. **Run pre-flight checks**:
   ```bash
   make test
   ./scripts/verify_imports.sh
   make lint
   ```

3. **Create and push tag manually** (only on a `master` commit whose CI push run has succeeded; otherwise `release.yml` refuses to create the release):
   ```bash
   git tag -a v1.2.3 -m "Release v1.2.3"
   git push origin v1.2.3
   ```

4. **Or manually trigger auto-tag workflow**:
   - Go to Actions → Auto Tag and Release → Run workflow
   - Select version bump type (major, minor, patch)

### Checking Workflow Status

```bash
# View workflow runs
gh run list

# Watch a specific run
gh run watch

# View logs
gh run view <run-id> --log
```

### Secrets Required

The following secrets should be configured in repository settings:

- `CODECOV_TOKEN` (optional) - For coverage uploads
- `GITHUB_TOKEN` - Automatically provided by GitHub

---

## Release gating

```
push master ──> CI (Test / Lint / Build)
                   │ completed
                   ▼
        auto-tag (workflow_run, concurrency group "auto-tag", queue: max, no cancel)
                   │
         gate job: success? push? master? same repo?   ── no ──> end (nothing released)
                   │ yes
         head_sha == current master tip?               ── no ──> end (stale; newer commit's CI will release)
                   │ yes
         stable tag already contains head_sha?         ── yes ─> end (idempotent)
                   │ no
         auto-tag job (checkout head_sha): bump? ── none ──> end
                   │
         tag the CI-verified commit, push tag
                   │
         gh workflow run release.yml --ref <tag>  (-race tests, build, GitHub Release)
                   │      (its gate first re-checks: commit on master, CI push run succeeded)
         push branch changelog/<tag>  ── maintainer opens and merges the PR
```

Design decisions:

- The tag is bound to `workflow_run.head_sha`, the commit CI actually tested, never to "whatever master is now".
- Stale SHA strategy: skip when `head_sha` is not the master tip. The newer commit has its own CI run, whose success triggers a release covering `last tag..that commit`, so no change is lost and no untested range is tagged.
- Changelog archive: the tag always points at the CI-verified commit. `master` rejects pushes from the workflow bot, so after tagging the job commits the finalized `CHANGELOG.md` to branch `changelog/<tag>` and puts a "create PR" link in the run summary; a maintainer opens and merges that PR promptly. If the next release happens first, its notes repeat the unarchived entries, and its archive files both releases' entries under the newer version. The job does not open the PR itself: CI on PRs created with `GITHUB_TOKEN` waits for manual approval, so it saves no step and needs an extra write permission.
- Archive check: entries added to `[Unreleased]` after the tag can be merged into the released section without a conflict, which would drop them from the next release notes. The required Lint job runs `scripts/check_changelog_archive.sh` on pull requests and on master pushes: a version section new in the change (on a push, all commits of that push) must have the same headings and number of entries as at its tag (wording may be corrected). If it fails on the archive PR, merge `master` into the branch and move the newer entries back to `[Unreleased]`. If it fails after the merge, fix the section with a follow-up PR: only that push fails, later pushes do not re-check an existing section. Release notes come from the version section, or from `[Unreleased]` at the tag when that section does not exist yet.
- Failure after tagging: "Re-run failed jobs" finds the existing tag on the commit and only dispatches the release and archives the changelog, without bumping again. A full re-run is skipped by the gate; in that case run `gh workflow run release.yml --ref <tag>`.
- No loops: pushes made with `GITHUB_TOKEN` trigger no CI and no `workflow_run`. Even with a PAT, a run whose `head_sha` is already contained in a stable tag is skipped.
- `workflow_dispatch` is a rescue path only. It must run on `master`, the SHA (input, or the latest successful CI push run on master) must be an ancestor of the master tip and have a successful CI push run on `master`, otherwise the job fails.

| Scenario | Result |
|----------|--------|
| CI succeeds on the master tip | gate passes, tag created for that SHA, release dispatched |
| CI fails | `workflow_run` condition not met, no tag |
| CI cancelled | same, no tag |
| Old commit's CI finishes after a newer push | `head_sha != tip`, skipped; the newer commit's CI releases the whole range |
| Release dispatch fails after the tag is pushed, failed job re-run | same tag reused: release dispatched, changelog archived, no second version |
| Duplicate trigger (re-run of CI, two runs close together) | concurrency group serializes runs and keeps all of them queued (`queue: max`), so a late run for an old commit cannot replace the pending run for the tip; the second sees the stable tag containing the SHA and skips |
| Tag for the calculated version already exists on another commit | job fails with an error, needs manual handling |
| Module path suffix in `go.mod` does not match the calculated major version | job fails before tagging; change the path, or dispatch manually with a smaller bump |
| Manual dispatch | needs master, an ancestor SHA with a successful CI push run; otherwise fails. Bump `none` skips |
| Calculated bump is `none` (no releasable commits) | skipped, no tag |
| Failed job re-run after a newer release already contains the commit | skipped, no lower version is tagged |
| Pre-release tag (`v1.0.0-rc.1`) contains the commit | ignored: a stable release can still be made, and the version is computed from the last stable tag |
| `v*` tag pushed by hand on a commit outside `master`, or without a successful CI push run | `release.yml` gate fails, no GitHub Release; the tag itself stays |
| `v*` tag pushed by hand while CI is still running | gate fails; re-run the failed jobs once CI succeeds |

### Required checks and branch protection (configure by hand)

Repository settings cannot be changed from the workflows. Recommended rule for `master` (Settings > Branches > Branch protection rules, or a ruleset):

- Require a pull request before merging
- Require status checks to pass before merging, and require branches to be up to date. Required check names (job names): `Test`, `Lint`, `Build` from `ci.yml`, plus `Validate PR` (API compatibility) and `Security Scan` (gosec) from `pr.yml`
- Block force pushes and deletion
- The release flow needs no bypass entry: it pushes only tags and `changelog/<tag>` branches
- Add a tag ruleset for `refs/tags/v*` that blocks updates and deletion, so a published version cannot be moved or removed. It does not stop someone with write access from pushing a new `v*` tag. The `release.yml` gate then refuses to create the GitHub Release, but the tag remains fetchable as a Go module version, and the gate runs from the tagged commit, so a tag on a commit that predates or edits the gate is not covered. Restricting tag creation would also apply to the `GITHUB_TOKEN` push in `auto-tag.yml` unless it can be given a bypass, so test that before enabling it
- Set "Workflow permissions" to read-only by default (each workflow declares what it needs)
- Remove the stale workflow registration "Fix release notes" (`fix-release-notes.yml`, no such file on master) from the Actions list

### Notes on other gates

- `pr.yml` gosec runs with a pinned version and is a blocking gate: any finding fails the step, and the SARIF is still uploaded to Code Scanning (`if: always()`). As of 2026-12-28 `master` branch protection requires `Test`, `Lint`, `Build`, `Validate PR` and `Security Scan`, without requiring branches to be up to date and without applying to admins. A tag ruleset blocks updating or deleting `v*` tags, with no bypass. Changing these settings needs the repository owner account.
- `nightly.yml` runs `gotestsum --rerun-fails`; tests that only pass after a rerun are listed in the step summary and `rerun-report.txt`, and a data race aborts the rerun. It also runs `make test-docker`.

---

## Workflow Files

| File | Description | Triggers |
|------|-------------|----------|
| `ci.yml` | Main CI pipeline | Push, PR |
| `auto-tag.yml` | Version tagging after CI passes | `workflow_run` of CI on master, manual |
| `release.yml` | Automated releases | Tag push (v*.*.*) |
| `pr.yml` | PR validation | PR events |
| `nightly.yml` | Nightly builds | Schedule, manual |

---

## Best Practices

### Before Creating a PR

```bash
# Format code (gofmt -w .; CI checks gofmt -l .)
make fmt

# Run tests locally
make test

# Verify imports
./scripts/verify_imports.sh

# Run linter, or the read-only combined check (gofmt -l, vet, lint)
make lint
make check
```

### Before Creating a Release

```bash
# All of the above, plus:

# Update CHANGELOG.md
vim CHANGELOG.md

# Update version references in docs
# (if applicable)

# Use the release script
./scripts/create_release.sh <version>
```

---

## Troubleshooting

### CI Failed

1. Check the Actions tab for error details
2. Run the same commands locally
3. Fix issues and push again

### Release Failed

1. Check workflow logs
2. Re-run the failed jobs if the failure was transient
3. Otherwise fix the issue on `master` and release the next patch version; pushed `v*` tags cannot be deleted

### Coverage Below Threshold

Add more tests to increase coverage:
```bash
# Check current coverage
go test -coverprofile=coverage.out ./...
go tool cover -html=coverage.out
```

### Import Layering Violation

Fix the import structure:
```bash
# Check violations
./scripts/verify_imports.sh

# See ARCHITECTURE.md for layer rules
```

---

## Additional Resources

- [Architecture Documentation](../../docs/architecture/ARCHITECTURE.md)
- [Import Layering Rules](../../docs/architecture/IMPORT_LAYERING.md)
- [Conventional Commits Specification](https://www.conventionalcommits.org/)
- [Semantic Versioning](https://semver.org/)
- [GitHub Actions Documentation](https://docs.github.com/en/actions)

---

## Support

For issues with workflows:
1. Check workflow logs in the Actions tab
2. Consult this README
3. Review `.github/RELEASE.md`
4. Open an issue with the `ci` label
