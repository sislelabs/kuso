# Upgrades without ssh

Status: phase 1 is built (`server-go/internal/platformdrift`), phases 2 to 4
are design. Written against `d2e5e967d` (after v0.61.2). Building phase 1
showed that some claims were wrong; they are corrected in place and listed under
[Phase 1 as built](#phase-1-as-built).

## Goal

A normal kuso release reaches a customer's cluster from the Update button or
`kuso upgrade`, with no ssh and no `kubectl apply` by a person. "Normal" means
anything under `deploy/`, the CRDs and the images. Upstream components
(Traefik, cert-manager, CloudNativePG) come later and only in part; k3s and
node files stay manual. Both limits are argued below.

## What happens today

1. kuso-server polls GitHub, downloads `release.json` and `release.json.sig`
   and checks the Ed25519 signature against the key embedded in its binary
   (`server-go/internal/updater/updater.go:1351`, `:1400-1465`). The env key
   `KUSO_RELEASE_PUBLIC_KEY` never replaces the embedded one (`:1370-1384`).
2. `POST /api/system/update` needs the `system:update` permission
   (`server-go/internal/http/handlers/updater.go:96`; downgrade also needs
   settings admin, `:122`). The server creates a Job that runs **as the
   kuso-server ServiceAccount** (`server-go/internal/updater/job.go:74`) and
   hands it the image digests and asset hashes as env vars
   (`updater.go:992-1009`).
3. The Job (`build/updater/entrypoint.sh`) checks each asset's sha256 against
   the env value (`:64-83`), dry-runs and applies `crds.yaml` (`:145-151`),
   applies `upgrade-manifests.yaml` best effort (`:231-239`), backs up the
   control-plane database (`:251-282`), then rolls server, activator and
   operator with a revert on a failed rollout (`:346-372`, `:434-447`,
   `:488-501`).
4. The new server compares the rest of `deploy/` with the cluster and reports
   what is behind (`server-go/internal/platformdrift/platformdrift.go:1-14`).
   It updates one object itself, the backup CronJob
   (`platformdrift/deliver.go:84`).

Only kuso-server verifies the signature. The Job trusts whatever env it was
started with, so the signature protects against a hijacked GitHub release, not
against a hijacked kuso-server. That is fine today because the Job has no more
power than the server. It stops being fine the moment the Job gets more.

What is left to a person:

| Gap | Why | Evidence |
| --- | --- | --- |
| 12 RBAC objects (operator, activator, server, pkg-probe, incident-agent, registry-gc roles) | Kubernetes refuses a role that grants more than its author holds | `hack/release.sh:1513-1526` |
| Admission policies | kuso-server has no admissionregistration verbs, on purpose | `deploy/kuso-admission-policy.yaml:6-10` |
| Deployments, DaemonSets, CronJobs, ConfigMaps, Services | bundle is limited to RBAC and policy kinds | `hack/release.sh:1474-1478` |
| Traefik, cert-manager, CNPG | installed once by `hack/install.sh` (`:916-1000`, `:1018+`, `:1277`) | |
| k3s, kubelet and systemd drop-ins, `registries.yaml`, `/etc/hosts` | host files written by `hack/install.sh` (`:495-553`, `:661`, `:750-761`) | |

The owed steps are tracked in a `kuso-manual-apply` ConfigMap "until a cluster
admin deletes it" (`entrypoint.sh:191-203`).

## What the last releases needed by hand

From `git diff` between tags on `deploy/` and `hack/install.sh`, plus the
owner's roll notes. Image-only bumps are left out.

| Release | Manual step | Removed by |
| --- | --- | --- |
| v0.54.0 | apply `deploy/kuso-admission-policy.yaml`, delete `kuso-manual-apply` | phase 2 |
| v0.54.0 | buildkitd, registry, activator, prometheus, pgbouncer manifests | phase 1 (buildkitd: phase 2) |
| v0.54.0 | `kuso-server` ClusterRole, one new resourceName | phase 2 |
| v0.54.0 | kubelet `systemReserved` on existing nodes | **not removed** (node file) |
| v0.55–v0.56.7 | server-go, prometheus, activator, registry, postgres manifests | phase 1 |
| v0.55–v0.56.7 | pkg-probe and operator manifests (RBAC, operator namespace), buildkitd DaemonSet | phase 2 |
| v0.55 | registry auth on old installs (`registries.yaml` + k3s restart) | **not removed** (node file) |
| v0.58.0 | narrowed `kuso-operator` ClusterRole | phase 2 |
| v0.58.0 | `deploy/incident-bot.yaml` env change; applying it whole turned a stopped bot on | phase 1 (replicas are kept) |
| v0.59.0 | `CronJob/kuso-registry-gc` script | phase 1 |
| v0.59.0 | Traefik `maxHeaderBytes` (helm values) | **not removed** (phase 4 covers images only) |
| v0.59.0 | GitHub App permissions on github.com | **not removed** (outside the cluster; stays a `kuso needs` item) |
| 2026-12-28 | cert-manager 1.19 → 1.20 → 1.21, Traefik chart 40 → 42 with renamed values, CNPG 1.24 → 1.30 with a Secret annotation first | **not removed** (multi-hop, value migrations) |
| after v0.61.2 | CNPG 1.30.1 → 1.30.3, Traefik image v3.7.23 for CVE-2026-97050 | phase 4 |
| open | k3s 1.36 and node reboots | **not removed** |

Phases 1 and 2 remove every step that came from kuso's own manifests. What
stays manual is host state and upstream major upgrades.

## Threat model

Stated plainly, because the design leans on it.

A project admin reaches the cluster only through the API. Starting an update
needs `system:update`. That user picks a version and nothing else.

A compromised kuso-server is held back by a namespace fence: it writes
Secrets, Jobs and exec only in namespaces labelled `managed-by=kuso`
(`deploy/server-go.yaml:397-476`), and an admission policy stops it binding
itself elsewhere (`deploy/kuso-admission-policy.yaml:18-39`). The fence has
holes that already exist. These come from reading the manifests; none was
exercised:

- It may patch the operator Deployment in any namespace
  (`deploy/server-go.yaml:184-192`), and the operator role "amounts to control
  of the cluster" (`deploy/operator.yaml:25-33`).
- It may create Jobs in `kuso`, which has no Pod Security enforcement, and the
  host-access policy only covers pods with a project label
  (`deploy/kuso-admission-policy.yaml:196-230`).
- It reads every Secret (`deploy/server-go.yaml:95-97`), including the k3s
  join token (`hack/install.sh:1608-1622`).

So the upgrader does not raise today's ceiling for a full server compromise.
The design still treats kuso-server as untrusted, for two reasons: a project
admin must gain nothing, and when those holes are closed the upgrader must not
be the one left open. Phase 3 closes the first hole.

## Design

### Identity

A ServiceAccount `kuso-upgrader` in its own namespace `kuso-upgrade`, bound to
`cluster-admin`, used by one single-replica Deployment that runs the
kuso-server image with the command `kuso-server upgrader`.

Why `cluster-admin` and not a narrow role: to write arbitrary ClusterRoles it
needs `escalate` and `bind`, which is cluster-admin in effect. A narrower
looking role would only hide that. The limit is on **what it will apply**, not
on what the API lets it do.

Why a long-running pod and not a Job: whoever creates a pod picks its image
and env. If kuso-server could create the privileged pod, it would own the
privilege. A Deployment that nobody but itself and a cluster admin can touch
has no such caller.

Rules that keep it from becoming a way up:

1. **It verifies the release itself.** It downloads `release.json` and the
   signature and checks them with the key embedded in its own binary. It
   ignores `KUSO_RELEASE_PUBLIC_KEY`: that Secret lives where kuso-server can
   write.
2. **Every byte it applies comes from the signed release.** Manifests are
   embedded in the image (`deploy/embed.go`), and the image is pinned by
   digest in the signed `release.json`. `crds.yaml` is checked against the
   sha256 in the same file. There is no `--allow-unverified` on this path.
3. **kuso-server gives it two inputs only**: a version string matching
   `ValidVersion` (`updater.go:799-802`), and per-object answers to a conflict
   (take the release's version, or keep mine). It reads them from a ConfigMap
   `kuso-upgrade-request` in `kuso`.
4. **It never goes backwards.** A target older than its own version is
   refused. Downgrades stay on today's unprivileged image-only path.
5. **Merges never carry live values into privileged objects.** RBAC, admission
   policies and everything in `kuso-upgrade` are replaced whole.
6. **A fence around its namespace**: a new ValidatingAdmissionPolicy
   `kuso-upgrade-fence` denies every write in `kuso-upgrade` by any
   ServiceAccount other than `kuso-upgrader` and the `kube-system`
   controllers. This also stops the operator, which can create Deployments
   anywhere, from rendering a pod there. The namespace carries no
   `managed-by=kuso` label, so the existing policy already stops kuso-server
   binding itself in.
7. **No token to steal.** No token Secret is created. The pod runs on a
   control-plane node, where root already has the admin kubeconfig, has no
   Service and no open port, and a NetworkPolicy denies all ingress.
8. Its ClusterRoleBinding is not in the resourceNames kuso-server may patch
   (`deploy/server-go.yaml:333-342`); a test keeps it out.

It rolls its own image first, from the signed digest, with surge 1 and
unavailable 0. The old pod stays until the new one is Ready and undoes the
roll after 3 minutes otherwise. A Lease makes sure one pod acts.

What this leaves: the release signing key can now do anything on every
customer cluster. Today it is a file on the release machine
(`hack/release.sh:1716-1719`). See Risks.

### Merging: keep local edits, show conflicts

The merge already exists for one object. `platformdrift` uses kubectl's
`last-applied-configuration` annotation as the base and builds a three-way
strategic merge patch (`deliver.go:142-155`), after copying operator-tuned
fields from live (`deliver.go:194-224`). The design widens that to every kind
under `deploy/`. No new library.

Three classes of field:

| Class | Fields | Rule |
| --- | --- | --- |
| Per cluster | replicas, suspend, disk sizes (`compare.go`) | live always wins |
| Tuning | resources, `GOMEMLIMIT`, placement, probes, schedule | live wins a disagreement and never conflicts; an untouched value follows the release once the base is one kuso delivered |
| Everything else in workloads, ConfigMaps, Services | image, env, args, scripts, config text | three-way, below |
| RBAC, admission policies, CRDs, the upgrader's own objects | all | release wins whole; removed live rules are listed first |

Three-way, per field: live equals base → take the release's value. Live
differs and the release did not change it → keep live, list it as "edited".
Both changed → **conflict**: the object is left untouched and named.

`last-applied-configuration` is a weak base: the installer rewrites a few
values before applying, and an operator may apply an edited copy of a manifest,
so a size in it can be somebody's choice. Each delivery therefore also writes
the untouched release manifest into `kuso.sislelabs.com/shipped-manifest`, and
that is the base from then on. For the first delivery the base counts only when
it is a manifest kuso published: `released.json` holds a hash of every revision
of each delivered object, without the installer's values, and `hack/release.sh`
rebuilds it from git. Any other base is somebody's edited copy, so each value
the release would change is a conflict. A test over every shipped manifest holds
that installer values survive the first delivery.

No base (an object never applied with kubectl): on first run the upgrader
stamps the annotation when live equals the running version's manifest outside
tuning fields. Otherwise the object is "edited, no base" and waits for an
answer. After that every apply writes the annotation, so this happens once.

Conflicts on required objects (RBAC, policies, CRDs, server, operator) stop
the upgrade before it changes anything. Conflicts elsewhere skip that object
and the upgrade ends "done, 1 conflict". "Keep mine" stores the hash of the
release's version, so the same conflict is not raised again until the release
changes that object again.

Rejected here: server-side apply. Field ownership would give conflicts for
free, but every existing object was created by client-side apply, and moving
between the two is known to leave fields that can no longer be removed.

### Order and health gates

Expand, roll, contract. Each step is "compute the patch; empty means skip".

| # | Step | Gate |
| --- | --- | --- |
| 0 | Preflight: signature, version rules (`minServerBlock`, canary, kill switch), full plan, conflicts | no required conflict; no writes yet |
| 1 | Control-plane database backup | as today (`entrypoint.sh:251-282`): warn, don't block |
| 2 | CRDs | server-side dry run first (`entrypoint.sh:145`) |
| 3 | Namespaces, ServiceAccounts, PriorityClasses | applied |
| 4 | RBAC, **expanded**: each role gets the union of live and release rules | applied |
| 5 | NetworkPolicies, PodDisruptionBudgets, ConfigMaps, Services | applied |
| 6 | pgbouncer | rollout ready |
| 7 | kuso-server | rollout ready and leader loops alive (`entrypoint.sh:378-430`) |
| 8 | activator | rollout ready |
| 9 | operator | rollout ready, then watch helm releases (`entrypoint.sh:509-534`) |
| 10 | registry, prometheus, other Deployments | rollout ready |
| 11 | buildkitd DaemonSet | waits up to 10 min for no running build, else deferred |
| 12 | CronJobs | applied (no pods) |
| 13 | RBAC and admission policies, **exact**: rules the release dropped go now | applied; kuso-server logs show no `forbidden` for 60 s |
| 14 | Verify: `platformdrift.Check` is clean, delete `kuso-manual-apply` | |

Old code keeps its permissions until all new code runs (4 before, 13 after).
Each manifest can carry `kuso.sislelabs.com/upgrade: auto | idle | manual`:
`idle` waits for builds (buildkitd, since applying it fails running builds),
`manual` is never applied, only reported. The CNPG `Cluster` and anything with
immutable fields (volumeClaimTemplates) are `manual`.

### Failure midway

Before each patch the upgrader writes the object's live state to a journal
ConfigMap in `kuso-upgrade` (gzip, split under 900 KB), then patches, then
marks the gate passed.

- Steps 2 to 5 only add and are never rolled back, except a ConfigMap that a
  workload mounts: it is delivered and put back together with that workload.
  The old pods would otherwise start with the new config.
- A workload that fails its gate is put back from the journal and the run
  stops. Workloads that already passed stay on the new version; the updater
  already produces that state and resumes from it (`updater.go:888-894`).
- If step 7 (server) fails, the cluster is on the old version with extra CRDs
  and permissions, which is harmless.
- Step 13 runs only if every workload passed.
- Resume is a re-run from the top. Empty patches skip, so finished steps cost
  nothing. A journal entry without a "gate passed" mark, left by a crash
  between patch and gate, gets its gate checked first and is reverted on
  failure.
- Database migrations are not undone, as today: a reverted server image keeps
  the new schema (`entrypoint.sh:248-250`).

### Existing installs

One last manual step, once per cluster, as root on a control-plane node (or
anywhere with an admin kubeconfig):

    kuso upgrade bootstrap | kubectl apply -f -

The CLI checks the release signature with its own embedded key
(`cli/cmd/kusoCli/releasekey.pub`) and prints the upgrader's manifest. `kuso
upgrade` names the command and the Updates page shows it until it is done.
Re-running `hack/install.sh` does the same; new installs get it from the
installer. Until then upgrades work as today, with phase 1 on top.

A no-touch route exists and is rejected: kuso-server can start a host-mounting
Job in `kuso` and read the admin kubeconfig. That builds the upgrade on the
exact hole phase 3 and later hardening should close, to save one command on
the owner's two existing clusters. Customer clusters are new installs.

### Platform components

Out for the first version. Their upgrades are not manifests kuso owns: the
2026-12-28 round needed two hops for cert-manager, a values rename for the
Traefik chart, and a Secret annotation before the CNPG operator. Each is a
recipe per version pair, and a mistake takes down ingress for every app or the
control-plane database. Until then the plan shows installed versus pinned
versions, read-only.

Phase 4 adds only the safe subset: a patch-level bump inside the same minor.
The signed `release.json` gains a `platform` block (component, from-range,
target, image digests or pinned manifest sha256). Traefik gets a new image
digest only; cert-manager and CNPG get their upstream manifest, applied
server-side. Health gate, then revert. Anything outside the from-range is
shown as "needs a maintenance upgrade" with a link to the steps.

k3s, kubelet drop-ins, `registries.yaml` and `/etc/hosts` stay manual. Writing
them needs root on every node and a k3s restart, which orphans buildkitd and
restarts every pod's network on that node. That is a maintenance window, not a
release step.

### What the owner sees

Before (today):

    $ kuso upgrade
    upgraded to v0.59.0 with warnings: apply by hand if you run them, then
    kubectl -n kuso delete configmap kuso-manual-apply: ClusterRole/kuso-operator,
    ...; still running older platform manifests, apply by hand: CronJob/kuso-registry-gc

After:

    $ kuso upgrade --plan
    v0.61.2 → v0.62.0   signed, verified by the upgrader
    changes   14 objects (3 roles, 1 policy, 2 config, 8 workloads)
    restarts  kuso-server, activator, operator, prometheus
    waits     buildkitd (until no build is running)
    kept      prometheus memory 2Gi (yours), incident-bot replicas 0 (yours)
    conflict  ConfigMap/kuso-prometheus-config scrape_interval: yours 30s,
              release 20s (was 15s)   → kuso upgrade resolve ...
    platform  traefik v3.7.17, pinned v3.7.23 (not applied by kuso yet)
    by hand   nothing

    $ kuso upgrade resolve configmap/kuso-prometheus-config --keep-mine
    $ kuso upgrade
    $ kuso upgrade status --wait
    step 9/14 operator: watching helm releases (120s left)

The Updates page (`web/src/app/(app)/settings/updates/page.tsx`) shows the same
plan before the button, the steps while running, and on failure the step, what
was put back and a Resume button. A cluster without the upgrader shows the
one-time command instead of the plan. New routes (`GET system/update/plan`,
`POST system/update/resolve`, `POST system/update/resume`) are classified in
`auth/scope_routes.go` under `system:update`.

The plan needs the target version's manifests, which only the target image
has. So a plan request makes the upgrader verify the release and roll
**itself** to the target, then compute the plan and wait. An upgrader that is
ahead of the server changes nothing in the cluster.

## Phases

Each ships alone and is useful alone.

**Phase 1: deliver what kuso-server may already write.** No new identity, no
manual step. kuso-server already holds patch on Deployments, StatefulSets,
ConfigMaps and CronJobs in `kuso` (`deploy/server-go.yaml:397-476`), but not on
Services, and it may not create a Deployment. Widen
`DeliverBackupCronJob` into a leader-elected delivery of every such object,
with the merge rules and gates above, run by the new server after its own
roll. Its own Deployment is patched with surge, and the old pod undoes it on
timeout. Conflicts show in Settings → Health and `kuso needs`
(`handlers/needs.go:1254`), with `kuso upgrade resolve`. Removes about two
thirds of the steps in the table.
Tests: a table test of the merge (tuning kept, edit kept, conflict found,
no-base); one test over every embedded manifest that installer-substituted
values produce an empty patch; a gate test with a fake clientset where a
failed rollout restores the journal copy. One sandbox run: install the
previous release, edit a resource limit and one conflicting field, upgrade,
check both.

#### Phase 1 as built

- **When.** The leader starts once no updater Job is rolling images. The Job
  then sits in the phase `delivering-manifests` for up to 10 minutes, so
  `kuso upgrade` ends with the real result.
- **Unit.** A workload and the ConfigMaps it mounts are merged, delivered and
  put back as one. A conflict in the ConfigMap holds the workload too.
- **Order.** Lone ConfigMaps, pgbouncer, kuso-server, activator, registry,
  Prometheus and the rest, then CronJobs. Each patch is dry-run first and
  carries the resourceVersion it was computed from.
- **Gate.** The rollout must be complete and stay so for 20 seconds, within 5
  minutes (kuso-server: its startup probe's budget plus 2, at most 10). A pod
  that plainly can't start, such as one whose image can't be pulled, ends it
  after a minute.
- **Builds.** Restarting the registry fails every build that pushes, so its
  update waits until no build is queued or running. The rest goes on. The updater
  Job waits up to 5 minutes for it, showing "waiting for builds", then ends;
  kuso-server asks again every 15 seconds. A build that starts during the restart
  itself can still fail to push. buildkitd will need the same in phase 2.
- **Failure.** The previous state goes back, except fields somebody changed in
  the meantime. Deployments behind a failed one wait until it is answered with
  `--retry` or `--keep-mine`; CronJobs start no pods and go on.
- **kuso-server.** Its own update ends the process that made it, so the next
  leader reads the journal and gives the verdict. If the server's strategy on
  this cluster would stop the old pod first, it is listed to apply by hand.
- **Journal and answers.** ConfigMaps `kuso-platform-delivery` and
  `kuso-upgrade-request` in `kuso`.
- **Versions.** An object delivered by a newer release is left alone, so a
  downgrade or a mixed rollout never goes backwards.
- **Off.** `KUSO_PLATFORM_DELIVERY_DISABLED=true`. An update already half done
  is still finished or put back.
- **Still by hand.** DaemonSets, the operator's namespace, Services, roles and
  policies, the CNPG `Cluster`, and workloads a release adds. A ConfigMap a
  DaemonSet mounts waits for that DaemonSet, and a CronJob waits for its Role.

What the design had wrong:

- *Tuning always wins.* No resource change would ever have reached an install.
- *Installer values all fall under tuning.* True only by luck; hence the second
  base annotation.
- *ConfigMaps are never rolled back.* That leaves a component down.
- *`last-applied` tells an edit from an old manifest.* Not when the edited file
  was applied: both copies then agree.
- *An edited args list is a whole-field conflict.* Comparing field by field and
  then patching the list would have dropped an operator's extra argument
  without a word. The merge now treats lists without names as one value.
- API server defaults look like edits when a release starts setting such a
  field. The merge knows the defaults of the fields kuso uses; an unknown one
  asks.
- There is no StatefulSet under `deploy/`, so none is delivered.

**Phase 2: the upgrader.** Namespace, ServiceAccount, fence policy, Deployment,
bootstrap command, installer change; its own signature check; steps 2 to 5 and
13; DaemonSets and the operator namespace. Delivery moves from the server to
the upgrader where one is installed. `ESCALATION_EXCLUDED` and the
`kuso-manual-apply` ConfigMap go away. `hack/release-impact.py` changes from
"list manual steps" to "fail the ship if a changed object has no way in".
Tests: signature (tampered json, wrong key, env key ignored, older target
refused, missing digest refused); a static test that no role but the
upgrader's reaches `kuso-upgrade` and its binding is not patchable by
kuso-server; on the sandbox, `kubectl --as` the kuso-server and operator
accounts fails to create a Job, RoleBinding or Deployment in `kuso-upgrade`; a
state-machine test that stops after each step, re-runs and ends in the same
state; a role with a dropped rule keeps it until the workloads pass.

**Phase 3: plan first, and close the operator hole.** Plan, resolve and resume
in CLI, API and web. The upgrader takes over the operator image roll, and
`kuso-operator-controller-manager` leaves kuso-server's patchable names
(`deploy/server-go.yaml:184-192`), so the operator's image changes only
through a signed release. Needs every install to have the upgrader, so the
release that does this is `BREAKING=yes` for installs without it.
Tests: plan output for a fixture cluster; kuso-server's account can no longer
patch the operator Deployment (sandbox).

**Phase 4: patch-level platform bumps.** As described above.
Tests: from-range matching (pure); sandbox: Traefik image bump keeps serving a
test host through the roll; a failing image is put back.

Not planned: k3s and node files.

## Risks

- **The signing key is worth every customer cluster.** Move it to a hardware
  token before phase 2 ships, and keep the canary delay
  (`updater.go:596-601`) and kill switch on the upgrader's path. A stolen
  GitHub account alone still gets nothing.
- **A lost key cannot be rotated remotely.** Rotation is a release signed by
  the old key that embeds the new one. Lose the old key and every cluster
  needs the one manual step again.
- **A bad merge rule keeps a stale value forever or overwrites a tuned one.**
  The tuning list is one regex today; the all-manifests test is the guard.
- **A broken upgrader cannot fix itself.** The surge roll keeps the old pod.
  Past that, `hack/install.sh` re-run remains the way back, over ssh.
- **NetworkPolicies cut live traffic when they change** (v0.42.0 did this for
  8.5 minutes). They are applied before the roll, as today, with no gate that
  could catch it. Not solved here.
- **Mixed versions after a stopped run** can last until someone resumes. The
  status says so; a notification on "stopped" is part of phase 2.
- **GitHub must be reachable from the cluster.** Air-gapped installs are not
  covered.
- **A second control-plane node** needs the Lease and the node selector to
  agree; untested, as multi-node installs are generally.

## Rejected

- **Give kuso-server `escalate`, or more RBAC verbs.** Makes any server bug
  cluster-admin, and removes the reason the fence exists.
- **Keep the Job, add a privileged ServiceAccount in `kuso`.** kuso-server
  creates Jobs there, so it would hold the privilege. An admission policy
  cannot check a signature.
- **A suspended CronJob in the upgrader namespace that kuso-server triggers.**
  Creating a Job from it still lets the creator set the pod spec.
- **Scale the upgrader from zero on demand.** Saves an idle pod's memory and
  needs a new grant for kuso-server that the current updater cannot apply.
  Possible later.
- **Have the operator apply platform manifests as a chart.** The operator is
  already too powerful and kuso-server chooses its image.
- **Flux, Argo CD or Rancher's system-upgrade-controller.** A second control
  plane to install, upgrade and secure on a single small server; none of them
  keeps local edits the way the merge above does.
- **Bootstrap through a host-mounting Job.** See Existing installs.
- **Automatic rollback of a whole release.** Migrations do not go back, and
  re-rendering every chart twice restarts apps twice.

## Not checked

- Phases 2 to 4 were not run. The fence holes under Threat model come from
  reading manifests.
- Whether every object in `deploy/` carries a `last-applied` annotation on
  real installs. Objects created by Jobs or by `kubectl create` will not.
- The size of the journal for a full run.
- Whether the kuso-server image starts fast enough as the upgrader on a small
  control-plane node.
