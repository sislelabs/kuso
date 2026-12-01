package projects

import (
	"context"

	"errors"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"

	"github.com/sislelabs/kuso/compose"

	"kuso/server/internal/kube"
)

func TestNormalizeFiles_Refusals(t *testing.T) {
	t.Parallel()
	big := strings.Repeat("x", maxFileContent+1)
	for name, f := range map[string][]kube.KusoFile{
		"relative":            {{Path: "etc/app.conf"}},
		"root":                {{Path: "/"}},
		"a directory":         {{Path: "/etc"}},
		"init":                {{Path: "/init"}},
		"dot dot":             {{Path: "/etc/app/../passwd"}},
		"trailing slash":      {{Path: "/etc/app/"}},
		"double slash":        {{Path: "/etc//app"}},
		"colon":               {{Path: "/etc/app:rw"}},
		"space":               {{Path: "/etc/my app"}},
		"expansion":           {{Path: "/etc/$(HOME)"}},
		"passwd":              {{Path: "/etc/passwd"}},
		"preload":             {{Path: "/etc/ld.so.preload"}},
		"proc":                {{Path: "/proc/self/environ"}},
		"bin":                 {{Path: "/bin/sh"}},
		"lib":                 {{Path: "/usr/lib/x/y.so"}},
		"service account":     {{Path: "/var/run/secrets/kubernetes.io/serviceaccount/token"}},
		"hosts":               {{Path: "/etc/hosts"}},
		"both":                {{Path: "/etc/app/a", Content: "x", SecretKey: "K"}},
		"secret path":         {{Path: "/etc/app/a", SecretKey: "other-secret/key"}},
		"secret name":         {{Path: "/etc/app/a", SecretKey: "beta-web-secrets"}},
		"mode":                {{Path: "/etc/app/a", Mode: "4755"}},
		"mode words":          {{Path: "/etc/app/a", Mode: "rwx"}},
		"too big":             {{Path: "/etc/app/a", Content: big}},
		"not text":            {{Path: "/etc/app/a", Content: "a\x00b"}},
		"invalid utf-8":       {{Path: "/etc/app/a", Content: "\xff\xfe"}},
		"twice":               {{Path: "/etc/app/a"}, {Path: "/etc/app/a"}},
		"one inside another":  {{Path: "/etc/app/a"}, {Path: "/etc/app/a/b"}},
		"too much altogether": {{Path: "/a/1", Content: big[1:]}, {Path: "/a/2", Content: big[1:]}, {Path: "/a/3", Content: big[1:]}, {Path: "/a/4", Content: big[1:]}, {Path: "/a/5", Content: "x"}},
	} {
		if _, err := NormalizeFiles(f); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: %v", name, err)
		}
	}
	many := make([]kube.KusoFile, maxFiles+1)
	for i := range many {
		many[i].Path = "/a/" + strings.Repeat("b", i+1)
	}
	if _, err := NormalizeFiles(many); !errors.Is(err, ErrInvalid) {
		t.Errorf("too many: %v", err)
	}
	got, err := NormalizeFiles([]kube.KusoFile{{Path: "/run/secrets/b", SecretKey: "B"}, {Path: "/etc/nginx/nginx.conf", Content: "x", Mode: "0755"}})
	if err != nil || len(got) != 2 || got[0].Path != "/etc/nginx/nginx.conf" {
		t.Errorf("%+v %v", got, err)
	}
}

// The compose importer can't import this package, so it has its own copy of
// the rule; a path it let through would fail the whole apply.
func TestComposeFilePathRuleAgrees(t *testing.T) {
	t.Parallel()
	paths := []string{"", "x", "/", "//", "/a", "/a/", "/a//b", "/a/../b", "/a b", "/a:b", "/etc/nginx/nginx.conf", "/app.conf", "/run/secrets/x", "/" + strings.Repeat("a", 254), "/" + strings.Repeat("a", 255)}
	for _, d := range append(slices.Clone(systemDirs), systemFiles...) {
		paths = append(paths, d, d+"/x", d+"x")
	}
	for _, p := range paths {
		if got, want := compose.FilePathAllowed(p), validateFilePath(p) == nil; got != want {
			t.Errorf("%q: compose allows it: %v, the server: %v", p, got, want)
		}
	}
}

