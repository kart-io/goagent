# Release Management

This document describes the release process for GoAgent.

## Versioning

GoAgent follows [Semantic Versioning 2.0.0](https://semver.org/):

- **MAJOR** version: Incompatible API changes
- **MINOR** version: New functionality in a backward-compatible manner
- **PATCH** version: Backward-compatible bug fixes

### Version Format

- Release versions: `v1.2.3`
- Pre-release versions:
  - Alpha: `v1.2.3-alpha.1`
  - Beta: `v1.2.3-beta.1`
  - Release Candidate: `v1.2.3-rc.1`

## Release Process

### 1. Prepare for Release

Before creating a release, ensure:

1. All tests pass locally:
   ```bash
   make test
   ```

2. Import layering is valid:
   ```bash
   ./scripts/verify_imports.sh
   ```

3. Code is properly formatted:
   ```bash
   make fmt
   make check   # read-only: gofmt -l, vet, lint
   ```

4. Linter passes:
   ```bash
   make lint
   ```

5. Update CHANGELOG.md with release notes
6. Update version references in documentation

### 2. Create a Release Tag

> Normal releases are created by `auto-tag.yml` after CI passes on the master tip; see "Release gating" in [workflows/README.md](workflows/README.md). The steps below are the manual path. The tagged commit must be on `master` and have a successful CI push run, otherwise `release.yml` fails before creating the release.

#### For a Standard Release

```bash
# Make sure you're on the main branch
git checkout main
git pull origin main

# Create and push the tag
git tag -a v1.2.3 -m "Release v1.2.3

- Feature: Add approval resume for durable graphs
- Fix: Improve error handling
- Docs: Update API documentation"

git push origin v1.2.3
```

#### For a Pre-release

```bash
# For alpha
git tag -a v1.3.0-alpha.1 -m "Release v1.3.0-alpha.1 - Early preview"
git push origin v1.3.0-alpha.1

# For beta
git tag -a v1.3.0-beta.1 -m "Release v1.3.0-beta.1 - Feature complete"
git push origin v1.3.0-beta.1

# For release candidate
git tag -a v1.3.0-rc.1 -m "Release v1.3.0-rc.1 - Final testing"
git push origin v1.3.0-rc.1
```

Pre-release tags do not affect automatic versioning: `auto-tag.yml` computes the next version from the last stable `vX.Y.Z` tag, and can still release the same commit as stable.

### 3. Automated Release Process

When you push a tag, GitHub Actions automatically:

1. Verifies that the tagged commit is on `master` and passed CI
2. Runs all tests with race detection
3. Verifies import layering compliance
4. Builds binaries for multiple platforms:
   - Linux (AMD64, ARM64)
   - macOS (AMD64, ARM64)
   - Windows (AMD64)
5. Generates SHA256 checksums
6. Creates a GitHub Release with:
   - Release notes (from CHANGELOG.md or auto-generated)
   - Binary artifacts
   - Checksums file
7. Publishes to pkg.go.dev

### 4. Monitor the Release

1. Check the [Actions tab](https://github.com/kart-io/goagent/actions) to monitor the release workflow
2. Verify the [Releases page](https://github.com/kart-io/goagent/releases) shows the new release
3. Confirm the package appears on [pkg.go.dev](https://pkg.go.dev/github.com/kart-io/goagent)

### 5. Post-Release

1. Announce the release in:
   - Project README
   - Discussion boards
   - Social media (if applicable)

2. Update documentation website (if applicable)

3. Close related milestone on GitHub

## Emergency Hotfix Release

For critical bugs that need immediate fixes:

```bash
# Create a hotfix branch from the tag
git checkout v1.2.3
git checkout -b hotfix/v1.2.4

# Make your fixes
git add .
git commit -m "Fix critical bug in agent execution"

# Open a pull request into master and merge it
git push -u origin hotfix/v1.2.4
gh pr create --base master

# After CI has succeeded on the merged master commit, create and push the tag there
git checkout master
git pull origin master
git tag -a v1.2.4 -m "Hotfix v1.2.4 - Fix critical execution bug"
git push origin v1.2.4

# Clean up
git branch -d hotfix/v1.2.4
```

## Yanking a Release

If a release has critical issues:

Published `v*` tags cannot be moved or deleted (tag ruleset), and Go module proxies may keep serving the version anyway. Withdraw it with a new release instead:

1. Fix the issue and add a `retract` directive to `go.mod`, in a pull request into `master`:
   ```
   retract v1.2.3 // Reason for the retraction
   ```

2. Release a new patch version from that commit; the retraction takes effect once that version is published

3. Mark the affected GitHub Release as withdrawn in its notes

## Version Compatibility

### Go Version Support

We officially support the **last 3 major Go versions**. For example, if the latest is Go 1.23:
- ✅ Go 1.23 (latest)
- ✅ Go 1.22
- ✅ Go 1.21
- ⚠️ Older versions may work but are not tested

### Breaking Changes

When introducing breaking changes:

1. **Clean Break**: Replace the old API directly and update every caller in the same change; no deprecated aliases or shims (see [API stability policy](../docs/API_STABILITY.md))
2. **Documentation**: Clearly document the migration path in `CHANGELOG.md`
3. **Examples**: Provide before/after code examples
4. **Registry**: Register removed names in `scripts/apicheck/retired_api.go`

### API Stability

- **Stable**: `v1.x.x` - Production ready, no breaking changes in minor/patch versions
- **Beta**: `v1.x.x-beta.x` - API may change, not recommended for production
- **Alpha**: `v1.x.x-alpha.x` - Experimental, API will likely change

## Changelog Guidelines

Update `CHANGELOG.md` before each release following [Keep a Changelog](https://keepachangelog.com/):

```markdown
## [1.2.3] - 2024-01-15

### Added
- Durable checkpoints for parallel graph branches
- Shared request budget between parent and child agents

### Changed
- Improved error messages in agent execution
- Updated dependencies

### Fixed
- Fixed race condition in tool dispatcher
- Corrected import layering violations

### Deprecated
- `OldMethod()` - Use `NewMethod()` instead

### Removed
- Removed deprecated `LegacyAgent`

### Security
- Updated crypto dependencies to address CVE-2024-XXXX
```

## Useful Commands

```bash
# List all tags
git tag -l

# Show tag details
git show v1.2.3

# List tags by pattern
git tag -l "v1.2.*"

# Delete a local tag that has not been pushed (pushed v* tags cannot be deleted)
git tag -d v1.2.3

# Fetch all tags
git fetch --tags

# Check out a specific version
git checkout v1.2.3

# See what's changed since last tag
git log $(git describe --tags --abbrev=0)..HEAD --oneline
```

## Release Checklist

Use this checklist for each release:

- [ ] All tests pass locally
- [ ] Import layering verified
- [ ] Code formatted (`make fmt`)
- [ ] Linter passes (`make lint`)
- [ ] CHANGELOG.md updated
- [ ] Version bumped in relevant files
- [ ] Documentation updated
- [ ] Tag created with proper message
- [ ] Tag pushed to origin
- [ ] GitHub Actions workflow succeeds
- [ ] Release appears on GitHub
- [ ] Package indexed on pkg.go.dev
- [ ] Release announcement posted

## Troubleshooting

### Workflow Failed

If only the `Verify Release Commit` job failed because CI was still running, wait for CI to succeed and re-run the failed jobs; no new tag is needed.

If the release workflow fails for any other reason:

1. Check the Actions tab for error details
2. If the failure was transient, re-run the failed jobs
3. Otherwise merge a fix into `master` and wait for CI to succeed
4. Release the next patch version; leave the failed tag in place, it cannot be deleted

### pkg.go.dev Not Updating

If the package doesn't appear on pkg.go.dev:

1. Wait 15-30 minutes (indexing takes time)
2. Try fetching explicitly:
   ```bash
   GOPROXY=proxy.golang.org go list -m github.com/kart-io/goagent@v1.2.3
   ```
3. Visit: `https://pkg.go.dev/github.com/kart-io/goagent@v1.2.3`

### Wrong Tag Pushed

A pushed `v*` tag cannot be moved, deleted or reused. Release the correct commit under the next version, and `retract` the wrong one as described in "Yanking a Release".

## References

- [Semantic Versioning](https://semver.org/)
- [Keep a Changelog](https://keepachangelog.com/)
- [GitHub Releases](https://docs.github.com/en/repositories/releasing-projects-on-github)
- [Go Modules](https://go.dev/blog/publishing-go-modules)
