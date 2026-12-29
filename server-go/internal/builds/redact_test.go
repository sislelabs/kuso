package builds

import (
	"context"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/kube"
	"kuso/server/internal/releaserun"
)

func TestRedactSecrets(t *testing.T) {
	t.Parallel()
	vals := []string{"hunter2secret", "hunter2secret-and-more", "abc"}
	got := redactSecrets("a=hunter2secret-and-more b=hunter2secret c=abc", vals)
	want := "a=[redacted] b=[redacted] c=abc"
	if got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// A failing migration that prints its DATABASE_URL must not carry the
// password into the build annotations or the notification.
func TestMarkReleaseFailed_RedactsSecretValues(t *testing.T) {
	t.Parallel()
	const dsn = "postgres://app:S3cretPassw0rd@alpha-db:5432/app"
	env := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "alpha-api-production",
			Namespace: "kuso",
			Labels: map[string]string{
				kube.LabelProject: "alpha",
				kube.LabelService: "api",
				kube.LabelEnv:     "production",
			},
		},
		Spec: kube.KusoEnvironmentSpec{
			Project: "alpha", Service: "alpha-api", Kind: "production",
			EnvFromSecrets: []string{"alpha-db-conn"},
		},
	}
	build := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-def", Namespace: "kuso"},
		Spec: kube.KusoBuildSpec{
			Project: "alpha", Service: "alpha-api", Ref: "def",
			Image: &kube.KusoImage{Repository: "registry/alpha/api", Tag: "def"},
		},
	}
	s := fakeService(t,
		seedBuild(build),
		typedSeed(kube.GVREnvironments, "KusoEnvironment", env),
	)
	mkSecret(t, s, "alpha-db-conn", "DATABASE_URL", dsn)
	em := &recordingEmitter{}
	p := &Poller{Svc: s, Notifier: em}
	tail := "connecting to " + dsn + "\nerror: relation \"users\" does not exist"
	p.markReleaseFailed(context.Background(), "kuso", build, env, releaserun.Result{
		Outcome: releaserun.OutcomeFailed, JobName: "rel", LogTail: tail, LogTailLong: "migrating\n" + tail,
	})
	got, err := s.Kube.GetKusoBuild(context.Background(), "kuso", "alpha-api-def")
	if err != nil {
		t.Fatalf("get build: %v", err)
	}
	for _, k := range []string{annMessage, annReleaseLogTail} {
		v := got.Annotations[k]
		if strings.Contains(v, "S3cretPassw0rd") {
			t.Errorf("%s leaks the secret: %q", k, v)
		}
		if !strings.Contains(v, "does not exist") {
			t.Errorf("%s lost the non-secret error text: %q", k, v)
		}
	}
	if len(em.events) != 1 {
		t.Fatalf("want 1 event, got %d", len(em.events))
	}
	ev := em.events[0]
	if strings.Contains(ev.Body+ev.Description+ev.LogTail, "S3cretPassw0rd") {
		t.Errorf("notification leaks the secret: %q", ev.Body)
	}
	// The card shows three lines of description; the log must not push the
	// outcome out of them.
	if !strings.HasPrefix(ev.Description, "The release hook failed. The image was not promoted") || !strings.Contains(ev.LogTail, "does not exist") {
		t.Errorf("description %q, log %q", ev.Description, ev.LogTail)
	}
}

// Conn identity fields are words that appear all over build logs; only the
// credentials beside them are scrubbed.
func TestSecretValuesForBuild_SkipsConnIdentityFields(t *testing.T) {
	t.Parallel()
	build := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-def", Namespace: "kuso"},
		Spec:       kube.KusoBuildSpec{Project: "alpha", Service: "alpha-api", Ref: "def"},
	}
	s := fakeService(t, seedBuild(build))
	_, err := s.Kube.Clientset.CoreV1().Secrets("kuso").Create(context.Background(), &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: kube.ServiceSecretName("alpha", "api"), Namespace: "kuso"},
		Data: map[string][]byte{
			"POSTGRES_USER":     []byte("postgres"),
			"POSTGRES_HOST":     []byte("alpha-db-rw.kuso.svc"),
			"POSTGRES_DB":       []byte("appdata"),
			"POSTGRES_PASSWORD": []byte("S3cretPassw0rd"),
			"DATABASE_URL":      []byte("postgres://postgres:S3cretPassw0rd@alpha-db-rw.kuso.svc:5432/appdata"),
		},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	vals, err := s.secretValuesForBuild(context.Background(), "kuso", build)
	if err != nil {
		t.Fatal(err)
	}
	got := redactSecrets("apk add postgresql16-client; pw S3cretPassw0rd", vals)
	if got != "apk add postgresql16-client; pw [redacted]" {
		t.Fatalf("redacted = %q", got)
	}
	if slices.Contains(vals, "alpha-db-rw.kuso.svc") || slices.Contains(vals, "appdata") {
		t.Fatalf("identity values kept for scrubbing: %v", vals)
	}
}

func TestRedactLog(t *testing.T) {
	t.Parallel()
	const secret = "tok_9f8e7d6c5b4a"
	for in, want := range map[string]string{
		"\x1b[31mred\x1b[0m " + secret:             "\x1b[31mred\x1b[0m " + redactedMarker,
		"\x1b[31mred tok_9f\x1b[0m8e7d6c5b4a done": "red " + redactedMarker + " done",
	} {
		if got := redactLog(in, []string{secret}); got != want {
			t.Errorf("redactLog(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildLogRedactor_ScrubsServiceSecrets(t *testing.T) {
	t.Parallel()
	build := &kube.KusoBuild{
		ObjectMeta: metav1.ObjectMeta{Name: "alpha-api-def", Namespace: "kuso"},
		Spec:       kube.KusoBuildSpec{Project: "alpha", Service: "alpha-api", Ref: "def"},
	}
	s := fakeService(t, seedBuild(build))
	mkSecret(t, s, kube.ServiceSecretName("alpha", "api"), "STRIPE_KEY", "sk_live_51abcdef")
	redact := s.BuildLogRedactor(context.Background(), "kuso", "alpha-api-def")
	if got := redact("#7 RUN echo sk_live_51abcdef"); got != "#7 RUN echo "+redactedMarker {
		t.Errorf("redacted = %q", got)
	}
	if got := s.BuildLogRedactor(context.Background(), "kuso", "missing")("plain sk_live_51abcdef"); strings.Contains(got, "sk_live") {
		t.Errorf("unreadable build passed the line through: %q", got)
	}
}
