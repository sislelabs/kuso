package addons

import (
	"context"
	"encoding/base64"
	"errors"
	"log/slog"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"
	"k8s.io/client-go/util/exec"

	"kuso/server/internal/kube"
)

// rotationFixture is an addon whose database is a map of user to password,
// driven through the same exec argv the real one gets.
type rotationFixture struct {
	t        *testing.T
	s        *Service
	cs       *kubefake.Clientset
	kind     string
	db       map[string]string
	beforeDB func() error
	afterDB  func() error
}

func newRotationFixture(t *testing.T, kind string, admin bool) *rotationFixture {
	t.Helper()
	connWriteBackoff = time.Millisecond
	f := &rotationFixture{t: t, kind: kind, db: map[string]string{"kuso": "old", "root": "old"}}
	f.s = fakeService(t, seedProj("alpha"), seedAddon("alpha", "db", kind))
	data := map[string][]byte{
		"POSTGRES_USER": []byte("kuso"), "POSTGRES_PASSWORD": []byte("old"),
		"DATABASE_URL": []byte("postgres://kuso:old@db:5432/app"),
	}
	if kind == "mysql" {
		data = map[string][]byte{
			"MYSQL_USER": []byte("kuso"), "MYSQL_PASSWORD": []byte("old"),
			"MYSQL_URL": []byte("mysql://kuso:old@db:3306/app"),
		}
	}
	objs := []runtime.Object{
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-conn", Namespace: "kuso"}, Data: data},
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-0", Namespace: "kuso"}},
	}
	if admin {
		f.db["root"] = "rootpw"
		objs = append(objs, &corev1.Secret{
			ObjectMeta: metav1.ObjectMeta{Name: "alpha-db-admin", Namespace: "kuso"},
			Data:       map[string][]byte{"ADMIN_PASSWORD": []byte("rootpw")},
		})
	}
	f.cs = kubefake.NewSimpleClientset(objs...)
	f.s.Kube.Clientset = f.cs
	f.s.execFn = func(_ context.Context, _, _, _ string, argv []string) (string, string, error) {
		if f.beforeDB != nil {
			if err := f.beforeDB(); err != nil {
				return "", "boom", err
			}
		}
		stdin := argv[len(argv)-1]
		if kind == "mysql" {
			pw, stmt, _ := strings.Cut(stdin, "\n")
			user := argv[4]
			if f.db[user] != pw {
				return "", "ERROR 1045 (28000): Access denied", exitErr()
			}
			_, lit, _ := strings.Cut(stmt, "IDENTIFIED BY '")
			lit, _, _ = strings.Cut(lit, "'")
			f.db["kuso"] = lit
			if strings.Contains(stmt, "'root'@") {
				f.db["root"] = lit
			}
		} else {
			_, lit, ok := strings.Cut(stdin, "PASSWORD '")
			if !ok {
				return "scram", "", nil
			}
			lit, _, _ = strings.Cut(lit, "'")
			f.db["kuso"] = f.passwordOf(lit)
		}
		if f.afterDB != nil {
			if err := f.afterDB(); err != nil {
				return "", "", err
			}
		}
		return "", "", nil
	}
	f.s.execStdinFn = func(ctx context.Context, ns, pod, c string, argv []string, stdin string) (string, string, error) {
		noSecretsInArgv(t, f.cs, argv)
		return f.s.execFn(ctx, ns, pod, c, append(slices.Clone(argv), stdin))
	}
	return f
}

// passwordOf finds the password in the cluster's Secrets that verifier is of.
func (f *rotationFixture) passwordOf(verifier string) string {
	f.t.Helper()
	for _, v := range secretValues(f.t, f.cs) {
		if setsPassword("PASSWORD '"+verifier+"'", v) {
			return v
		}
	}
	f.t.Errorf("sent %q, which is no verifier of a password in the cluster", verifier)
	return ""
}

