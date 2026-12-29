package incidents

import (
	"encoding/json"
	"testing"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/db"
)

func TestJobName(t *testing.T) {
	t.Parallel()
	if got := investigateJobName("inc-abcd1234"); got != "kuso-incident-inc-abcd1234-investigate" {
		t.Errorf("investigateJobName = %q", got)
	}
	if got := implementJobName("inc-abcd1234"); got != "kuso-incident-inc-abcd1234-implement" {
		t.Errorf("implementJobName = %q", got)
	}
}

// envMap flattens the container env into a name→value map for assertions.
func envMap(env []corev1.EnvVar) map[string]string {
	m := make(map[string]string, len(env))
	for _, e := range env {
		m[e.Name] = e.Value
	}
	return m
}

func TestBuildJob(t *testing.T) {
	t.Parallel()
	in := db.Incident{
		ID:          "inc-deadbeef",
		Project:     "shop",
		Service:     "checkout",
		AgentToken:  "iat-cafef00dbabe",
		ContextPack: json.RawMessage(`{"type":"pod.crashed","title":"checkout CrashLoopBackOff"}`),
	}
	s := &KubeSpawner{
		// nil Kube on purpose: buildJob must not touch the cluster.
		APIBaseURL: "http://kuso-server.kuso.svc:8080",
		AgentImage: "ghcr.io/sislelabs/kuso-incident-agent:v1",
	}

	tests := []struct {
		phase    string
		wantName string
	}{
		{"investigate", "kuso-incident-inc-deadbeef-investigate"},
		{"implement", "kuso-incident-inc-deadbeef-implement"},
	}

	for _, tt := range tests {
		t.Run(tt.phase, func(t *testing.T) {
			repo := RepoInfo{}
			if tt.phase == "implement" {
				repo = RepoInfo{Owner: "o", Name: "r", DefaultBranch: "main", GitToken: "ght"}
			}
			job := s.buildJob(in, tt.phase, repo, "kuso-shop")

			if job.Name != tt.wantName {
				t.Errorf("Name = %q, want %q", job.Name, tt.wantName)
			}
			if job.Namespace != jobNamespace {
				t.Errorf("Namespace = %q, want %q", job.Namespace, jobNamespace)
			}
			if job.Labels["kuso.sislelabs.com/incident"] != in.ID {
				t.Errorf("incident label = %q", job.Labels["kuso.sislelabs.com/incident"])
			}
			if job.Labels["kuso.sislelabs.com/phase"] != tt.phase {
				t.Errorf("phase label = %q", job.Labels["kuso.sislelabs.com/phase"])
			}

			// Backoff 0 (no re-run storm) + TTL 1d.
			if job.Spec.BackoffLimit == nil || *job.Spec.BackoffLimit != 0 {
				t.Errorf("BackoffLimit = %v, want 0", job.Spec.BackoffLimit)
			}
			if job.Spec.TTLSecondsAfterFinished == nil || *job.Spec.TTLSecondsAfterFinished != 86400 {
				t.Errorf("TTLSecondsAfterFinished = %v, want 86400", job.Spec.TTLSecondsAfterFinished)
			}
			// A hung agent must not hold its slot forever (LOOP-05).
			if d := job.Spec.ActiveDeadlineSeconds; d == nil || *d != int64(investigateTimeout.Seconds()) {
				t.Errorf("ActiveDeadlineSeconds = %v, want %d", d, int64(investigateTimeout.Seconds()))
			}

			pod := job.Spec.Template.Spec
			if pod.RestartPolicy != corev1.RestartPolicyNever {
				t.Errorf("RestartPolicy = %q, want Never", pod.RestartPolicy)
			}
			if pod.ServiceAccountName != agentServiceAccount {
				t.Errorf("ServiceAccountName = %q, want %q", pod.ServiceAccountName, agentServiceAccount)
			}

			if len(pod.Containers) != 1 {
				t.Fatalf("Containers = %d, want 1", len(pod.Containers))
			}
			c := pod.Containers[0]
			if c.Image != "ghcr.io/sislelabs/kuso-incident-agent:v1" {
				t.Errorf("Image = %q", c.Image)
			}

			// CC creds secret mounted read-only at /cc.
			if len(pod.Volumes) == 0 || pod.Volumes[0].Secret == nil ||
				pod.Volumes[0].Secret.SecretName != ccSecretName {
				t.Fatalf("CC secret volume not wired: %+v", pod.Volumes)
			}
			if len(c.VolumeMounts) == 0 || c.VolumeMounts[0].MountPath != ccMountPath ||
				!c.VolumeMounts[0].ReadOnly {
				t.Errorf("CC volume mount not wired: %+v", c.VolumeMounts)
			}
			// OPS-1: the per-Job Secret is mounted only by the init
			// container; the agent container sees the copied files.
			secretVol := ""
			for _, v := range pod.Volumes {
				if v.Secret != nil && v.Secret.SecretName == agentSecretName(job.Name) {
					secretVol = v.Name
				}
			}
			if secretVol == "" {
				t.Fatalf("per-Job secret volume missing: %+v", pod.Volumes)
			}
			for _, m := range c.VolumeMounts {
				if m.Name == secretVol {
					t.Errorf("agent container mounts the per-Job secret directly")
				}
			}
			if len(pod.InitContainers) != 1 || pod.InitContainers[0].VolumeMounts[0].Name != secretVol {
				t.Errorf("init container does not copy the per-Job secret: %+v", pod.InitContainers)
			}

			// Env contract.
			env := envMap(c.Env)
			if env["INCIDENT_ID"] != in.ID {
				t.Errorf("INCIDENT_ID = %q", env["INCIDENT_ID"])
			}
			if env["PHASE"] != tt.phase {
				t.Errorf("PHASE = %q, want %q", env["PHASE"], tt.phase)
			}
			if env["KUSO_API_URL"] != s.APIBaseURL {
				t.Errorf("KUSO_API_URL = %q", env["KUSO_API_URL"])
			}
			// KUSO_TOKEN must NOT reuse the incident bearer (least privilege):
			// empty in v1 (agent falls back to the read-only SA + kubectl).
			if env["KUSO_TOKEN"] != "" {
				t.Errorf("KUSO_TOKEN = %q, want empty (must not reuse AgentToken)", env["KUSO_TOKEN"])
			}
			// The log-carrying context pack is investigate-only.
			_, hasPack := env["CONTEXT_PACK"]
			if tt.phase == "investigate" && env["CONTEXT_PACK"] != string(in.ContextPack) {
				t.Errorf("CONTEXT_PACK = %q", env["CONTEXT_PACK"])
			}
			if tt.phase == "implement" && hasPack {
				t.Errorf("implement phase must not carry CONTEXT_PACK")
			}
			if env["LOG_NAMESPACE"] != "kuso-shop" {
				t.Errorf("LOG_NAMESPACE = %q", env["LOG_NAMESPACE"])
			}
			if !*job.Spec.Suspend {
				t.Errorf("job must be created suspended until its secret + egress policy exist")
			}
			// OPS-1: credentials never in the container env, where every
			// child of the agent could read them from /proc/1/environ.
			for _, e := range c.Env {
				if e.Name == "INCIDENT_TOKEN" || e.Name == "GIT_TOKEN" || e.ValueFrom != nil {
					t.Errorf("credential env %s on the agent container", e.Name)
				}
			}
			for _, e := range c.Env {
				if e.Value == in.AgentToken || (repo.GitToken != "" && e.Value == repo.GitToken) {
					t.Errorf("credential leaked as literal env %s", e.Name)
				}
			}
			if env["PROJECT"] != in.Project {
				t.Errorf("PROJECT = %q", env["PROJECT"])
			}
			if env["SERVICE"] != in.Service {
				t.Errorf("SERVICE = %q", env["SERVICE"])
			}
		})
	}
}

func TestBuildJobDefaultImage(t *testing.T) {
	t.Parallel()
	s := &KubeSpawner{} // no AgentImage → default
	job := s.buildJob(db.Incident{ID: "inc-x"}, "investigate", RepoInfo{}, "")
	if got := job.Spec.Template.Spec.Containers[0].Image; got != DefaultAgentImage {
		t.Errorf("Image = %q, want default %q", got, DefaultAgentImage)
	}
}
