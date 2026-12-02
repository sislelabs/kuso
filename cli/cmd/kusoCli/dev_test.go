//go:build !windows

package kusoCli

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/gorilla/websocket"

	"kuso/pkg/kusoApi"
)

func devAddon(name, kind string) kusoApi.ResolvedAddon {
	return kusoApi.ResolvedAddon{Project: "p", Name: name, Kind: kind, Host: "p-" + name, Namespace: "kuso", InCluster: true, Mounted: true}
}

// Every conn Secret shape the addon charts emit, against the rewriter.
func TestRewriteForLocal(t *testing.T) {
	shared := devAddon("pg", "postgres")
	shared.Project, shared.Host = "kuso-instance", "kuso-instance-pg"
	external := devAddon("neon", "postgres")
	external.InCluster = false
	haRedis := devAddon("rha", "redis")
	haRedis.HA = true
	env := &kusoApi.ResolvedEnv{Addons: []kusoApi.ResolvedAddon{
		devAddon("db", "postgres"), devAddon("db-staging", "postgres"), devAddon("ch", "clickhouse"),
		devAddon("q", "redpanda"), devAddon("n", "nats"), devAddon("s3", "s3"), devAddon("m", "mongodb"),
		devAddon("rmq", "rabbitmq"), devAddon("mail", "mailpit"), haRedis, shared, external,
	}}
	in := map[string]string{
		"DATABASE_URL":         "postgres://kuso:p%40ss@p-db:5432/p-db?sslmode=disable",
		"POOLER_URL":           "postgres://kuso:pw@p-db-pooler:6432/app",
		"STAGING_URL":          "postgres://u:pw@p-db-staging:5432/app",
		"READONLY_URL":         "postgres://u:pw@p-db-ro.kuso.svc.cluster.local:5432/app",
		"INSTANCE_URL":         "postgres://u:pw@kuso-instance-pg-pooler.kuso.svc:6432/app",
		"NO_PORT":              "postgres://u:pw@p-db/app",
		"JDBC_URL":             "jdbc:postgresql://p-db:5432/app",
		"KEYWORD_DSN":          "host=p-db port=5432 user=kuso dbname=p-db",
		"POSTGRES_HOST":        "p-db",
		"POSTGRES_PORT":        "5432",
		"POSTGRES_DB":          "p-db",
		"POSTGRES_USER":        "kuso",
		"PGHOST":               "p-db",
		"PGPORT":               "5432",
		"CLICKHOUSE_HOST":      "p-ch",
		"CLICKHOUSE_HTTP_PORT": "8123", "CLICKHOUSE_NATIVE_PORT": "9000",
		"CLICKHOUSE_URL":      "http://default:pw@p-ch:8123/d",
		"MONGO_URL":           "mongodb://kuso:pw@p-m:27017/d?authSource=admin",
		"AMQP_URL":            "amqp://kuso:pw@p-rmq:5672/%2F",
		"S3_ENDPOINT":         "http://p-s3:9000",
		"KAFKA_BROKERS":       "p-q:9092",
		"NATS_URL":            "nats://t@p-n-0.p-n-cluster:4222,nats://t@p-n-1.p-n-cluster:4222",
		"SMTP_HOST":           "p-mail",
		"SMTP_PORT":           "1025",
		"REDIS_HOST":          "p-rha-0.p-rha",
		"REDIS_URL":           "redis://default:pw@p-rha-primary:6379",
		"REDIS_PORT":          "6379",
		"REDIS_SENTINEL_HOST": "p-rha-sentinel", "REDIS_SENTINEL_PORT": "26379",
		"REDIS_SENTINEL_URL": "redis-sentinel://default:pw@p-rha-sentinel:26379/p-rha",
		"EXTERNAL_URL":       "postgres://u:pw@ep-cool.neon.tech:5432/d",
		"OTHER_PROJECT":      "postgres://u:pw@p-dbx:5432/d",
		"API_URL":            "http://p-api-staging.kuso.svc.cluster.local:8080",
		"PORT":               "3000",
	}
	for k, v := range in {
		src := "env"
		if k == "PORT" {
			src = "kuso"
		}
		env.Vars = append(env.Vars, kusoApi.ResolvedEnvVar{Name: k, Value: v, Source: src})
	}
	ports := map[tunnelKey]int{}
	got, notes, err := rewriteForLocal(env, func(k tunnelKey) (int, error) {
		if _, ok := ports[k]; !ok {
			ports[k] = 40000 + len(ports)
		}
		return ports[k], nil
	})
	if err != nil {
		t.Fatal(err)
	}
	at := func(project, addon, target string, port int) string {
		p, ok := ports[tunnelKey{project, addon, target, port}]
		if !ok {
			t.Errorf("no tunnel for %s/%s %s:%d", project, addon, target, port)
		}
		return fmt.Sprint(p)
	}
	db := at("p", "db", "p-db", 5432)
	want := map[string]string{
		"DATABASE_URL":           "postgres://kuso:p%40ss@127.0.0.1:" + db + "/p-db?sslmode=disable",
		"POOLER_URL":             "postgres://kuso:pw@127.0.0.1:" + at("p", "db", "p-db-pooler", 6432) + "/app",
		"STAGING_URL":            "postgres://u:pw@127.0.0.1:" + at("p", "db-staging", "p-db-staging", 5432) + "/app",
		"READONLY_URL":           "postgres://u:pw@127.0.0.1:" + at("p", "db", "p-db-ro", 5432) + "/app",
		"INSTANCE_URL":           "postgres://u:pw@127.0.0.1:" + at("kuso-instance", "pg", "kuso-instance-pg-pooler", 6432) + "/app",
		"NO_PORT":                "postgres://u:pw@127.0.0.1:" + at("p", "db", "p-db", 0) + "/app",
		"JDBC_URL":               "jdbc:postgresql://127.0.0.1:" + db + "/app",
		"KEYWORD_DSN":            "host=127.0.0.1 port=" + db + " user=kuso dbname=p-db",
		"POSTGRES_HOST":          "127.0.0.1",
		"POSTGRES_PORT":          db,
		"POSTGRES_DB":            "p-db",
		"PGHOST":                 "127.0.0.1",
		"PGPORT":                 db,
		"CLICKHOUSE_HOST":        "127.0.0.1",
		"CLICKHOUSE_HTTP_PORT":   at("p", "ch", "p-ch", 8123),
		"CLICKHOUSE_NATIVE_PORT": at("p", "ch", "p-ch", 9000),
		"CLICKHOUSE_URL":         "http://default:pw@127.0.0.1:" + at("p", "ch", "p-ch", 8123) + "/d",
		"MONGO_URL":              "mongodb://kuso:pw@127.0.0.1:" + at("p", "m", "p-m", 27017) + "/d?authSource=admin",
		"AMQP_URL":               "amqp://kuso:pw@127.0.0.1:" + at("p", "rmq", "p-rmq", 5672) + "/%2F",
		"S3_ENDPOINT":            "http://127.0.0.1:" + at("p", "s3", "p-s3", 9000),
		"KAFKA_BROKERS":          "127.0.0.1:" + at("p", "q", "p-q", 9092),
		"NATS_URL": "nats://t@127.0.0.1:" + at("p", "n", "p-n-0.p-n-cluster", 4222) +
			",nats://t@127.0.0.1:" + at("p", "n", "p-n-1.p-n-cluster", 4222),
		"SMTP_HOST":  "127.0.0.1",
		"SMTP_PORT":  at("p", "mail", "p-mail", 1025),
		"REDIS_HOST": "127.0.0.1",
		"REDIS_PORT": at("p", "rha", "p-rha-0.p-rha", 6379),
		"REDIS_URL":  "redis://default:pw@127.0.0.1:" + at("p", "rha", "p-rha-primary", 6379),
	}
	for k, v := range in {
		if w, ok := want[k]; ok {
			v = w
		}
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
	for k := range ports {
		if strings.HasSuffix(k.Target, "-sentinel") || k.Port == 26379 {
			t.Errorf("sentinel must not be tunnelled: %+v", k)
		}
	}
	all := strings.Join(notes, "\n")
	for _, w := range []string{"API_URL points at a host", "Kafka", "replicated Redis", "Sentinel"} {
		if !strings.Contains(all, w) {
			t.Errorf("no note about %q in:\n%s", w, all)
		}
	}
	if strings.Contains(all, "pw@") {
		t.Errorf("notes print a value:\n%s", all)
	}
	hits := addonHostsInValues(env)
	if !hits["p-db"] || !hits["kuso-instance-pg"] || hits["p-neon"] {
		t.Errorf("hosts in values: %v", hits)
	}
}

// fakeKuso serves the env list, resolved values and the port-forward
// WebSocket (an echo server that prefixes the target).
type fakeKuso struct {
	*httptest.Server
	mu        sync.Mutex
	resolved  map[string]kusoApi.ResolvedEnv
	envs      []map[string]any
	dials     []string
	reads     atomic.Int32
	active    atomic.Int32
	failNext  atomic.Int32
	failAfter int          // after this many dials, fail the next two
	status    atomic.Int32 // refuse every tunnel with this status
}

func newFakeKuso(t *testing.T) *fakeKuso {
	t.Helper()
	f := &fakeKuso{resolved: map[string]kusoApi.ResolvedEnv{}}
	up := websocket.Upgrader{Subprotocols: []string{"kuso.bearer"}}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/projects/p/envs", func(w http.ResponseWriter, _ *http.Request) {
		_ = json.NewEncoder(w).Encode(f.envs)
	})
	mux.HandleFunc("GET /api/projects/p/services/web/envs/{env}/resolved", func(w http.ResponseWriter, r *http.Request) {
		f.reads.Add(1)
		e, ok := f.resolved[r.PathValue("env")]
		if !ok {
			http.Error(w, `{"error":"environment not found"}`, 404)
			return
		}
		_ = json.NewEncoder(w).Encode(e)
	})
	mux.HandleFunc("GET /ws/projects/p/addons/{addon}/portforward", func(w http.ResponseWriter, r *http.Request) {
		if c := f.status.Load(); c != 0 {
			w.WriteHeader(int(c))
			_, _ = w.Write([]byte(`{"error":"forbidden: addon port-forward requires settings:admin"}`))
			return
		}
		if f.failNext.Add(-1) >= 0 {
			w.WriteHeader(http.StatusBadGateway)
			return
		}
		f.mu.Lock()
		f.dials = append(f.dials, r.PathValue("addon")+"?"+r.URL.RawQuery)
		if len(f.dials) == f.failAfter {
			f.failNext.Store(2)
		}
		f.mu.Unlock()
		c, err := up.Upgrade(w, r, nil)
		if err != nil {
			return
		}
		f.active.Add(1)
		defer f.active.Add(-1)
		defer c.Close()
		for {
			_, msg, err := c.ReadMessage()
			if err != nil {
				return
			}
			_ = c.WriteMessage(websocket.BinaryMessage, append([]byte("echo:"), msg...))
			if string(msg) == "drop" {
				return
			}
		}
	})
	f.Server = httptest.NewServer(mux)
	t.Cleanup(f.Close)
	prev := api
	api = &kusoApi.KusoClient{}
	api.Init(f.URL, "test-token")
	t.Cleanup(func() { api = prev })
	old := tunnelRetryDelays
	tunnelRetryDelays = []time.Duration{10 * time.Millisecond, 10 * time.Millisecond, 10 * time.Millisecond}
	t.Cleanup(func() { tunnelRetryDelays = old })
	return f
}

