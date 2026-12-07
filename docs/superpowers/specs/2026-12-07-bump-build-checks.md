# Bump build checks and guarded bump deploys

Follow-up to `2026-12-07-dependency-bumps-design.md`.

## Why

A bump can only automerge when every service on its repo gets a PR preview,
and a preview needs a staging env per service (previews never inherit from
production, ISO-1). On the live instance 3 of ~30 projects have one, so
almost every bump PR waits for a person. The user asked for bumps that ship
on their own with a check that nothing broke.

## Decision

User picked: patch/minor bumps automerge on a green **build check**, and the
production deploy that follows runs with the deploy-check guard forced on, so
a regression goes back to the previous image and a revert PR is opened.
Majors never automerge on a build check alone.

## Part A: build check on the bump PR

- Trigger: the PR webhook for a `renovate/` head (`kube.IsBumpBranch`),
  actions opened / synchronize / reopened, same-repo PRs only (never forks).
  For every service whose repo matches the PR (`serviceRepoIDMatches`), that
  is not an env-group clone (label env != production), whose effective
  default branch (`builds.EffectiveDefaultBranch`) equals the PR's base ref,
  and that will NOT get a preview for this PR, create a DryRun build at the
  PR head SHA (`builds.CreateBuildRequest{DryRun: true, Ref: headSHA,
  Branch: headRef, TriggeredBy: "webhook"}`). Runs even when the project has
  previews off.
- "Will get a preview" must be ONE predicate shared by the dispatcher and
  `deps.getsBumpPreview` (deps imports github, so it lives in github or kube).
- Status: the build's commit-status context is pinned (annotation
  `annCommitStatusContext`) to `kuso/<short> build check`. Post `pending`
  ("Building the bump") when the build is created, so Renovate never sees an
  empty check list while it builds. Success "Builds with the bump", failure
  as today's build failure text.
- `github.bumpState`: a successful `… build check` counts as judged (it is
  not a "kuso build waiting for its deploy check").
- Renovate re-run: when a bump build check succeeds, call the deps worker's
  `TriggerRepo(owner, repo)` (debounced already) so the merge happens within
  minutes. On failure emit `deps.failing` like a red deploy check does.
- Policy (`internal/deps/policy.go`): an unpreviewed enabled service no
  longer forces automerge off; it caps the repo at `minor` (majors only
  automerge with a real preview deploy check).

## Part B: guarded deploy of a merged bump

- At deploy-verdict time for a PRODUCTION env, ask GitHub which PRs the
  deployed commit belongs to (`GET /repos/{o}/{r}/commits/{sha}/pulls`). If a
  merged PR's head is a `renovate/` branch, this is a bump deploy.
- For a bump deploy, `verdict.Watcher.guard` behaves as if
  `spec.verify.guard` were on (still honouring `holdReason`).
- When a bump deploy regresses: after the guard acts (reverted, held or
  revert failed), open a revert PR of the bump via GitHub GraphQL
  `revertPullRequest` (installation token, contents+pull_requests write) and
  emit `deps.failing` with the bump PR, the revert PR and the guard detail.
  Idempotent per (repo, bump PR): never open two revert PRs.
- No new tables: the commit→PR lookup replaces any stored "merged bump" mark.

## Out of scope

- Runtime checks beyond the existing production verdict for unpreviewed
  repos (no boot-in-sandbox).
- Creating staging envs.
