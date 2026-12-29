package clusterstate_test

import (
	"bytes"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/go-chi/chi/v5"
	_ "github.com/lib/pq"
	"gopkg.in/yaml.v3"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"

	"kuso/server/internal/addons"
	"kuso/server/internal/auth"
	"kuso/server/internal/clusterstate"
	"kuso/server/internal/http/handlers"
	"kuso/server/internal/kube"
	"kuso/server/internal/testsh"
)

const (
	rehearsalK3s   = "rancher/k3s:v1.36.8-k3s1"
	rehearsalPG    = "postgres:16-alpine"
	rehearsalMinio = "pgsty/minio:RELEASE.2026-08-04T00-00-00Z"
	rehearsalMC    = "pgsty/mc:RELEASE.2026-10-26T00-00-00Z"
)

// TestDisasterRecovery_Docker is Path C of docs/BACKUP_RESTORE.md: the whole
// cluster is lost and only the bucket, the state archive and its key are
// left. Two real API servers (k3s without an agent, so no pods), real
// Postgres servers, a real S3, the rendered backup script and the restore
// Jobs kuso creates. What it stands in for is the operator and the kubelet:
// the databases and the Jobs' containers are started by hand.
func TestDisasterRecovery_Docker(t *testing.T) {
	if os.Getenv("KUSO_TEST_DOCKER") == "" {
		t.Skip("docker-backed test: set KUSO_TEST_DOCKER=1 (make test-docker) to run it")
	}
	// The bucket is on this machine.
	t.Setenv("KUSO_ALLOW_PRIVATE_OUTBOUND", "true")
	ctx := context.Background()
	l := newRehearsal(t)

	// --- the old cluster
	l.startPG("instance", "instance-pw")
	l.startPG("main", "main-pw")
	kc := l.startCluster("old")
	if err := kc.EnsureNamespace(ctx, "shop-ns"); err != nil {
		t.Fatal(err)
	}
	l.secret(kc, "kuso", "kuso-backup-s3", map[string]string{"bucket": "backups", "endpoint": l.s3URL, "region": "us-east-1", "accessKeyId": "rootuser", "secretAccessKey": l.s3pw})
	l.secret(kc, "kuso", "kuso-instance-shared", map[string]string{"INSTANCE_ADDON_PG_DSN_ADMIN": l.dsn("instance", "kuso", "instance-pw", "postgres").String()})
	l.secret(kc, "kuso", "kuso-instance-pg-conn", map[string]string{"POSTGRES_PASSWORD": "instance-pw"})
	l.secret(kc, "kuso", "kuso-instance-pg-backup-key", map[string]string{"key": l.key("instance")})
	l.secret(kc, "shop-ns", "shop-main-conn", map[string]string{"POSTGRES_HOST": l.ip, "POSTGRES_PORT": l.port["main"], "POSTGRES_USER": "kuso", "POSTGRES_PASSWORD": "main-pw", "POSTGRES_DB": "kuso"})
	l.secret(kc, "shop-ns", "shop-main-backup-key", map[string]string{"key": l.key("main")})
	if _, err := kc.CreateKusoProject(ctx, "kuso", &kube.KusoProject{ObjectMeta: metav1.ObjectMeta{Name: "shop"}, Spec: kube.KusoProjectSpec{Namespace: "shop-ns", BaseDomain: "example.test"}}); err != nil {
		t.Fatal(err)
	}
	addon := func(ns, name string, spec kube.KusoAddonSpec) {
		t.Helper()
		if _, err := kc.CreateKusoAddon(ctx, ns, &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{kube.LabelProject: spec.Project}}, Spec: spec}); err != nil {
			t.Fatal(err)
		}
	}
	addon("kuso", "kuso-instance-pg", kube.KusoAddonSpec{Project: "kuso-instance", Kind: "postgres", Version: "16", Backup: &kube.KusoBackup{Schedule: "0 3 * * *"}})
	addon("shop-ns", "shop-main", kube.KusoAddonSpec{Project: "shop", Kind: "postgres", Version: "16"})
	addon("shop-ns", "shop-copy", kube.KusoAddonSpec{Project: "shop", Kind: "postgres", Version: "16",
		RestoreFrom: &kube.KusoAddonRestoreFrom{ID: "r", SourceAddon: "shop-main", Prefix: "p", Generation: "20260101T000000Z-1", Base: "20260101T000000Z", TargetTime: "2026-01-01T00:00:00Z", Image: "i", KeySecret: "k", S3Secret: "s", Finished: true}})
	svc := addons.New(kc, "kuso")
	svc.NSResolver = kube.NewProjectNamespaceResolver(kc, "kuso")
	if _, err := svc.Add(ctx, "shop", addons.CreateAddonRequest{Name: "db", Kind: "postgres", UseInstanceAddon: "pg"}); err != nil {
		t.Fatalf("instance addon: %v", err)
	}
	tenant := l.conn(kc, "shop-ns", "shop-db-conn")
	l.sql(tenant, `CREATE TABLE orders (id int primary key, v text); INSERT INTO orders VALUES (1,'one'),(2,'two')`)
	main := l.dsn("main", "kuso", "main-pw", "kuso")
	l.sql(main, `CREATE TABLE users (id int primary key); INSERT INTO users SELECT generate_series(1,5)`)

	script := l.backupScript()
	l.backup(script, "instance", "instance-pw", "kuso-instance", "kuso-instance-pg", l.key("instance"))
	l.backup(script, "main", "main-pw", "shop", "shop-main", l.key("main"))
	// Ownership forgives two minutes of clock skew; put the dumps where only
	// the old cluster's addons can claim them.
	l.backdate(110 * time.Second)

	arch, err := clusterstate.Collect(ctx, kc, "kuso")
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := clusterstate.Seal(arch, "escrowed-key")
	if err != nil {
		t.Fatal(err)
	}

	// --- everything but the bucket is lost
	for _, c := range []string{"old", "instance", "main"} {
		l.docker("rm", "-fv", l.id+"-"+c)
	}
	time.Sleep(15 * time.Second)

	// --- the new one
	kc = l.startCluster("new")
	if arch, err = clusterstate.Open(bytes.NewReader(sealed), "escrowed-key"); err != nil {
		t.Fatal(err)
	}
	for _, dry := range []bool{true, false} {
		rep, err := clusterstate.Restore(ctx, kc, "kuso", arch, clusterstate.Options{DryRun: dry})
		if err != nil || len(rep.Failed) != 0 {
			t.Fatalf("state restore (dry run %t): %v %+v", dry, err, rep)
		}
	}
	// What the operator would do: empty databases with the old passwords.
	l.startPG("instance", l.conn(kc, "kuso", "kuso-instance-pg-conn").password)
	l.startPG("main", l.conn(kc, "shop-ns", "shop-main-conn").password)
	svc = addons.New(kc, "kuso")
	svc.NSResolver = kube.NewProjectNamespaceResolver(kc, "kuso")
	rctx, stop := context.WithCancel(ctx)
	defer stop()
	go svc.RunCredentialRecovery(rctx, slog.New(slog.DiscardHandler))
	l.eventually("the tenant's role and database", func() bool {
		_, err := kc.Clientset.CoreV1().Secrets("shop-ns").Get(ctx, "shop-db-credential-change", metav1.GetOptions{})
		return apierrors.IsNotFound(err)
	})
	if got := l.conn(kc, "shop-ns", "shop-db-conn"); got != tenant {
		t.Errorf("the tenant's credentials changed: %+v, want %+v", got, tenant)
	}
	if c, err := kc.GetKusoAddon(ctx, "shop-ns", "shop-copy"); err != nil || c.Spec.RestoreFrom != nil || c.AutoMounts() {
		t.Errorf("the old point-in-time restore would run again: %+v %v", c, err)
	}

	h := &handlers.BackupsHandler{Kube: kc, Addons: svc, Namespace: "kuso", Logger: slog.New(slog.DiscardHandler)}
	api := chi.NewRouter()
	h.Mount(api)
	call := func(method, path string, body, out any) {
		t.Helper()
		raw, _ := json.Marshal(body)
		actx := auth.WithClaimsForTest(ctx, &auth.Claims{UserID: "root", Permissions: []string{string(auth.PermSettingsAdmin)}})
		rec := httptest.NewRecorder()
		api.ServeHTTP(rec, httptest.NewRequest(method, "/api/projects/shop/addons/"+path, bytes.NewReader(raw)).WithContext(actx))
		if rec.Code >= 300 {
			t.Fatalf("%s %s: %d %s", method, path, rec.Code, rec.Body)
		}
		if err := json.Unmarshal(rec.Body.Bytes(), out); err != nil {
			t.Fatalf("%s: %v %s", path, err, rec.Body)
		}
	}
	for _, name := range []string{"db", "main"} {
		var dumps []struct{ Key string }
		call(http.MethodGet, name+"/backups", nil, &dumps)
		if len(dumps) != 1 {
			t.Fatalf("%s lists %v, want its one dump from the old cluster", name, dumps)
		}
		var started struct{ Job string }
		call(http.MethodPost, name+"/backups/restore", map[string]any{"key": dumps[0].Key, "confirm": name, "skipSnapshot": true}, &started)
		l.runJob(kc, "shop-ns", started.Job, map[string]string{"db": "instance", "main": "main"}[name])
	}
	if got := l.sql(tenant, `SELECT string_agg(id||v, ',' ORDER BY id) FROM orders`); got != "1one,2two" {
		t.Errorf("instance-shared database after recovery = %q", got)
	}
	if got := l.sql(main, `SELECT count(*)::text FROM users`); got != "5" {
		t.Errorf("addon after recovery = %q rows", got)
	}
}

