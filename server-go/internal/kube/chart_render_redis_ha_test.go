package kube

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"kuso/server/internal/testsh"
)

type redisHAObj struct {
	Kind     string `yaml:"kind"`
	Metadata struct {
		Name string `yaml:"name"`
	} `yaml:"metadata"`
	Data map[string]string `yaml:"data"`
	Spec struct {
		Selector map[string]any `yaml:"selector"`
		Template struct {
			Spec struct {
				TerminationGracePeriodSeconds int `yaml:"terminationGracePeriodSeconds"`
				Containers                    []struct {
					Name      string   `yaml:"name"`
					Args      []string `yaml:"args"`
					Lifecycle struct {
						PreStop struct {
							Exec struct {
								Command []string `yaml:"command"`
							} `yaml:"exec"`
						} `yaml:"preStop"`
					} `yaml:"lifecycle"`
				} `yaml:"containers"`
			} `yaml:"spec"`
		} `yaml:"template"`
	} `yaml:"spec"`
}

func renderRedisHA(t *testing.T) map[string]redisHAObj {
	t.Helper()
	out := helmTemplateAddon(t, "redis", "ha=true")
	objs := map[string]redisHAObj{}
	for _, doc := range strings.Split(out, "\n---\n") {
		var o redisHAObj
		if err := yaml.Unmarshal([]byte(doc), &o); err != nil {
			t.Fatalf("decode: %v\n%s", err, doc)
		}
		if o.Kind != "" {
			objs[o.Kind+"/"+o.Metadata.Name] = o
		}
	}
	return objs
}

// D-1: pod 0 started as master unconditionally, so after a failover it came
// back as a second master, and REDIS_URL pinned clients to it: writes were
// answered OK and then discarded. Pods now join the master they find, a
// master hands over before it stops, and REDIS_URL goes through a Service
// that follows the master.
func TestRedisHAChart_FollowsTheMaster(t *testing.T) {
	objs := renderRedisHA(t)
	sts, ok := objs["StatefulSet/test-addon"]
	if !ok || len(sts.Spec.Template.Spec.Containers) == 0 {
		t.Fatalf("no redis StatefulSet: %v", objs)
	}
	redis := sts.Spec.Template.Spec.Containers[0]
	start := strings.Join(redis.Args, "\n")
	if strings.Contains(start, `"${HOSTNAME##*-}" = "0"`) || !strings.Contains(start, "find_master") {
		t.Errorf("redis start does not ask for the master:\n%s", start)
	}
	if got := strings.Join(redis.Lifecycle.PreStop.Exec.Command, " "); !strings.Contains(got, "prestop.sh") {
		t.Errorf("redis preStop = %q, want the handover script", got)
	}
	if g := sts.Spec.Template.Spec.TerminationGracePeriodSeconds; g < 45 {
		t.Errorf("terminationGracePeriodSeconds = %d, leaves the handover no room", g)
	}
	conf := objs["ConfigMap/test-addon-conf"].Data
	if !strings.Contains(conf["sentinel.conf"], "sentinel monitor test-addon MASTER_PLACEHOLDER 6379 2") {
		t.Errorf("a new sentinel monitors a fixed pod:\n%s", conf["sentinel.conf"])
	}
	if !strings.Contains(conf["prestop.sh"], "SENTINEL FAILOVER") {
		t.Errorf("preStop does not fail over:\n%s", conf["prestop.sh"])
	}
	if _, ok := objs["Service/test-addon-primary"]; !ok {
		t.Error("no test-addon-primary Service")
	}
	if _, ok := objs["Deployment/test-addon-primary"]; !ok {
		t.Error("no test-addon-primary Deployment")
	}
	if !strings.Contains(conf["haproxy.cfg"], "expect string role:master") {
		t.Errorf("the proxy does not check the role:\n%s", conf["haproxy.cfg"])
	}
	conn := objs["Secret/test-addon-conn"].Data
	for key, want := range map[string]string{"REDIS_HOST": "test-addon-primary", "REDIS_URL": "@test-addon-primary:6379"} {
		v, _ := base64.StdEncoding.DecodeString(conn[key])
		if !strings.Contains(string(v), want) {
			t.Errorf("%s = %q, want it through %q", key, v, want)
		}
	}
}

// find_master picks the master the pods and Sentinel agree on. Run with a
// redis-cli stub that answers ROLE per host and the Sentinel query from env.
func TestRedisHAChart_FindMaster(t *testing.T) {
	lib := renderRedisHA(t)["ConfigMap/test-addon-conf"].Data["lib.sh"]
	if lib == "" {
		t.Fatal("no lib.sh")
	}
	bin := t.TempDir()
	stub := `#!/bin/bash
host=""; while [ $# -gt 0 ]; do case "$1" in -h) host=$2; shift 2;; -p|-a) shift 2;; --no-auth-warning) shift;; *) break;; esac; done
key=$(printf '%s' "$host" | tr -c 'A-Za-z0-9\n' '_')
if [ "$1" = SENTINEL ]; then v=$SENTINEL_ANSWER; else eval "v=\${ROLE_$key:-}"; fi
[ -n "$v" ] || exit 1
printf '%s\n' "$v"
`
	if err := os.WriteFile(filepath.Join(bin, "redis-cli"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(bin, "timeout"), []byte("#!/bin/bash\nshift; exec \"$@\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, self string
		env        []string
		master     string
		answered   string
	}{
		{"back after a failover: follow the live master, not the stale seed", "test-addon-0.test-addon",
			[]string{"SENTINEL_ANSWER=test-addon-2.test-addon", "ROLE_test_addon_2_test_addon=master", "ROLE_test_addon_1_test_addon=slave"}, "test-addon-2.test-addon", "1"},
		{"sentinel still names this pod and no other is master", "test-addon-0.test-addon",
			[]string{"SENTINEL_ANSWER=test-addon-0.test-addon", "ROLE_test_addon_1_test_addon=slave"}, "test-addon-0.test-addon", "1"},
		{"no sentinel: the pods", "test-addon-2.test-addon",
			[]string{"ROLE_test_addon_1_test_addon=master"}, "test-addon-1.test-addon", "1"},
		{"two masters: the one sentinel names", "",
			[]string{"SENTINEL_ANSWER=test-addon-2.test-addon", "ROLE_test_addon_1_test_addon=master", "ROLE_test_addon_2_test_addon=master"}, "test-addon-2.test-addon", "1"},
		{"sentinel names a pod that is down", "test-addon-1.test-addon",
			[]string{"SENTINEL_ANSWER=test-addon-2.test-addon", "ROLE_test_addon_0_test_addon=slave"}, "test-addon-2.test-addon", "1"},
		{"nobody answers: the seed", "test-addon-1.test-addon", nil, "test-addon-0.test-addon", "0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := testsh.Command(t, lib+`
find_master "$SELF"; echo "$MASTER $ANSWERED"`)
			cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "SELF=" + tc.self, "REDIS_PASSWORD=x"}, tc.env...)
			out, err := cmd.CombinedOutput()
			if err != nil {
				t.Fatalf("%v\n%s", err, out)
			}
			if got, want := strings.TrimSpace(string(out)), tc.master+" "+tc.answered; got != want {
				t.Errorf("got %q, want %q", got, want)
			}
		})
	}
}
