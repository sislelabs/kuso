package backupscope

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	kubefake "k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

type rig struct {
	kc    *kube.Client
	cs    *kubefake.Clientset
	mints []string
	fail  error
	now   time.Time
	r     *Refresher
}

// newRig: alpha in the home namespace (backup CronJob from a chart that
// passes session tokens), beta in kuso-beta (CronJob from an older chart),
// gamma with a key an admin set, delta in kuso-delta (no addons yet).
func newRig(t *testing.T) *rig {
	t.Helper()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(runtime.NewScheme(), map[schema.GroupVersionResource]string{
		kube.GVRProjects: "KusoProjectList", kube.GVRAddons: "KusoAddonList",
	})
	for name, ns := range map[string]string{"alpha": "", "beta": "kuso-beta", "gamma": "", "delta": "kuso-delta"} {
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&kube.KusoProject{Spec: kube.KusoProjectSpec{Namespace: ns}})
		if err != nil {
			t.Fatal(err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(kube.GVRProjects.GroupVersion().WithKind("KusoProject"))
		u.SetName(name)
		u.SetNamespace("kuso")
		if err := dyn.Tracker().Create(kube.GVRProjects, u, "kuso"); err != nil {
			t.Fatal(err)
		}
	}
	shared := map[string][]byte{"bucket": []byte("b"), "endpoint": []byte("https://s3.example"), "region": []byte("r"),
		"accessKeyId": []byte("ROOT"), "secretAccessKey": []byte("rootsecret")}
	cronjob := func(ns, project string, tokens bool) *batchv1.CronJob {
		labels := map[string]string{kube.LabelProject: project}
		if tokens {
			labels[kube.LabelS3SessionToken] = "true"
		}
		cj := &batchv1.CronJob{ObjectMeta: metav1.ObjectMeta{Name: project + "-db-backup", Namespace: ns, Labels: map[string]string{kube.LabelProject: project}}}
		cj.Spec.JobTemplate.Spec.Template.Labels = labels
		cj.Spec.JobTemplate.Spec.Template.Spec.Containers = []corev1.Container{{Name: "b", Env: []corev1.EnvVar{{Name: "AWS_ACCESS_KEY_ID",
			ValueFrom: &corev1.EnvVarSource{SecretKeyRef: &corev1.SecretKeySelector{LocalObjectReference: corev1.LocalObjectReference{Name: "kuso-backup-s3"}, Key: "accessKeyId"}}}}}}
		return cj
	}
	cs := kubefake.NewSimpleClientset(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: kube.BackupSecretName, Namespace: "kuso"}, Data: shared},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: kube.BackupSecretName, Namespace: "kuso-beta", Labels: map[string]string{kube.ManagedByLabel: kube.ManagedByValue}}, Data: shared},
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: kube.BackupSecretName, Namespace: "kuso-delta", Labels: map[string]string{kube.ManagedByLabel: kube.ManagedByValue}}, Data: shared},
		cronjob("kuso", "alpha", true), cronjob("kuso-beta", "beta", false),
		&corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "kuso-delta", Labels: map[string]string{kube.ManagedByLabel: kube.ManagedByValue}}},
	)
	g := &rig{kc: &kube.Client{Clientset: cs, Dynamic: dyn}, cs: cs, now: time.Now().UTC().Truncate(time.Hour)} // the code compares expiry with the real clock
	if err := g.kc.SetScopedBackupCredential(context.Background(), "gamma", "GAMMA", "gammasecret"); err != nil {
		t.Fatal(err)
	}
	g.r = &Refresher{Kube: g.kc, Now: func() time.Time { return g.now }, Logger: slog.New(slog.DiscardHandler),
		Mint: func(_ context.Context, s Settings, project string, buckets []string) (kube.MintedBackupCredential, error) {
			if g.fail != nil {
				return kube.MintedBackupCredential{}, g.fail
			}
			g.mints = append(g.mints, project)
			return kube.MintedBackupCredential{AccessKeyID: fmt.Sprintf("%s-%d", project, len(g.mints)), SecretAccessKey: "s", SessionToken: "tok",
				Issued: g.now, Expires: g.now.Add(36 * time.Hour), Scope: ScopeOf(s, buckets)}, nil
		}}
	return g
}

func (g *rig) secret(t *testing.T, ns, name string) *corev1.Secret {
	t.Helper()
	s, err := g.cs.CoreV1().Secrets(ns).Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return s
}

