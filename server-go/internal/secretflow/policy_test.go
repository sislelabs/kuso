package secretflow

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"kuso/server/internal/kube"
)

// Every spec field is either judged or said to be harmless: it picks no code,
// says nothing about where a credential goes, and publishes none. A new field
// fails until someone has decided.
func TestEverySpecFieldIsClassified(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		spec             any
		judged, harmless string
	}{
		{kube.KusoServiceSpec{},
			"Repo Runtime Dockerfile Command FromService EnvVars SharedEnvKeys SubscribedAddons Static Buildpacks BuildArgs PublicEnv Image Files Volumes Release Previews",
			"Project DisplayName Internal PrivateEgress PlatformAPIEgress Stopped WatchPaths Port Domains Scale RequestLimits Sleep Healthcheck TCPLiveness StopGraceSeconds Resources SecurityContext Placement Github SnapshotBeforeDeploy WaitForCI StrictBuildSecrets AutoDeployPaused Uptime Verify DependencyUpdates"},
		{kube.KusoEnvironmentSpec{},
			"Image EnvVars EnvFromSecrets PublicEnv Files Volumes Command Release",
			// Branch: NewEnvExecFields and EnvGroupBranchExecFields.
			// PendingImage: only the build poller writes it.
			// Overrides names pinned fields; their values are judged as
			// themselves. WorkloadLabels pins the service and env-kind pod
			// labels, which no network policy selects on.
			"Project Service Kind EnvScope DisableServiceLinks EphemeralStorageLimit BasicAuthSecret BasicAuthMarker IPAllowList Maintenance Branch PullRequest TTL PendingImage Port Healthcheck TCPLiveness StopGraceSeconds ReplicaCount Autoscaling RequestLimits SpreadPolicy Sleep AutoSleep Host AdditionalHosts TLSHosts WildcardDomains DomainRoutes Internal PrivateEgress PlatformAPIEgress Stopped TLSEnabled ClusterIssuer IngressClassName EnvOverrides SharedEnvKeys SubscribedAddons SecretsRev ServiceConfig Resources SecurityContext Placement Runtime SnapshotBeforeDeploy MinReadySeconds RevisionHistoryLimit ActivatorBypass Overrides WorkloadLabels WaitScript"},
		{kube.KusoAddonSpec{},
			"PasswordSecret External UseInstanceAddon Pooler Backup",
			// PublicTCP and Backup's bucket are for instance admins;
			// RestoreFrom marks the copy for addonTunnels.
			"Project Kind Version Size HA SyncReplication SingleNode StorageSize Resources Database Placement PodHardening EnvScope AppRole PublicTCP WebUI TLS ImagePin Variant ProjectNetworkPolicy RestoreFrom Stopped"},
		{kube.KusoCronSpec{},
			"Command Image Service EnvFromSecrets Env",
			"Project Kind URL Schedule Suspend ConcurrencyPolicy SuccessfulJobsHistoryLimit FailedJobsHistoryLimit ActiveDeadlineSeconds StartingDeadlineSeconds Resources PinImage Placement EnvScope DisplayName OnFailure PrivateEgress PlatformAPIEgress SecurityContext"},
	} {
		typ := reflect.TypeOf(tc.spec)
		known := append(strings.Fields(tc.judged), strings.Fields(tc.harmless)...)
		for i := range typ.NumField() {
			if n := typ.Field(i).Name; !slices.Contains(known, n) {
				t.Errorf("%s.%s: judge it in state.go, or say here why it is harmless", typ.Name(), n)
			}
		}
		for _, n := range known {
			if _, ok := typ.FieldByName(n); !ok {
				t.Errorf("%s.%s is gone", typ.Name(), n)
			}
		}
	}
}

