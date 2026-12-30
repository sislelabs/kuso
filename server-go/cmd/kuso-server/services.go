package main

import (
	"context"
	"errors"
	"os"
	"strings"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/audit"
	"kuso/server/internal/auth"
	"kuso/server/internal/buildkittls"
	"kuso/server/internal/builds"
	"kuso/server/internal/config"
	"kuso/server/internal/crons"
	"kuso/server/internal/db"
	"kuso/server/internal/gitremote"
	httphandlers "kuso/server/internal/http/handlers"
	"kuso/server/internal/imagecheck"
	"kuso/server/internal/instancepg"
	"kuso/server/internal/instancesecrets"
	"kuso/server/internal/kube"
	"kuso/server/internal/logs"
	"kuso/server/internal/notify"
	"kuso/server/internal/pgupgrade"
	"kuso/server/internal/podsizes"
	"kuso/server/internal/previewdb"
	"kuso/server/internal/projects"
	"kuso/server/internal/projectsecrets"
	"kuso/server/internal/registryauth"
	"kuso/server/internal/rehearsal"
	"kuso/server/internal/releaserun"
	"kuso/server/internal/runs"
	"kuso/server/internal/secrets"
	"kuso/server/internal/servicehistory"
	"kuso/server/internal/spec"
	"kuso/server/internal/status"
	"kuso/server/internal/trash"
	"kuso/server/internal/updater"
	"kuso/server/internal/version"
)

// wireServices builds the domain services. Each step may read what the
// earlier ones built, so the order matters.
func (cp *controlPlane) wireServices(ctx context.Context) {
	cp.nsResolver = kube.NewProjectNamespaceResolver(cp.kubeClient, cp.namespace)
	cp.wireProjects(ctx)
	cp.wireSecrets()
	cp.wireRevisions(ctx)
	cp.wireBuilds(ctx)
	cp.wireReaders()
	cp.wireAddons()
	cp.wireCronsAndRuns(ctx)
	cp.wireSharedSecrets()
	cp.wireUpgrades()
	cp.linkServices()
	cp.wireEnvAddons(ctx)
	cp.wireSpecAndTrash()
}

// wireProjects builds the project service and starts its boot heals.
func (cp *controlPlane) wireProjects(ctx context.Context) {
	kc, logger := cp.kubeClient, cp.logger
	cp.projSvc = projects.New(kc, cp.namespace)
	cp.projSvc.Notify = cp.notifyDisp.EmitDurable
	cp.projSvc.PreviewRemoved = cp.notifyDisp.PreviewRemoved
	// Heal services whose managed <svc>-secrets Secret exists but was
	// never mounted on their env CRs (the pre-fix unified-write gap:
	// values sat in the Secret while pods ran without them). Runs in
	// the background — it lists every project/service and shouldn't
	// gate boot. Idempotent across replicas and restarts.
	cp.goSafe(logger, "heal-managed-secret-mounts", func() { cp.projSvc.HealManagedSecretMounts(ctx, logger) })
	// Restamp service crons' egress fields from their service: crons
	// created before the cron CR carried them would otherwise render
	// with public egress even when the service is private.
	cp.goSafe(logger, "heal-cron-egress", func() { cp.projSvc.HealCronEgress(ctx, logger) })
	// Give runtime=image envs created before they stamped promoted-at a
	// deploy time, so "deployed N ago" isn't blank for them.
	cp.goSafe(logger, "heal-image-promoted-at", func() { cp.projSvc.HealImagePromotedAt(ctx, logger) })
	cp.goSafe(logger, "warn-env-expansions", func() { cp.projSvc.WarnEnvExpansions(ctx, logger) })
	cp.goSafe(logger, "heal-ingress-auth-markers", func() { cp.projSvc.HealIngressAuthMarkers(ctx, logger) })
	cp.goSafe(logger, "heal-production-conn-refs", func() { cp.projSvc.HealProductionConnRefs(ctx, logger) })
	// An image may name the in-cluster registry by its Service address.
	cp.goSafe(logger, "registry-addrs", func() {
		svc, err := kc.Clientset.CoreV1().Services(cp.namespace).Get(ctx, "kuso-registry", metav1.GetOptions{})
		if err != nil {
			logger.Warn("registry Service lookup failed; images naming it by address aren't checked", "err", err)
			return
		}
		registryauth.SetInClusterAddrs(append([]string{svc.Spec.ClusterIP}, svc.Spec.ClusterIPs...)...)
	})
}