func TestRefresherMintsPerProjectKeys(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	ctx := context.Background()
	rep, err := g.r.RefreshOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(rep.Minted) != "[alpha delta]" && fmt.Sprint(rep.Minted) != "[delta alpha]" || fmt.Sprint(rep.Waiting) != "[beta]" {
		t.Fatalf("report %+v", rep)
	}
	a := g.secret(t, "kuso", kube.ProjectBackupSecretName("alpha"))
	if a == nil || string(a.Data["accessKeyId"]) == "ROOT" || string(a.Data["sessionToken"]) != "tok" || string(a.Data["bucket"]) != "b" {
		t.Fatalf("alpha's Secret: %+v", a)
	}
	if g.secret(t, "kuso-beta", kube.ProjectBackupSecretName("beta")) != nil {
		t.Error("beta was minted while its CronJob can't pass a session token")
	}
	if s := g.secret(t, "kuso", kube.ProjectBackupSecretName("gamma")); s == nil || string(s.Data["accessKeyId"]) != "GAMMA" {
		t.Errorf("gamma's own key was replaced: %+v", s)
	}
	if g.secret(t, "kuso-delta", kube.BackupSecretName) != nil {
		t.Error("kuso-delta still holds the bucket-wide key though its only project has its own")
	}
	if g.secret(t, "kuso-beta", kube.BackupSecretName) == nil {
		t.Error("kuso-beta lost the bucket-wide key its backups still use")
	}

	// The heal sweep re-renders project Secrets from the settings; it must
	// not hand alpha the bucket-wide key back.
	if _, err := g.kc.HealBackupSecrets(ctx); err != nil {
		t.Fatal(err)
	}
	if a := g.secret(t, "kuso", kube.ProjectBackupSecretName("alpha")); string(a.Data["accessKeyId"]) == "ROOT" {
		t.Error("the heal sweep replaced alpha's minted key with the bucket-wide one")
	}

	// Renewed at half its life, not before.
	n := len(g.mints)
	g.now = g.now.Add(17 * time.Hour)
	if _, err := g.r.RefreshOnce(ctx); err != nil || len(g.mints) != n {
		t.Fatalf("re-minted before half-life: %v %v", g.mints, err)
	}
	g.now = g.now.Add(2 * time.Hour)
	if _, err := g.r.RefreshOnce(ctx); err != nil || len(g.mints) != n+2 {
		t.Fatalf("not renewed after half-life: %v %v", g.mints, err)
	}

	// The storage stops minting: the key is kept while it lasts, then the
	// project goes back to the bucket-wide key so backups keep running.
	g.fail = fmt.Errorf("%w: no STS", ErrUnsupported)
	g.now = g.now.Add(20 * time.Hour)
	if rep, err := g.r.RefreshOnce(ctx); err != nil || rep.Err == nil {
		t.Fatalf("%+v %v", rep, err)
	}
	if a := g.secret(t, "kuso", kube.ProjectBackupSecretName("alpha")); string(a.Data["accessKeyId"]) == "ROOT" {
		t.Error("a key with 17h left was dropped")
	}
	g.now = g.now.Add(17 * time.Hour)
	rep, err = g.r.RefreshOnce(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if a := g.secret(t, "kuso", kube.ProjectBackupSecretName("alpha")); string(a.Data["accessKeyId"]) != "ROOT" || len(a.Data["sessionToken"]) != 0 {
		t.Errorf("an expiring key that can't be renewed was kept: %s", a.Data["accessKeyId"])
	}
	if len(rep.Shared) == 0 {
		t.Errorf("report %+v", rep)
	}
}

func TestRefresherOffDropsMintedKeys(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	ctx := context.Background()
	if _, err := g.r.RefreshOnce(ctx); err != nil {
		t.Fatal(err)
	}
	g.r.Off = true
	if _, err := g.r.RefreshOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if a := g.secret(t, "kuso", kube.ProjectBackupSecretName("alpha")); a == nil || string(a.Data["accessKeyId"]) != "ROOT" {
		t.Errorf("KUSO_BACKUP_SCOPED_KEYS=off left a minted key: %+v", a)
	}
}

func TestRefresh_OneProjectsErrorKeepsTheOthersGoing(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.cs.PrependReactor("create", "secrets", func(a k8stesting.Action) (bool, runtime.Object, error) {
		if a.(k8stesting.CreateAction).GetObject().(*corev1.Secret).Name == kube.ProjectBackupSecretName("alpha") {
			return true, nil, errors.New("admission webhook denied the request")
		}
		return false, nil, nil
	})
	rep, err := g.r.RefreshOnce(context.Background())
	if err == nil || !strings.Contains(err.Error(), "alpha") {
		t.Errorf("err = %v, want one that names alpha", err)
	}
	if !slices.Contains(rep.Minted, "delta") || slices.Contains(rep.Minted, "alpha") {
		t.Errorf("minted %v, want delta and not alpha", rep.Minted)
	}
}