// setsPassword reports SQL that gives a role a SCRAM verifier of pw.
func setsPassword(sql, pw string) bool {
	for _, m := range regexp.MustCompile(`'(SCRAM-SHA-256\$4096:([^$]+)\$[^']+)'`).FindAllStringSubmatch(sql, -1) {
		salt, err := base64.StdEncoding.DecodeString(m[2])
		if err != nil {
			continue
		}
		if v, err := scramVerifierWith(pw, salt); err == nil && v == m[1] {
			return true
		}
	}
	return false
}

func exitErr() error { return exec.CodeExitError{Err: errors.New("exit 1"), Code: 1} }

func (f *rotationFixture) secret(name string) *corev1.Secret {
	sec, err := f.cs.CoreV1().Secrets("kuso").Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return sec
}

func (f *rotationFixture) connPw() string {
	return string(f.secret("alpha-db-conn").Data[dbPasswordKeys[f.kind].pass])
}

func (f *rotationFixture) hasRecord() bool { return f.secret("alpha-db-credential-change") != nil }

func (f *rotationFixture) recover() {
	f.t.Helper()
	if err := f.s.recoverCredentialChanges(context.Background(), slog.New(slog.DiscardHandler)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *rotationFixture) wantAgree(changed bool) {
	f.t.Helper()
	if f.connPw() != f.db["kuso"] {
		f.t.Errorf("conn secret %q, database %q", f.connPw(), f.db["kuso"])
	}
	if (f.connPw() != "old") != changed {
		f.t.Errorf("password changed = %v, want %v", f.connPw() != "old", changed)
	}
	if f.hasRecord() {
		f.t.Error("change record left behind")
	}
}

func eachDB(t *testing.T, fn func(t *testing.T, f *rotationFixture)) {
	for _, tc := range []struct {
		name, kind string
		admin      bool
	}{{"postgres", "postgres", false}, {"mysql", "mysql", true}, {"mysql legacy root", "mysql", false}} {
		t.Run(tc.name, func(t *testing.T) { fn(t, newRotationFixture(t, tc.kind, tc.admin)) })
	}
}

// onConnUpdate makes the next writes of the conn Secret fail with err().
func (f *rotationFixture) onConnUpdate(err func() error) {
	f.cs.PrependReactor("update", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.UpdateAction).GetObject().(*corev1.Secret).Name == "alpha-db-conn" {
			if e := err(); e != nil {
				return true, nil, e
			}
		}
		return false, nil, nil
	})
}

// CON-1: the client going away between ALTER and the Secret write.
func TestRotate_SurvivesClientDisconnect(t *testing.T) {
	eachDB(t, func(t *testing.T, f *rotationFixture) {
		ctx, cancel := context.WithCancel(context.Background())
		var seen error
		inner := f.s.execFn
		f.s.execFn = func(ctx context.Context, ns, pod, c string, argv []string) (string, string, error) {
			cancel()
			seen = ctx.Err()
			return inner(ctx, ns, pod, c, argv)
		}
		if _, err := f.s.RotateDBPassword(ctx, "alpha", "db"); err != nil {
			t.Fatal(err)
		}
		if seen != nil {
			t.Errorf("exec ran on the request's context: %v", seen)
		}
		f.wantAgree(true)
		if f.kind == "mysql" && f.db["root"] != "rootpw" && f.db["root"] != f.db["kuso"] {
			t.Errorf("root left on %q", f.db["root"])
		}
	})
}

// CON-1: the server dies after ALTER. The next server finishes it, whichever
// entry point gets there first.
func TestRotate_InterruptedIsFinished(t *testing.T) {
	for name, finish := range map[string]func(f *rotationFixture) error{
		"recovery loop": func(f *rotationFixture) error { f.recover(); return nil },
		"repair-password": func(f *rotationFixture) error {
			return f.s.RepairPassword(context.Background(), "alpha", "db")
		},
		"rotate-password": func(f *rotationFixture) error {
			_, err := f.s.RotateDBPassword(context.Background(), "alpha", "db")
			return err
		},
	} {
		t.Run(name, func(t *testing.T) {
			eachDB(t, func(t *testing.T, f *rotationFixture) {
				down := errors.New("apiserver down")
				f.onConnUpdate(func() error { return down })
				if _, err := f.s.RotateDBPassword(context.Background(), "alpha", "db"); !errors.Is(err, ErrConflict) {
					t.Fatalf("err = %v", err)
				}
				if f.connPw() == f.db["kuso"] || !f.hasRecord() {
					t.Fatalf("fixture: conn %q db %q record %v", f.connPw(), f.db["kuso"], f.hasRecord())
				}
				down = nil
				if err := finish(f); err != nil {
					t.Fatal(err)
				}
				f.wantAgree(true)
			})
		})
	}
}