func envCR(name, service, group, kind string) map[string]any {
	return map[string]any{
		"metadata": map[string]any{"name": name, "labels": map[string]any{"kuso.sislelabs.com/env": group}},
		"spec":     map[string]any{"service": service, "kind": kind},
	}
}

func TestDefaultLocalEnv(t *testing.T) {
	f := newFakeKuso(t)
	prod := envCR("p-web-production", "p-web", "production", "production")
	preview := envCR("p-web-pr-7", "p-web", "preview-pr-7", "preview")
	clone := envCR("p-web-staging-production", "p-web-staging", "staging", "production")
	qa := envCR("p-web-qa", "p-web", "qa", "custom")
	other := envCR("p-api-dev", "p-api", "dev", "custom")
	for _, c := range []struct {
		envs    []map[string]any
		want    string
		wantErr string
	}{
		{[]map[string]any{prod, preview, other}, "", "no non-production environment"},
		{[]map[string]any{prod, clone, other}, "staging", ""},
		{[]map[string]any{prod, qa, preview}, "qa", ""},
		{[]map[string]any{prod, qa, clone}, "staging", ""},
		{[]map[string]any{prod, qa, envCR("p-web-dev", "p-web", "dev", "custom")}, "", "dev, qa"},
	} {
		f.envs = c.envs
		got, err := defaultLocalEnv("p", "web")
		if got != c.want || (err == nil) != (c.wantErr == "") || err != nil && !strings.Contains(err.Error(), c.wantErr) {
			t.Errorf("got %q, %v; want %q, %q", got, err, c.want, c.wantErr)
		}
	}
}