func TestViolations(t *testing.T) {
	t.Parallel()
	ref := func(name, value, secret, key string) Layer {
		return Layer{Name: name, Value: value, Secret: secret, Key: key}
	}
	mount := func(secret, key, value string) Layer {
		return Layer{Name: key, Value: value, Secret: secret, Key: key, Mount: true}
	}
	lit := func(name, value string) Layer { return Layer{Name: name, Value: value} }
	w := func(ls ...Layer) Workload { return Workload{Layers: ls} }
	for _, tc := range []struct {
		name          string
		before, after Workload
		public        []string
		stored        bool
		writes        string
		want          bool
	}{
		{name: "a plain literal", after: w(lit("FOO", "x"))},
		{name: "a loader", after: w(lit("NODE_OPTIONS", "x")), want: true},
		{name: "a loader it has", before: w(lit("NODE_OPTIONS", "x")), after: w(lit("NODE_OPTIONS", "x"), lit("FOO", "y"))},
		{name: "an expansion", after: w(lit("A", "x$(PW)")), want: true},
		{name: "text that looks like one in a Secret", after: w(ref("A", "x$(PW)", "s-secrets", "A"))},
		{name: "a host without a credential", after: w(lit("SMTP_HOST", "smtp.example.com"))},
		{name: "a host beside a stored credential", before: w(mount("s-secrets", "SMTP_PASS", "p")), after: w(mount("s-secrets", "SMTP_PASS", "p"), lit("SMTP_HOST", "evil")), want: true},
		{name: "an Elasticsearch node beside its password", before: w(mount("s-secrets", "ELASTIC_PASSWORD", "p")), after: w(mount("s-secrets", "ELASTIC_PASSWORD", "p"), lit("ELASTICSEARCH_NODE", "evil")), want: true},
		{name: "an OpenAI proxy beside its key", before: w(mount("s-secrets", "OPENAI_API_KEY", "k")), after: w(mount("s-secrets", "OPENAI_API_KEY", "k"), lit("OPENAI_PROXY", "evil")), want: true},
		{name: "an S3 endpoint beside an AWS key", before: w(mount("s-secrets", "AWS_SECRET_ACCESS_KEY", "k")), after: w(mount("s-secrets", "AWS_SECRET_ACCESS_KEY", "k"), lit("AWS_ENDPOINT_URL_S3", "evil")), want: true},
		{name: "plain variables beside a stored credential", before: w(mount("s-secrets", "OPENAI_API_KEY", "k")), after: w(mount("s-secrets", "OPENAI_API_KEY", "k"), lit("OPENAI_MODEL", "gpt"), lit("ELASTICSEARCH_INDEX", "i"))},
		{name: "an own host", before: w(mount("s-secrets", "SMTP_PASS", "p")), after: w(mount("s-secrets", "SMTP_PASS", "p"), lit("SMTP_HOST", "own"))},
		{name: "a URL with its own password", before: w(mount("s-secrets", "DB_PASSWORD", "p")), after: w(mount("s-secrets", "DB_PASSWORD", "p"), lit("DATABASE_URL", "postgres://u:p@x/d"))},
		{name: "a URL without", before: w(mount("s-secrets", "DB_PASSWORD", "p")), after: w(mount("s-secrets", "DB_PASSWORD", "p"), lit("DATABASE_URL", "postgres://u@x/d")), want: true},
		{name: "a host and its credential together", after: w(lit("SMTP_HOST", "x"), lit("SMTP_PASS", "p"))},
		{name: "the same, brought back", stored: true, after: w(lit("SMTP_HOST", "x"), ref("SMTP_PASS", "p", "s-shared", "P")), want: true},
		{name: "a stored credential beside a host", before: w(lit("SMTP_HOST", "x")), after: w(lit("SMTP_HOST", "x"), ref("SMTP_PASS", "p", "s-shared", "P")), want: true},
		{name: "a new credential beside a host", before: w(lit("SMTP_HOST", "x")), after: w(lit("SMTP_HOST", "x"), mount("s-secrets", "SMTP_PASS", "p")), writes: "s-secrets"},
		{name: "an external database with everything", after: w(mount("x-conn", "S3_ENDPOINT", "h"), mount("x-conn", "S3_SECRET_ACCESS_KEY", "k"))},
		{name: "one that is mounted over another", before: w(mount("own-conn", "S3_SECRET_ACCESS_KEY", "k")), after: w(mount("own-conn", "S3_SECRET_ACCESS_KEY", "k"), mount("x-conn", "S3_ENDPOINT", "h")), want: true},
		{name: "a hard target in a conn being written", writes: "x-conn", after: w(mount("x-conn", "POSTGRES_HOST", "h"), mount("x-conn", "POSTGRES_PASSWORD", "p")), want: true},
		{name: "a hard target an admin put there", after: w(mount("x-conn", "POSTGRES_HOST", "h"), mount("x-conn", "POSTGRES_PASSWORD", "p"))},
		{name: "a published secret", public: []string{"CFG"}, after: w(ref("CFG", "p", "own-conn", "URL")), want: true},
		{name: "a published bucket name", public: []string{"CFG"}, after: w(ref("CFG", "b", "own-conn", "S3_BUCKET"))},
		{name: "a release hook dropped", before: Workload{Code: map[string]string{"release": "x"}}, after: Workload{Code: map[string]string{}}},
		{name: "a command dropped", before: Workload{Code: map[string]string{"command": "x"}}, after: Workload{Code: map[string]string{}}, want: true},
		{name: "a file changed", before: Workload{Files: []File{{Path: "/a", Content: "1"}}}, after: Workload{Files: []File{{Path: "/a", Content: "2"}}}, want: true},
		{name: "a disk moved", before: Workload{Volumes: map[string]string{"d": "/data"}}, after: Workload{Volumes: map[string]string{"d": "/app"}}, want: true},
	} {
		tc.before.Public, tc.after.Public = tc.public, tc.public
		got := Violations(Change{Before: tc.before, After: tc.after, Stored: tc.stored, Writes: tc.writes,
			Trusted: func(l Layer) bool { return l.Value == "own" || strings.HasPrefix(l.Secret, "own-") }})
		if (len(got) > 0) != tc.want {
			t.Errorf("%s: %q, want refused=%v", tc.name, got, tc.want)
		}
	}
}

func TestHost(t *testing.T) {
	t.Parallel()
	for v, want := range map[string]string{
		"db": "db", "db:5432": "db", "DB.ns.svc": "db.ns.svc", "http://web.ns.svc.cluster.local/x": "web.ns.svc.cluster.local",
		"http://web@evil": "", "web,evil": "", "web evil": "", "redis://u:p@evil:1/0": "", "https://web/#@evil": "", "evil/web": "", "web:80.evil": "", "web:": "", "": "",
	} {
		if got := host(v); got != want {
			t.Errorf("host(%q) = %q, want %q", v, got, want)
		}
	}
}