// wireSecrets builds the secrets service and the cleanups deletes run.
func (cp *controlPlane) wireSecrets() {
	kc := cp.kubeClient
	cp.secSvc = secrets.New(kc, cp.namespace)
	cp.secSvc.NSResolver = cp.nsResolver
	// Wire the per-env Secret cleanup hook so DeleteEnvironment in
	// projects can wipe orphan secrets. Set as a func to keep the
	// projects package free of a hard dep on secrets (and to make
	// it trivial to no-op in tests).
	cp.projSvc.SecretsCleanupForEnv = cp.secSvc.DeleteForEnv
	cp.projSvc.SecretsCleanupForService = cp.secSvc.DeleteForService
	if cp.database != nil {
		cp.projSvc.BuildHistoryCleanupForService = func(ctx context.Context, project, service string) error {
			return errors.Join(
				cp.database.DeleteBuildRecordsForService(ctx, project, service),
				cp.database.DeleteBuildLogsForService(ctx, project, service),
			)
		}
		cp.projSvc.BuildHistoryCleanupForProject = func(ctx context.Context, project string) error {
			return errors.Join(
				cp.database.DeleteBuildRecordsForProject(ctx, project),
				cp.database.DeleteBuildLogsForProject(ctx, project),
				cp.database.PurgeProjectState(ctx, project),
			)
		}
		cp.projSvc.HistoryRenamed = cp.database.RenameServiceHistory
	}
}

// historyMover keeps recorded history with a renamed service; nil without a
// database.
func (cp *controlPlane) historyMover() *servicehistory.Mover {
	if cp.database == nil || cp.kubeClient == nil {
		return nil
	}
	return &servicehistory.Mover{
		Store:  cp.database,
		Logger: cp.logger,
		Services: func(ctx context.Context, project string) ([]kube.KusoService, error) {
			return cp.kubeClient.ListKusoServicesLive(ctx, cp.nsResolver.NamespaceFor(ctx, project), map[string]string{kube.LabelProject: project})
		},
	}
}

// wireRevisions wires revision history and pod sizes into projects.
func (cp *controlPlane) wireRevisions(ctx context.Context) {
	logger := cp.logger
	// Revision history: log every successful spec mutation so the
	// History tab + revert path have something to show. Best-
	// effort — a DB miss never fails the user-facing save.
	if cp.database != nil {
		cp.projSvc.RecordRevision = func(ctx context.Context, project, kind, name, summary string, snapshot []byte) {
			actor := auth.ActorName(ctx)
			_ = cp.database.InsertRevision(ctx, db.Revision{
				Project:  project,
				Kind:     kind,
				Name:     name,
				Actor:    actor,
				Summary:  summary,
				Snapshot: snapshot,
			})
		}
		cp.projSvc.ServiceRenames = func(ctx context.Context, project string) ([]projects.ServiceRename, error) {
			rows, err := cp.database.ServiceRenames(ctx, project)
			out := make([]projects.ServiceRename, len(rows))
			for i, r := range rows {
				out[i] = projects.ServiceRename(r)
			}
			return out, err
		}
		if n, err := podsizes.Seed(ctx, cp.database); err != nil {
			logger.Warn("podsizes: seed presets", "err", err)
		} else if n > 0 {
			logger.Info("podsizes: seeded default presets", "count", n)
		}
		cp.projSvc.DefaultPodResources = func(ctx context.Context) (map[string]any, error) {
			return podsizes.DefaultResources(ctx, cp.database)
		}
		cp.projSvc.PodSizeResources = func(ctx context.Context, name string) (map[string]any, bool, error) {
			return podsizes.ResourcesFor(ctx, cp.database, name)
		}
	}
}

