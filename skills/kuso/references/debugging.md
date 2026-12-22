# Debugging a service and editing it safely

## Debugging a misbehaving service

Start with the state and its reason, then open what it points at. You rarely need every command.

```bash
# What does kuso think is running?
kuso status <project>
kuso service pods <project> <service>           # pods + phases for the env

# Latest build — succeeded? Failed with what? Let kuso classify it.
kuso build list <project> <service>
kuso build why <project> <service>              # cause + suggested fix; also a rollout whose pods fail

# Live logs.
kuso logs <project> <service> -f

# Crash-looping, Stuck or Rollout failing? Why the container died + kube events.
kuso service crash <project> <service>
kuso service events <project> <service>

# Aggregated recent errors + archive search (NOTE the --q flag).
kuso service errors <project> <service> --since-deploy
kuso logs search <project> <service> --q "ECONNREFUSED" --since 24h

# Env vars — is what you expect actually set? Any drift?
kuso env list <project> <service>
kuso service drift <project> <service>

# One command in a running pod (needs the admin role). `kuso shell` is the interactive one, for people.
kuso exec <project> <service> -- ls -la /app
```

`kuso redeploy <project> <service>` builds and rolls production again. It is a fix for a transient build failure, not a diagnostic step: find the cause first.

## What can go wrong

In rough order of frequency (start with `kuso build why`):

1. **GitHub App not installed on the repo's owner** → clone 404s. Build clones auto-resolve the installation from the repo URL; PR PREVIEWS additionally need the install bound on the project: `kuso project update <p> --github-installation <id>`.
2. **Transient clone failure** → `Could not resolve host: github.com` is usually a momentary DNS blip in the build pod. Just re-trigger.
3. **Build OOM** → "exit code 137" / `cannot allocate memory` in the build's failure message. Dockerfile/nixpacks/static builds compile inside the shared `kuso-buildkitd` daemon, not the build pod, so raising the build memory limit (Settings → Build) does nothing for them. Node sizes its heap from the host's RAM, so cap it in the Dockerfile: `ENV NODE_OPTIONS=--max-old-space-size=3072` before the build step. `NODE_OPTIONS` set via `kuso env` is stripped from build env, so the Dockerfile is the only place it works.
4. **App reads wrong port** → kuso always sets `$PORT` to the service spec's port. Apps that hardcode `3000` while spec says `8080` fail readiness. Fix: bind to `process.env.PORT || 3000`.
5. **App redirects to wrong host on a custom domain** → kuso routes correctly; the app's `NEXTAUTH_URL` / `AUTH_URL` / `APP_URL` is hardcoded to the auto-domain. Fix: `kuso env set` then `kuso redeploy`.
6. **CrashLoopBackOff with no logs** → readiness/liveness probe failing before the app prints. Tail with `kuso logs -f`; the previous pod's last 200 lines persist in the archive even after pod GC. Also check `kuso service errors`.
7. **`release-failed` → new pods never come up** → the release hook (migration) blocked the promotion, as it should; the env keeps its last green image. `kuso build why`, then fix the migration and re-trigger — or, if the failure was transient (DB briefly unreachable), `kuso build retry-release <p> <s> <id>` re-runs just the hook and promotes on success.
8. **`InvalidImageName` / pod image `:latest`** → the env's `spec.image` is empty (never promoted). Causes: a release-failed build (see #7), or a recreated preview env whose terminal build didn't re-promote. Fix: re-trigger the build.
9. **Exit 127 right at container start (marketplace-style images)** → image drops root itself (setpriv/gosu) but kuso strips capabilities. Fix: `--cap-add SETUID --cap-add SETGID --allow-privilege-escalation on` (`references/marketplace.md`).
10. **Build fails/mis-builds reading a secret at BUILD time** → secret-sourced env vars are withheld from the build (anti-leak); build log shows `secret-sourced build env vars are no longer passed as build-args`. Typical culprit: `prisma migrate deploy` in the build script (→ move to a release hook), or a Dockerfile `ARG <secret>` (→ `RUN --mount=type=secret,id=<KEY>`). See "Build-time vs runtime" in `references/env-vars.md`.

## Editing safely — what's hot-swappable vs. what triggers a rollout

| Change                         | Effect                                           |
| ------------------------------ | ------------------------------------------------ |
| `env set KEY=...`              | Rolls a new pod (spec literal or managed-Secret change). |
| `env set --env <n> KEY=...`    | Rolls only that one env's pod.                   |
| `env share/unshare KEY`        | Rolls the service's pod(s) (changes mounted secrets). |
| `shared-secret set KEY=...`    | Rolls every SUBSCRIBED service in the project.   |
| `addon subscribe/unsubscribe`  | Rolls that service's pod(s).                     |
| `domains add <host>`           | Live — Ingress + LE cert mint, no pod restart.   |
| `domains remove <host>`        | Live — Ingress update only.                      |
| `service set --port/...`       | Rolls a new pod when the field is in the template.|
| `release` block change         | Takes effect at NEXT deploy. Existing pods unaffected. |
| `wakeOn.excludePaths` change   | Re-propagates to env's replicaCount on next save.  |
| `addon update --tls`           | Addon pod restarts; consumers keep stale sslmode until THEY restart. |
| Addon password rotation        | Existing pods keep old creds until they restart. `kuso project addon rotate-password` restarts them; it asks first, so scripts need `--yes` (`s3 rotate-credentials` too). |
| `command` override    | Rolls a new pod with the container CMD replaced.  |

**Container command override:** any runtime (not just `worker`)
can override the image's default CMD via `spec.command`. Use it when an
image bundles several processes that contend for the same `PORT` — point
the command at the single process kuso should serve. Set it with
`kuso project service set <p> <s> --command node --command server.js` (replaces
the argv; `--command ''` clears it) or `--command` on `service add` (worker only).
It replaces ENTRYPOINT and CMD together.

Only edit production env-vars when you mean to. The web UI shows a **Diff Confirm** modal before applying; the CLI applies immediately. Every spec edit is recorded with the values it replaced: `kuso revision undo` takes back the newest one.