type rehearsal struct {
	t     *testing.T
	id    string
	ip    string
	s3URL string
	s3pw  string
	image string
	port  map[string]string
	keys  map[string]string
}

func newRehearsal(t *testing.T) *rehearsal {
	docker, err := exec.LookPath("docker")
	if err != nil {
		t.Fatal("KUSO_TEST_DOCKER is set but docker is not on PATH")
	}
	for _, img := range []string{rehearsalK3s, rehearsalPG, rehearsalMinio, rehearsalMC} {
		if exec.Command(docker, "image", "inspect", img).Run() != nil {
			if out, err := exec.Command(docker, "pull", "-q", img).CombinedOutput(); err != nil {
				t.Fatalf("pull %s: %v\n%s", img, err, out)
			}
		}
	}
	l := &rehearsal{t: t, id: fmt.Sprintf("kuso-dr-%d", mrand.Int64()), image: testsh.BackupImage(t, docker), port: map[string]string{}, keys: map[string]string{}}
	l.s3pw = l.random()
	// Not loopback: kuso refuses to talk to a bucket there.
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok && n.IP.To4() != nil && n.IP.IsPrivate() {
			l.ip = n.IP.String()
			break
		}
	}
	if l.ip == "" {
		t.Skip("no private IPv4 address to serve the bucket on")
	}
	l.docker("network", "create", l.id)
	t.Cleanup(func() {
		out, _ := exec.Command(docker, "ps", "-aq", "--filter", "name="+l.id).Output()
		for _, c := range strings.Fields(string(out)) {
			_ = exec.Command(docker, "rm", "-fv", c).Run()
		}
		_ = exec.Command(docker, "network", "rm", l.id).Run()
	})
	s3 := l.freePort()
	l.s3URL = "http://" + l.ip + ":" + s3
	l.docker("run", "-d", "--name", l.id+"-s3", "--network", l.id, "-p", l.ip+":"+s3+":9000", "-e", "MINIO_ROOT_USER=rootuser", "-e", "MINIO_ROOT_PASSWORD="+l.s3pw, rehearsalMinio, "server", "/data")
	l.mc("mc mb s3/backups")
	return l
}