func fileSecret(name string, data map[string]string) *corev1.Secret {
	s := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kuso", Labels: map[string]string{labelProject: "alpha"}}, Data: map[string][]byte{}}
	for k, v := range data {
		s.Data[k] = []byte(v)
	}
	return s
}

func fileEnv(name, env string, mounts ...string) seed {
	e := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Project: "alpha", Service: "alpha-web", Kind: "production", EnvFromSecrets: mounts}}
	e.Name, e.Namespace = name, "kuso"
	e.Labels = map[string]string{labelProject: "alpha", labelService: "web", labelEnv: env}
	return typedSeed(kube.GVREnvironments, "KusoEnvironment", name, e)
}

func filesService(t *testing.T, secrets ...k8sruntime.Object) *Service {
	t.Helper()
	return fakeServiceWithSecrets(t, secrets,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Runtime: "image", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"},
			Volumes: []kube.KusoVolume{{Name: "data", MountPath: "/data"}}}),
		fileEnv("alpha-web-production", "production", "alpha-web-secrets", "alpha-web-production-secrets"),
		fileEnv("alpha-web-staging", "staging", "alpha-web-secrets", "alpha-web-staging-secrets"),
		// A preview that doesn't mount the service's Secret.
		fileEnv("alpha-web-pr-7", "preview-pr-7", "alpha-web-pr-7-secrets"),
	)
}

func envFile(t *testing.T, s *Service, env, path string) *kube.KusoEnvFile {
	t.Helper()
	e := envByName(t, s, "alpha", "web")[env]
	for i := range e.Spec.Files {
		if e.Spec.Files[i].Path == path {
			return &e.Spec.Files[i]
		}
	}
	return nil
}