func TestResolveEnvForLocalUse_Production(t *testing.T) {
	f := newFakeKuso(t)
	db := devAddon("db", "postgres")
	db.UsedByProduction = true
	unmounted := db
	unmounted.Mounted = false
	url := []kusoApi.ResolvedEnvVar{{Name: "DATABASE_URL", Value: "postgres://u:p@p-db:5432/d"}}
	f.resolved = map[string]kusoApi.ResolvedEnv{
		"production":   {Name: "production", Production: true},
		"sneaky":       {Name: "production", Production: true}, // any name the server says is production
		"shared":       {Name: "shared", Addons: []kusoApi.ResolvedAddon{db}},
		"literal":      {Name: "literal", Vars: url, Addons: []kusoApi.ResolvedAddon{unmounted}},
		"isolated":     {Name: "isolated", Addons: []kusoApi.ResolvedAddon{unmounted}},
		"preview-pr-7": {Name: "preview-pr-7"},
	}
	tty := stdinIsTTYFn
	stdinIsTTYFn = func() bool { return false }
	t.Cleanup(func() { stdinIsTTYFn = tty })

	for _, env := range []string{"production", "sneaky", "shared", "literal"} {
		if _, err := resolveEnvForLocalUse("p", "web", resolveOpts{env: env}); err == nil || !strings.Contains(err.Error(), "--production") {
			t.Errorf("%s without --production: %v", env, err)
		}
		if _, err := resolveEnvForLocalUse("p", "web", resolveOpts{env: env, yes: true}); err == nil {
			t.Errorf("%s: --yes alone must not allow production", env)
		}
		if _, err := resolveEnvForLocalUse("p", "web", resolveOpts{env: env, production: true}); err == nil || !strings.Contains(err.Error(), "--yes") {
			t.Errorf("%s without confirmation: %v", env, err)
		}
		if _, err := resolveEnvForLocalUse("p", "web", resolveOpts{env: env, production: true, yes: true}); err != nil {
			t.Errorf("%s confirmed: %v", env, err)
		}
	}
	for _, env := range []string{"isolated", "preview-pr-7"} {
		if _, err := resolveEnvForLocalUse("p", "web", resolveOpts{env: env}); err != nil {
			t.Errorf("%s: %v", env, err)
		}
	}
	before := f.reads.Load()
	_, _ = resolveEnvForLocalUse("p", "web", resolveOpts{env: "production"})
	if f.reads.Load() != before {
		t.Error("production values were fetched before the refusal")
	}
}

