package addons

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"
)

type rotateBox struct {
	t    *testing.T
	name string
	s    *Service
}

func newRotateBox(t *testing.T, kind string, secrets map[string]map[string]string, run ...string) *rotateBox {
	t.Helper()
	if os.Getenv("KUSO_TEST_DOCKER") != "1" {
		t.Skip("set KUSO_TEST_DOCKER=1")
	}
	b := &rotateBox{t: t, name: fmt.Sprintf("kuso-rotate-%d", rand.Int64())}
	b.start(b.name, run...)
	b.s = fakeService(t, seedProj("alpha"), seedAddon("alpha", "db", kind))
	cs := kubefake.NewClientset(&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-0", Namespace: "kuso"}})
	for name, data := range secrets {
		sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso"}, Data: map[string][]byte{}}
		for k, v := range data {
			sec.Data[k] = []byte(v)
		}
		if err := cs.Tracker().Add(sec); err != nil {
			t.Fatal(err)
		}
	}
	b.s.Kube.Clientset = cs
	b.s.execStdinFn = func(_ context.Context, _, _, _ string, argv []string, stdin string) (string, string, error) {
		noSecretsInArgv(t, cs, argv)
		var out, stderr bytes.Buffer
		cmd := exec.Command("docker", append([]string{"exec", "-i", b.name}, argv...)...)
		cmd.Stdin, cmd.Stdout, cmd.Stderr = strings.NewReader(stdin), &out, &stderr
		err := cmd.Run()
		return out.String(), stderr.String(), err
	}
	return b
}

func (b *rotateBox) start(name string, run ...string) {
	b.t.Helper()
	b.t.Cleanup(func() { _ = exec.Command("docker", "rm", "-fv", name).Run() })
	if out, err := exec.Command("docker", append([]string{"run", "-d", "--name", name}, run...)...).CombinedOutput(); err != nil {
		b.t.Fatalf("docker run: %v\n%s", err, out)
	}
}

// login signs in with pw. script gets the user and the password.
func (b *rotateBox) login(script, user, pw string) error {
	out, err := exec.Command("docker", "exec", b.name, "sh", "-c", script, "sh", user, pw).CombinedOutput()
	if err != nil {
		return fmt.Errorf("%w: %s", err, out)
	}
	return nil
}

func (b *rotateBox) eventually(what string, fn func() error) {
	b.t.Helper()
	var err error
	for range 180 {
		if err = fn(); err == nil {
			return
		}
		time.Sleep(500 * time.Millisecond)
	}
	b.t.Fatalf("%s: %v", what, err)
}

func (b *rotateBox) wantSwitched(script, user, oldPw, newPw string) {
	b.t.Helper()
	if err := b.login(script, user, newPw); err != nil {
		b.t.Errorf("%s: the new password is refused: %v", user, err)
	}
	if b.login(script, user, oldPw) == nil {
		b.t.Errorf("%s: the old password still works", user)
	}
}

const awkwardPassword = `n'w"; \x $(id) %s`

func TestRotateRabbitMQ_Docker(t *testing.T) {
	t.Parallel()
	const login = `rabbitmqctl authenticate_user "$1" "$2"`
	for _, image := range []string{"rabbitmq:3-management-alpine", "rabbitmq:4-management-alpine"} {
		t.Run(image, func(t *testing.T) {
			t.Parallel()
			b := newRotateBox(t, "rabbitmq", nil, "-e", "RABBITMQ_DEFAULT_USER=kuso", "-e", "RABBITMQ_DEFAULT_PASS=old-password", image)
			// Before it is up, a command here would create the server's cookie as root.
			b.eventually("start", func() error {
				out, err := exec.Command("docker", "logs", b.name).CombinedOutput()
				if err == nil && !bytes.Contains(out, []byte("Server startup complete")) {
					return fmt.Errorf("not up: %.200s", out)
				}
				return err
			})
			a, err := b.s.GetOwned(t.Context(), "alpha", "db")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := b.s.setDBPassword(t.Context(), "kuso", a, "kuso", awkwardPassword); err != nil {
				t.Fatal(err)
			}
			b.wantSwitched(login, "kuso", "old-password", awkwardPassword)
		})
	}
}

func TestRotateMySQL_Docker(t *testing.T) {
	t.Parallel()
	const login = `MYSQL_PWD="$2" mysql -h 127.0.0.1 -u "$1" -e 'SELECT 1'`
	for _, legacy := range []bool{false, true} {
		t.Run(fmt.Sprintf("legacy=%t", legacy), func(t *testing.T) {
			t.Parallel()
			secrets, root := map[string]map[string]string{"alpha-db-admin": {"ADMIN_PASSWORD": "root-password"}}, "root-password"
			if legacy {
				secrets, root = nil, "old-password"
			}
			b := newRotateBox(t, "mysql", secrets, "-e", "MYSQL_ROOT_PASSWORD="+root, "-e", "MYSQL_USER=kuso", "-e", "MYSQL_PASSWORD=old-password", "-e", "MYSQL_DATABASE=shop", "mysql:8.4")
			b.eventually("start", func() error { return b.login(login, "kuso", "old-password") })
			a, err := b.s.GetOwned(t.Context(), "alpha", "db")
			if err != nil {
				t.Fatal(err)
			}
			// The first login it tries is a wrong one.
			if _, err := b.s.setDBPassword(t.Context(), "kuso", a, "kuso", awkwardPassword, "wrong", "old-password"); err != nil {
				t.Fatal(err)
			}
			b.wantSwitched(login, "kuso", "old-password", awkwardPassword)
			if legacy {
				b.wantSwitched(login, "root", "old-password", awkwardPassword)
			} else if err := b.login(login, "root", "root-password"); err != nil {
				t.Errorf("root was changed: %v", err)
			}
		})
	}
}

// Direct and through the pooler the chart configures, which signs in to the
// database with the plaintext from the conn Secret.
func TestRotatePostgres_Docker(t *testing.T) {
	t.Parallel()
	const direct = `PGPASSWORD="$2" psql -h "$(hostname -i)" -U "$1" -d shop -c 'SELECT 1'`
	const pooled = `PGPASSWORD="$2" psql -h 127.0.0.1 -p 6432 -U "$1" -d shop -c 'SELECT 1'`
	for _, tc := range []struct {
		image, stored string
	}{{"postgres:16-alpine", "scram-sha-256"}, {"postgres:18", "scram-sha-256"}, {"postgres:16-alpine", "md5"}} {
		t.Run(tc.image+" "+tc.stored, func(t *testing.T) {
			t.Parallel()
			b := newRotateBox(t, "postgres", nil, "-e", "POSTGRES_USER=kuso", "-e", "POSTGRES_PASSWORD=old-password", "-e", "POSTGRES_DB=shop",
				"-e", "POSTGRES_HOST_AUTH_METHOD="+tc.stored, tc.image, "-c", "password_encryption="+tc.stored, "-c", "log_statement=all")
			b.eventually("start", func() error { return b.login(direct, "kuso", "old-password") })
			// The image makes the first password a SCRAM one either way.
			if out, err := exec.Command("docker", "exec", b.name, "psql", "-U", "kuso", "-d", "shop", "-c", "SET log_statement = 'none'", "-c", "ALTER ROLE kuso PASSWORD 'old-password'").CombinedOutput(); err != nil {
				t.Fatalf("%v: %s", err, out)
			}
			if err := b.login(direct, "kuso", "old-password"); err != nil {
				t.Fatal(err)
			}
			ctx := t.Context()
			if err := b.s.alterPostgresPassword(ctx, "kuso", "alpha-db", "kuso", awkwardPassword); err != nil {
				t.Fatal(err)
			}
			b.wantSwitched(direct, "kuso", "old-password", awkwardPassword)
			stored, err := exec.Command("docker", "exec", b.name, "psql", "-U", "kuso", "-d", "shop", "-tAc", `SELECT rolpassword LIKE 'md5%' FROM pg_authid WHERE rolname = 'kuso'`).Output()
			if want := map[bool]string{true: "t", false: "f"}[tc.stored == "md5"]; err != nil || strings.TrimSpace(string(stored)) != want {
				t.Errorf("stored as md5 = %s, want %s (%v)", stored, want, err)
			}

			ip, err := exec.Command("docker", "exec", b.name, "hostname", "-i").Output()
			if err != nil {
				t.Fatal(err)
			}
			b.start(b.name+"-pooler", "--network", "container:"+b.name, "--entrypoint", "sh", "edoburu/pgbouncer:v1.26.2-p0", "-c", `umask 077
printf '"kuso" "%s"\n' "$(printf %s "$1" | sed 's/"/""/g')" > /tmp/users
printf '[databases]\n* = host=%s port=5432\n[pgbouncer]\nlisten_addr = 0.0.0.0\nlisten_port = 6432\nauth_type = scram-sha-256\nauth_file = /tmp/users\npool_mode = transaction\n' "$2" > /tmp/ini
exec pgbouncer /tmp/ini`, "sh", awkwardPassword, strings.TrimSpace(string(ip)))
			b.eventually("through the pooler", func() error { return b.login(pooled, "kuso", awkwardPassword) })
			if b.login(pooled, "kuso", "old-password") == nil {
				t.Error("the pooler takes the old password")
			}

			for role, ensure := range map[string]func(context.Context, string, string, string, string, string) error{
				BrowserRole: b.s.EnsureBrowserRole, ReaderRole: b.s.EnsureReaderRole,
			} {
				// Unique, because provisioned roles are remembered per password.
				first, second := "first-password"+b.name, awkwardPassword+b.name
				for _, pw := range []string{first, second} {
					if err := ensure(ctx, "kuso", "alpha-db", "kuso", pw, "shop"); err != nil {
						t.Fatal(err)
					}
				}
				b.wantSwitched(direct, role, first, second)
			}
			logs, err := exec.Command("docker", "logs", b.name).CombinedOutput()
			if err != nil || !bytes.Contains(logs, []byte("ALTER ROLE")) || bytes.Contains(logs, []byte("$(id)")) || bytes.Contains(logs, []byte("first-password")) {
				t.Errorf("statement log: %v, or it holds a password", err)
			}
		})
	}
}

func TestRedisRole_Docker(t *testing.T) {
	t.Parallel()
	b := newRotateBox(t, "redis", nil, "-e", "REDIS_PASSWORD=pw", "redis:7-alpine", "sh", "-c", `exec redis-server --requirepass "$REDIS_PASSWORD"`)
	b.eventually("role", func() error {
		out, err := exec.Command("docker", "exec", b.name, "sh", "-c", redisRoleShell).CombinedOutput()
		if err == nil && strings.TrimSpace(string(out)) != "master" {
			return fmt.Errorf("role %q", out)
		}
		return err
	})
}