// An exec that breaks off leaves the database on an unknown side.
func TestRotate_ExecStreamLost(t *testing.T) {
	eachDB(t, func(t *testing.T, f *rotationFixture) {
		lost := errors.New("stream closed")
		f.afterDB = func() error { return lost }
		if _, err := f.s.RotateDBPassword(context.Background(), "alpha", "db"); !errors.Is(err, lost) {
			t.Fatalf("err = %v", err)
		}
		f.afterDB = nil
		f.recover()
		f.wantAgree(true)
	})
}

func TestRotate_RefusedAlterChangesNothing(t *testing.T) {
	eachDB(t, func(t *testing.T, f *rotationFixture) {
		refusals := 1
		if f.kind == "postgres" {
			refusals = 2 // the socket-path form and its fallback
		}
		f.beforeDB = func() error {
			if refusals--; refusals >= 0 {
				return exitErr()
			}
			return nil
		}
		if _, err := f.s.RotateDBPassword(context.Background(), "alpha", "db"); err == nil || !strings.Contains(err.Error(), "unchanged") {
			t.Fatalf("err = %v", err)
		}
		f.wantAgree(false)
	})
}

// CON-1: a second rotation, on this or another replica, while one runs.
func TestRotate_OneAtATime(t *testing.T) {
	eachDB(t, func(t *testing.T, f *rotationFixture) {
		var second, repair error
		other := &Service{Kube: f.s.Kube, Namespace: "kuso", execFn: f.s.execFn, execStdinFn: f.s.execStdinFn}
		f.afterDB = func() error {
			f.afterDB = nil
			_, second = other.RotateDBPassword(context.Background(), "alpha", "db")
			repair = other.RepairPassword(context.Background(), "alpha", "db")
			return other.recoverCredentialChanges(context.Background(), slog.New(slog.DiscardHandler))
		}
		if _, err := f.s.RotateDBPassword(context.Background(), "alpha", "db"); err != nil {
			t.Fatal(err)
		}
		if !errors.Is(second, ErrConflict) || !errors.Is(repair, ErrConflict) {
			t.Errorf("second = %v, repair = %v, want ErrConflict", second, repair)
		}
		f.wantAgree(true)
	})
}

// A lost write race on the conn Secret is re-read, not answered by setting an
// older password back.
func TestRotate_ConnWriteConflictRetries(t *testing.T) {
	eachDB(t, func(t *testing.T, f *rotationFixture) {
		conflicts := 2
		f.onConnUpdate(func() error {
			if conflicts--; conflicts >= 0 {
				return apierrors.NewConflict(schema.GroupResource{Resource: "secrets"}, "alpha-db-conn", errors.New("stale"))
			}
			return nil
		})
		if _, err := f.s.RotateDBPassword(context.Background(), "alpha", "db"); err != nil {
			t.Fatal(err)
		}
		f.wantAgree(true)
	})
}

// repair-password on mysql signs in as root when the Secret's password is dead.
func TestRepairPassword_MySQL(t *testing.T) {
	f := newRotationFixture(t, "mysql", true)
	f.db["kuso"] = "drifted"
	if err := f.s.RepairPassword(context.Background(), "alpha", "db"); err != nil {
		t.Fatal(err)
	}
	f.wantAgree(false)

	f = newRotationFixture(t, "mysql", false)
	f.db["kuso"], f.db["root"] = "drifted", "drifted"
	if err := f.s.RepairPassword(context.Background(), "alpha", "db"); err == nil {
		t.Error("repair claimed success with no way in")
	}
	if f.hasRecord() {
		t.Error("a failed repair left a record to be retried forever")
	}
}

