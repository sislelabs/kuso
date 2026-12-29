package kube

import (
	"encoding/base64"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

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
				TerminationGracePeriodSeconds int  `yaml:"terminationGracePeriodSeconds"`
				ShareProcessNamespace         bool `yaml:"shareProcessNamespace"`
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
	t.Parallel()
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
	if !slices.Contains(strings.Split(conf["redis.conf"], "\n"), "replica-priority 0") {
		t.Errorf("Sentinel may promote a replica that never synced:\n%s", conf["redis.conf"])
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
// Every probe leaves an orphan (busybox timeout) that redis-server as PID 1
// never reaps: after about 26 hours no process could start in the pod, and a
// failed save makes Redis refuse writes.
func TestRedisHAChart_ProbeOrphansAreReaped(t *testing.T) {
	t.Parallel()
	if !renderRedisHA(t)["StatefulSet/test-addon"].Spec.Template.Spec.ShareProcessNamespace {
		t.Error("redis-server is PID 1, so the probes' orphans are never reaped")
	}
}

func TestRedisHAChart_FindMaster(t *testing.T) {
	t.Parallel()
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
	testsh.Stub(t, filepath.Join(bin, "redis-cli"), stub)
	testsh.Stub(t, filepath.Join(bin, "timeout"), "#!/bin/bash\nshift; exec \"$@\"\n")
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

// redisScript is one of the chart's scripts as a pod runs it, with lib.sh
// inlined and /conf in a scratch directory. The redis-cli stub answers from
// files in dir/state: <host>.info, sentinels, replicas, master.
func redisScript(t *testing.T, name string) (script, state, bin string) {
	t.Helper()
	conf := renderRedisHA(t)["ConfigMap/test-addon-conf"].Data
	if conf[name] == "" {
		t.Fatalf("no %s", name)
	}
	dir := t.TempDir()
	state, bin = filepath.Join(dir, "state"), filepath.Join(dir, "bin")
	stub := `#!/bin/bash
S="` + state + `"
host=""; while [ $# -gt 0 ]; do case "$1" in -h) host=$2; shift 2;; -p|-a) shift 2;; --no-auth-warning) shift;; *) break;; esac; done
[ "$1 $2" = "INFO replication" ] && set -- INFO
case "$*" in
  ROLE) tr -d '\r' < "$S/$host.info" | sed -n 's/^role://p' ;;
  PING) [ -s "$S/$host.info" ] || exit 1; echo "${PING_REPLY:-PONG}" ;;
  DBSIZE) [ -s "$S/$host.info" ] || exit 1; echo "${DBSIZE:-0}" ;;
  INFO)
    if [ -s "$S/$host.later" ]; then
      n=$(cat "$S/$host.count" 2>/dev/null || echo 0); echo $((n+1)) > "$S/$host.count"
      [ "$n" -lt 3 ] || mv "$S/$host.later" "$S/$host.info"
    fi
    cat "$S/$host.info" ;;
  "CLIENT PAUSE"*) echo "$host $*" >> "$S/log"; [ ! -f "$S/master.paused" ] || mv "$S/master.paused" "$S/master"; echo OK ;;
  "SENTINEL SENTINELS"*) cat "$S/sentinels" ;;
  "SENTINEL REPLICAS"*) cat "$S/replicas" ;;
  "SENTINEL FAILOVER"*) echo "FAILOVER with $(sed -n 's/^slave_repl_offset://p' "$S"/r*.info | tr -d '\r' | sort -u | tr '\n' ' ')" >> "$S/log"; echo r1 > "$S/master"; echo OK ;;
  "SENTINEL get-master"*) cat "$S/master" ;;
  "CONFIG SET replica-priority"*)
    echo "$host priority $4" >> "$S/log"
    [ ! -f "$S/replicas.after" ] || mv "$S/replicas.after" "$S/replicas"; echo OK ;;
  *) echo "$host $*" >> "$S/log"; echo OK ;;
esac
`
	for p, body := range map[string]string{
		"bin/redis-cli": stub,
		"bin/timeout":   "#!/bin/bash\nshift; exec \"$@\"\n",
		"state/log":     "",
		"state/master":  "test-addon-0.test-addon\n",
		"conf/x":        "",
	} {
		writeState(t, filepath.Join(dir, p), body)
	}
	script = strings.ReplaceAll(conf[name], ". /raw/lib.sh", conf["lib.sh"])
	return strings.ReplaceAll(script, "/conf/", dir+"/conf/"), state, bin
}

func writeState(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if strings.HasPrefix(body, "#!") {
		testsh.Stub(t, path, body)
		return
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func replicaInfo(link, offset, runID string) string {
	return "role:slave\r\nmaster_host:m\r\nmaster_link_status:" + link + "\r\nslave_repl_offset:" + offset + "\r\nslave_priority:0\r\nrun_id:" + runID + "\r\n"
}

// A new replica answers PING while it is still empty. Counting that as Ready
// let a roll go on to the master, and Sentinel then promoted the empty one.
func TestRedisHAChart_ReplicaIsReadyOnceInSync(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		self, master string
		goneFor      time.Duration
		env          []string
		ready        bool
		priority     string
	}{
		{name: "in sync", self: replicaInfo("up", "9", "a"), master: "role:master\n", ready: true, priority: "80"},
		{name: "not synced yet, master is up", self: replicaInfo("down", "0", "a"), master: "role:master\n"},
		{name: "not synced yet, master is loading its data", self: replicaInfo("down", "0", "a"), master: "x", env: []string{"PING_REPLY=LOADING Redis is loading the dataset in memory"}},
		{name: "master just went away", self: replicaInfo("down", "0", "a")},
		{name: "no master to wait for: an ordered start must go on, without promoting it", self: replicaInfo("down", "0", "a"), goneFor: 20 * time.Second, env: []string{"DBSIZE=5"}, ready: true},
		{name: "master never came back", self: replicaInfo("down", "0", "a"), goneFor: 200 * time.Second, env: []string{"DBSIZE=5"}, ready: true, priority: "80"},
		{name: "master never came back, but this one is empty", self: replicaInfo("down", "0", "a"), goneFor: 200 * time.Second, ready: true},
		{name: "the master has to sync again before a later promotion", self: "role:master\r\n", ready: true, priority: "0"},
		{name: "redis does not answer"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			script, state, bin := redisScript(t, "ready.sh")
			writeState(t, state+"/127.0.0.1.info", tc.self)
			if tc.master != "" {
				writeState(t, state+"/m.info", tc.master)
			}
			if tc.goneFor > 0 {
				writeState(t, state+"/../conf/master-gone", strconv.FormatInt(time.Now().Add(-tc.goneFor).Unix(), 10))
			}
			cmd := testsh.Command(t, script)
			cmd.Env = append([]string{"PATH=" + bin + ":/usr/bin:/bin", "HOSTNAME=test-addon-2", "REDIS_PASSWORD=x"}, tc.env...)
			out, err := cmd.CombinedOutput()
			if (err == nil) != tc.ready {
				t.Errorf("ready = %v, want %v\n%s", err == nil, tc.ready, out)
			}
			log, _ := os.ReadFile(state + "/log")
			want := ""
			if tc.priority != "" {
				want = "127.0.0.1 priority " + tc.priority + "\n"
			}
			if string(log) != want {
				t.Errorf("priority set %q, want %q", log, want)
			}
		})
	}
}

func TestRedisHAChart_MasterHandsOverOnlyToAReplicaInSync(t *testing.T) {
	t.Parallel()
	const self = "role:master\r\nmaster_repl_offset:100\r\n"
	entry := func(host, runID, prio string) string {
		return "name\n" + host + "\nip\n" + host + "\nrunid\n" + runID + "\nflags\nslave\nslave-priority\n" + prio + "\n"
	}
	run := func(t *testing.T, files map[string]string) []string {
		script, state, bin := redisScript(t, "prestop.sh")
		writeState(t, state+"/127.0.0.1.info", self)
		writeState(t, state+"/sentinels", "name\ns1\nip\ns1\nflags\nsentinel\n")
		writeState(t, state+"/test-addon-1.test-addon.info", "x")
		for f, body := range files {
			writeState(t, filepath.Join(state, f), body)
		}
		cmd := testsh.Command(t, script)
		cmd.Env = []string{"PATH=" + bin + ":/usr/bin:/bin", "HOSTNAME=test-addon-0", "REDIS_PASSWORD=x"}
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v\n%s", err, out)
		}
		log, _ := os.ReadFile(state + "/log")
		return strings.Split(strings.TrimSpace(string(log)), "\n")
	}
	const pause, follow, unpause = "127.0.0.1 CLIENT PAUSE 60000 WRITE", "127.0.0.1 REPLICAOF r1 6379", "127.0.0.1 CLIENT UNPAUSE"

	const other = "127.0.0.1 REPLICAOF r2 6379"
	for _, tc := range []struct {
		name  string
		files map[string]string
		want  []string
	}{
		{"waits for the last writes", map[string]string{
			"replicas": entry("r1", "a", "90"),
			"r1.info":  replicaInfo("up", "40", "a"), "r1.later": replicaInfo("up", "100", "a"),
		}, []string{pause, "FAILOVER with 100 ", follow, unpause}},
		{"does not pause writes for one that is still syncing, and rules it out", map[string]string{
			"replicas":       entry("r1", "a", "90") + entry("r2", "b", "80"),
			"replicas.after": entry("r1", "a", "90") + entry("r2", "b", "0"),
			"r1.info":        replicaInfo("up", "100", "a"), "r2.info": replicaInfo("down", "0", "b"),
		}, []string{"r2 priority 0", pause, "FAILOVER with 0 100 ", follow, unpause}},
		{"does not trust what sentinel remembers of a replaced pod", map[string]string{
			"replicas":       entry("r1", "a", "90") + entry("r2", "old", "80"),
			"replicas.after": entry("r1", "a", "90"),
			"r1.info":        replicaInfo("up", "100", "a"), "r2.info": replicaInfo("up", "100", "new"),
		}, []string{"r2 priority 0", pause, "FAILOVER with 100 ", follow, unpause}},
		// Asking then would take the role from the new master, which is not paused.
		{"follows a master sentinel already chose", map[string]string{
			"replicas": entry("r1", "a", "90"), "master": "r2\n",
			"r1.info": replicaInfo("up", "100", "a"),
		}, []string{other, unpause}},
		{"follows a master sentinel chose during the pause", map[string]string{
			"replicas": entry("r1", "a", "90"), "master.paused": "r2\n",
			"r1.info": replicaInfo("up", "100", "a"),
		}, []string{pause, other, unpause}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := run(t, tc.files); !slices.Equal(got, tc.want) {
				t.Errorf("log = %q\nwant  %q", got, tc.want)
			}
		})
	}
}

// With ordered start a pod whose node is gone kept every other one from being
// recreated.
func TestRedisHAChart_PodsStartIndependently(t *testing.T) {
	t.Parallel()
	var sts struct {
		Metadata struct{ Annotations map[string]string }
		Spec     struct {
			PodManagementPolicy string `yaml:"podManagementPolicy"`
		}
	}
	for _, doc := range strings.Split(helmTemplateAddon(t, "redis", "ha=true"), "\n---\n") {
		if strings.Contains(doc, "\nkind: StatefulSet\n") {
			if err := yaml.Unmarshal([]byte(doc), &sts); err != nil {
				t.Fatal(err)
			}
		}
	}
	if sts.Spec.PodManagementPolicy != "Parallel" || sts.Metadata.Annotations["kuso.sislelabs.com/pod-management"] != "Parallel" {
		t.Errorf("StatefulSet = %+v", sts)
	}
}

// Pod 0 came back with a replaced volume while no Sentinel could promote the
// one pod that still had the data. It must never start as an empty master:
// that pod would sync from it and drop its copy.
func TestRedisHAChart_EmptyPodNeverReplacesAPeersData(t *testing.T) {
	t.Parallel()
	const peer = "test-addon-2.test-addon"
	for _, tc := range []struct {
		name, dbsize, want string
		promoted, late     bool
	}{
		{"peer has data", "5", "waiting", false, false},
		{"peer with data starts later", "5", "waiting for a peer with data", false, true},
		{"peer is loading its data", "LOADING Redis is loading the dataset in memory", "waiting", false, false},
		{"peer was promoted", "5", "redis-server /conf/redis.conf --replicaof " + peer + " 6379", true, false},
		{"new cluster", "0", "redis-server /conf/redis.conf\n", false, false},
		{"new cluster, peers start later", "0", "redis-server /conf/redis.conf\n", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			state := t.TempDir()
			role := "role:slave\r\n"
			if tc.promoted {
				role = "role:master\r\n"
			}
			up := ".info"
			if tc.late {
				up = ".starting"
			}
			writeState(t, filepath.Join(state, peer+up), role)
			writeState(t, filepath.Join(state, "test-addon-1.test-addon"+up), "role:slave\r\n")
			// Up to 120 rounds of the wait loops, so nothing here starts a
			// process. The peers come up in the tenth.
			fakes := `
S="` + state + `"; slept=0
rcli() {
  [ "$1" != test-addon-sentinel ] || { echo test-addon-0.test-addon; return; }
  [ -s "$S/$1.info" ] || return 1
  case "$3" in
    ROLE) read -r r < "$S/$1.info"; r=${r%$'\r'}; echo "${r#role:}" ;;
    PING) echo PONG ;;
    DBSIZE) echo "$DBSIZE" ;;
  esac
}
sleep() {
  slept=$((slept+1))
  [ $slept -ne 10 ] || for f in "$S"/*.starting; do [ ! -e "$f" ] || mv "$f" "${f%.starting}.info"; done
  [ $slept -lt 120 ] || { echo waiting; exit 1; }
}
redis-server() { echo redis-server "$@"; exit 0; }
exec() { "$@"; }
`
			objs := renderRedisHA(t)
			script := strings.ReplaceAll(objs["StatefulSet/test-addon"].Spec.Template.Spec.Containers[0].Args[0], ". /raw/lib.sh", objs["ConfigMap/test-addon-conf"].Data["lib.sh"]+fakes)
			cmd := testsh.Command(t, strings.ReplaceAll(script, "/conf/master-gone", state+"/gone"))
			cmd.Env = []string{"PATH=/usr/bin:/bin", "HOSTNAME=test-addon-0", "REDIS_PASSWORD=x", "DBSIZE=" + tc.dbsize}
			out, _ := cmd.CombinedOutput()
			if !strings.Contains(string(out), tc.want) || (strings.HasPrefix(tc.want, "waiting") && strings.Contains(string(out), "redis-server")) {
				t.Errorf("want %q, got:\n%s", tc.want, out)
			}
		})
	}
}
