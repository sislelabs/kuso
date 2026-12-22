package main

import (
	"context"
	"os"
	"time"

	"kuso/server/internal/db"
	"kuso/server/internal/incidents"
	"kuso/server/internal/kube"
)

// wireIncidents builds the incident-response agent.
func (cp *controlPlane) wireIncidents(ctx context.Context) {
	logger := cp.logger
	// Autonomous incident-response agent. The Manager is ALWAYS constructed
	// now — enable/disable + the trigger/cap/cooldown knobs live in the DB
	// (db.IncidentAgentConfig) and are read via a cached ConfigProvider, so
	// the settings UI hot-reloads without a redeploy. The KUSO_INCIDENT_*
	// env vars only SEED the DB config on first boot (back-compat for
	// env-configured installs).
	{
		// Seed-once from env if no incident.* config exists yet.
		seedCtx, seedCancel := context.WithTimeout(ctx, 5*time.Second)
		if exists, err := cp.database.IncidentAgentConfigExists(seedCtx); err == nil && !exists {
			seed := db.DefaultIncidentAgentConfig()
			seed.Enabled = os.Getenv("KUSO_INCIDENT_AGENT") == "true"
			seed.AgentImage = os.Getenv("KUSO_INCIDENT_AGENT_IMAGE")
			if err := cp.database.SetIncidentAgentConfig(seedCtx, seed, "env-seed"); err != nil {
				logger.Warn("incident: seed config from env", "err", err)
			}
		}
		seedCancel()

		cp.incidentCfgProvider = &incidents.DBConfigProvider{DB: cp.database}

		var repoResolver incidents.RepoResolver
		if cp.ghDeps != nil && cp.ghDeps.Client != nil {
			repoResolver = &incidents.GithubRepoResolver{
				Kube:      cp.kubeClient,
				Tokens:    cp.ghDeps.Client,
				Namespace: cp.namespace,
			}
		}
		cp.incidentMgr = &incidents.Manager{
			DB:        cp.database,
			Kube:      cp.kubeClient,
			Notify:    cp.notifyDisp,
			Config:    cp.incidentCfgProvider,
			Namespace: cp.namespace,
			Spawner: &incidents.KubeSpawner{
				Kube:      cp.kubeClient,
				Namespace: cp.namespace,
				// The kuso-server Service listens on :80 (→ container :3000).
				APIBaseURL: envOr("KUSO_INCIDENT_API_URL", "http://kuso-server.kuso:80"),
				// Fallback default image; the config's AgentImage override wins.
				AgentImage: envOr("KUSO_INCIDENT_AGENT_IMAGE", "ghcr.io/sislelabs/kuso-incident-agent:latest"),
				Repos:      repoResolver,
				Config:     cp.incidentCfgProvider,
				// Agent log access is granted in the incident project's
				// namespace only.
				ProjectNamespace: kube.NewProjectNamespaceResolver(cp.kubeClient, cp.namespace).NamespaceFor,
				CloneOnly:        os.Getenv("KUSO_INCIDENT_CLONE_ONLY") == "true",
				Logger:           logger.With("component", "incident-spawner"),
			},
			Logger: logger.With("component", "incidents"),
		}
		// The Hook self-gates on the live config (disabled → no-op), so it's
		// always registered.
		cp.notifyDisp.SetEventHook(cp.incidentMgr.Hook)
		logger.Info("incident-response agent wired (enable/configure via /settings/incident-agent)")
	}
}