func TestRotate_ErrorsRedactPasswords(t *testing.T) {
	f := newRotationFixture(t, "mysql", false)
	inner := f.s.execFn
	f.s.execFn = func(ctx context.Context, ns, pod, c string, argv []string) (string, string, error) {
		_, _, _ = inner(ctx, ns, pod, c, argv)
		return "", strings.Join(argv, " "), errors.New("lost")
	}
	_, err := f.s.RotateDBPassword(context.Background(), "alpha", "db")
	if err == nil || !f.hasRecord() {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), string(f.secret("alpha-db-credential-change").Data[credKeyNew])) {
		t.Errorf("new password in error: %v", err)
	}
}

// A record left by a deleted addon of the same name is not replayed.
func TestCredentialChange_StaleOwner(t *testing.T) {
	f := newRotationFixture(t, "postgres", false)
	ctx := context.Background()
	gone := &kube.KusoAddon{ObjectMeta: metav1.ObjectMeta{Name: "alpha-db", Namespace: "kuso", UID: "gone"}}
	ch, err := f.s.beginCredentialChange(ctx, "kuso", "alpha-db", credentialKindDB, gone, time.Minute, func() (map[string][]byte, error) {
		return map[string][]byte{credKeyNew: []byte("stale"), credKeyOld: []byte("old")}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ch.release(ctx)
	if err := f.s.RepairPassword(ctx, "alpha", "db"); err != nil {
		t.Fatal(err)
	}
	f.wantAgree(false)
}

// A server lost between writing MinIO's new root password and restarting it.
func TestRotateS3Root_InterruptedIsFinished(t *testing.T) {
	s3AdminPoll = time.Millisecond
	s, cs := rotateFixture(t, s3Secrets("APPAK", "APPSK", "ROOTAK", "ROOTSK"))
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go completeJobs(ctx, cs, false)
	ch, err := s.beginCredentialChange(ctx, "kuso", "alpha-files", credentialKindS3, nil, time.Minute, func() (map[string][]byte, error) {
		return map[string][]byte{
			credKeyAccessKey: []byte("APPAK"), credKeyNew: []byte("APPSK"), credKeyOldKey: []byte("OLDAK"),
			credKeyRotateRoot: []byte("true"), credKeyRoot: []byte("NEWROOT"),
		}, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	ch.release(ctx)
	if err := s.recoverCredentialChanges(ctx, slog.New(slog.DiscardHandler)); err != nil {
		t.Fatal(err)
	}
	root, _ := cs.CoreV1().Secrets("kuso").Get(ctx, "alpha-files-root", metav1.GetOptions{})
	sts, _ := cs.AppsV1().StatefulSets("kuso").Get(ctx, "alpha-files", metav1.GetOptions{})
	if string(root.Data["MINIO_ROOT_PASSWORD"]) != "NEWROOT" || sts.Spec.Template.Annotations[annS3RootRotatedAt] == "" {
		t.Errorf("root password %q, restarted at %q", root.Data["MINIO_ROOT_PASSWORD"], sts.Spec.Template.Annotations[annS3RootRotatedAt])
	}
	conn, _ := cs.CoreV1().Secrets("kuso").Get(ctx, "alpha-files-conn", metav1.GetOptions{})
	if string(conn.Data["S3_ACCESS_KEY_ID"]) != "APPAK" {
		t.Error("resume minted another app key")
	}
	if _, err := cs.CoreV1().Secrets("kuso").Get(ctx, "alpha-files-credential-change", metav1.GetOptions{}); !apierrors.IsNotFound(err) {
		t.Errorf("record left: %v", err)
	}
	// With the record gone, a late resume must not start a new rotation.
	if _, err := s.rotateS3Credentials(ctx, "alpha", "files", S3RotateOptions{}, true); !errors.Is(err, ErrNotFound) {
		t.Errorf("resume without a record: %v", err)
	}
}