func (l *rehearsal) random() string {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		l.t.Fatal(err)
	}
	return hex.EncodeToString(b)
}

func (l *rehearsal) key(name string) string {
	if l.keys[name] == "" {
		l.keys[name] = l.random() + l.random()
	}
	return l.keys[name]
}

func (l *rehearsal) docker(args ...string) string {
	l.t.Helper()
	out, err := exec.Command("docker", args...).CombinedOutput()
	if err != nil {
		l.t.Fatalf("docker %s: %v\n%s", args[0], err, out)
	}
	return string(out)
}

func (l *rehearsal) freePort() string {
	l.t.Helper()
	ln, err := net.Listen("tcp", l.ip+":0")
	if err != nil {
		l.t.Fatal(err)
	}
	defer ln.Close()
	_, p, _ := net.SplitHostPort(ln.Addr().String())
	return p
}

func (l *rehearsal) eventually(what string, ok func() bool) {
	l.t.Helper()
	for deadline := time.Now().Add(2 * time.Minute); !ok(); time.Sleep(time.Second) {
		if time.Now().After(deadline) {
			l.t.Fatalf("timed out waiting for %s", what)
		}
	}
}

func (l *rehearsal) mc(sh string) string {
	l.t.Helper()
	return l.docker("run", "--rm", "--network", l.id, "-e", "HOME=/tmp", "--entrypoint", "sh", rehearsalMC, "-c",
		"for i in $(seq 1 60); do mc alias set s3 http://"+l.id+"-s3:9000 rootuser "+l.s3pw+" >/dev/null 2>&1 && break; sleep 1; done; set -e\n"+sh)
}

