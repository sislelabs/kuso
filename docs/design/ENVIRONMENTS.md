# One environment model

Status: design, not implemented. Base: `fa3fa686` (branch `t3/multi-vertical-review-priorities`).
Scope: data model, every subsystem it touches, a zero-data-loss migration for live clusters, and a phased plan.

## 1. Decision in one paragraph

An Environment (production, staging, a PR preview, a branch env) is one named entry in the project plus one
`KusoEnvironment` CR per participating service, and every one of those CRs belongs to the **same** `KusoService` as
production. The service spec is the default; each env CR carries its own values for the fields it overrides. The
whole-project "env group" stops cloning services. Existing groups are converted in place by an explicit, resumable
leader operation that relabels and re-owns the env CRs it already has. It does not rename them, copy data or touch
anything the chart renders into a pod template, so the pods keep running. The cloned `KusoService` CRs are retired
only after a soak period.

## 2. What exists today

### 2.1 Two concepts

| | Single-service named env | Env group (whole project) |
|---|---|---|
| Created by | `AddEnvironment` (`projects/services_ops.go:1178`), `kuso environment add` | `CreateEnvGroup` (`projects/env_groups.go:330`), UI "New environment", `kuso env-group create`, kuso.yml `environments:` |
| Service | the production `KusoService` | a copy `KusoService <p>-<svc>-<group>`, labels `env=<group>`, `service=<svc>-<group>`, annotation `env-group-source-service=<p>-<svc>` |
| Env CR | `<p>-<svc>-<env>`, `spec.service=<p>-<svc>`, `kind=custom`, labels `service=<svc>`, `env=<env>` | `<p>-<svc>-<group>-production`, `spec.service=<p>-<svc>-<group>`, `kind=production`, labels `service=<svc>-<group>`, `env=<group>`, owned by the copy |
| Config differences | env vars pinned in `spec.envOverrides`, domains, branch, image, access; everything else follows the service | anything: the copy's whole spec is its own |
| Managed secrets | `<p>-<svc>-secrets` (production's values) + `<p>-<svc>-<env>-secrets` | copy-at-create `<p>-<svc>-<group>-secrets` + `<p>-<svc>-<group>-<group>-secrets` |
| Addons | per-env copies `<p>-<addon>-<env>` via `previewdb.EnsureEnvAddonsMapped`, label `env=<env>`, annotation `env-group-source-addon` | same naming and labels, created inline in `createEnvGroup` |
| Builds | builds of `<p>-<svc>` on the env's branch | builds of the copy, image repo `<p>/<svc>-<group>` |
| Crons | none per env | copies `<p>-<svc>-<group>-<cron>`, `envScope=<group>`, owned by the copy |

PR previews already have the target shape: env CR `<p>-<svc>-pr-<N>` of the production service, label
`env=preview-pr-<N>`. Addon copies are already shared between both mechanisms. Only the service copy is the problem.

### 2.2 What the copy costs

From `.review/2026-11-30/simp/simplicity.md` and the r5/r6 UX reports, all PROVEN on a sandbox:

- S-01 (High): `build trigger … <svc>-staging --follow` succeeds, then exits 1 with "has no staging environment".
- S-02: `kuso status` lists the copy as a second service whose environment is "production"; deleting the app keeps "Other services (1) simp-todo-staging".
- r5 H1: domains, shell and variables of a whole-project staging 404 because `ServiceEnvTarget` builds `web-staging-staging`.
- r6 H1: "Branch in staging" sends the copy's name to a route that appends the group again.
- r6 H2: promote from staging leaves production running `<svc>-staging:<sha>`, which no build of `<svc>` matches, so the Deployments tab has no live build.
- r6 L5/L10: pods named `…-staging-production-…`; env-scoped var writes on a copy skip audit and scope checks.
- 8 places to put a config value; four CLI commands named env/environment/env-group/project env.

The defect history in the memory index (env-group clone breakage, clone field drops, preview clone origin derivation,
env-delete group-name false success, env-group delete orphans, staging isolation) is mostly the same shape: code that
derives identity from `<svc>-<group>` or `-production` name shapes, and hand-maintained field lists that the copy path
forgets.

### 2.3 Live inventory (kuso.sislelabs.com, read-only API calls, 2026-12-02)

`kuso api GET projects/<p>/env-groups` over all 30 projects, non-production groups only:

| Project | Group | Shape | Notes |
|---|---|---|---|
| lumber | staging | **4 service copies** (operator, render, site, web), copies db-staging, storage-staging, policy fresh/fresh | the only real env group on the instance |
| acornshop | staging, mcp | single-service named envs (env CRs of the production services) with own addons | already target-shaped; no anchor metadata |
| gadgets | staging | single-service named envs (api, backoffice, frontend, worker) with own addons | already target-shaped |

lumber's copies, compared field by field against their sources (names only, no values printed):

| Copy | Service spec fields that differ | Env vars only in production | only in staging | different value |
|---|---|---|---|---|
| operator-staging | scale (min 2 → 1) | 6 | 0 | 2 |
| render-staging | none | 0 | 0 | 0 |
| site-staging | **buildArgs** | 0 | 0 | 0 |
| web-staging | scale (min 2 → 1) | 7 | 1 | 3 |

Production tracks branch `release`, the copies track `main`. Two staging envs sit at 0 replicas. Their images come
from the copies' own repositories (`web-staging:e48292f3f4d8`). This one project is the migration's real target, and it
already exercises three hard cases: pinned scale, production-only variables, and build args that differ per
environment.

## 3. Target model

### 3.1 Concepts

- **Service**: one `KusoService` per application. Its spec is the configuration production runs and the default every
  other environment inherits. Code, build recipe and runtime are per service only.
- **Environment**: a named entry in `KusoProject.spec.environments[]` (production is implicit) holding what is true
  for the whole environment: kind, default branch, isolation policy, seed source, TTL, whether new services join.
- **Service in an environment**: one `KusoEnvironment` CR of that service, labelled `env=<name>`. It holds the
  resolved values the chart renders, plus the list of fields it overrides.

### 3.2 Invariants

1. **Identity is labels.** An env CR is identified by `(project, kuso.sislelabs.com/service, kuso.sislelabs.com/env)`
   and `spec.service`. Its name is opaque. No code may derive a service, an env label or "is production" from an env CR
   name, a Secret name or a Service DNS name. New env CRs are named `<p>-<svc>-<env>` (previews keep `<p>-<svc>-pr-<N>`),
   but migrated ones keep `<p>-<svc>-<group>-production` forever.
2. **One service.** No `KusoService` is ever created for an environment. A `KusoService` carrying `kuso.sislelabs.com/env`
   is a legacy copy and only the dual-read and migration code may look at that label.
3. **Overrides are explicit.** Propagation stamps every service field onto every env CR except the fields listed in
   the env's override list and the variable names in `spec.envOverrides`. There is no value comparison.
4. **Production is a label.** The production rule, scope checks, backups, scale-to-zero policy and build-env
   selection classify an env by its `env` label only (`kube.IsProductionEnv` with no name or kind fallback for labelled
   CRs).
5. **A migration never changes a pod template.** Converting a legacy group writes metadata, non-rendered spec fields
   and label pins. Anything that would roll pods waits for that env's next deploy.

### 3.3 What can be overridden per environment

| Field group | Lives on | Today for named envs | Target |
|---|---|---|---|
| Branch | env `spec.branch` | per env | per env (metadata `branch` is the default for new members) |
| Image / pending image | env `spec.image` | per env | per env |
| Domains, TLS, routes | env `spec.additionalHosts` … | per env | per env |
| Access: password, IP allowlist, maintenance | env spec | per env | per env, plus an environment-level default in metadata (P3, optional) |
| Variables (literal, ref) | env `spec.envVars` + `spec.envOverrides` | pinned names | pinned names + `overrides.varsUnset` (vars this env does not get; Secrets that hold one are mounted as a copy without it) |
| Variables (secret) | `<p>-<svc>-<env>-secrets` | env-scoped Secret | same; see 3.5 for the service-level Secret |
| Files | env `spec.files` | follows service | override field `files` |
| Scale (replicas, HPA, spread) | env spec | follows service (previews pinned) | override field `scale` |
| Resources, request limits, security context | env spec | follows service | override fields `resources`, `requestLimits`, `securityContext` |
| Sleep, stopped | env spec | follows service | override fields `sleep`, `stopped` |
| Placement | env spec | follows service | override field `placement` |
| Command, port, healthcheck, TCP liveness | env spec | follows service | override fields `command`, `port`, `healthcheck` |
| Release hook, snapshot before deploy | env spec | follows service | override fields `release`, `snapshot` |
| Volumes | env spec | follows service, no backup outside production | override field `volumes` (sizes and membership; backups stay production-only) |
| Egress (private, platform API), internal | env spec | follows service | override fields `egress`, `internal` |
| Addon subscriptions, shared keys | env spec | follows service | override field `subscriptions` |
| Build args | service only | service only | `overrides.buildArgs`, used by builds made for this env (section 6.4) |

Service-only (never per env): runtime, repo URL and path, Dockerfile, static and buildpacks config, build-time
strict secrets, `fromService`, previews config, uptime config, watch paths, display name. A legacy copy that differs in
one of these is a migration blocker (section 8.3).

### 3.4 Data model (additive CRD changes)

`KusoProject.spec`:

```yaml
environments:
  type: array
  items:
    type: object
    properties:
      name:            { type: string }
      kind:            { type: string }        # custom | branch ; validated server-side, no enum (an enum added later is breaking)
      branch:          { type: string }        # default for services that join
      joinNewServices: { type: boolean }       # AddService creates this env's CR too
      isolation:
        type: object
        properties:
          addons:         { type: object, additionalProperties: { type: string } }   # short addon -> own | shared
          sharedKeys:     { type: string }     # inherit | none
          serviceSecrets: { type: string }     # inherit | copy
          s3ReadWrite:    { type: boolean }
      seedFrom:        { type: string }
      ttl:
        type: object
        properties:
          expiresAt: { type: string }
          idleAfter: { type: string }
      createdAt:       { type: string }
      layout:          { type: string }        # v2 | migrated
      migration:
        type: object
        x-kubernetes-preserve-unknown-fields: true   # state, opID, cutAt, retiredAt, reportHash
```

`KusoEnvironment.spec`:

```yaml
overrides:
  type: object
  properties:
    fields:    { type: array, items: { type: string } }   # field groups from 3.3
    varsUnset: { type: array, items: { type: string } }
    buildArgs: { type: object, additionalProperties: { type: string } }
workloadLabels:          # pins the pod-template labels the chart derives from spec.service / spec.kind
  type: object
  properties:
    service: { type: string }
    kind:    { type: string }
```

All nodes are new, optional, untyped beyond `type`, with no enum, bound, pattern, default or CEL rule, so
`hack/crd-guard.py` passes without `--allow-breaking-crds`. Go shapes go into `server-go/internal/kube/types.go`
(`KusoProjectEnvironment`, `KusoEnvOverrides`, `KusoWorkloadLabels`) together with the CRD schema test fixtures.

Annotations on env CRs (no CRD change). Two exist already: `addons.AnnotationOwnAddons` and
`AnnotationSharedS3ReadOnly`. New ones:

| Annotation | Meaning |
|---|---|
| `kuso.sislelabs.com/managed-secrets` | ordered list of the env's own managed Secrets; replaces the name derivation in section 5.2 |
| `kuso.sislelabs.com/migrated-from-service` | the legacy copy's FQN; drives read aliases (logs, errors, builds, var history) |
| `kuso.sislelabs.com/legacy-image-repo` | registry repo the env may still run or roll back to; keeps the orphan sweep off it |
| `kuso.sislelabs.com/host-scheme: group` | recompute the host with `buildEnvHost` on a base-domain change |

Chart change (`operator/helm-charts/kusoenvironment/templates/_helpers.tpl`, the only two lines derived from
`spec.service` and `spec.kind`):

```
kuso.sislelabs.com/service: {{ (.Values.workloadLabels).service | default .Values.service | default "unknown" | quote }}
kuso.sislelabs.com/env-kind: {{ (.Values.workloadLabels).kind | default .Values.kind | default "production" | quote }}
```

Probe (helm template of the current chart, release `lumber-web-staging-production`, values differing only in
`service`/`kind` as a migration would set them): `pod template equal: False`, `pod template equal ignoring labels:
True`, `selector equal: True`. So re-pointing `spec.service` today rolls pods through those two labels alone, and with
the pin the template is byte-identical. When `workloadLabels` is unset, the render is unchanged, which a golden test
over every chart fixture must show.

### 3.5 Managed secrets per environment

The env mounts, in order: project/instance shared keys per `sharedEnvKeys`, addon conns, then its managed Secrets.
Which managed Secrets it mounts comes from one function, `kube.EnvManagedSecrets(env, isolation)`:

- `managed-secrets` annotation present: exactly that list (migrated envs).
- `serviceSecrets: inherit`: `<p>-<svc>-secrets`, then `EnvScopeSecretName(p, svc, env)`. This is how single-service named envs behave today.
- `serviceSecrets: copy`: `EnvScopeSecretName(p, svc, env)` only, seeded from `<p>-<svc>-secrets` at creation, the way env groups behave today.
- previews: never `<p>-<svc>-secrets`; their per-PR Secret is merged from the base env's managed Secrets (`preview_base.go`).

A naming coincidence makes migration cheap: `EnvSecretName(p, "web", "staging")` and
`ServiceSecretName(p, "web-staging")` are both `p-web-staging-secrets` (`kube/selectors.go:79,95`). The copy's managed
Secret already *is* the canonical env Secret of (web, staging). Only the copy's own env Secret
`p-web-staging-staging-secrets` is extra, and it stays listed in the annotation until normalization merges it.

## 4. API, CLI, web, MCP, kuso.yml

### 4.1 HTTP API

New:

| Route | Does |
|---|---|
| `GET /api/projects/{p}/environments` | metadata entries plus production plus legacy groups (synthesized from labels, `layout: legacy`), each with its member services `{service, envCR, branch, host, overrides, phase}` |
| `POST /api/projects/{p}/environments` | `{name, kind, branch, services|all, isolation, seedFrom, ttl}`; detached operation like env-group create (`env_group_ops.go` pattern, op recorded on the project) |
| `PATCH /api/projects/{p}/environments/{env}` | branch for all members, TTL, joinNewServices, access defaults |
| `DELETE /api/projects/{p}/environments/{env}` | every member env through `deleteEnvironmentWith`, then the metadata entry |
| `POST/DELETE /api/projects/{p}/environments/{env}/services/{svc}` | add or remove one service |
| `GET/PATCH /api/projects/{p}/services/{svc}/envs/{env}/overrides` | read the effective value and origin ("production" or "this env") per field; pin a field to a value; reset a field to production. Each change is an environment revision in History that can be reverted to or undone; a field that can only be pinned comes back pinned at the value it has then |
| `POST /api/projects/{p}/environments/{env}/migrate` | `{mode: plan|apply|soak-done|retire|rollback, reportHash}`; admin only |

Kept as aliases during the dual-read period, mapped onto the above: `/env-groups*` (addon policy fresh → own),
`POST /services/{svc}/envs` (add one service to an environment, creating its metadata entry when missing),
`/envs` and `/envs/{env}`. The existing `/services/{svc}/envs/{env}/…` routes (domains, access, image, variables,
password, maintenance) stay as they are; they already address `(service, env)`.

**Legacy name alias.** After a group is cut over, a request naming the copy (`/services/web-staging/...`) resolves to
`(web, staging)`. Env-scoped operations go to the env CR; a service PATCH is translated field by field into overrides
(3.3) and refused with a pointer for service-only fields. A `Deprecation` header and a CLI warning name the new form.
This keeps CI scripts such as `build trigger p web-staging --follow` working.

### 4.2 CLI

`kuso environment` is the single command: `list`, `get`, `create`, `delete`, `set` (branch, TTL, access),
`add-service`, `remove-service`, `override <svc> --env <e> --scale-min 1 …`, `reset <svc> --env <e> <field>`,
`migrate <project> [--plan|--apply <hash>|--retire|--rollback]`. `env-group` and `project env` become hidden aliases.
`kuso env …` stays the variables command and keeps `--env`. Name-composing helpers go: `envCRName`
(`domains.go:48`), the `s+"-"+group` match in `rollout.go:211`, and `envGroupOf`'s `spec.kind` fallback (`get.go:334`).
`rollout wait`, `build wait` and `build trigger --follow` resolve `(service, env)` through the server (fixes S-01).

### 4.3 Web

- The env switcher lists `GET /environments`. A service page under an environment shows the *same* service; each
  settings field shows "Production" or "Overridden in staging", with "Reset to production" next to the override.
- `NewEnvironmentDialog` posts `/environments`; the predicted host comes from the server, which fixes r5 L6.
- Deleted: `lib/env-target.ts` (`sourceServiceOf`, `counterpartIn`, `placeService`, `shortNameFromURL`'s clone case),
  `cloneBaseName` and `groupReferenceNames` in `lib/env-group.ts`, and the clone branches in `paletteIndex.ts:94-98`,
  `railResources.ts:37`, `NewEnvironmentDialog.tsx:450`, `ServiceSettingsPanel.tsx:763` and `promote.ts:24`.
  `resourceGroup` stays for addons only.
- Deployments: build history of `(svc, env)` comes from `GET /services/{svc}/builds?env=` with the legacy alias
  folded in, which fixes S-03/r6 H2.

### 4.4 MCP

`manage_environment` gains project-level `create`/`delete`/`add_service`/`remove_service` and `override`/`reset`.
`list_environments` returns `GET /environments`. No tool takes a copy's name.

### 4.5 kuso.yml and export/import

The `environments:` block (`spec/environments.go`) already uses the target vocabulary. Changes:
`EnvironmentSpec` gains `branch`, `isolation`, `ttl`, `joinNewServices`; `EnvironmentServiceSpec` gains the override
fields from 3.3 (`scale`, `resources`, `sleep`, `files`, …) with "left out = keep" semantics; `addons: fresh|shared`
is read as `own|shared`. Plan/apply creates through `CreateEnvironment`. `liveEnvironments` reads labels and
metadata, and `EnvSourceService`'s annotation branch becomes legacy-only.

Export (`spec/export.go`) emits per-env overrides; it already skips env-scoped services and addons. Archive export
(`handlers/export.go`) carries `spec.environments` and the new env fields as data. On import, an env CR re-owns to
`spec.service` (already done at line 737), so v2 archives restore without changes. A legacy archive (copy services
inside) imports as legacy and can then be migrated. An archive made by a v2 server and imported into a pre-P2 server
loses the new fields to pruning, so the import refuses when the target CRD lacks them.

## 5. Subsystem changes

### 5.1 Projects, propagation, drift

- `propagate.go writeEnvsPass` becomes a pure `computeEnvSpec(svc, project, env, inputs) → spec` plus the write
  loop. The pure function honours `overrides.fields`, `varsUnset` and `envOverrides`, and it is what migration plan,
  drift (`drift.go`) and the post-cut check call. It also removes the field-list drift between the three env literals
  (`AddService`, `AddEnvironment`, `createEnvGroup`): all three become `computeEnvSpec` over a seed CR.
- `rescopeServiceRefLiterals` (`propagate.go:895`) rewrites `<fqn>-production.` to `<fqn>-<scope>.` by string. It
  becomes a lookup of the sibling's env CR with the same `env` label, because a migrated sibling's Service is
  `<p>-api-staging-production`, not `<p>-api-staging`. The same goes for `missingSiblingWarnings`
  (`shared_env_ops.go:372`) and `buildServiceResolver` (`services_ops.go:2352-2443`).
- `drift.go:359` decides "fields kept by the env" by `-production` name suffix; it becomes `overrides.fields`.
- `webHostForEnv` (`services_ops.go:3764`) uses `host-scheme` instead of the name suffix.
- `AddService` creates env CRs for environments with `joinNewServices`.

### 5.2 Addons, subscriptions, secrets

Every writer of `envFromSecrets` goes through `kube.EnvManagedSecrets`:
`addons.refreshEnvSecrets` (`addons/addons.go:2104-2121`), the managed-secret heal (`projects/managed_secret_attach.go`),
`secrets.go:774`, `propagate.go` and `preview_base.go:93`. This is the highest-risk change in the design: today
`addons.go:2104` composes `ServiceSecretName(project, labels[service])`. On a relabelled staging env that is
`p-web-secrets`, production's values, and the same pass drops `p-web-staging-staging-secrets`. One addon add anywhere
in the project would leak production secrets into staging and drop its overrides. P1 has to ship and be on every
replica before any env is relabelled (8.6).

Addon copies keep their names, labels and source annotations. The only call path that still creates them is
`EnsureEnvAddonsMapped`; `createEnvGroup`'s inline clone code is deleted. `addons/boot_heal.go:60` derives the source
by trimming `-<scope>` from the name and has to read `env-group-source-addon` instead. The withholding rules
(`isolated_envs.go`) are unchanged: they already work per env label and keep what an env mounts.

Secrets write paths (`secrets/secrets.go:522`, `:890`) classify by service label and env-name suffix; they resolve the
env CR by labels instead. Managed Secrets get `kuso.sislelabs.com/env` and `service` labels on write, so that
`secretflow.productionSecret` (`production.go:369`) can judge a Secret by its labels instead of `CutSuffix(name,
"-secrets")` followed by Get.

### 5.3 Builds and promotion

- `builds/envresolve.go:185` `isProductionEnv`: `Kind == "production" || HasSuffix(name, "-production")`. A migrated
  staging env named `…-staging-production` would read as production here: builds would bake production variables and
  promotion would gate it as production. It becomes label-first (P1).
- `targets.go:108` and `promotion_view.go:187` (`Copies`) drop the copy logic. Promotion is already by branch match
  across a service's envs (`promotionBranchMatches`), so a build of `web@main` reaches the staging env tracking
  `main`.
- New builds of a migrated env push to `<p>/<svc>`. The old repo `<p>/<svc>-<group>` stays reachable for rollback
  through `legacy-image-repo`, which `registry_orphans.go listRepoOwners` adds to its owners.
- Build-time differences (section 6.4).
- Legacy builds of the copy are re-owned to the base service at cut, so GC can't delete them with the copy, and they
  get annotation `kuso.sislelabs.com/target-env=<group>`. `BuildRecord`/`BuildLog` rows keep service = copy FQN and
  are read through the alias.
- `promoteToFromServiceConsumers`: a `fromService` worker's env labelled G follows the producer's env labelled G. A
  copied worker has `fromService=api-staging` today (`env_groups.go:842`); at cut it becomes `fromService=api` plus its
  env label.

### 5.4 Crons and runs

Crons get an env dimension through the existing `spec.envScope`. `refreshServiceCrons` (`cron_env_refresh.go:22`)
and `repointCrons` (`builds.go:4079`) resolve the source env as "env of `spec.service` labelled `envScope`" instead
of `<fqn>-production` (`builds.go:4127`, `crons.go:798,839`). Today a cron with `spec.service=p-web` is assumed to
follow production. Once copied crons are re-pointed, the old logic would give a staging cron production's
`envFromSecrets` and run it against the production database, so this is P1. `cloneServiceCron` goes. Creating a cron
in an environment means creating it with `envScope`.

Runs and sandboxes: `runs.go:327,348` (`<fqn>-production`) and `sandbox.go:410` (copy label) resolve through the env
label.

### 5.5 Previews

`resolvePreviewBase` (`github/preview_base.go`) already prefers the "plain" env of the service. The `group` branch and
its Secret name composition go, replaced by `EnvManagedSecrets(base)`. The dispatcher's `isEnvGroupCloneService` skip
(`dispatcher.go:722`) and the clone host map (`dispatcher.go:2520-2528`) become legacy-only, then go. Preview hosts map
from every non-preview env of the previewed service, looked up by label.

### 5.6 Production rule, scopes, audit

- `secretflow/production.go isProduction`: env and service writes are already judged by label. After migration the
  base service is production, so an editor can no longer change a staging setting by editing the copy's service spec.
  They change overrides on the staging env CR, which is labelled staging and allowed. This is the "editors can't
  change production config" direction already approved. `state.go:409 runsElsewhere` and `state.go:196` drop their
  copy and suffix cases.
- `handlers/env_scope.go serviceTargets` (`:116`) stops special-casing labelled services. A token limited to staging
  can't PATCH the service; it can PATCH `/services/{svc}/envs/staging/overrides`. Behaviour change for scoped tokens,
  listed in section 11.
- r6 L10: `SetEnvScopedVar`/`UnsetEnvScopedVar` and the new override routes write audit entries and call
  `requireEnvScope`.

### 5.7 Observability (logs, metrics, errors, requests)

Pods of migrated envs keep the pinned `service` label until their next deploy, so pod → service attribution has to go
through `app.kubernetes.io/instance` (the env CR name) → env CR → `spec.service`. That applies to
`logship/shipper.go:622`, `podusage/sampler.go:168`, `health/health.go:599-608` (which also trims `-production`),
`nodeshape/consumers.go:155`, `scaledown.go:606` (pods selected by service label), `alerts/episodic.go:306` and
`cronwatch.go:601`. Existing Postgres rows (`LogLine`, `ErrorEvent`, `HttpRequest`, `BuildLog`, `BuildRecord`,
`EnvHint`, `NotificationEvent`; `AlertRule` is configuration) are not rewritten. Reads for `(svc, env)` add
`service IN (<fqn>, <migrated-from-service>)`. `AlertRule` rows that name the copy are rewritten at cut, with the old
values kept in the migration record.

### 5.8 Activator, scale-to-zero, drift repair, backups

- Activator: host index and wake key on env host and env CR name, both unchanged by migration. No change.
- `scaledown/policy.go:77` checks the service label first; that check goes and the env label decides.
  `traefikServiceOf` (`scaledown.go:546`) keys on the env CR name and is unaffected.
- `driftrepair`: per deployed helm release. Retiring a copy uninstalls its `kusoservice` release (a ConfigMap), which
  is not a repair target. No change.
- Volume backups: `backuphealth/volumes.go:233-238` and `projects/volume_backup.go:65` build `s.Name+"-production"`
  and exempt labelled copies. They iterate env CRs of the service and exempt non-production labels instead; backups
  stay production-only.
- Addon backups: copies are created with `Backup=nil`. Unchanged.

### 5.9 Rename, delete, recycle bin

- Rename (`rename_service.go`) already recreates env CRs under new names. It names them canonically
  (`<p>-<new>-<envLabel>`) instead of carrying the old suffix (`:240`), and since it restarts pods anyway it
  normalizes migrated envs on the way (drops pins, merges secret layers). `:433-437` keeps carrying the scope label.
- Deleting a service deletes all its env CRs, so S-02's "Kept: other services (1) web-staging" disappears.
- Recycle bin: not in the tree at `fa3fa686`; it is proposal #20 in `simp/innovation.md`. Constraints for it: an
  environment is trashed as a unit (metadata entry `state: trashed`, member env CRs stopped, addon copies kept); a
  service is trashed with all its env CRs; restore reverses that. No per-copy special case is needed.

## 6. Creation, deletion, builds in the new model

### 6.1 Create

`CreateEnvironment(project, req)` replaces both `createEnvGroup` and `AddEnvironment`'s body, under the same
`envGroupLock` and detached-operation record:

1. Validate the name (rules of `envGroupNameRE` plus `AddEnvironment`'s reservations: `production`, `pr-*`,
   `preview-*`, `*-pr-N`, `activator`, `*-activator`). Check the release name with `checkReleaseNameFree` for every
   `<p>-<svc>-<env>`, then check hosts free.
2. Write the metadata entry (`layout: v2`, op running).
3. Addon copies through `EnsureEnvAddonsMapped` with the policy map (own/shared), seed from `seedFrom`.
4. Per service: seed the env CR literal → `computeEnvSpec` → create, owned by the production service. With
   `serviceSecrets: copy`, copy `<p>-<svc>-secrets` into `EnvScopeSecretName` using the existing host rewrite and
   warnings (`copyManagedServiceSecret`).
5. Crons of the service get env-scoped copies (`envScope=<env>`, `spec.service=<p>-<svc>`).
6. Release hooks against own databases (`RunEnvRelease`), as today.

### 6.2 Delete

Each member goes through `deleteEnvironmentWith`, which already owns TLS Secret, volume PVC, env Secret and
last-env-of-scope addon reclaim. Then env-scoped crons, then the metadata entry. No service CR is deleted.

### 6.3 Branch

`PATCH /environments/{env}` sets `spec.branch` on every member; `kuso environment set --service` sets one member.
`setCloneServiceBranch` goes. The dispatcher already builds a service for any branch one of its envs tracks
(`dispatcher.go:413,492`).

### 6.4 Build-time differences

Builds read build args from the service and env variables from the env selected by `buildEnvSource` (branch match,
production wins). That works for a non-production env on its own branch. It does not work for two envs on one branch
that need different baked inputs.

- `overrides.buildArgs`: `builds.Create` merges it over the service's build args when the build's target env (named,
  or the single non-production env matching the branch) has it. lumber/site-staging needs exactly this, and since its
  branch (`main`) differs from production's (`release`), it is enough there.
- Same branch, different build inputs: P3b adds per-env builds. The dispatcher creates a second build with
  `AnnTargetEnv=<env>`, and the shared build skips promoting to that env. Until P3b ships, migration reports such a
  group as blocked (owner decision D7).

## 7. Name derivations to remove

Every site that builds or parses `<svc>-<group>`, `<fqn>-production` or a clone label, found with
`grep -rn` for: `serviceGroup(`, `envGroupOf(`, `isEnvGroupCloneService`, `env-group-source-service`,
`env-group-source-addon`, `"-production"`, `Sprintf("%s-%s-%s"`, `"-"+group|env|req.Name`, `TrimSuffix(…, "-"+…)`,
`Labels[labelEnv]` read on a KusoService, plus the web equivalents. P1 removes or rewrites everything marked P1;
everything marked P5 survives only as legacy read support until removal.

### 7.1 Server: construction of copy names

| Site | What | Change | Phase |
|---|---|---|---|
| `projects/env_groups.go:481-541, 599, 732, 758, 925` | copy service/env/addon/cron names | deleted with `createEnvGroup` | P5 (create switched off in P3) |
| `projects/env_groups.go:1396-1412` `SetServiceBranchInEnv` | `%s-%s-%s-%s`, `HasSuffix(serviceShort,"-"+env)` | resolve by labels | P1 |
| `projects/exec_branch.go:91` | `GetService(service+"-"+group)` | env CR by labels | P1 |
| `github/preview_base.go:69-93` | `serviceFQN+"-"+name`, `short+"-"+name` Secret names | plain path + `EnvManagedSecrets` | P1 |
| `github/dispatcher.go:2520-2528` | copy host and DNS map `fqn+"-production"` | env-label lookup | P1 (legacy branch until P5) |
| `kube/env_resolve.go:50-55` | owners `fqn+"-"+env` | legacy-only fallback, behind the alias table | P5 |
| `projects/env_lock.go:55` | `envGroupLock` `<p>-<group>-group` | kept (a lock name, not an identity) | none |

### 7.2 Server: parsing names for identity

| Site | What | Change | Phase |
|---|---|---|---|
| `builds/envresolve.go:185` | production = kind or `-production` suffix | label-first | P1 |
| `projects/env_image_deploy.go:402` | `e.Name == e.Spec.Service+"-production"` | label | P1 |
| `projects/envs_ops.go:643-690` `inferServiceFQNFromEnv`, `envScopeForDelete`, `previewPRNumber` | suffix parsing when the CR is gone | read from the delete's pre-read CR; keep for unlabelled legacy only | P1 |
| `projects/services_ops.go:3771` `webHostForEnv` | `HasSuffix(name,"-production")` + `TrimSuffix(service,"-"+scope)` | `host-scheme` annotation | P1 |
| `projects/drift.go:359` | named env = not `-production` suffix | `overrides.fields` | P2 |
| `projects/propagate.go:895-920` `rescopeServiceRefLiterals` | `-production.` → `-<scope>.` | sibling env lookup | P1 |
| `projects/env_groups.go:1572` `rewriteEnvVarsForGroup` | same rewrite | deleted with create path | P5 |
| `projects/shared_env_ops.go:372-376` | sibling by `-production.` DNS and `sibling+"-"+env` | env lookup | P1 |
| `health/health.go:603-607` | instance label minus `-pr-`/`-production` | instance → env CR | P1 |
| `secretflow/state.go:196` | trusted host = `TrimSuffix(name,"-production")` is a service | trusted = any env CR's Service name | P1 |
| `secretflow/production.go:388-404` | Secret owner by `CutSuffix(name,"-secrets")` then Get | Secret labels, name fallback for unlabelled | P1 |
| `secrets/secrets.go:890` | env by `HasSuffix(e.Name,"-"+env)` | labels | P1 |
| `addons/boot_heal.go:60` | source = `TrimSuffix(name,"-"+scope)` | source annotation | P1 |
| `scaledown/scaledown.go:546` | traefik label `<ns>-<envCR>-` | keep (env CR name is the right key) | none |
| `backuphealth/volumes.go:233` | env = `s.Name+"-production"` | iterate env CRs | P1 |
| `builds/builds.go:4127-4129` | cron source env `Spec.Service+"-production"` | env by `envScope` | P1 |
| `runs/runs.go:327, 348` | `<fqn>-production` | env label | P1 |
| `crons/crons.go:798, 839` | `serviceFQN+"-production"` | env by `envScope` | P1 |
| `projects/derived_names.go:144`, `rename_service.go:240`, `envShortName` (13 uses) | new env name from old suffix | canonical `<p>-<new>-<label>` | P3 |
| `projects/env_domains.go:498-502` `envCRNameFor` (21 uses), `handlers/env_domains_status.go:354`, `revision_record.go:150` `envRevisionName` (8 uses) | compose CR name from (svc, env) | pass the resolved `*KusoEnvironment`; revisions key by `(service, env label)` | P1 |
| `kube/env_resolve.go:85-125` `ServiceEnvRef`/`ServiceEnvTarget` (10 uses) | split a CR name into (short, suffix) | removed; callers take the resolved CR | P1 |
| `projects/projects.go:467` `productionEnvName` (8 uses) | `<p>-<svc>-production` | kept for production only (its name is stable) but read through labels where a migrated env could match | P1 audit |

### 7.3 Server: copy service detected by its label or annotation

| Site | Change | Phase |
|---|---|---|
| `projects/services_ops.go:2443` `serviceGroup` and its 11 callers (`services_ops.go:1373, 2361-2421`, `propagate.go:400, 851`, `serving_config.go:610`, `services_deltas.go:366`, `var_history.go:507`) | caller group = the env's label, never the service's | P1 |
| `projects/env_effective.go:37`, `env_resolved.go:182` | "service values are the env's own" when copy; becomes "field is in overrides" | P2 |
| `projects/env_groups.go:1439` `setCloneServiceBranch` | deleted | P3 |
| `projects/env_declare.go:17` `EnvSourceService`, `:85` | legacy-only | P5 |
| `projects/promote.go:35,66`, `secretflow/state.go:409-418`, `builds/promotion_view.go:187` (`Copies`) | legacy-only, then gone | P5 |
| `github/dispatcher.go:722, 946` `isEnvGroupCloneService` | also skip retired copies; gone in P5 | P1/P5 |
| `envisolation/envisolation.go:169` `plainProduction` | env label | P1 |
| `runs/sandbox.go:410` | env label | P1 |
| `scaledown/policy.go:77` | env label | P1 |
| `backuphealth/volumes.go:238`, `projects/volume_backup.go:65` | env label | P1 |
| `handlers/env_scope.go:116-135` `serviceTargets` | no labelled-service case | P3 |
| `secrets/secrets.go:522` | env label of the resolved env | P1 |
| `previewdb/previewdb.go:207` (skip labelled sources) | keep; addons still use the label | none |
| `addons/addons.go:1961, 2104-2121` | `EnvManagedSecrets` | P1 |
| `projects/managed_secret_attach.go:119` | `EnvManagedSecrets`; skip retired copies | P1 |
| `projects/files.go:192`, `serving_config.go:152,222,623`, `env_image_deploy.go:198`, `envGroupOf` (`env_image_deploy.go:405`) | label only; drop kind fallback for labelled CRs | P1 |
| service list helpers (`listServicesForProject`, `ListProjectServices` callers in builds, github, http notification, projectsecrets) | filter `kuso.sislelabs.com/retired-into` | P1 (no-op until P4 retires) |

### 7.4 CLI

| Site | Change | Phase |
|---|---|---|
| `cli/cmd/kusoCli/get.go:334` `envGroupOf` (`spec.kind` fallback) and uses in `get.go:253,475`, `environment.go:188`, `deploy.go:206`, `resolved_env.go:104`, `service_diag.go:417`, `build_hint.go:217`, `rollout.go:124` | label only | P1 |
| `rollout.go:198-212` `envMatches` (`svc == s+"-"+group`) | server-side resolution | P1 |
| `domains.go:48` `envCRName` | drop; server resolves | P1 |
| `envgroup.go` (31 refs), `groups.go`, `environment.go`, `service_sleep.go`, `token.go`, `run.go`, `registry_rebuild.go` | move to `kuso environment`; `env-group` alias | P3 |
| `pkg/kusoApi/envgroups.go`, `builds.go`, `admin_parity.go` | new `environments.go` client | P3 |

### 7.5 Web

| Site | Change | Phase |
|---|---|---|
| `lib/env-target.ts` (all), `lib/env-group.ts` `cloneBaseName`/`groupReferenceNames`/`resourceInGroup` for services | deleted; services are never group-labelled | P3 |
| `components/command/paletteIndex.ts:94-98`, `service/workspace/railResources.ts:37`, `layout/NewEnvironmentDialog.tsx:450-451`, `service/overlay/ServiceSettingsPanel.tsx:763`, `features/services/promote.ts:24`, `service/envvars/refCatalog.tsx`, `service/workspace/hrefs.ts`, `staged/StagedChangesBar.tsx`, `addon/overlay/OverviewTab.tsx`, `features/projects/names.ts`, `lib/default-host.ts:35` | use `GET /environments` membership and server-provided hosts | P3 |
| `lib/env-group.ts` `envGroupName`/`isProductionGroup` `spec.kind` fallback | label only | P1 |

## 8. Migration of live clusters

### 8.1 Principles

- **Explicit.** Nothing migrates on upgrade. The updater only applies CRDs and rolls images (section 9). An admin runs
  `kuso environment migrate <project>` per project, after reading its plan. The live instance carries personal and
  client apps, and the memory rule is "ask before any mutation".
- **Relabel, don't rebuild.** Env CRs, Deployments, Services, Ingresses, PVCs, certificates, addon StatefulSets, PVCs
  and conn Secrets keep their names and content. Nothing is copied.
- **No pod restart at cut.** Only fields that don't render into the pod template change (3.4 probe). Pod-affecting
  cleanups ride the env's next deploy.
- **Verified no-op.** After the cut, a propagation pass from the base service must produce the env spec that is
  already live. The plan computes this up front and the apply checks it again; any difference blocks.
- **Resumable and idempotent.** One leader-run operation per `(project, group)`, recorded on the project like the
  env-group ops (`env_group_ops.go`). Each step checks its own end state first and skips when it holds.
- **Reversible** until the copy is retired. After that, rollback rebuilds the copy from the snapshot.

### 8.2 States

```
legacy ──plan──▶ planned ──apply──▶ cut ──(soak ≥ 7d)──▶ retired ──(next deploy / normalize)──▶ normalized
                    ▲                 │                      │
                    └──── rollback ◀──┴──────────────────────┘ (retired: rebuild the copy from the record)
```

Already target-shaped projects (acornshop, gadgets) skip to `cut` with one write: their metadata entry with the
isolation read off the env CRs' own-addons annotation. Nothing else changes for them.

### 8.3 Plan (dry run, read-only)

`PlanMigration(project)` runs on the leader against live reads (not the informer cache) and returns a report with a
content hash. Per group, per copy C of base B (base found by the `env-group-source-service` annotation; never by name):

1. **Preconditions**, each a blocker when false: B exists and isn't being renamed; C isn't being renamed; no build of
   C is queued or running; no env-group op is running; C has exactly one non-preview env E (`<C>-production`, label
   `env=G`); B has no env labelled G already (a single-service env and a copy in the same group); C has no preview envs;
   versions are high enough (8.6).
2. **Service spec diff** C vs B, by field group:
   - ignored: `project`, `displayName`, `domains` (env level already), `repo.defaultBranch` (E carries `spec.branch`),
     `envVars`, `files`, `volumes`, `sharedEnvKeys`, `subscribedAddons` (all compared at env level in step 3),
     `image` for runtime=image (per env already), `previews` (copies get none).
   - `fromService` pointing at a sibling copy that is migrated in the same run: mapped to the base, no blocker.
   - override-able fields (3.3) that differ: added to `overrides.fields`. Their values already sit in E.
   - `buildArgs` differ: `overrides.buildArgs = C.buildArgs`; blocker when E's branch equals B's branch and P3b isn't
     shipped.
   - service-only fields that differ (runtime, repo url/path, Dockerfile, static, buildpacks, strictBuildSecrets):
     blocker, reported with the field name. The owner aligns the copy (and rebuilds) or keeps the group legacy.
   - `uptime`, `watchPaths`: warning (the base's settings apply after cut).
3. **Env simulation.** Build E′: E with the new labels, `spec.service=B`, `kind=custom`, the planned overrides and
   the `managed-secrets` annotation set to E's current managed Secrets in their current order. Run
   `computeEnvSpec(B.spec, project, E′)` and diff against live `E.spec`:
   - a variable whose value differs → `envOverrides += name` (keeps E's value).
   - a variable only in E → `envOverrides += name`.
   - a variable only in the result → `overrides.varsUnset += name`.
   - any other field that differs → add its group to `overrides.fields` and repeat. This reaches a fixed point in at
     most one pass per field group.
   - the final diff must be empty, `envFromSecrets` included, compared as an ordered list because envFrom order
     decides duplicate keys. If it isn't, the group is blocked with the field named. That is a bug in
     `computeEnvSpec` or a case this design missed, and the migration refuses rather than guesses.
   lumber's expected plan: operator-staging `fields=[scale]`, 6 `varsUnset`, 2 pinned names; web-staging
   `fields=[scale]`, 7 `varsUnset`, 4 pinned names; site-staging `buildArgs` override (branches differ, so no blocker);
   render-staging nothing.
4. **Crons** of C: the planned `spec.service=B`, labels and owner, and the P1 cron refresh simulated; it must be a no-op.
5. **Builds** of C: count, newest per phase; owner and annotation patch planned.
6. **Secrets**: list C's managed, env, var-history, repo-token and deploy-hook Secrets. None is copied or deleted.
   Var history is read through the alias.
7. **Registry**: `<p>/<C-short>` protected through `legacy-image-repo` on E.
8. **Database rows** under service C, counted per table (informational). `AlertRule` rows naming C are planned for
   rewrite.
9. **Hosts**: E keeps its host; `host-scheme: group` recorded.
10. **Restart expectation**: "none" when only metadata, `spec.service`, `spec.kind` (pinned), `overrides`,
    `envOverrides` and annotations change, which is the case by construction once step 3's diff is empty.

Report output (`-o json` and a table) lists per copy: ready/blocked, reasons, overrides, pinned names, varsUnset,
warnings, object counts, expected writes and the hash. `--apply <hash>` refuses when a re-plan gives another hash, so
the owner can't apply something different from what they read.

### 8.4 Apply (cut)

Under `envGroupLock(project, G)` and a recorded op (`kind: migrate`), with live reads and resourceVersion
preconditions throughout:

1. Re-plan; compare hash.
2. Write the migration record: Secret `kuso-envmigrate-<G>` in the project namespace (env specs can hold literal
   values), containing pre-images of E, C's crons, build metadata (owner refs, labels), C's spec and metadata, and the
   `AlertRule` rows. Create-if-absent; a resumed run reuses it.
3. Freeze C: annotation `kuso.sislelabs.com/migrating=<opID>`. `kube.ServiceWritable` refuses writes to it, the same
   way rename's `AnnotationRenamedTo` does, and the dispatcher skips it.
4. Write `spec.environments[G]` with `layout: migrated`, isolation from the anchor's `env-group-addon-policy`
   (fresh → own), `serviceSecrets: copy`, `branch` (common branch of the members, else empty), `migration.state: cutting`.
5. Per E, one update: labels `service=<B-short>` (env label unchanged); ownerReferences `[B]`; annotations
   `migrated-from-service=<C>`, `managed-secrets=<ordered list>`, `legacy-image-repo=<p>/<C-short>`,
   `host-scheme=group`; keep `env-group-source-service` for rollback; `spec.service=<B>`, `spec.kind=custom`,
   `spec.workloadLabels={service: <C>, kind: production}`, `spec.overrides`, `spec.envOverrides`. Then wait for the
   operator's reconcile (status observedGeneration) and check that the Deployment still has one ReplicaSet with the
   pre-cut `pod-template-hash`. If a new ReplicaSet appeared, the op records `restarted` and stops before the next
   copy. Rolling updates keep serving, but the invariant broke and a human should look.
6. Run the propagation check for E from B in compare mode. Not a no-op → roll back this group (8.7) and fail.
7. Crons: owner → B, `spec.service=<B>`, label `service=<B>`; `envScope` unchanged.
8. Builds of C: owner → B (so deleting C can't GC them), annotation `target-env=G`, label `env=G`.
9. `fromService` workers: env label carries the follow; the base worker's spec is not touched.
10. `AlertRule` rows: rewrite `service` to B with env G, in one transaction.
11. Mark C retired-in-waiting: label `kuso.sislelabs.com/retired-into=<B-short>.<G>`. Verify with live lists across
    envs, crons, builds, runs and Secrets that no object has an ownerReference to C's UID.
12. `migration.state: cut`, `cutAt`. Finish the op.

If the server dies at any step, the leader's op runner (`RunEnvGroupOps`) resumes it. Each step tests its end state
first: E already labelled with B, owner already B, and so on.

### 8.5 Soak, retire, normalize

- **Soak** (default 7 days; owner decision D6). C exists, frozen and hidden by the retired filter. Everything runs
  through the target code paths. The alias shim answers requests naming C.
- **Retire** (`--retire`): re-verify there are no dependents, then delete only C's `KusoService` CR. Never through
  `DeleteService`, which cascades env CRs, Secrets, repo-token and var-history Secrets. helm-operator uninstalls the
  `kusoservice` release (one ConfigMap). Secrets stay because E mounts them. `migration.state: retired`.
- **Normalize** (automatic on E's next image promotion, or `kuso environment normalize --restart`): in the same env
  write that rolls the pods anyway, merge `p-<C>-<G>-secrets` keys over `p-<C>-secrets` (= `EnvSecretName(B, G)`, the
  canonical one), drop the second layer and the `managed-secrets` annotation when the list equals the canonical one,
  and clear `workloadLabels`. The env CR name stays. The merged-from Secret is kept 30 days, then deleted by the
  record GC. `migration.state: normalized`.

### 8.6 Version gates

The cut refuses unless all of these hold, checked live at step 1:

- every `kuso-server` replica runs a version with P1-P4. The Deployment rollout is complete, with `updatedReplicas ==
  replicas == availableReplicas`. An old replica running addon refresh on a relabelled env would mount production's
  managed Secret (5.2).
- `kuso-operator` runs an image with the `workloadLabels` chart change and its rollout is complete. An old chart
  ignores the pin and rolls every pod.
- the live CRDs carry `overrides` and `workloadLabels`. Otherwise the structural schema prunes them on write and the
  pin is lost. `kube/schema_check.go` already detects stale CRDs; the gate reads the live openAPI schema.
- instance config `environments.migration` is `on`.

### 8.7 Rollback

`--rollback` works from `cutting`, `cut` and `retired`:

1. From `retired`, first recreate C from the record (new UID).
2. Restore E's labels, owner (C), annotations and `spec.service`/`kind` from the pre-image. Clear `overrides`
   (C's own spec has those values) and `workloadLabels` (labels again equal what `spec.service`/`kind` render, so no
   restart). Restore crons, build owners and `AlertRule` rows.
3. Unfreeze C, drop the retired label, delete the metadata entry.

From `normalized`, rollback is refused. Normalization was a deploy; the group stays in the new model, and the record
holds what an admin needs to rebuild a copy by hand.

### 8.8 Feature flags

Instance config (`/api/config`, `Kuso` CR), overridable by env var for the sandbox:

| Flag | Values | Default in P3 | Later |
|---|---|---|---|
| `environments.create` | `legacy` / `v2` | `legacy` | `v2` from the release after the rehearsal; `legacy` removed in P5 |
| `environments.migration` | `off` / `plan` / `on` | `plan` (dry runs only) | `on` once rehearsed |

## 9. Upgrade mechanics

**Updater** (`build/updater/entrypoint.sh`): applies `crds.yaml` (additive: P2 fields), then rolls server and operator
images. It runs no migration and changes no CR. `platformdrift` is unaffected because no `deploy/` manifest changes.
No new RBAC is needed: the migration patches KusoEnvironment, KusoCron, KusoBuild, KusoService, KusoProject and
Secrets in project namespaces, all within the existing `kuso-server` ClusterRole. The operator's ClusterRole is
unchanged because the chart renders the same kinds.

**Owner, by hand**, per instance:

1. Upgrade to the P2 release (CRDs + operator chart) and check that no env pod restarted. Compare every Deployment's
   ReplicaSet count and `pod-template-hash` before and after, using `kuso api GET` on the env status or
   `kuso service pods` per service.
2. Upgrade to the P4 release; set `environments.migration=plan`.
3. Per project with groups: `kuso environment migrate <p> --plan`, read it, resolve blockers.
4. Set `environments.migration=on`; `kuso environment migrate <p> --apply <hash>`; check that the apps still answer
   (`kuso uptime status <p>`, curl the hosts).
5. After the soak: `--retire`.

On kuso.sislelabs.com that means one real migration (lumber) and two metadata-only ones (acornshop, gadgets).

## 10. Sandbox rehearsal

Goal: start from v0.53.1, upgrade, migrate, and show that every app keeps serving and no data moved.

1. **Seed on the old version.** In a worktree at tag `v0.53.1`: `KUSO_SANDBOX_NAME=envm make sandbox-up`. Seed a
   project `rehearse` from `kuso-demo-todo-api` + `kuso-demo-todo-web` with:
   - production on branch `main`; a postgres `db` and an s3 `storage`;
   - an env group `staging` with policy db=fresh, storage=shared, the lumber divergences reproduced: scale min 2/1, two
     production-only vars, one staging-only var, one var with another value, different `buildArgs` on web, staging on
     branch `staging` (build it once);
   - a staging-only volume on api (`/data`, RWO) with a file written into it;
   - a staging cron on api; a staging custom domain; a staging password;
   - a second group `qa` with every addon fresh, branch equal to production's (no divergence), to exercise the no-op path;
   - a single-service named env `demo` on web (the gadgets shape);
   - rows in staging's db (`INSERT` 1,000 todos through the app), an object in storage.
2. **Record the baseline** with `hack/sandbox/kubectl` (debugging the migration is the documented kubectl exception):
   for every Deployment and StatefulSet its UID, ReplicaSet names and `pod-template-hash`, pod UIDs and restart counts;
   every PVC UID and bound PV; conn Secrets' `resourceVersion` and a sha256 of their data; Ingress and Certificate
   UIDs; `SELECT count(*), md5(string_agg(…))` of staging's todos; the object's ETag. Start a curl loop against every
   host at 5 req/s that logs any non-2xx.
3. **Upgrade.** Switch the instance to this branch: `KUSO_SANDBOX_NAME=envm make sandbox-reload` (server and
   operator from the new tree) plus `hack/sandbox/kubectl apply -f operator/config/crd/bases/`. That is the sandbox's
   stand-in for the updater, whose upgrade path the sandbox README lists as untestable. Repeat step 2's capture; the
   expected diff is empty apart from the operator and server pods.
4. **Plan** both groups; compare with the expected plan (3 `fields`, the var pins, `varsUnset`, `buildArgs`,
   restart "none"); then plan with an injected service-only difference (Dockerfile on the qa copy) and confirm it
   blocks.
5. **Apply** staging, then qa. During the cut and for 10 minutes after: the curl loop shows no errors; step 2's
   capture shows identical pod UIDs, restart counts, ReplicaSets, PVC UIDs and conn Secret hashes. Then exercise the
   shapes that used to leak: add an addon to the project (triggers `refreshEnvSecrets` on every env), restart the
   server (triggers the managed-secret heal sweep), run the staging cron, and check staging's `envFromSecrets` and
   resolved variables (`kuso env list rehearse web --env staging`) against the baseline after each.
6. **Use the new model.** Push to `staging`: one build of `web`, promoted to staging only, pushed to `rehearse/web`;
   staging normalizes (one rolling restart, secret layers merged, labels unpinned). Promote staging to production.
   Roll staging back to a pre-migration image from `rehearse/web-staging`. Open a PR and check the preview bases on
   staging's merged Secrets. Run `kuso build trigger rehearse web-staging --follow` (alias) and check the exit code is 0.
7. **Rollback** qa from `cut`; recapture; then re-apply. **Retire** staging with the soak set to 0; check that only the
   copy's CR and ConfigMap went away.
8. **Data unchanged:** todos count and md5, the object ETag, the file in the api volume, PVC and PV UIDs, and addon
   StatefulSet UIDs all equal the baseline.
9. `make sandbox-smoke` with `SMOKE=all`, then `make sandbox-down`.

This rehearsal is the ship gate for P4. It is scripted as `hack/sandbox/rehearse-envmodel.sh` so it can be re-run
after any change to the migration code.

## 11. Behaviour changes users will see

- One Environment concept in UI, CLI and MCP; copies disappear from service lists, status and delete dialogs.
- A staging service page edits overrides; changing a service-only setting changes production and needs production
  rights.
- Scoped tokens limited to an environment can change overrides but not the service. Scripts that PATCH `<svc>-staging`
  keep working through the alias for overrideable fields, with a deprecation warning.
- After migration, staging builds come from the base service and push to `<p>/<svc>`. Pushes to a branch build once
  per service, not once per copy.
- New services join environments with `joinNewServices` (D2).
- Historical logs and errors of a copy show under the base service's environment.

## 12. Phases

Every phase ships on its own, behind its own gate, with `make test-db`, `make dry-run` and a sandbox smoke. "Agent
days" means focused implementation days including tests. Each regression test is mutation-checked against a broken
implementation (memory: always mutation-test).

| Phase | Content | Ships safely because | Effort |
|---|---|---|---|
| **P1 Identity by labels** | Section 7 rows marked P1: env resolution passes `*KusoEnvironment`, no name derivation; `EnvManagedSecrets` chokepoint (default list identical to today); cron/run/fromService env awareness via `envScope`/labels; pod → service through the instance label; label-first production checks; retired-service filter (no-op); Secret labels on write; S-01, r5 H1, r6 H1 fixed as a side effect | default results are byte-identical for every existing CR; gate: snapshot all env CR specs and RS hashes on a seeded sandbox, reload, diff empty | L, 8-10 |
| **P2 Data model + overrides** | CRD fields (3.4); `workloadLabels` chart pin; `computeEnvSpec` pure function, three env literals folded into it; propagation honours `overrides`; drift via overrides; `GET/PATCH …/overrides` API + `kuso environment override/reset` | no CR has overrides or pins; golden chart test shows unchanged renders; CRD guard passes; operator image ships | M, 5-7 |
| **P3 New create path (flag)** | `CreateEnvironment`/delete/branch/membership; `/environments` API + aliases; CLI `kuso environment`; web switcher + override UI; MCP; kuso.yml extensions; rename canonical names; legacy-name alias shim | `environments.create=legacy` by default; v2 creates only v2-shaped CRs, which P1 already reads | L, 10-12 |
| **P3b Per-env builds** | `overrides.buildArgs` in `builds.Create`; same-branch own builds (`AnnTargetEnv` fan-out in the dispatcher) | only envs with `buildArgs` overrides are affected | M, 3-4 |
| **P4 Migration** | plan/apply/soak/retire/normalize/rollback, version gates, migration record, op resume, read aliases for DB rows and builds, rehearsal script | `environments.migration=plan` by default; nothing runs without an admin's `--apply <hash>` | L, 8-10 |
| **P5 Remove legacy writes** | delete `createEnvGroup` and its helpers, copy creation in kuso.yml, the copy branches in section 7 marked P5; legacy *reads* (names, aliases) stay | ships only when every known instance reports zero `legacy` groups (`GET /environments` across projects); server logs a health warning and keeps the read paths if one appears | M, 3-5 |

Total: about 37-48 agent days. P1 and P2 can be worked on in parallel by separate agents if P2's `computeEnvSpec` is
built on P1's resolver interface; P3 needs both. With a 7-day soak on the live instance, plan on 7-9 calendar weeks.

## 13. Risks

| # | Risk | Where | Mitigation |
|---|---|---|---|
| R1 | A writer recomputes `envFromSecrets` or vars from labels after relabel: staging mounts `p-web-secrets` (production values) and drops its own layer | `addons.go:2104`, `managed_secret_attach.go`, `secrets.go:774`, propagate | P1 chokepoint; migration step 6 compare; rehearsal step 5 triggers every writer; version gate on all replicas |
| R2 | A re-pointed staging cron follows the production env and runs on production data | `cron_env_refresh.go`, `builds.go:4079-4129`, `crons.go:798` | P1 `envScope` resolution; plan step 4 simulation; rehearsal runs the cron |
| R3 | Name-suffix production checks classify `…-staging-production` as production | `builds/envresolve.go:185`, `health.go:607`, `drift.go:359`, `secretflow/state.go:196` | P1 removes every suffix check (section 7.2); a test seeds a migrated-shape env and asserts non-production everywhere |
| R4 | Deleting the copy before re-owning cascades its env CR (the Deployment) and builds | ownerRefs `env_groups.go:977,1193`, `builds.go:1457` | re-own at cut; retire only after a live no-dependents check; retire never calls `DeleteService` |
| R5 | The chart change re-renders differently for unpinned envs: fleet-wide restart | `_helpers.tpl` | golden render test over every fixture; P2 upgrade check in section 9 step 1 |
| R6 | Old server replicas or an old operator during a rolling upgrade act on migrated envs | multi-replica control plane | version gates (8.6) |
| R7 | Divergence that overrides can't express leaves groups in legacy for good | service-only fields | report names the field; dual-read stays until P5, and P5 waits for zero legacy groups |
| R8 | Automation addressing `<svc>-<group>` breaks after cut | CI scripts, scoped tokens | alias shim with deprecation; lifetime is owner decision D9 |
| R9 | History under the copy's name looks lost | DB rows, builds, registry | read aliases and `legacy-image-repo`; nothing deleted |
| R10 | Rollback after new builds landed | images from `<p>/<svc>` on E | rollback leaves `spec.image` alone; the image repo is independent of `spec.service` |
| R11 | `computeEnvSpec` misses a field (field-list rot) | propagation | it is the single implementation for create, propagate, drift and plan; a reflection test fails when a `KusoEnvironmentSpec` field is unclassified (memory: hand-maintained field lists rot) |

The riskiest parts, in order: R1 (silent secret crossover, the leak class this codebase has hit three times), R2
(staging code on production data), R6 (a window where one replica runs old code).

## 14. Owner decisions

Decided 2026-12-02 (owner delegated): every recommendation below is accepted as written.

| # | Decision | Recommendation |
|---|---|---|
| D1 | Default `serviceSecrets` for new environments: `inherit` (single-service env today, production's service-level secrets flow in) or `copy` (env group today, a snapshot at creation) | `copy` for whole-project environments created in the UI, `inherit` offered explicitly; both are just isolation values |
| D2 | Does a service added later join existing environments (`joinNewServices`)? | yes for environments created with "all services", no for subsets |
| D3 | CLI naming: `kuso environment` as the one command, `env-group`/`project env` hidden aliases, `kuso env` stays variables | yes; renaming `kuso env` to `kuso vars` is a separate question |
| D4 | Migration by hand only, or automatic for zero-divergence projects | by hand; three projects on the live instance |
| D5 | Keep legacy env CR names forever, or offer a blue/green rename (new Deployment, PVC data has to move) | keep; rename normalizes them when a user renames a service anyway |
| D6 | Soak before retire | 7 days |
| D7 | Same-branch environments with different build inputs: build per environment (P3b) or require a separate branch | P3b; lumber doesn't need it (separate branches) |
| D8 | Scoped tokens limited to staging can no longer change service-level settings | accept; it follows "editors can't change production config" |
| D9 | How long `<svc>-<group>` aliases stay in API/CLI | two minor releases after the last instance migrates |
| D10 | `kind` values | `custom` and `branch` (agent branch envs, innovation #14); previews stay derived from PRs |

## Appendix: probes run for this design

- Chart render (`helm template` of `operator/helm-charts/kusoenvironment` at `fa3fa686`, two values files differing
  only in `service` and `kind`): pod template differs only in labels; selector equal. Values files lived in the
  session scratchpad and were not committed.
- Live inventory: `dist/kuso-darwin-arm64` (server v0.53.1), `kuso api GET projects/<p>/env-groups` for all 30
  projects, `kuso get services lumber -o json`, `kuso api GET projects/lumber/envs`. All read-only; values were never
  printed, only field and variable names.