func TestMergeLocalEnv(t *testing.T) {
	env := &kusoApi.ResolvedEnv{Vars: []kusoApi.ResolvedEnvVar{
		{Name: "PORT", Value: "8080", Source: "kuso"}, {Name: "A", Value: "remote"},
		{Name: "NODE_OPTIONS", Value: "--import x", Exec: true}, {Name: "HOME", Value: "/app"},
		{Name: "DYLD_INSERT_LIBRARIES", Value: "x"}, {Name: "KUSO_TOKEN", Value: "x"},
	}}
	got := mergeLocalEnv([]string{"PORT=3000", "A=local", "HOME=/Users/me", "EMPTY="}, env, envMap(env), false)
	if want := []string{"A=remote", "EMPTY=", "HOME=/Users/me", "PORT=3000"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	got = mergeLocalEnv(nil, env, envMap(env), true)
	if want := []string{"A=remote", "NODE_OPTIONS=--import x", "PORT=8080"}; !slices.Equal(got, want) {
		t.Errorf("--exec-vars: got %v, want %v", got, want)
	}
}

// The test binary doubles as the command kuso dev runs.
func TestMain(m *testing.M) {
	switch os.Getenv("KUSO_DEV_TEST_CHILD") {
	case "talk":
		os.Exit(devChildTalk())
	}
	os.Exit(m.Run())
}

func devChildTalk() int {
	addr, _, _ := strings.Cut(strings.TrimPrefix(os.Getenv("REDIS_URL"), "redis://"), "/")
	for _, msg := range []string{"one", "drop", "two"} {
		c, err := net.Dial("tcp", addr)
		if err != nil {
			fmt.Println(err)
			return 9
		}
		_, _ = c.Write([]byte(msg))
		buf := make([]byte, 64)
		n, _ := io.ReadAtLeast(c, buf, len("echo:"+msg))
		c.Close()
		if string(buf[:n]) != "echo:"+msg {
			fmt.Printf("got %q for %q\n", buf[:n], msg)
			return 8
		}
	}
	if os.Getenv("SECRET") != "s3cret" {
		return 7
	}
	return 42
}

func redirectStdout(t *testing.T) *os.File {
	t.Helper()
	f, err := os.Create(filepath.Join(t.TempDir(), "out"))
	if err != nil {
		t.Fatal(err)
	}
	old := os.Stdout
	os.Stdout = f
	t.Cleanup(func() { os.Stdout = old; f.Close() })
	return f
}

func devEnvWithRedis() *kusoApi.ResolvedEnv {
	return &kusoApi.ResolvedEnv{
		Name:   "staging",
		Vars:   []kusoApi.ResolvedEnvVar{{Name: "REDIS_URL", Value: "redis://p-cache:6379/0"}, {Name: "SECRET", Value: "s3cret"}},
		Addons: []kusoApi.ResolvedAddon{devAddon("cache", "redis")},
	}
}

// The whole path: values, tunnel, a stream that drops, a server that is
// briefly down, the command's exit code, and teardown.
func TestRunDev_TunnelsReconnectAndExitCode(t *testing.T) {
	f := newFakeKuso(t)
	out := redirectStdout(t)
	t.Setenv("KUSO_DEV_TEST_CHILD", "talk")
	f.failAfter = 2 // the check and the first connection
	err := runDev(context.Background(), devEnvWithRedis(), os.Args[0], []string{"child"}, false, false)
	var code childExitError
	if !errors.As(err, &code) || code != 42 {
		b, _ := os.ReadFile(out.Name())
		t.Fatalf("exit: %v\n%s", err, b)
	}
	for _, d := range f.dialsSeen() {
		if d != "cache?port=6379&target=p-cache" {
			t.Errorf("dialled %s", d)
		}
	}
	deadline := time.Now().Add(5 * time.Second)
	for f.active.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if n := f.active.Load(); n != 0 {
		t.Errorf("%d streams left open", n)
	}
}

func (f *fakeKuso) dialsSeen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.dials)
}