// wireBuilds builds the build service with its registry and BuildKit auth.
func (cp *controlPlane) wireBuilds(ctx context.Context) {
	kc, logger := cp.kubeClient, cp.logger
	cp.registryAuth = &registryauth.Store{Kube: kc, Namespace: cp.namespace, Host: builds.RegistryHost}
	// Fresh installs create kuso-registry-auth without htpasswd; the
	// registry waits until this fills it.
	go cp.registryAuth.CompleteLoop(ctx, 30*time.Second, logger.Warn)
	builds.SetRegistryAuth(func(ctx context.Context) (string, bool) {
		c, err := cp.registryAuth.Get(ctx)
		if err != nil || c == nil {
			return "", false
		}
		return c.BasicAuth(), true
	})
	cp.buildSvc = builds.New(kc, cp.namespace)
	cp.buildSvc.NSResolver = cp.nsResolver
	// Branch heads for repos no GitHub App installation covers.
	cp.buildSvc.Remote = &gitremote.Inspector{}
	cp.buildSvc.Images = builds.NewInClusterImageDeleter(builds.RegistryHost)
	cp.projSvc.Promotions = cp.buildSvc
	resolver := &imagecheck.Resolver{InClusterHost: builds.RegistryHost, InCluster: cp.buildSvc.Images.ResolveTagDigest, InClusterArchs: builds.NewInClusterArchs(builds.RegistryHost)}
	cp.projSvc.Images, cp.buildSvc.Archs = resolver, resolver
	if cp.vulnGate != nil {
		cp.projSvc.ImageGate = cp.vulnGate
	}
	cp.buildSvc.RegistryAuth = cp.registryAuth
	buildkitTLS := &buildkittls.Store{Kube: kc, Namespace: cp.namespace}
	go func() {
		buildkitTLS.EnsureLoop(ctx, 30*time.Second, logger.Warn)
		// Upgraded installs run the daemon without client auth until
		// this turns it on (review ISO-1). It waits for an idle build
		// queue so the daemon restart interrupts nothing.
		buildkitTLS.AutoEnableLoop(ctx, 2*time.Minute, func(ctx context.Context) (bool, error) {
			n, err := buildsInFlight(ctx, kc)
			return n > 0, err
		}, logger)
	}()
	cp.buildSvc.BuildkitTLS = buildkitTLS
	// Cluster-wide concurrent-build cap. Defaults to 2 — sized
	// for the 2-core indie box where 2 kaniko Jobs (1.5 CPU each)
	// already saturate the node. Operators with bigger machines
	// raise this with KUSO_BUILD_MAX_CONCURRENT. To effectively
	// disable the cap on large clusters, set it to a high number
	// (e.g. 999); the envInt helper rejects 0 / negative.
	// MaxConcurrentBuilds is the static fallback. The live value
	// comes from the Settings table (admin-tunable via /settings)
	// — see buildsSettingsAdapter below.
	// Adaptive default: when the operator hasn't pinned the env
	// var, size the static fallback to the cluster's allocatable
	// CPU. The live value still wins (Settings.GetBuildSettings),
	// so an admin who tuned /settings stays tuned; this only
	// changes what a fresh install sees on first boot.
	//
	// Sized to buildkitd capacity, see adaptiveBuildCap.
	defaultBuildCap := adaptiveBuildCap(ctx, kc, cp.namespace, logger)
	cp.buildSvc.MaxConcurrentBuilds = envInt("KUSO_BUILD_MAX_CONCURRENT", defaultBuildCap)
	// A build node joined or removed moves the cap without a restart.
	if os.Getenv("KUSO_BUILD_MAX_CONCURRENT") == "" {
		go refreshBuildCap(ctx, cp.buildSvc, kc, cp.namespace, logger)
	}
	cp.buildSvc.AdmitTimeout = time.Duration(envInt("KUSO_BUILD_ADMIT_TIMEOUT_SECONDS", 60)) * time.Second
	cp.buildSvc.Settings = buildsSettingsAdapter{db: cp.database}
	// Notifier on Service emits build.superseded when a new build
	// for the same (project, service) cancels an in-flight one.
	// The Poller has its own Notifier slot for build.{succeeded,
	// failed} events.
	cp.buildSvc.Notifier = notifyAdapter{cp.notifyDisp}
	// Rollback fallback: when retention has GC'd a build's CR, resolve
	// its image from the archived BuildRecord so rollback still works
	// for builds within the image-retention window.
	cp.buildSvc.RecordLookup = buildRecordLookupAdapter{cp.database}
	cp.buildSvc.CI = cp.ghBridge
	// GC the per-(project,service) lock map every 15min. Without
	// this, ephemeral preview-env services (created/torn down on
	// every PR) leave one mutex pointer behind forever — slow
	// memory growth on churn-heavy clusters.
	cp.buildSvc.RunServiceLockGC(ctx)
	cp.projSvc.RunServiceLockGC(ctx)
}

