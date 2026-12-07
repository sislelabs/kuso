# Automatic Dependency Bumps Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** kuso runs Renovate on every GitHub repo it deploys; a bump PR whose preview deploys and passes the deploy check merges itself and ships through the normal prod build.

**Architecture:** A leader-elected `internal/deps` worker launches one Renovate Job per GitHub App installation (daily, plus targeted re-runs when a bump PR's deploy check turns green). Renovate automerges only when every commit status is green; kuso makes that safe by posting `kuso/<svc> deploy check` as `pending` from the moment a `renovate/` preview build deploys until the verdict decides. Policy comes from a new additive `dependencyUpdates` block on KusoProject/KusoService plus an instance master switch (off by default) in the `Kuso` config CR.

**Tech Stack:** Go stdlib + client-go, go-github v66, Renovate image `ghcr.io/renovatebot/renovate` (pin an exact version tag ≥2 weeks old at build time), cobra CLI.

**Spec:** `docs/superpowers/specs/2026-12-07-dependency-bumps-design.md`

## Global Constraints

- CRD change additive only (release.sh CRD guard); regenerate goldens with `KUSO_UPDATE_GOLDENS=1 go test ./internal/kube/ -run TestCRDSchema_GoldenStable`.
- Master switch `dependencyUpdates.enabled` in the Kuso CR spec defaults to **false**; nothing runs until it is true.
- Defaults when unset: project/service `enabled: true`, `automerge: "minor"`. Allowed automerge values: `minor | all | off`.
- Branch prefix that marks a bump: `renovate/` (one constant, `deps.BranchPrefix`).
- Status context reused exactly: `kuso/<short> deploy check` (from `builds.BuildFacts`).
- No LLM, no GitLab, no web UI in v1. CLI is the contract.
- Renovate token: installation token scoped to the run's repos, perms `contents:write, pull_requests:write, statuses:read, checks:read`. Tokens expire in 1h.
- `github-actions` manager disabled (App has no `workflows:write`).
- New background loop: register only when it runs and beats every tick (memory: heartbeat-register-only-if-it-beats).
- `-o` flags bind `&outputFormat` with default `"table"` only.
- Named errors wrap with `fmt.Errorf("%w: …", ErrX)`. No hex, no `any` in TS (no TS here).
- Commits only when the user asks — tasks end with "stage", not commit.

## Review Focus

1. Preview crash-loops (rollout never completes): build status says Deployed, no verdict row → deploy check must stay `pending`, never absent. Test in Task 1.
2. Monorepo with two services, one opted out: Renovate gets an `ignorePaths` entry for that service's path, repo still included. Test in Task 3.
3. Service opts in while project opts out: service wins. Test in Task 3.
4. A repo deployed by two projects with conflicting automerge: strictest wins (`off` < `minor` < `all`). Test in Task 3.
5. Master switch off: worker ticks (heartbeat) but launches no Job and `deps run` returns 409 with a clear message. Test in Task 4.

---

### Task 1: Deploy check is pending from deploy until decided (renovate previews)

**Files:**
- Modify: `server-go/internal/verdict/watcher.go` (`start`: report a `watching` verdict), `server-go/cmd/kuso-server/pr_report.go` (skip PR comment while watching)
- Modify: `server-go/internal/builds/commit_status.go` (post pending deploy check for `renovate/` preview builds that reached Deployed with no decided verdict)
- Create: `server-go/internal/deps/branch.go` (`const BranchPrefix = "renovate/"`, `func IsBumpBranch(branch string) bool`)
- Test: `server-go/internal/verdict/watcher_test.go`, `server-go/internal/builds/commit_status_test.go`, `server-go/internal/deps/branch_test.go`

**Interfaces:**
- Produces: `deps.IsBumpBranch(string) bool`; `verdict.Env.HeadRef string` (set in `EnvOf` from `e.Spec.PullRequest.HeadRef`).
- Poller gains an optional dependency `DeployVerdicts interface{ DeployVerdictsByBuild(ctx, project, service string, builds []string) (map[string][]db.DeployVerdict, error) }`; nil → feature off.

- [ ] **Step 1: Failing tests**
  - `TestWatcherStart_ReportsWatching`: fakeReporter records one Report with `v.State == StateWatching` after `start` inserts a fresh rollout.
  - `TestDesiredDeployCheck_PendingForBumpPreview`: a succeeded build with `Spec.Branch="renovate/next-15.x"`, env kind preview, no verdict rows → poller posts `{Context:"kuso/web deploy check", State:"pending", Description:"Waiting for the deploy check"}` once (annotation `kuso.sislelabs.com/deploy-check-pending=posted` stops repeats).
  - `TestDesiredDeployCheck_SkipsWhenDecided`: same build, verdict row `healthy` exists → nothing posted.
  - `TestDesiredDeployCheck_SkipsNonBump`: `Spec.Branch="feature/x"` → nothing posted.
- [ ] **Step 2:** `cd server-go && go test ./internal/verdict/ ./internal/builds/ ./internal/deps/` → FAIL.
- [ ] **Step 3: Implement.** In `start`, after a successful insert with `State==StateWatching`, call `w.Reporter.Report(ctx, e, v)` (CommitState maps watching → pending). In `prReporter.report`, return after posting the status when `v.State == verdict.StateWatching`. In the poller, after `syncCommitStatuses` posts a build's own status, for builds with phase succeeded, not dry-run, not not-deployed, `deps.IsBumpBranch(b.Spec.Branch)`, and no annotation → look up verdicts; post pending via `BuildFacts`-equivalent target only if no verdict for that build or its state is `watching`. Wire `DeployVerdicts: dbConn` in `main.go`.
- [ ] **Step 4:** same command → PASS. Mutation check: delete the annotation guard, confirm the "once" assertion fails, restore.
- [ ] **Step 5:** `git add` the files.

### Task 2: `dependencyUpdates` on KusoProject and KusoService

**Files:**
- Modify: `server-go/internal/kube/types.go` (`KusoProjectSpec`, `KusoServiceSpec`), both CRD YAMLs under `operator/config/crd/bases/`, goldens in `server-go/internal/kube/testdata/crd_schema/`
- Modify: `server-go/internal/projects/types.go` + `projects_ops.go` (project Update), `services_ops.go` (`PatchServiceRequest`), `api/apiv1/projects.go`, `server-go/internal/projects/undo_patch.go` if the patch shape requires it
- Modify: `cli/cmd/kusoCli/project.go` (`--deps on|off`, `--deps-automerge minor|all|off`), `cli/cmd/kusoCli/service_set_fields.go` (same flags on `service set`)
- Also: `server-go/internal/projects` AddService env literal is NOT touched (field is service-level only, not env).
- Test: `server-go/internal/projects/*_test.go`

**Interfaces:**
- Produces:
  ```go
  type KusoDependencyUpdates struct {
      Enabled   *bool  `json:"enabled,omitempty"`
      Automerge string `json:"automerge,omitempty"` // minor | all | off; "" = inherit
  }
  // KusoProjectSpec.DependencyUpdates, KusoServiceSpec.DependencyUpdates *KusoDependencyUpdates `json:"dependencyUpdates,omitempty"`
  ```
  API patch: `DependencyUpdates *DependencyUpdatesPatch{Enabled *bool; Automerge *string; Clear bool}` on both project update and service patch requests. Invalid automerge → `fmt.Errorf("%w: automerge must be minor, all or off", ErrInvalid)` (use the package's existing invalid-input sentinel).

- [ ] **Step 1: Failing tests** `TestUpdateProject_DependencyUpdates` (sets enabled=false, automerge=off; reading back the CR shows both), `TestPatchService_DependencyUpdatesInvalidAutomerge` (→ invalid error), `TestPatchService_DependencyUpdatesClear` (block removed).
- [ ] **Step 2:** `go test ./internal/projects/ -run DependencyUpdates` → FAIL.
- [ ] **Step 3:** Add types, CRD schema (`type: object`, `enabled: boolean`, `automerge: string, enum [minor, all, off]`), merge logic mirroring the previews block, CLI flags. Regenerate goldens.
- [ ] **Step 4:** `go test ./internal/projects/ ./internal/kube/` and `cd ../cli && go build ./... && go test ./cmd/...` → PASS.
- [ ] **Step 5:** stage.

### Task 3: Policy → Renovate config (pure)

**Files:**
- Create: `server-go/internal/deps/policy.go`, `server-go/internal/deps/renovate_config.go`
- Test: `server-go/internal/deps/policy_test.go`, `renovate_config_test.go`

**Interfaces:**
- Consumes: Task 2 types; `kube.KusoProject`, `kube.KusoService`.
- Produces:
  ```go
  type RepoPolicy struct {
      Owner, Repo string
      Automerge   string   // minor | all | off (strictest across services/projects)
      IgnorePaths []string // build paths of opted-out services in a repo that stays included
  }
  type Run struct { InstallationID int64; Repos []RepoPolicy } // repos sorted owner/repo
  func Plan(projects []kube.KusoProject, services []kube.KusoService) []Run // sorted by InstallationID
  func RenovateConfig(r Run, author string) ([]byte, error) // JSON for RENOVATE_CONFIG
  ```
  Installation resolution: `svc.Spec.Github.InstallationID`, else project's — export the existing `builds.githubInstallationID` as `builds.GithubInstallationID` rather than duplicating. Repo: `svc.Spec.Repo` else project `DefaultRepo`; github.com URLs only; skip services with no installation.

- [ ] **Step 1: Failing tests** (table-driven `TestPlan`):
  - two services same repo, paths `apps/web` + `apps/api`, api opted out → one RepoPolicy, `IgnorePaths=["apps/api/**"]`.
  - all services on a repo opted out → repo absent.
  - project `enabled:false`, service `enabled:true` → repo present.
  - repo in two projects, automerge `all` and `off` → `off`.
  - unset everywhere → `minor`.
  - gitlab / no installation → absent.
  - `TestRenovateConfig`: unmarshal and assert `onboarding=false`, `requireConfig="optional"`, `platformCommit="enabled"`, `repositories=["o/r"]`, `enabledManagers` absent but `github-actions` disabled via `packageRules`/`"github-actions":{"enabled":false}`, `schedule=["before 5am on monday"]`, `automergeSchedule=["at any time"]`, `rebaseWhen="behind-base-branch"`, a packageRule `matchUpdateTypes:["minor","patch","pin","digest"]` grouped `groupName:"all non-major dependencies"`, automerge per repo (`off` → no automerge rules; `minor` → automerge on the non-major group only; `all` → also majors), per-repo settings emitted in the `repositories` object form (verified supported, docs.renovatebot.com/self-hosted-configuration/#repositories): a repo with no overrides is a plain `"o/r"` string; otherwise `{"repository":"o/r","ignorePaths":[…],"packageRules":[…automerge rules…]}`.
- [ ] **Step 2:** `go test ./internal/deps/` → FAIL.
- [ ] **Step 3:** Implement. Strictness order `off < minor < all`.
- [ ] **Step 4:** PASS + mutation check on the strictest-wins rule.
- [ ] **Step 5:** stage.

### Task 4: Worker, Job, token, settings

**Files:**
- Create: `server-go/internal/deps/worker.go`, `server-go/internal/deps/job.go`, `deploy/deps-egress.yaml` (copy `vulnscan-egress.yaml` shape: DNS + 0.0.0.0/0 minus private ranges; selector `app.kubernetes.io/name: kuso-deps`), add it to the upgrade-manifests list in `hack/release.sh` next to vulnscan-egress.
- Modify: `server-go/internal/github/client.go` (`MintDepsToken`), `server-go/internal/serverstate/serverstate.go` (`LoopDeps`), `server-go/cmd/kuso-server/main.go` (start under cluster-singletons lease, add to UnregisterLoop list)
- Test: `server-go/internal/deps/worker_test.go`, `job_test.go`, `server-go/internal/github/client_token_scope_test.go`

**Interfaces:**
- Consumes: `Plan`, `RenovateConfig`.
- Produces:
  ```go
  func (c *Client) MintDepsToken(ctx context.Context, installationID int64, repos []string) (string, error)
  type Settings struct { Enabled bool; Hour int } // from Kuso CR spec key "dependencyUpdates": {enabled, hourUTC (default 3)}
  type Worker struct {
      Kube *kube.Client; Namespace, Image, Author string
      Settings func() Settings
      Mint func(ctx context.Context, inst int64, repos []string) (string, error)
      Now func() time.Time; Logger *slog.Logger
  }
  func (w *Worker) Run(ctx context.Context)                         // 1-min tick, heartbeat every tick, full run once per UTC day at Hour
  func (w *Worker) RunNow(ctx context.Context, project string) (int, error) // jobs launched; ErrDisabled if switch off
  func (w *Worker) TriggerRepo(ctx context.Context, owner, repo string)      // targeted run, debounced 5 min per repo
  var ErrDisabled = errors.New("dependency updates are turned off")
  ```
  Job (`buildJob`): labels `app.kubernetes.io/name: kuso-deps`, `managed-by: kuso-server`, `kuso.sislelabs.com/deps-installation: <id>`; token in a Secret `kuso-deps-<id>-<unix>` mounted as env `RENOVATE_TOKEN`, Secret ownerRef → Job after create; env `RENOVATE_CONFIG`, `RENOVATE_PLATFORM=github`, `LOG_LEVEL=info`; non-root, no SA token, `BackoffLimit 0`, `ActiveDeadlineSeconds 3300` (< token TTL), `TTLSecondsAfterFinished 86400`; skip launching if a Job for that installation is still active. Last-run date persisted as an annotation on the Kuso CR? No — use the Job list (newest `kuso-deps` Job creationTimestamp per installation) so it survives restarts with no new state.
  Settings `Author`: `"kuso-deps <deps@kuso.invalid>"`; image from `KUSO_DEPS_IMAGE` env falling back to the pinned constant.

- [ ] **Step 1: Failing tests**
  - `TestWorkerTick_DisabledLaunchesNothing` (heartbeat counted, zero Jobs).
  - `TestWorkerTick_LaunchesOncePerDay` (Now at 03:01 → one Job per installation; second tick same day → none).
  - `TestWorkerTick_SkipsActiveJob`.
  - `TestRunNow_Disabled` → `errors.Is(err, ErrDisabled)`.
  - `TestTriggerRepo_Debounced` (two calls inside 5 min → one Job, `repositories` = that repo only).
  - `TestBuildJob_TokenNotInSpec` (no env value starting `ghs_` in the pod spec; `RENOVATE_TOKEN` comes from `secretKeyRef`).
  - `TestMintDepsToken_Scope` (httptest asserts request body repositories + the four permissions).
- [ ] **Step 2:** `go test ./internal/deps/ ./internal/github/ -run 'Worker|RunNow|TriggerRepo|BuildJob|MintDeps'` → FAIL.
- [ ] **Step 3:** Implement; wire in `main.go` under `startKubeSingletons` with `serverstate.RegisterLoop(serverstate.LoopDeps, time.Minute)` only when the App client is configured.
- [ ] **Step 4:** PASS; `go vet ./...`.
- [ ] **Step 5:** stage.

### Task 5: Green → merge trigger, notify events

**Files:**
- Modify: `server-go/cmd/kuso-server/pr_report.go` (on decided verdict for a preview with `deps.IsBumpBranch(e.HeadRef)`: success → `deps.TriggerRepo(owner, repo)`; failure → emit `deps.failing`)
- Modify: `server-go/internal/github/dispatcher.go` `handlePullRequest` (closed+merged with bump head → emit `deps.merged`)
- Modify: `server-go/internal/notify/notify.go` (const + `EventCatalogue`: `deps.failing` with `DefaultMention:"@here"`, `deps.merged` with `""`)
- Test: `server-go/cmd/kuso-server/pr_report_test.go` (create if absent), `server-go/internal/github/pr_lifecycle_test.go`, notify catalogue test already enforces the list

**Interfaces:**
- Consumes: `Worker.TriggerRepo` via a small interface `depsTrigger interface{ TriggerRepo(ctx, owner, repo string) }` on prReporter (nil → skip).
- Produces: `notify.EventDepsMerged = "deps.merged"`, `notify.EventDepsFailing = "deps.failing"`.

- [ ] **Step 1: Failing tests** `TestPRReport_BumpGreenTriggersRenovate`, `TestPRReport_BumpRegressedEmitsFailing`, `TestPRReport_NonBumpNoTrigger`, `TestHandlePullRequest_MergedBumpEmitsMerged`.
- [ ] **Step 2:** run → FAIL. **Step 3:** implement. **Step 4:** `go test ./cmd/kuso-server/ ./internal/github/ ./internal/notify/` → PASS. **Step 5:** stage.

### Task 6: API + `kuso deps` CLI + skill reference

**Files:**
- Create: `server-go/internal/http/handlers/deps.go` (`GET /api/deps/prs?project=&failing=`, `POST /api/deps/run {project}`, admin-only for run), route in `internal/http/router.go`
- Create: `server-go/internal/github/deps_prs.go` (`func (c *Client) ListBumpPRs(ctx, inst int64, owner, repo string) ([]BumpPR, error)`: open PRs with head prefix `renovate/`, plus combined status + kuso deploy-check state for the head SHA)
- Create: `cli/pkg/kusoApi/deps.go`, `cli/cmd/kusoCli/deps.go` (`kuso deps list [project] [--failing] [-o json]`, `kuso deps run [project]`, `kuso deps settings [--enable|--disable] [--hour N]` → instance-config)
- Create: `skills/kuso/references/deps.md` and list it in `skills/kuso/FILES` + a one-line route in `skills/kuso/SKILL.md`
- Test: `server-go/internal/http/handlers/deps_test.go`, `server-go/internal/github/deps_prs_test.go`

**Interfaces:**
- Produces:
  ```go
  type BumpPR struct {
      Project, Repo string; Number int; Title, URL, HeadRef, SHA string
      Major bool          // title/labels say major; Renovate labels majors via `labels`/branch `renovate/major-`
      State string        // green | red | waiting
      Reason string       // first failing context's description
      OpenedAt time.Time
  }
  ```
  Table columns: PROJECT, REPO, PR, BUMP, STATE, AGE.

- [ ] **Step 1: Failing tests** `TestListBumpPRs_FiltersHeadPrefix`, `TestListBumpPRs_StateFromStatuses` (any failure → red with reason; any pending → waiting; else green), `TestDepsHandler_RunDisabled409`, `TestDepsHandler_ListScopedToProject`.
- [ ] **Step 2:** FAIL. **Step 3:** implement; rebuild CLI `cd cli && go build -o /tmp/kuso ./cmd`. **Step 4:** tests PASS; `/tmp/kuso deps --help` prints the three subcommands. **Step 5:** stage.

### Task 7: Whole-branch verification

- [ ] `make test-db` from repo root → all green (paste summary).
- [ ] `make dry-run VERSION=v0.0.0-deps` CRD guard passes (additive).
- [ ] Live verification is NOT part of this plan: the live instance is read-only without the user's go-ahead (memory: kuso-is-personal-dev-platform). Report what would be needed: ssh-apply `deploy/deps-egress.yaml`, ship, flip the master switch on one disposable project's repo first.