func TestRunDev_RefusedTunnelDoesNotStartCommand(t *testing.T) {
	f := newFakeKuso(t)
	f.status.Store(403)
	mark := filepath.Join(t.TempDir(), "ran")
	err := runDev(context.Background(), devEnvWithRedis(), "/usr/bin/touch", []string{"touch", mark}, false, false)
	if err == nil || !strings.Contains(err.Error(), "settings:admin") {
		t.Errorf("err = %v", err)
	}
	if _, serr := os.Stat(mark); serr == nil {
		t.Error("the command ran")
	}
	if n := len(f.dialsSeen()); n != 0 {
		t.Errorf("retried a refusal %d times", n)
	}
	// Without tunnels nothing is dialled and the hosts stay.
	if err := runDev(context.Background(), devEnvWithRedis(), "/bin/sh",
		[]string{"sh", "-c", `[ "$REDIS_URL" = redis://p-cache:6379/0 ]`}, true, false); err != nil {
		t.Errorf("--no-tunnels: %v", err)
	}
}

// SIGTERM to kuso reaches the command and what it spawned, and kuso
// reports it the way a shell would.
func TestDev_SignalReachesCommandGroup(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix signals")
	}
	newFakeKuso(t)
	out := redirectStdout(t)
	dir := t.TempDir()
	script := fmt.Sprintf(`sleep 60 & echo $! > %[1]s/grandchild; touch %[1]s/up; wait`, dir)
	done := make(chan error, 1)
	go func() {
		done <- runDev(context.Background(), devEnvWithRedis(), "/bin/sh", []string{"sh", "-c", script}, true, false)
	}()
	waitFor(t, func() bool { _, err := os.Stat(dir + "/up"); return err == nil })
	_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
	select {
	case err := <-done:
		var code childExitError
		if !errors.As(err, &code) || code != 143 {
			t.Errorf("exit: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the command did not stop")
	}
	_ = out
	pid, _ := os.ReadFile(dir + "/grandchild")
	waitFor(t, func() bool {
		return exec.Command("kill", "-0", strings.TrimSpace(string(pid))).Run() != nil
	})
}

