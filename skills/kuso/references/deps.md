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
kuso deps list [project]             # all open bumps: STATE is green, red, waiting or unchecked
```

`waiting` means checks are still running, or the preview deployed and its deploy check
hasn't finished. `red` means a CI check, kuso's preview build or the deploy check
failed, or the preview didn't become ready within 30 minutes (usually a crash on
boot); `reason` says which. `unchecked` means no CI and no preview ran on the PR, so
nothing tested it: don't merge it on that state. Build and run the branch yourself, or
turn on previews for the project.

## Fix a red bump

1. In the app repo, check out the PR's head branch (`headRef`, e.g.
   `renovate/react-19.x`).
2. Fix what the bump broke: code changes, config, lockfile. Read `reason` first, and
   for a preview build failure `kuso build why <project> <service> --env preview-pr-<N>`.
3. Commit and push to the same branch. Don't open a new PR.

The preview rebuilds and the deploy check runs again. Renovate won't merge a branch
someone else pushed to, so it won't merge this one. Once `kuso deps list` shows the PR
green, merge it yourself, e.g. `gh pr merge <number> --squash`.

## Opt out

```bash
kuso project update <project> --deps off            # no bump PRs for the project
kuso project update <project> --deps-automerge off  # PRs open, nothing merges itself (minor|all|off)
kuso service set <project> <service> --deps off     # one service; also takes --deps-automerge
```

The service setting overrides the project's. When services share a repo, the
strictest automerge setting among them applies to the repo. Opting out a service
that builds from the repo root has no effect while another service on the same repo
stays enabled.

A service that gets no PR preview (previews off for the project or the service, or
preview triggers that don't cover the deploy branch) gets a dry-run build of the bump
instead, posted as `kuso/<service> build check`. Minor and patch bumps merge on a
green build check; majors merge themselves only when every enabled service on the
repo gets a preview.

## Instance switch (admin)

```bash
kuso deps settings                       # show: on/off and the daily run hour (UTC)
kuso deps settings --enable [--hour 4]   # turn on; --disable turns off
kuso deps run                            # bump every repo now; starts within a minute
kuso deps run <project>                  # only that project's repos
kuso deps run <project> <service>        # only the repo that service builds from
```

`kuso deps run` and the daily run both need a GitHub App on the instance and the
switch on. Each App installation also needs `statuses: write` and `checks: read`
(App settings on GitHub, then accept on the account); an installation without
them is skipped, because kuso couldn't post the deploy check that gates the
merge. `kuso doctor` lists installations that lack them.