// wireReaders builds the log, config and status services.
func (cp *controlPlane) wireReaders() {
	kc := cp.kubeClient
	cp.logsSvc = logs.New(kc, cp.namespace)
	cp.logsSvc.NSResolver = cp.nsResolver
	// BuildLogs fallback: when a build:<id> stream lands but the
	// kaniko pod has been GC'd, the stream serves the archived
	// tail from the BuildLog table. Wired here so logs and
	// builds packages stay decoupled (each takes a small
	// interface, main.go is the composition root).
	cp.logsSvc.BuildLogs = cp.database
	cp.logsSvc.BuildHistory = cp.database
	cp.logsSvc.BuildLogRetentionDays = envInt("KUSO_BUILD_LOG_RETENTION_DAYS", 30)
	if cp.buildSvc != nil {
		cp.logsSvc.BuildRedactor = cp.buildSvc.BuildLogRedactor
	}
	cp.cfgSvc = config.New(kc, cp.namespace)
	cp.statSvc = status.New(kc, 5*time.Minute)
}

// wireAddons builds the addon service.
func (cp *controlPlane) wireAddons() {
	kc := cp.kubeClient
	cp.addonSvc = addons.New(kc, cp.namespace)
	cp.addonSvc.NSResolver = cp.nsResolver
	// Record addon config changes to the revision history (same sink
	// as service revisions) so the History tab can show + revert them.
	if cp.database != nil {
		cp.addonSvc.RecordRevision = func(ctx context.Context, project, kind, name, summary string, snapshot []byte) {
			actor := auth.ActorName(ctx)
			_ = cp.database.InsertRevision(ctx, db.Revision{
				Project: project, Kind: kind, Name: name,
				Actor: actor, Summary: summary, Snapshot: snapshot,
			})
		}
	}
}

// wireCronsAndRuns builds the scheduled and one-off job services.
func (cp *controlPlane) wireCronsAndRuns(ctx context.Context) {
	kc, logger := cp.kubeClient, cp.logger
	cp.cronSvc = crons.New(kc, cp.namespace)
	cp.cronSvc.NSResolver = cp.nsResolver
	// Same revision sink as services (nil when there's no DB).
	cp.cronSvc.RecordRevision = cp.projSvc.RecordRevision
	cp.goSafe(logger, "heal-project-cron-secrets", func() { cp.cronSvc.HealProjectCronSecrets(ctx, logger) })
	cp.runSvc = runs.New(kc, cp.namespace, logger.With("component", "runs"))
	cp.runSvc.NSResolver = cp.nsResolver
	cp.runSvc.Notifier = runsNotifyAdapter{cp.notifyDisp, logger}
	if cp.database != nil {
		cp.runSvc.LogArchive = cp.database
		cp.runSvc.Sizes = func(ctx context.Context, name string) (map[string]any, string, bool, error) {
			if name == "" {
				var err error
				if name, err = podsizes.DefaultName(ctx, cp.database); err != nil || name == podsizes.None {
					return nil, "", true, err
				}
			}
			res, ok, err := podsizes.ResourcesFor(ctx, cp.database, name)
			return res, name, ok, err
		}
	}
	cp.runSvc.Audit = cp.auditSvc
	cp.runSvc.SandboxQuota = envInt("KUSO_SANDBOX_MAX_PER_PROJECT", runs.DefaultSandboxQuota)
	cp.runSvc.SandboxUserNS = os.Getenv("KUSO_SANDBOX_USERNS") == "true"
	if cp.buildSvc != nil {
		cp.runSvc.Sources = sandboxSources{cp.buildSvc}
	}
}