func TestDev_KillsCommandThatIgnoresTerm(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("posix signals")
	}
	newFakeKuso(t)
	redirectStdout(t)
	old := devKillGrace
	devKillGrace = 100 * time.Millisecond
	t.Cleanup(func() { devKillGrace = old })
	up := filepath.Join(t.TempDir(), "up")
	done := make(chan error, 1)
	go func() {
		done <- runDev(context.Background(), devEnvWithRedis(), "/bin/sh",
			[]string{"sh", "-c", `trap "" TERM; touch ` + up + `; while :; do sleep 0.1; done`}, true, false)
	}()
	waitFor(t, func() bool { _, err := os.Stat(up); return err == nil })
	_ = syscall.Kill(os.Getpid(), syscall.SIGTERM)
	select {
	case err := <-done:
		var code childExitError
		if !errors.As(err, &code) || code != 137 {
			t.Errorf("exit: %v", err)
		}
	case <-time.After(8 * time.Second):
		t.Fatal("the command was not killed")
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out")
}

func TestDevArgs(t *testing.T) {
	for _, args := range [][]string{{"dev", "p", "web", "pnpm", "dev"}, {"dev", "p", "web", "--"}, {"dev", "p", "--", "x"}} {
		if _, err := runRoot(t, args...); err == nil || !strings.Contains(err.Error(), "-- <command>") {
			t.Errorf("%v: %v", args, err)
		}
	}
}

// An addon the caller has no tunnel to is left alone and named; a server
// that doesn't say gets tunnels as before.
func TestRewriteForLocal_RefusedAddons(t *testing.T) {
	yes, no := true, false
	env := &kusoApi.ResolvedEnv{
		Vars: []kusoApi.ResolvedEnvVar{
			{Name: "A_URL", Value: "postgres://u:pw@p-a:5432/d"}, {Name: "B_URL", Value: "postgres://u:pw@p-b:5432/d"},
			{Name: "C_URL", Value: "postgres://u:pw@p-c:5432/d"}, {Name: "B_HOST", Value: "p-b"}, {Name: "B_PORT", Value: "5432"},
		},
		Addons: []kusoApi.ResolvedAddon{
			{Project: "p", Name: "a", Host: "p-a", InCluster: true, Tunnel: &yes},
			{Project: "p", Name: "b", Host: "p-b", InCluster: true, Tunnel: &no},
			{Project: "p", Name: "c", Host: "p-c", InCluster: true},
		},
	}
	var opened []string
	vals, notes, err := rewriteForLocal(env, func(k tunnelKey) (int, error) {
		opened = append(opened, k.Addon)
		return 9999, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(opened, ","); got != "a,c" {
		t.Errorf("opened %s", got)
	}
	if vals["B_URL"] != "postgres://u:pw@p-b:5432/d" || vals["B_HOST"] != "p-b" || vals["A_URL"] != "postgres://u:pw@127.0.0.1:9999/d" {
		t.Errorf("values %v", vals)
	}
	if all := strings.Join(notes, "\n"); !strings.Contains(all, "B_URL points at addon b") || strings.Contains(all, "pw@") {
		t.Errorf("notes %q", notes)
	}
}
