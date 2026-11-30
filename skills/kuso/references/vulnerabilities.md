# Vulnerability scanning

## Vulnerability scanning

kuso scans images for known CVEs with Trivy. Service images get a scan after every
successful build and again nightly; addon and platform images are scanned nightly. New
fixable critical/high findings send a `security.vulnerabilities_found` notification.

**The deploy gate.** The instance default mode is `report`: every image is scanned and
reported, but nothing is held or blocked. In `enforce` mode (instance-wide or per service
policy) a freshly built image with a
fixable CRITICAL finding that is not ignored never goes live: the build ends `failed` with
`blocked: N fixable critical vulnerabilities (CVE-…)` and failure class `vuln-blocked`, and
the previous image keeps serving. While the scan runs, the build shows the hold
`scanning image for vulnerabilities…`. If the scanner breaks or takes over 15 minutes, the
build is promoted unscanned and `security.scan_failed` fires, so a broken scanner never
blocks deploys.

To unblock a `vuln-blocked` build, pick one:
1. Fix it: bump the base image or package to the `FIXED` version, push, and the rebuild
   goes through the gate again.
2. Accept it: `kuso vulns ignore add <p> <svc> <CVE> --reason "…" [--expires 30d]`, then
   `kuso build trigger <p> <svc>`.
3. Stop blocking this service: `kuso vulns policy <p> <svc> report` (scans and alerts,
   never blocks). `off` skips scanning the service entirely; `inherit` goes back to the
   instance mode.

```bash
kuso vulns list [project]                             # every service/addon image: status, C/H/M/L, fixable C/H (no project: all of them)
kuso vulns show <p> <svc> [--env staging] [--severity CRITICAL,HIGH] [--fixable] [--hide-ignored] [--origin app,os,image]
kuso vulns show <p> --addon <addon>
kuso vulns scan <p> <svc> [--env E] --wait            # rescan the live image; non-zero exit if the scan failed
kuso vulns scan <p> --addon <addon> --wait
kuso vulns policy <p> <svc> [inherit|enforce|report|off]   # no mode = print current + effective
kuso vulns ignore add <p> <svc> <VULN-ID>... --reason "…" [--expires 30d]   # several IDs at once; or <p> --addon <a> <ID>...; max 365d
kuso vulns ignore list <p> <svc>                      # or <p> --addon <a>
kuso vulns ignore rm <p> <svc> <id> --yes             # the finding counts toward the gate again
# admin
kuso vulns platform [--digest sha256:…]               # kuso's own images
kuso vulns scan-all                                   # run the nightly sweep now
kuso vulns settings get
kuso vulns settings set [--mode enforce|report|off] [--scan-addons=false] [--scan-platform=false] \
  [--nightly-hour 3] [--notify-min-severity critical|high|none]
```

- Counts exclude ignored findings. `show` lists ignored findings marked with their ignore ID.
- A scan with `status: failed` (image pull error, DB download error) does not mean the image
  is clean. Read the error in `show`.
- Instance mode `off` turns the whole feature off: no gate, no nightly scans.
- Every command except `ignore rm` takes `-o json` (raw API JSON; `show`'s `--fixable`/`--origin`
  filter it too). From MCP, `get_vulnerabilities` gives the same read-only view as `show`.

## Working through a service's findings ("check the vulns and fix them")

Each finding has an `origin` (and, in JSON, the `pkgPath` it was found at). The origin
decides what to do:

| origin | what it is | action |
| --- | --- | --- |
| `app` | a dependency in the app's own tree (lockfile, go.mod, requirements, …) | bump it in the repo to `fixedVersion` or later (a direct dep, or an override/resolution for a transitive one), push, let it rebuild |
| `image` | software the image carries outside the app: a package manager's bundled deps (`root/.cache/node/corepack/pnpm/…`), the npm bundled with Node, a language toolchain | bump the tool itself (`"packageManager": "pnpm@<newer>"` in package.json, the Node/Go version, the Dockerfile base); if there is no newer release or it only runs at build time, ignore with a reason and an expiry |
| `os` | a distro package of the base image | Dockerfile: bump the base image tag (or add `apt-get upgrade`/`apk upgrade`). nixpacks: kuso applies OS updates on each build (refreshed weekly), so a rebuild clears these; ignore what has no fix |
| blank | scanned before kuso recorded paths | `kuso vulns scan <p> <svc> --wait`, then read again |

```bash
kuso vulns show <p> <svc> --fixable -o json              # everything with a fix, with origin + pkgPath
kuso vulns show <p> <svc> --origin app --fixable          # what the repo itself must change
# after the fix is pushed and the build is live:
kuso vulns scan <p> <svc> --wait                          # confirm the counts dropped
kuso vulns ignore add <p> <svc> CVE-… GHSA-… --reason "pnpm's bundled tar, build-time only" --expires 30d
```

Rules for agents: fix `app` findings in code before ignoring anything. Never ignore a finding
just to make the count go down; the reason must say why it can't be exploited here or why
there is no fix yet. Give every ignore an `--expires`, so the finding comes back for review.
Don't change `kuso vulns policy` or instance settings unless the user asks.