// wireSharedSecrets builds the project and instance secret services.
func (cp *controlPlane) wireSharedSecrets() {
	kc, logger := cp.kubeClient, cp.logger
	cp.projectSecretSvc = projectsecrets.New(kc, cp.namespace)
	cp.projectSecretSvc.NSResolver = cp.nsResolver
	cp.instanceSecretSvc = instancesecrets.New(kc, cp.namespace)
	// Cluster-shared PG. Manages the optional kuso-managed Postgres
	// instance (StatefulSet on this cluster) AND the registration
	// of an external-PG admin DSN. The background Reconcile loop
	// promotes a freshly-provisioned managed PG from "pending" to
	// "ready" by harvesting the helm-chart's conn Secret and
	// writing the admin DSN into instance-secrets. The Run loop
	// is leader-gated below alongside the other singletons so
	// multi-replica installs don't triple-write the admin DSN.
	cp.instancePGSvc = instancepg.New(kc, cp.namespace, cp.instanceSecretSvc, logger)
}

// wireUpgrades builds addon version upgrades and migration rehearsals.
func (cp *controlPlane) wireUpgrades() {
	kc, logger := cp.kubeClient, cp.logger
	cp.upgradeSvc = &pgupgrade.Service{Kube: kc, Addons: cp.addonSvc, Switcher: cp.projSvc, Audit: cp.auditSvc, Logger: logger.With("component", "addon-upgrade")}
	cp.rehearsalSvc = &rehearsal.Service{Store: cp.database, Kube: kc, Addons: cp.addonSvc, Runner: releaserun.New(kc), HomeNS: cp.namespace, Logger: logger.With("component", "rehearsal")}
	if cp.buildSvc != nil {
		cp.buildSvc.ForgetFailedRehearsals = cp.database.SupersedeFailedRehearsals
	}
}

// linkServices connects services that call back into each other.
func (cp *controlPlane) linkServices() {
	// Wire the addon→env auto-attach hook so a freshly-created
	// service env starts with envFromSecrets pre-populated for
	// every existing project addon. Without this, services added
	// AFTER an addon boot without DATABASE_URL etc. and crashloop.
	cp.projSvc.AddonConnSecrets = cp.addonSvc.ConnSecretsForProject
	cp.projSvc.AutoMountConnSecrets = cp.addonSvc.AutoMountConnSecrets
	cp.projSvc.RefreshEnvAddons = cp.addonSvc.RefreshEnvScope
	cp.projSvc.ReferenceableConnSecrets = cp.addonSvc.ReferenceableConnSecrets
	// shared-secret unset must drop subscriptions before rolling pods —
	// see projectsecrets.Service.OnKeyRemoved.
	cp.projectSecretSvc.OnKeyRemoved = cp.projSvc.DropSharedKeyFromServices
	// shared-secret set must attach the key to services that subscribed
	// before it existed — see projectsecrets.Service.OnKeySet.
	cp.projectSecretSvc.OnKeySet = cp.projSvc.ResyncSharedKeySubscribers
	// A scoped override of a subscribed shared key must re-resolve the
	// envs, or the inline shared ref keeps winning (ISO-2).
	if cp.secSvc != nil {
		cp.secSvc.OnKeyChanged = func(ctx context.Context, project, service, key string) error {
			return errors.Join(cp.projSvc.ResyncServiceSharedKey(ctx, project, service, key), cp.projSvc.ResyncSecretFiles(ctx, project, service, key))
		}
		cp.secSvc.CheckUnset = cp.projSvc.CheckSecretKeyUnused
	}
	// Same resolver on the crons service so its onFailure webhook
	// secretRef ownership check (HIGH-1) can tell whether a signing-key
	// secret name belongs to the cron's own project.
	cp.cronSvc.AddonConnSecrets = cp.addonSvc.ConnSecretsForProject
	// Env-group clones write instance-shared addon CRs directly (bypassing
	// addons.Add), so wire the provisioner that mints their per-project DB +
	// <addon>-conn secret — without it the cloned service crashloops on a
	// missing DATABASE_URL secretKeyRef (CreateContainerConfigError).
	cp.projSvc.ProvisionInstanceAddon = cp.addonSvc.ProvisionInstanceAddon
	cp.projSvc.PreflightEnvAddonClone = cp.addonSvc.PreflightEnvClone
	// Teardown mirror: on env-group create partial failure, roll back the
	// per-project DB/role + conn secret a successful ProvisionInstanceAddon
	// left behind, so a mid-clone abort doesn't leak them on the shared server.
	cp.projSvc.CleanupInstanceAddon = cp.addonSvc.CleanupInstanceAddon
	cp.projSvc.KeepAddonData = cp.addonSvc.KeepData
	cp.projSvc.DropInstanceDatabase = cp.addonSvc.DropInstanceDatabase
	cp.projSvc.PurgeRetainedDatabases = cp.addonSvc.PurgeRetainedDatabases
}

