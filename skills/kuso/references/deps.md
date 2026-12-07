# Dependency bumps

## What kuso does on its own

When the instance switch is on, kuso runs Renovate on every GitHub repo it deploys
from. New bump PRs open on Mondays (UTC); a full run happens daily at the configured
hour. Each bump PR gets a preview environment like any other PR, and kuso posts its
build status and its deploy check on the PR. A bump whose checks all pass merges
itself on the next run: minor and patch bumps by default, majors only with
`--deps-automerge all`. When a bump's deploy check goes green, kuso starts a run for
that repo right away instead of waiting for the next daily one. A bump that breaks
its preview sends a `deps.failing` notification; a merged one sends `deps.merged`.

## Find the stuck bumps

```bash
kuso deps list --failing -o json     # red bump PRs you can see: repo, number, headRef, reason
kuso deps list [project]             # all open bumps: STATE is green, red or waiting
```

`waiting` means checks are still running, or the preview deployed and its deploy check
hasn't finished. `red` means a CI check, kuso's preview build or the deploy check
failed; `reason` says which.

## Fix a red bump

1. In the app repo, check out the PR's head branch (`headRef`, e.g.
   `renovate/react-19.x`).
2. Fix what the bump broke: code changes, config, lockfile. Read `reason` first, and
   for a preview build failure `kuso build why <project> <service> --env preview-pr-<N>`.
3. Commit and push to the same branch. Don't open a new PR.

The preview rebuilds, the deploy check goes green, and the next run merges the PR.
Don't merge it by hand unless the user asks.

## Opt out

```bash
kuso project update <project> --deps off            # no bump PRs for the project
kuso project update <project> --deps-automerge off  # PRs open, nothing merges itself (minor|all|off)
kuso service set <project> <service> --deps off     # one service; also takes --deps-automerge
```

The service setting overrides the project's. When services share a repo, the
strictest automerge setting among them applies to the repo.

## Instance switch (admin)

```bash
kuso deps settings                       # show: on/off and the daily run hour (UTC)
kuso deps settings --enable [--hour 4]   # turn on; --disable turns off
kuso deps run [project]                  # queue a run now; starts within a minute
```

`kuso deps run` and the daily run both need a GitHub App on the instance and the
switch on.
