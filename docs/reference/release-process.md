---
status: current
stage: CURRENT
tags: [release, ci, gates]
---

# Release process: the exact-commit pre-tag release gate

`just release` submits the current clean, full `HEAD` commit SHA to `release-request.yml` on `main`. It never creates a local tag or substitutes a newer commit on `main`. It takes no version argument: it reads the newest dated `## [X.Y.Z] - YYYY-MM-DD` heading in `CHANGELOG.md`, prints the version it chose, and dispatches the release request.

## Preparing a release

1. Write the release notes in `CHANGELOG.md` under `## [Unreleased]`, or rename `## [Unreleased]` to `## [X.Y.Z] - YYYY-MM-DD` (UTC date, with an empty `## [Unreleased]` section above it).
2. Commit and push to `origin/main` after `just check-ci` passes.
3. Run `just release` with no arguments from a clean checkout on `main`.

## What `just release` refuses

Each refusal prints the exact step that fixes it before any workflow is dispatched:

| Refused | Next step it names |
| :--- | :--- |
| A version argument | Run `just release` with none; the message names the version `CHANGELOG.md` gives |
| No dated section (with notes under `[Unreleased]`) | Rename `## [Unreleased]` to `## [X.Y.Z] - <today>` and commit |
| A newest dated version that is not `X.Y.Z` or `X.Y.Z-pre` | Fix the heading and commit |
| A newest dated section dated after today (UTC) | Set the date to the release day and commit |
| A dirty tree, or a `HEAD` not contained in `origin/main` | Commit, or push this exact commit |
| The version already tagged at another commit, with notes under `[Unreleased]` | Rename `[Unreleased]` for the next version and commit |
| The version already tagged at another commit, and nothing under `[Unreleased]` | Nothing new to release |
| A section rejected by `scripts/changelog-section.sh` | Write the section prose and commit |

## Capability boundaries and CI proof

1. **`eligibility` (`release-request.yml`):** Validates that the workflow runs from `main`, checks `origin/main` ancestry and tag state, and runs `tools/release-gate --dispatch-on-missing`. If no `push` run of `ci.yml` exists for that exact SHA (or a newer push cancelled it), `release-gate` dispatches `ci.yml` once with `sha` in a non-cancelling `CI-release-<sha>` concurrency group and waits for `check` and `integration` to pass. A failed CI run is never retried.
2. **`prepare-target` (read-only):** Checks out the frozen SHA without publication credentials, verifies `CHANGELOG.md` matches the requested version, and verifies `go build` compiles `./cmd/mavor` cleanly.
3. **`tag-and-release`:** Refuses reruns (`GITHUB_RUN_ATTEMPT != 1`), re-verifies CI proof and `origin/main` ancestry, creates the immutable annotated tag `vX.Y.Z` at the frozen SHA (or resumes a tag-only state at that exact SHA), and dispatches both `release.yml` and `publish.yml`.
4. **`release.yml` & `publish.yml`:** Both verify that the tag resolves to the requested SHA and validate `CHANGELOG.md` before publishing. `release.yml` extracts the release notes with `scripts/changelog-section.sh` and runs GoReleaser to publish the release archive and update `Formula/mavor.rb` in `mschulkind-oss/homebrew-tap`; `publish.yml` builds the Python wrapper wheel and publishes it to PyPI via OIDC trusted publishing.

## Read-only inspection after a failure

Never delete or move a tag or run `gh run rerun --failed` after tag creation. Inspect state read-only with:

```console
git ls-remote origin refs/tags/vVERSION 'refs/tags/vVERSION^{}'
gh run list --repo mschulkind-oss/mavor --workflow release-request.yml --limit 20
gh run list --repo mschulkind-oss/mavor --workflow release.yml --limit 20
gh run list --repo mschulkind-oss/mavor --workflow publish.yml --limit 20
gh run view RUN_ID --repo mschulkind-oss/mavor
gh release view vVERSION --repo mschulkind-oss/mavor
```