// startPG starts an empty server at the address its name has always had.
func (l *rehearsal) startPG(name, password string) {
	l.t.Helper()
	if l.port[name] == "" {
		l.port[name] = l.freePort()
	}
	l.docker("run", "-d", "--name", l.id+"-"+name, "--network", l.id, "-p", l.ip+":"+l.port[name]+":5432",
		"-e", "POSTGRES_USER=kuso", "-e", "POSTGRES_PASSWORD="+password, rehearsalPG)
	l.eventually(name+" postgres", func() bool {
		db, err := sql.Open("postgres", l.dsn(name, "kuso", password, "postgres").String())
		if err != nil {
			return false
		}
		defer db.Close()
		return db.Ping() == nil
	})
}

// pgConn is one database's credentials.
type pgConn struct{ host, port, user, password, db string }

func (c pgConn) String() string {
	return (&url.URL{Scheme: "postgres", User: url.UserPassword(c.user, c.password), Host: c.host + ":" + c.port, Path: "/" + c.db, RawQuery: "sslmode=disable"}).String()
}

func (l *rehearsal) dsn(name, user, password, db string) pgConn {
	return pgConn{l.ip, l.port[name], user, password, db}
}

func (l *rehearsal) conn(kc *kube.Client, ns, name string) pgConn {
	l.t.Helper()
	s, err := kc.Clientset.CoreV1().Secrets(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		l.t.Fatal(err)
	}
	g := func(k string) string { return string(s.Data["POSTGRES_"+k]) }
	return pgConn{g("HOST"), g("PORT"), g("USER"), g("PASSWORD"), g("DB")}
}

func (l *rehearsal) sql(c pgConn, q string) string {
	l.t.Helper()
	db, err := sql.Open("postgres", c.String())
	if err != nil {
		l.t.Fatal(err)
	}
	defer db.Close()
	if !strings.HasPrefix(q, "SELECT") {
		if _, err := db.Exec(q); err != nil {
			l.t.Fatalf("%s: %v", q, err)
		}
		return ""
	}
	var out sql.NullString
	if err := db.QueryRow(q).Scan(&out); err != nil {
		l.t.Fatalf("%s: %v", q, err)
	}
	return out.String
}

// startCluster is an API server with its controllers and the CRDs.
func (l *rehearsal) startCluster(name string) *kube.Client {
	l.t.Helper()
	c := l.id + "-" + name
	l.docker("run", "-d", "--name", c, "--tmpfs", "/run", "-p", "127.0.0.1::6443", rehearsalK3s, "server", "--disable-agent",
		"--disable=traefik,servicelb,metrics-server,coredns,local-storage", "--disable-helm-controller", "--disable-network-policy",
		"--disable-cloud-controller", "--tls-san=127.0.0.1")
	l.eventually("the "+name+" API server", func() bool {
		return exec.Command("docker", "exec", c, "kubectl", "get", "ns", "default").Run() == nil
	})
	root := l.root()
	l.docker("cp", filepath.Join(root, "operator", "config", "crd", "bases"), c+":/crds")
	l.docker("exec", c, "kubectl", "apply", "-f", "/crds")
	l.docker("exec", c, "kubectl", "wait", "--for=condition=Established", "crd", "--all", "--timeout=60s")
	l.docker("exec", c, "kubectl", "create", "namespace", "kuso")
	addr := strings.TrimSpace(l.docker("port", c, "6443/tcp"))
	raw := strings.ReplaceAll(l.docker("exec", c, "cat", "/etc/rancher/k3s/k3s.yaml"), "127.0.0.1:6443", addr)
	cfg, err := clientcmd.RESTConfigFromKubeConfig([]byte(raw))
	if err != nil {
		l.t.Fatal(err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		l.t.Fatal(err)
	}
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		l.t.Fatal(err)
	}
	return &kube.Client{Clientset: cs, Dynamic: dyn, Config: cfg}
}

func (l *rehearsal) root() string {
	l.t.Helper()
	root, err := filepath.Abs("../../..")
	if err != nil {
		l.t.Fatal(err)
	}
	return root
}

func (l *rehearsal) secret(kc *kube.Client, ns, name string, data map[string]string) {
	l.t.Helper()
	if _, err := kc.Clientset.CoreV1().Secrets(ns).Create(context.Background(), &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, StringData: data}, metav1.CreateOptions{}); err != nil {
		l.t.Fatal(err)
	}
}