// Each environment mounts its own value of the key, and one that doesn't
// mount the service's Secret as variables doesn't get it as a file either.
func TestFiles_SecretScoping(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := filesService(t,
		fileSecret("alpha-web-secrets", map[string]string{"TLS_KEY": "prod"}),
		fileSecret("alpha-web-staging-secrets", map[string]string{"TLS_KEY": "staging"}),
	)
	if err := s.SetFile(ctx, "alpha", "web", kube.KusoFile{Path: "/etc/app/tls.key", SecretKey: "TLS_KEY", Mode: "0440"}); err != nil {
		t.Fatal(err)
	}
	if f := envFile(t, s, "alpha-web-production", "/etc/app/tls.key"); f == nil || f.Secret != "alpha-web-secrets" || f.Mode != 0o440 || f.Content != "" {
		t.Errorf("production %+v", f)
	}
	if f := envFile(t, s, "alpha-web-staging", "/etc/app/tls.key"); f == nil || f.Secret != "alpha-web-staging-secrets" {
		t.Errorf("staging %+v", f)
	}
	if f := envFile(t, s, "alpha-web-pr-7", "/etc/app/tls.key"); f != nil {
		t.Errorf("the preview mounts %+v", f)
	}
	list, err := s.ListFiles(ctx, "alpha", "web")
	if err != nil || len(list) != 1 || !slices.Equal(list[0].Missing, []string{"preview-pr-7"}) {
		t.Errorf("%+v %v", list, err)
	}
	if err := s.CheckSecretKeyUnused(ctx, "alpha", "web", "TLS_KEY"); !errors.Is(err, ErrConflict) {
		t.Errorf("a mounted key may be removed: %v", err)
	}
	if err := s.CheckSecretKeyUnused(ctx, "alpha", "web", "OTHER"); err != nil {
		t.Error(err)
	}

	// Production gets its own value: the file follows.
	if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Create(ctx, fileSecret("alpha-web-production-secrets", map[string]string{"TLS_KEY": "own"}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.ResyncSecretFiles(ctx, "alpha", "web", "TLS_KEY"); err != nil {
		t.Fatal(err)
	}
	if f := envFile(t, s, "alpha-web-production", "/etc/app/tls.key"); f == nil || f.Secret != "alpha-web-production-secrets" {
		t.Errorf("production after its own value %+v", f)
	}
}

// A file can be declared before its secret is set; it appears once it is.
func TestFiles_MountedOnceTheSecretIsSet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := filesService(t)
	if err := s.SetFile(ctx, "alpha", "web", kube.KusoFile{Path: "/etc/app/tls.key", SecretKey: "TLS_KEY"}); err != nil {
		t.Fatal(err)
	}
	if f := envFile(t, s, "alpha-web-production", "/etc/app/tls.key"); f != nil {
		t.Fatalf("a missing key would leave a directory at the path: %+v", f)
	}
	if _, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Create(ctx, fileSecret("alpha-web-secrets", map[string]string{"TLS_KEY": "v"}), metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if err := s.bumpSecretsRevForService(ctx, "kuso", "alpha", "web"); err != nil {
		t.Fatal(err)
	}
	if f := envFile(t, s, "alpha-web-production", "/etc/app/tls.key"); f == nil || f.Secret != "alpha-web-secrets" {
		t.Errorf("%+v", f)
	}
}

func TestFiles_EditListAndRemove(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := filesService(t)
	set := func(path, content string) error {
		return s.SetFile(ctx, "alpha", "web", kube.KusoFile{Path: path, Content: content})
	}
	if err := errors.Join(set("/etc/app/a.conf", "one"), set("/etc/app/b.conf", "two"), set("/etc/app/a.conf", "three")); err != nil {
		t.Fatal(err)
	}
	if f := envFile(t, s, "alpha-web-staging", "/etc/app/a.conf"); f == nil || f.Content != "three" {
		t.Errorf("%+v", f)
	}
	for _, p := range []string{"/data/x.conf", "/data"} {
		if err := set(p, "x"); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s on a volume: %v", p, err)
		}
	}
	vols := []VolumePatch{{Name: "data", MountPath: "/data"}, {Name: "etc", MountPath: "/etc/app"}}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Volumes: &vols}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a volume over a file: %v", err)
	}

	// The mask an editor was shown keeps what is stored.
	masked := []kube.KusoFile{{Path: "/etc/app/a.conf", Content: EnvMaskSentinel}, {Path: "/etc/app/b.conf", Content: "new"}}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Files: &masked}); err != nil {
		t.Fatal(err)
	}
	if f := envFile(t, s, "alpha-web-production", "/etc/app/a.conf"); f == nil || f.Content != "three" {
		t.Errorf("masked save wrote %+v", f)
	}
	unknown := []kube.KusoFile{{Path: "/etc/app/z.conf", Content: EnvMaskSentinel}}
	if _, err := s.PatchService(ctx, "alpha", "web", PatchServiceRequest{Files: &unknown}); !errors.Is(err, ErrInvalid) {
		t.Errorf("the mask became a file: %v", err)
	}

	if err := s.DeleteFile(ctx, "alpha", "web", "/etc/app/a.conf"); err != nil {
		t.Fatal(err)
	}
	if err := s.DeleteFile(ctx, "alpha", "web", "/etc/app/a.conf"); !errors.Is(err, ErrNotFound) {
		t.Errorf("second delete: %v", err)
	}
	if f := envFile(t, s, "alpha-web-production", "/etc/app/a.conf"); f != nil {
		t.Errorf("still mounted: %+v", f)
	}
	if _, err := s.PatchService(withExpectedFiles(ctx, []kube.KusoFile{{Path: "/x/y"}}), "alpha", "web", PatchServiceRequest{Files: &[]kube.KusoFile{}}); !errors.Is(err, ErrConflict) {
		t.Errorf("a lost update: %v", err)
	}
}