// wireEnvAddons gives named envs their own addons and release hooks.
func (cp *controlPlane) wireEnvAddons(ctx context.Context) {
	kc, logger := cp.kubeClient, cp.logger
	// Per-env addon provisioning: a new named env (staging/qa) gets its OWN
	// addons (own DB/redis/s3) by default — the same isolation PR previews
	// get. Backed by a previewdb cloner (independent of the github/preview
	// path so it's always available for `kuso environment add`).
	cp.envAddonCloner = previewdb.New(ctx, kc, cp.addonSvc, cp.namespace, logger.With("component", "env-addons"))
	cp.projSvc.EnvAddons = func(ctx context.Context, project, envScope string, kinds []string, seedAll bool) ([]string, map[string]string, error) {
		return cp.envAddonCloner.EnsureEnvAddonsMapped(ctx, project, envScope, previewdb.EnvAddonOpts{Kinds: kinds, SeedAll: seedAll})
	}
	cp.addonSvc.CloneForEnv = func(ctx context.Context, project, envScope string, kinds []string) error {
		_, err := cp.envAddonCloner.EnsureEnvAddons(ctx, project, envScope, previewdb.EnvAddonOpts{Kinds: kinds})
		return err
	}
	cp.addonSvc.MountsChanged = cp.projSvc.RefreshProjectCrons
	cp.projSvc.EnvAddonsFrom = func(ctx context.Context, project, envScope string, kinds []string, seedAll bool, seedFrom string) ([]string, map[string]string, error) {
		return cp.envAddonCloner.EnsureEnvAddonsMapped(ctx, project, envScope, previewdb.EnvAddonOpts{Kinds: kinds, SeedAll: seedAll, SeedFromScope: seedFrom})
	}
	// Env-group clones inherit production's image but get fresh addons:
	// run the release hook (migrations) against them in the background.
	// releaserun's wait-for-addons init container covers the fresh DB
	// still starting up.
	envReleaseRunner := releaserun.New(kc)
	envReleaseLog := logger.With("component", "env-group-release")
	cp.projSvc.RunEnvRelease = func(env *kube.KusoEnvironment) {
		cp.goSafe(envReleaseLog, "env-group-release", func() {
			rctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
			defer cancel()
			var res releaserun.Result
			err := waitForConnSecrets(rctx, kc.Clientset, env.Namespace, env.Spec.EnvFromSecrets, 3*time.Second)
			if err == nil {
				res, err = envReleaseRunner.Run(rctx, env.Namespace, env, env.Spec.Image)
			}
			if err == nil && res.Outcome == releaserun.OutcomeSucceeded {
				envReleaseLog.Info("release hook succeeded", "env", env.Name, "job", res.JobName)
				return
			}
			msg := res.Message
			if err != nil {
				msg = err.Error()
			}
			envReleaseLog.Warn("release hook failed", "env", env.Name, "job", res.JobName, "outcome", res.Outcome, "err", msg)
			short := strings.TrimPrefix(env.Spec.Service, env.Spec.Project+"-")
			group := env.Labels[kube.LabelEnv]
			cp.notifyDisp.Emit(notify.Event{
				Type:        notify.EventRunFailed,
				Project:     env.Spec.Project,
				Service:     short,
				Env:         group,
				Title:       "✗ Release failed · " + notify.Scope(env.Spec.Project, short, group),
				Description: "The env group's fresh database was not migrated, so the service runs against an empty schema.",
				Body:        msg,
				LogTail:     res.LogTail,
				URL:         notify.ServiceLink(env.Spec.Project, short, "deployments", group),
				Severity:    notify.EnvSeverity(group, "error"),
				Fields:      []notify.EventField{{Name: "Reason", Value: msg, Inline: false}},
				Extra:       map[string]string{"kind": "release"}, // closed by the next deploy
			})
		})
	}
}