// backupScript is the postgres backup CronJob's, as the chart renders it.
func (l *rehearsal) backupScript() string {
	l.t.Helper()
	helm, err := exec.LookPath("helm")
	if err != nil {
		l.t.Skip("helm not found on PATH")
	}
	out, err := exec.Command(helm, "template", "x", filepath.Join(l.root(), "operator", "helm-charts", "kusoaddon"),
		"--set", "project=p,name=x,kind=postgres", "--set", "backup.schedule=0 3 * * *").CombinedOutput()
	if err != nil {
		l.t.Fatalf("helm template: %v\n%s", err, out)
	}
	for _, doc := range strings.Split(string(out), "\n---\n") {
		var cj struct {
			Kind string
			Spec struct {
				JobTemplate struct {
					Spec struct {
						Template struct {
							Spec struct{ Containers []struct{ Args []string } }
						}
					}
				} `yaml:"jobTemplate"`
			}
		}
		if yaml.Unmarshal([]byte(doc), &cj) == nil && cj.Kind == "CronJob" {
			return cj.Spec.JobTemplate.Spec.Template.Spec.Containers[0].Args[0]
		}
	}
	l.t.Fatal("no backup CronJob rendered")
	return ""
}

func (l *rehearsal) backup(script, db, password, project, addon, key string) {
	l.t.Helper()
	args := []string{"run", "--rm", "--network", l.id, "--entrypoint", "sh"}
	for _, e := range []string{"PROJECT=" + project, "ADDON=" + addon, "POSTGRES_HOST=" + l.id + "-" + db, "POSTGRES_USER=kuso", "POSTGRES_DB=kuso", "POSTGRES_PASSWORD=" + password,
		"RETENTION_DAYS=14", "BUCKET=backups", "S3_ENDPOINT=http://" + l.id + "-s3:9000", "AWS_ACCESS_KEY_ID=rootuser", "AWS_SECRET_ACCESS_KEY=" + l.s3pw, "AWS_DEFAULT_REGION=us-east-1", "BACKUP_ENCRYPTION_KEY=" + key} {
		args = append(args, "-e", e)
	}
	l.docker(append(args, l.image, "-c", script)...)
}

var stampRe = regexp.MustCompile(`\d{8}T\d{6}Z`)

func (l *rehearsal) backdate(by time.Duration) {
	l.t.Helper()
	var sh strings.Builder
	for _, key := range strings.Fields(l.mc("mc find s3/backups --name '2*'")) {
		moved := stampRe.ReplaceAllStringFunc(key, func(s string) string {
			at, err := time.Parse("20060102T150405Z", s)
			if err != nil {
				l.t.Fatal(err)
			}
			return at.Add(-by).Format("20060102T150405Z")
		})
		fmt.Fprintf(&sh, "mc mv -q %s %s >/dev/null\n", key, moved)
	}
	if sh.Len() == 0 {
		l.t.Fatal("no dumps in the bucket")
	}
	l.mc(sh.String())
}

// runJob does the kubelet's part: the Job's container, its env resolved from
// the cluster's Secrets.
func (l *rehearsal) runJob(kc *kube.Client, ns, name, pg string) {
	l.t.Helper()
	ctx := context.Background()
	j, err := kc.Clientset.BatchV1().Jobs(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		l.t.Fatal(err)
	}
	c := container(l.t, j)
	// A container may not reach this machine's own address.
	inside := strings.NewReplacer(l.s3URL, "http://"+l.id+"-s3:9000", l.ip, l.id+"-"+pg)
	args := []string{"run", "--rm", "--network", l.id, "--entrypoint", c.Command[0]}
	for _, e := range c.Env {
		v := e.Value
		if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil {
			ref := e.ValueFrom.SecretKeyRef
			s, err := kc.Clientset.CoreV1().Secrets(ns).Get(ctx, ref.Name, metav1.GetOptions{})
			if err != nil && (ref.Optional == nil || !*ref.Optional) {
				l.t.Fatalf("%s needs Secret %s: %v", name, ref.Name, err)
			}
			if err != nil || s.Data[ref.Key] == nil {
				continue
			}
			v = string(s.Data[ref.Key])
		}
		args = append(args, "-e", e.Name+"="+inside.Replace(v))
	}
	out, err := exec.Command("docker", append(append(append(args, l.image), c.Command[1:]...), c.Args...)...).CombinedOutput()
	if err != nil {
		l.t.Fatalf("restore job %s: %v\n%s", name, err, out)
	}
}

func container(t *testing.T, j *batchv1.Job) corev1.Container {
	t.Helper()
	if n := len(j.Spec.Template.Spec.InitContainers); n != 0 {
		t.Fatalf("unexpected init containers: %d", n)
	}
	return j.Spec.Template.Spec.Containers[0]
}
