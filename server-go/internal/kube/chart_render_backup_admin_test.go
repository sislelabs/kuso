package kube

import (
	"regexp"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kuso/server/internal/backup"
)

type renderedCronJob struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Spec struct {
		JobTemplate struct {
			Spec struct {
				Template struct {
					Spec struct {
						Containers []struct {
							Name string `yaml:"name"`
							Env  []struct {
								Name      string `yaml:"name"`
								Value     string `yaml:"value"`
								ValueFrom struct {
									SecretKeyRef struct {
										Name string `yaml:"name"`
										Key  string `yaml:"key"`
									} `yaml:"secretKeyRef"`
								} `yaml:"valueFrom"`
							} `yaml:"env"`
						} `yaml:"containers"`
					} `yaml:"spec"`
				} `yaml:"template"`
			} `yaml:"spec"`
		} `yaml:"jobTemplate"`
	} `yaml:"spec"`
}

// backupJobEnv returns every env var of the addon's backup CronJob as
// "value" or "secret/key", failing on a name declared twice (the last one
// would silently win).
func backupJobEnv(t *testing.T, out string) map[string]string {
	t.Helper()
	for _, doc := range strings.Split(out, "\n---\n") {
		var cj renderedCronJob
		if err := yaml.Unmarshal([]byte(doc), &cj); err != nil {
			t.Fatalf("decode: %v\n%s", err, doc)
		}
		if cj.Kind != "CronJob" || !strings.HasSuffix(cj.Metadata.Name, "-backup") {
			continue
		}
		env := map[string]string{}
		for _, c := range cj.Spec.JobTemplate.Spec.Template.Spec.Containers {
			for _, e := range c.Env {
				v := e.Value
				if e.ValueFrom.SecretKeyRef.Name != "" {
					v = e.ValueFrom.SecretKeyRef.Name + "/" + e.ValueFrom.SecretKeyRef.Key
				}
				if _, dup := env[e.Name]; dup {
					t.Fatalf("env %s declared twice", e.Name)
				}
				env[e.Name] = v
			}
		}
		return env
	}
	t.Fatalf("no backup CronJob rendered:\n%s", out)
	return nil
}

// L-1: every rclone S3 remote of the bucket snapshot and its restore keeps
// keys byte for byte; the default encoding turned a key with U+201B into
// another name and failed the whole snapshot.
func TestS3Snapshot_RcloneRemotesRaw(t *testing.T) {
	t.Parallel()
	remote := regexp.MustCompile(`RCLONE_CONFIG_([A-Z0-9]+)_TYPE=s3`)
	for name, script := range map[string]string{
		"backup":  renderedCronJobScript(t, "s3"),
		"restore": backup.S3SnapshotRestoreScript,
	} {
		ms := remote.FindAllStringSubmatch(script, -1)
		if len(ms) == 0 {
			t.Fatalf("%s: no rclone s3 remote", name)
		}
		for _, m := range ms {
			if !regexp.MustCompile(`RCLONE_CONFIG_` + m[1] + `_ENCODING=Raw\b`).MatchString(script) {
				t.Errorf("%s: remote %s keeps rclone's default name encoding", name, strings.ToLower(m[1]))
			}
		}
	}
}

// D-3/D-4: a new mysql lets its app user create triggers with binary logging
// on and accepts the 1G packet a restore of a large row needs.
func TestMySQLChart_ServerFlags(t *testing.T) {
	t.Parallel()
	out := helmTemplateAddon(t, "mysql")
	for _, flag := range []string{"--log-bin-trust-function-creators=1", "--max-allowed-packet=1G"} {
		if !strings.Contains(out, `"`+flag+`"`) {
			t.Errorf("mysqld is not started with %s", flag)
		}
	}
}

// D-2/D-3: the app role of an appRole addon can own objects it cannot dump
// (a FORCE ROW LEVEL SECURITY table, a root-defined MySQL routine), so the
// scheduled backup, and the pre-restore snapshot made from it, dump as the
// superuser in <name>-admin.
func TestAddonBackup_AppRoleDumpsAsAdmin(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind     string
		sets           []string
		userEnv, pwEnv string
		user, pw       string
	}{
		{"postgres appRole", "postgres", []string{"appRole=true"}, "POSTGRES_USER", "POSTGRES_PASSWORD", "test-addon-admin/ADMIN_USER", "test-addon-admin/ADMIN_PASSWORD"},
		{"postgres legacy", "postgres", nil, "POSTGRES_USER", "POSTGRES_PASSWORD", "kuso", "test-addon-conn/POSTGRES_PASSWORD"},
		// CNPG has no -admin Secret.
		{"postgres ha", "postgres", []string{"ha=true", "appRole=true"}, "POSTGRES_USER", "POSTGRES_PASSWORD", "kuso", "test-addon-conn/POSTGRES_PASSWORD"},
		{"mysql appRole", "mysql", []string{"appRole=true"}, "MYSQL_ADMIN_USER", "MYSQL_ADMIN_PASSWORD", "test-addon-admin/ADMIN_USER", "test-addon-admin/ADMIN_PASSWORD"},
		// Before appRole, root shared the app password.
		{"mysql legacy", "mysql", nil, "MYSQL_ADMIN_USER", "MYSQL_ADMIN_PASSWORD", "root", "test-addon-conn/MYSQL_PASSWORD"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out := helmTemplateAddon(t, tc.kind, append([]string{"backup.schedule=0 3 * * *"}, tc.sets...)...)
			env := backupJobEnv(t, out)
			if env[tc.userEnv] != tc.user || env[tc.pwEnv] != tc.pw {
				t.Fatalf("%s=%q %s=%q, want %q and %q", tc.userEnv, env[tc.userEnv], tc.pwEnv, env[tc.pwEnv], tc.user, tc.pw)
			}
		})
	}
}
