# Automatic dependency bumps

## Why

Every app deployed on kuso drifts out of date until someone remembers to
bump it, and then it's a manual sweep across every repo. The goal: bumps
happen on their own, and the ones that pass ship to production with nobody
watching. The ones that don't pass wait in one list that a person or an
agent can work through.

## Goals

- kuso opens dependency-bump PRs on every repo it deploys, on a schedule,
  with no per-repo setup.
- A bump whose PR preview builds, deploys and stays healthy merges on its
  own and ships through the normal production build.
- Opt-out per project and per service, both for bumping and for automerge.
- One command shows what's stuck: `kuso deps list`. An agent can work
  through it from `-o json`.

## Non-goals

- No LLM inside kuso. Bumps are mechanical. Fixing the ones that break is
  the job of the user's own agents, using `kuso deps list`.
- Not GitLab in v1. GitHub App repos only.
- Not addons or platform images. Addon image auto-updates already exist
  (`spec.imagePin`).

## Anti-goals

- A bump that merges without a real green signal. No preview means no
  automerge.
- A flood of PRs. One grouped PR per repo for non-major bumps, one PR per
  major.

## Approaches considered

1. **Self-hosted Renovate run by kuso (picked).** kuso runs the Renovate
   image as a scheduled Job, with tokens from its existing GitHub App and
   one global config injected. Renovate already handles every ecosystem,
   lockfiles, grouping, rebasing, and "automerge only when every status
   check is green". kuso's part is the schedule, the opt-outs, and the
   green signal.
2. **Hosted Renovate/Dependabot app per repo.** No kuso code, but each repo
   needs onboarding and a config file, and the opt-outs live in each repo
   instead of in kuso. This is the setup the user wants to get away from.
3. **Embedded agent (OpenCode + OpenAI).** Costs money on every run, gives
   different results each time, and adds a key to manage. Most bumps don't
   need a model. Rejected.

## Design

### 1. The green signal (the part that makes automerge safe)

kuso already posts a `kuso/<svc> (<env>)` commit status per build, and
marks it `success` when the build reaches `Deployed` (after the release
hook). "Deployed" is not "healthy", so this adds a second status per preview
env, `kuso/<svc> health (<env>)`:

- `pending` while the deploy verdict (`internal/verdict`) is `watching`.
- `success` when the verdict is `healthy`, or `inconclusive` with no
  regression evidence. Previews get little traffic, so "inconclusive" is
  the normal outcome. Pods ready, no restarts, and the service's HTTP
  checks passing is the bar.
- `failure` when the verdict is `regressed`. The description carries the
  evidence summary.

Posted only on Renovate PR heads (`renovate/` branches) so normal PRs don't
change. Renovate waits for all checks: every service in the repo, plus any
GitHub Actions. A repo with no preview has no kuso status, and Renovate
counts a PR with no commit statuses and passing check runs as green, so
Actions alone would merge it. kuso enforces the "no preview means no
automerge" anti-goal in the plan instead: a repo automerges only when every
enabled service on it gets a preview for a PR into its default branch
(project previews on, the service not opted out, triggers covering that
branch). For a project with `previews.requireLabel`, Renovate puts that
label on its PRs so the preview runs.

### 2. Running Renovate

- A leader-elected singleton (`internal/deps`) runs one Renovate Job per
  GitHub App installation in the `kuso` namespace on a schedule
  (instance default: weekly, Monday 03:00 UTC). The image is pinned,
  `ghcr.io/renovatebot/renovate:<version>` (slim; tools installed on
  demand).
- Token: an installation token scoped to exactly the repos kuso deploys
  for that installation, with `contents:write` and `pull_requests:write`
  (plus `statuses:read` and `checks:read` so Renovate can see checks).
  `mintRepoToken` grows a multi-repo variant.
- Global config, passed as `RENOVATE_CONFIG`:
  `onboarding: false`, `requireConfig: "optional"`, an explicit
  `repositories` list, non-major grouped into one PR per repo, majors
  separate, `automerge` per the policy below, `platformAutomerge: false`
  so Renovate merges itself only after checks pass, and
  `rebaseWhen: "behind-base-branch"`. A repo's own `renovate.json` still
  layers on top.
- Netpol: the Job needs internet egress (GitHub plus package registries).
  It gets the same egress shape as build pods.
- Merging to the default branch triggers kuso's normal push build, so
  production goes through the existing release-hook gate and post-deploy
  verdict like any other commit.

### 3. Opt-outs

An additive CRD field on `KusoProject` and `KusoService`:

```yaml
dependencyUpdates:
  enabled: true        # false = Renovate skips this project / this service's path
  automerge: minor     # minor | all | off
```

- Defaults: enabled, `automerge: minor`. Patch and minor merge when green.
  Majors open a PR and wait. The user can set `all` per project if they
  want majors to merge when green too.
- Service overrides project. A service opt-out in a monorepo becomes a
  Renovate `ignorePaths` entry for that service's build path. If every
  service on a repo opts out, the repo is dropped from `repositories`.
- An instance-wide master switch in `/api/config` (Settings), **off until
  turned on**, so the first release doesn't open PRs on every repo at once.

### 4. Seeing and fixing what's stuck

- `kuso deps list [project]` shows open Renovate PRs across the instance:
  repo, PR, bump summary, major or not, kuso status (green, red with
  reason, waiting), age. `--failing` and `-o json` are for agents.
- `kuso deps run [project]` triggers a run now. `kuso deps settings`
  reads and sets the schedule and the master switch. Per-project and
  per-service settings go through the existing `project`/`service` set
  commands.
- Notify events: `deps.merged` (digest per run) and `deps.failing` (a bump
  PR went red).
- A skill reference, `skills/kuso/references/deps.md`, gives the agent loop:
  `kuso deps list --failing -o json`, check out the PR branch, fix, push.
  The preview rebuilds and the status goes green. Renovate won't merge a
  branch someone else pushed to (it treats it as edited), so once
  `kuso deps list` shows the PR green the agent merges it itself.
- The same list on the web project page is out of scope for v1. The CLI
  is the contract.

## Constraints

- Additive CRD change only (release.sh CRD guard).
- The GitHub App already has `contents:write` and `pull_requests:write`
  (used by `MintRepoPushToken`). Installations created before that will
  show up in the existing permission-gap check.
- Live instance: nothing turns on until the master switch is flipped.

## Left to the builder

- Exact verdict window for previews and the timeout when a preview never
  settles. Suggestion: reuse the verdict's window, and set `failure` after
  30 min stuck.
- Renovate Job resources and concurrency (one installation at a time is
  fine).
- How `deps list` finds PRs: GitHub search for `head:renovate/` per repo,
  or the PR webhooks kuso already receives. Prefer the webhooks, which
  avoids rate limits.