// Contents can be credentials and revisions are readable by viewers.
func TestFiles_ContentsStayOutOfRevisions(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := filesService(t)
	var recorded []string
	s.RecordRevision = func(_ context.Context, _, _, _, _ string, snap []byte) { recorded = append(recorded, string(snap)) }
	for _, c := range []string{"hunter2-first", "hunter2-second"} {
		if err := s.SetFile(ctx, "alpha", "web", kube.KusoFile{Path: "/etc/app/a.conf", Content: c}); err != nil {
			t.Fatal(err)
		}
	}
	if len(recorded) != 2 || strings.Contains(strings.Join(recorded, ""), "hunter2") {
		t.Errorf("recorded %v", recorded)
	}
	if strings.Contains(recorded[1], `"before"`) {
		t.Errorf("an undo would claim to restore contents that aren't stored: %s", recorded[1])
	}
	svc, err := s.GetService(ctx, "alpha", "web")
	if err != nil || svc.Spec.Files[0].Content != "hunter2-second" {
		t.Errorf("recording masked the live file: %+v %v", svc.Spec.Files, err)
	}
}

func TestExecPatchFields_Files(t *testing.T) {
	t.Parallel()
	cur := &kube.KusoServiceSpec{Files: []kube.KusoFile{{Path: "/etc/app/a", Content: "x"}}}
	for name, c := range map[string]struct {
		files []kube.KusoFile
		want  bool
	}{
		"unchanged":      {[]kube.KusoFile{{Path: "/etc/app/a", Content: "x"}}, false},
		"masked echo":    {[]kube.KusoFile{{Path: "/etc/app/a", Content: EnvMaskSentinel}}, false},
		"new content":    {[]kube.KusoFile{{Path: "/etc/app/a", Content: "y"}}, true},
		"removed":        {nil, true},
		"another secret": {[]kube.KusoFile{{Path: "/etc/app/a", SecretKey: "K"}}, true},
	} {
		files := c.files
		if files == nil {
			files = []kube.KusoFile{}
		}
		got := slices.Contains(ExecPatchFields(cur, nil, PatchServiceRequest{Files: &files}), ExecFieldFiles)
		if got != c.want {
			t.Errorf("%s: gated %v, want %v", name, got, c.want)
		}
	}
}

// A copy of a service mounts its own copy of the Secret, never the
// original's.
func TestFiles_RenameAndCloneFollowTheSecret(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	mk := func() *Service {
		s := fakeServiceWithSecrets(t, []k8sruntime.Object{fileSecret("alpha-web-secrets", map[string]string{"TLS_KEY": "v"})},
			seedProject("alpha", kube.KusoProjectSpec{BaseDomain: "alpha.example.com"}),
			seedService("alpha", "web", kube.KusoServiceSpec{Project: "alpha", Runtime: "image", Image: &kube.KusoImage{Repository: "nginx", Tag: "1"}}),
			fileEnv("alpha-web-production", "production", "alpha-web-secrets"),
		)
		if err := errors.Join(
			s.SetFile(ctx, "alpha", "web", kube.KusoFile{Path: "/etc/app/tls.key", SecretKey: "TLS_KEY"}),
			s.SetFile(ctx, "alpha", "web", kube.KusoFile{Path: "/etc/app/a.conf", Content: "x"}),
		); err != nil {
			t.Fatal(err)
		}
		return s
	}
	check := func(s *Service, service, env, secret string) {
		t.Helper()
		e, ok := envByName(t, s, "alpha", service)[env]
		if !ok {
			t.Fatalf("no env %s", env)
		}
		want := []kube.KusoEnvFile{{Path: "/etc/app/a.conf", Content: "x"}, {Path: "/etc/app/tls.key", Secret: secret, SecretKey: "TLS_KEY"}}
		if !slices.Equal(e.Spec.Files, want) {
			t.Errorf("%s mounts %+v, want %+v", env, e.Spec.Files, want)
		}
	}
	s := mk()
	if _, err := s.CreateEnvGroup(ctx, "alpha", CreateEnvGroupRequest{Name: "staging"}); err != nil {
		t.Fatal(err)
	}
	check(s, "web-staging", "alpha-web-staging-production", "alpha-web-staging-secrets")
	s = mk()
	if _, err := s.RenameService(ctx, "alpha", "web", "site"); err != nil {
		t.Fatal(err)
	}
	check(s, "site", "alpha-site-production", "alpha-site-secrets")
}