// wireSpecAndTrash builds config-as-code and the recycle bin.
func (cp *controlPlane) wireSpecAndTrash() {
	kc, logger := cp.kubeClient, cp.logger
	// Spec reconciler — the apply endpoint reuses the same
	// project + addon services for create/update/delete so the
	// validation rules stay in one place.
	cp.specRecon = &spec.Reconciler{Projects: cp.projSvc, Addons: cp.addonSvc, Crons: cp.cronSvc, Secrets: cp.secSvc}

	retention, err := trash.ParseRetention(os.Getenv("KUSO_TRASH_RETENTION"))
	if err != nil {
		logger.Warn("recycle bin: bad KUSO_TRASH_RETENTION; keeping the default", "err", err)
		retention = trash.DefaultRetention
	}
	binLog := logger.With("component", "trash")
	cp.binSvc = &trash.Service{
		DB: cp.database, Kube: kc, Namespace: cp.namespace, Projects: cp.projSvc, Addons: cp.addonSvc, Retention: retention, Logger: binLog,
		ProjectPurged: func(ctx context.Context, project string) error {
			return httphandlers.PurgeProjectRows(ctx, cp.database, binLog, project)
		},
		Event: func(ctx context.Context, it *db.TrashItem, action, msg string) {
			sev := "critical"
			if action != "trash.purge" {
				sev = "error"
			}
			e := audit.Entry{User: "system", Severity: sev, Action: action, Pipeline: it.Project, Resource: "kuso" + it.Kind, Message: msg}
			if it.Kind != trash.KindProject {
				e.App = it.Name
			}
			cp.auditSvc.Log(ctx, e)
		},
	}
	cp.specRecon.Bin = cp.binSvc
}

// startConfigAndUpdater starts the workers every replica runs.
func (cp *controlPlane) startConfigAndUpdater(ctx context.Context) {
	kc, logger := cp.kubeClient, cp.logger
	// Per-replica workers. These are safe to run on every pod —
	// they don't mutate cluster state or write the same DB rows
	// from multiple replicas.
	//
	// - The updater service still polls GH releases on every pod
	//   so /api/system/version returns fresh data from any
	//   replica, but the actual rollout (StartUpdate) creates
	//   a kube Job and is idempotent enough that a duplicate
	//   request from a second pod no-ops.
	// - cfgSvc (Kuso CR cache) is per-pod state.
	if os.Getenv("KUSO_UPDATER_DISABLED") != "true" {
		// Construct unconditionally — the HTTP handler reads state off
		// this service on every replica. Only the POLLING LOOP is a
		// singleton (see startSingletons): it calls the GitHub releases
		// API against one shared rate limit and patches the operator
		// Deployment, so running it on every replica multiplies both.
		cp.updaterSvc = updater.New(cp.database, kc, cp.namespace, version.Version(), logger)
		cp.updaterSvc.Notify = cp.notifyDisp
	}
	cp.goSafe(logger, "config", func() {
		cp.cfgSvc.Run(ctx, 60*time.Second, func(err error) {
			logger.Warn("config: reload", "err", err)
		})
	})
	cp.addonSvc.NSResolver = cp.nsResolver
}

// buildsInFlight counts the queued and running builds of every project.
func buildsInFlight(ctx context.Context, kc *kube.Client) (int, error) {
	inFlight, err := kc.ListKusoBuildsFiltered(ctx, "", builds.LabelBuildState+"!="+builds.BuildStateDone, nil)
	if err != nil {
		return 0, err
	}
	// A build Job is capped at 1h, so a non-done CR older than
	// 3h is a stray that would otherwise hold a caller off forever.
	cutoff := time.Now().Add(-3 * time.Hour)
	n := 0
	for i := range inFlight {
		if !inFlight[i].Spec.Done && inFlight[i].CreationTimestamp.After(cutoff) {
			n++
		}
	}
	return n, nil
}
