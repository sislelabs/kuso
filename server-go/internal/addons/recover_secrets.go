package addons

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/helmrelease"
	"kuso/server/internal/kube"
)

// The Secrets of a native addon are generated once and read back from the
// cluster on every reconcile, so a lost one has to be put back rather than
// generated again. In order: the copy in the addon's helm release, the
// environment of the running pod, and, for datastores that can be told
// another one without knowing the old, a new value.

type credentialSetter int

const (
	// setAtStart: read from the pod's environment every time it starts.
	setAtStart credentialSetter = iota
	// setInPlace: kuso can tell the datastore (applyDBPassword).
	setInPlace
	// setWithAdmin: as setInPlace, signing in with the admin Secret.
	setWithAdmin
	// setNever: only the password itself opens the datastore.
	setNever
)

// credential is a generated Secret of a native addon. Everything else in it
// is rendered by the chart around these keys.
type credential struct {
	suffix string
	fixed  map[string]string
	// keys to their length when generated.
	keys map[string]int
	how  credentialSetter
	// lossNote: generated all the same, and this is what it costs.
	lossNote string
}

// credentialsOf lists the Secrets of a native addon whose values exist
// nowhere else. See TestCredentials_CoverEveryKind.
func credentialsOf(spec kube.KusoAddonSpec) []credential {
	pw := func(k string) map[string]int { return map[string]int{k: 32} }
	conn := func(how credentialSetter, fixed map[string]string, key string) credential {
		return credential{suffix: "-conn", fixed: fixed, keys: pw(key), how: how}
	}
	switch spec.Kind {
	case "postgres":
		out := []credential{conn(setInPlace, map[string]string{"POSTGRES_USER": "kuso"}, "POSTGRES_PASSWORD")}
		if spec.HA {
			return append(out, credential{suffix: "-app", fixed: map[string]string{"username": "kuso"}, keys: pw("password"), how: setInPlace})
		}
		if spec.AppRole {
			out = append(out, credential{suffix: adminSecretSuffix, fixed: map[string]string{"ADMIN_USER": "postgres"}, keys: pw("ADMIN_PASSWORD"), how: setInPlace})
		}
		return out
	case "mysql":
		fixed := map[string]string{"MYSQL_USER": "kuso", "MYSQL_DB": firstNonEmpty(spec.Database, spec.Project)}
		if !spec.AppRole {
			return []credential{conn(setNever, fixed, "MYSQL_PASSWORD")}
		}
		return []credential{
			conn(setWithAdmin, fixed, "MYSQL_PASSWORD"),
			{suffix: adminSecretSuffix, fixed: map[string]string{"ADMIN_USER": "root"}, keys: pw("ADMIN_PASSWORD"), how: setNever,
				lossNote: "the database keeps its old root password, which is lost: apps work, backup tests and other root logins don't"},
		}
	case "mongodb":
		return []credential{conn(setNever, nil, "MONGO_PASSWORD")}
	case "rabbitmq":
		return []credential{conn(setInPlace, map[string]string{"RABBITMQ_USER": "kuso"}, "RABBITMQ_PASSWORD")}
	case "redis", "valkey":
		return []credential{conn(setAtStart, nil, "REDIS_PASSWORD")}
	case "clickhouse":
		return []credential{conn(setAtStart, nil, "CLICKHOUSE_PASSWORD")}
	case "meilisearch":
		return []credential{conn(setAtStart, nil, "MEILI_MASTER_KEY")}
	case "nats":
		return []credential{conn(setAtStart, nil, "NATS_TOKEN")}
	case "s3":
		return []credential{
			{suffix: "-conn", keys: map[string]int{"S3_ACCESS_KEY_ID": 20, "S3_SECRET_ACCESS_KEY": 40}, how: setAtStart},
			{suffix: s3RootSuffix, keys: map[string]int{"MINIO_ROOT_USER": 20, "MINIO_ROOT_PASSWORD": 40}, how: setAtStart},
		}
	}
	return nil // redpanda, mailpit: no credentials
}

// passwordKeys is the conn Secret's user and password key of a kind whose
// datastore keeps its own copy of the password and can be told another.
func passwordKeys(kind string) (user, pass string, ok bool) {
	if k, ok := dbPasswordKeys[kind]; ok {
		return k.user, k.pass, true
	}
	if kind == "rabbitmq" {
		return "RABBITMQ_USER", "RABBITMQ_PASSWORD", true
	}
	return "", "", false
}

// RepairResult says what a repair did.
type RepairResult struct {
	// Restored Secrets hold the values they had, Generated ones new values.
	Restored  []string `json:"restored,omitempty"`
	Generated []string `json:"generated,omitempty"`
	Message   string   `json:"message"`

	// restart: the running pods have other values than the Secrets.
	restart bool
	notes   []string
}

func (r *RepairResult) any() bool { return len(r.Restored)+len(r.Generated) > 0 }

func (r *RepairResult) say(msg string) *RepairResult {
	var parts []string
	if len(r.Restored) > 0 {
		parts = append(parts, "put back with the values they had: "+strings.Join(r.Restored, ", "))
	}
	if len(r.Generated) > 0 {
		parts = append(parts, "rebuilt with a new password: "+strings.Join(r.Generated, ", "))
	}
	parts = append(parts, r.notes...)
	if msg != "" {
		parts = append(parts, msg)
	}
	r.Message = strings.Join(parts, "; ")
	return r
}

// recoverSecrets puts back the generated Secrets of a native addon that are
// missing, and has the operator render the rest. ErrConflict when one held
// the only copy of a password nothing else can replace.
func (s *Service) recoverSecrets(ctx context.Context, ns string, a *kube.KusoAddon) (*RepairResult, error) {
	out := &RepairResult{}
	rel, err := helmrelease.Deployed(ctx, s.Kube.Clientset, ns, a.Name)
	switch {
	case err == nil:
		if out.Restored, err = helmrelease.RestoreSecrets(ctx, s.Kube.Clientset, rel); err != nil {
			return nil, err
		}
	case !errors.Is(err, helmrelease.ErrNone):
		return nil, err
	}
	if err := s.generateSecrets(ctx, ns, a.Name, a.Spec, out); err != nil {
		return nil, err
	}
	if out.any() {
		if err := s.nudgeAddon(ctx, ns, a.Name); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// keepSecrets puts back what is missing from an addon about to be deleted
// with its data kept: the release that has a copy goes with it.
func (s *Service) keepSecrets(ctx context.Context, ns string, a *kube.KusoAddon) {
	if s.Kube.Clientset == nil || a.Spec.External != nil || a.Spec.UseInstanceAddon != "" {
		return
	}
	rel, err := helmrelease.Deployed(ctx, s.Kube.Clientset, ns, a.Name)
	if err == nil {
		_, err = helmrelease.RestoreSecrets(ctx, s.Kube.Clientset, rel)
	}
	if err != nil && !errors.Is(err, helmrelease.ErrNone) {
		slog.WarnContext(ctx, "addon delete: a missing Secret could not be put back; a reattach will have to rebuild it", "addon", ns+"/"+a.Name, "err", err)
	}
}

// generateSecrets fills in what the release did not have, from the running
// pod's environment or with new values. All or nothing.
func (s *Service) generateSecrets(ctx context.Context, ns, fqn string, spec kube.KusoAddonSpec, out *RepairResult) error {
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	var writes []*corev1.Secret
	exists := map[string]bool{}
	data := map[string]map[string][]byte{}
	for _, c := range credentialsOf(spec) {
		name := fqn + c.suffix
		sec, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("read %s: %w", name, err)
		}
		exists[name] = err == nil
		if err != nil {
			sec = newGeneratedSecret(ns, fqn, c.suffix, spec)
		}
		if sec.Data == nil {
			sec.Data = map[string][]byte{}
		}
		data[c.suffix] = sec.Data
		missing, generated := false, false
		for k, n := range c.keys {
			if len(sec.Data[k]) > 0 {
				continue
			}
			missing = true
			if v := s.fromPodEnv(ctx, ns, fqn, name, k); v != "" {
				sec.Data[k] = []byte(v)
				continue
			}
			if v := s.givenPassword(ctx, ns, spec); v != "" && (k == "POSTGRES_PASSWORD" || k == "password") {
				sec.Data[k] = []byte(v)
				continue
			}
			never := c.how == setNever && c.lossNote == ""
			if never || (c.how == setWithAdmin && len(s.secretValue(ctx, ns, fqn+adminSecretSuffix, "ADMIN_PASSWORD")) == 0) {
				return fmt.Errorf("%w: %s held the only copy of %s and no running pod has it, so this %s data can't be opened any more; restore a backup into an addon under another name", ErrConflict, name, k, spec.Kind)
			}
			v, err := randString(n)
			if err != nil {
				return err
			}
			sec.Data[k], generated = []byte(v), true
		}
		if !missing {
			continue
		}
		for k, v := range c.fixed {
			if len(sec.Data[k]) == 0 {
				sec.Data[k] = []byte(v)
			}
		}
		writes = append(writes, sec)
		if !generated {
			out.Restored = append(out.Restored, name)
			continue
		}
		out.Generated = append(out.Generated, name)
		out.restart = out.restart || c.how == setAtStart
		if c.lossNote != "" {
			out.notes = append(out.notes, c.lossNote)
		}
	}
	// A CloudNativePG cluster has one app password, kept in both.
	if spec.Kind == "postgres" && spec.HA && len(writes) > 0 {
		pw := data["-app"]["password"]
		if slices.Contains(out.Generated, fqn+"-app") {
			pw = data["-conn"]["POSTGRES_PASSWORD"]
		}
		data["-app"]["password"], data["-conn"]["POSTGRES_PASSWORD"] = pw, pw
	}
	for _, sec := range writes {
		var err error
		if exists[sec.Name] {
			_, err = secrets.Update(ctx, sec, metav1.UpdateOptions{})
		} else {
			_, err = secrets.Create(ctx, sec, metav1.CreateOptions{})
		}
		if err != nil {
			return fmt.Errorf("write %s: %w", sec.Name, err)
		}
	}
	return nil
}

// givenPassword is the password of an addon that takes it from a Secret of
// the user's; the chart puts it over whatever the conn Secret holds.
func (s *Service) givenPassword(ctx context.Context, ns string, spec kube.KusoAddonSpec) string {
	if spec.Kind != "postgres" || spec.PasswordSecret == nil {
		return ""
	}
	return string(s.secretValue(ctx, ns, spec.PasswordSecret.Name, firstNonEmpty(spec.PasswordSecret.Key, "password")))
}

func newGeneratedSecret(ns, fqn, suffix string, spec kube.KusoAddonSpec) *corev1.Secret {
	sec := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: fqn + suffix, Namespace: ns, Labels: map[string]string{
		"app.kubernetes.io/name": "kusoaddon", "app.kubernetes.io/instance": fqn,
		kube.LabelProject: spec.Project, "kuso.sislelabs.com/addon-kind": spec.Kind,
	}}, Type: corev1.SecretTypeOpaque}
	helmrelease.Own(&sec.ObjectMeta, ns, fqn)
	metav1.SetMetaDataAnnotation(&sec.ObjectMeta, "helm.sh/resource-policy", "keep")
	switch suffix {
	case adminSecretSuffix:
		sec.Labels[s3RoleLabel] = "db-admin"
	case s3RootSuffix:
		sec.Labels[s3RoleLabel] = "s3-root"
	case "-app":
		sec.Type = corev1.SecretTypeBasicAuth
	}
	return sec
}

func (s *Service) secretValue(ctx context.Context, ns, name, key string) []byte {
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil
	}
	return sec.Data[key]
}

// fromPodEnv reads a Secret value back from a running container of the addon
// that was started with it.
func (s *Service) fromPodEnv(ctx context.Context, ns, fqn, secret, key string) string {
	pods, err := s.ownPods(ctx, ns, fqn)
	if err != nil {
		return ""
	}
	for _, p := range pods {
		running := map[string]bool{}
		for _, cs := range p.Status.ContainerStatuses {
			running[cs.Name] = cs.State.Running != nil
		}
		for _, c := range p.Spec.Containers {
			for _, e := range c.Env {
				if !running[c.Name] || e.ValueFrom == nil || e.ValueFrom.SecretKeyRef == nil ||
					e.ValueFrom.SecretKeyRef.Name != secret || e.ValueFrom.SecretKeyRef.Key != key {
					continue
				}
				out, _, err := s.execInPod(ctx, ns, p.Name, c.Name, []string{"printenv", e.Name})
				if v := strings.TrimRight(out, "\r\n"); err == nil && v != "" {
					return v
				}
			}
		}
	}
	return ""
}

// ownPods is the addon's pods without those of its Jobs.
func (s *Service) ownPods(ctx context.Context, ns, fqn string) ([]corev1.Pod, error) {
	list, err := s.Kube.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=" + fqn})
	if err != nil {
		return nil, fmt.Errorf("list addon pods: %w", err)
	}
	return slices.DeleteFunc(list.Items, func(p corev1.Pod) bool {
		o := metav1.GetControllerOf(&p)
		return p.DeletionTimestamp != nil || (o != nil && o.Kind == "Job")
	}), nil
}

// nudgeAddon has the operator render the addon now.
func (s *Service) nudgeAddon(ctx context.Context, ns, fqn string) error {
	patch := fmt.Appendf(nil, `{"metadata":{"annotations":{%q:%q}}}`, helmrelease.ForceAnnotation, time.Now().UTC().Format(time.RFC3339Nano))
	if _, err := s.Kube.Dynamic.Resource(kube.GVRAddons).Namespace(ns).Patch(ctx, fqn, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("reconcile addon: %w", err)
	}
	return nil
}

// restartAddonPods replaces the addon's pods so they read their Secrets.
func (s *Service) restartAddonPods(ctx context.Context, ns, fqn string) error {
	pods, err := s.ownPods(ctx, ns, fqn)
	if err != nil {
		return err
	}
	for _, p := range pods {
		if err := s.Kube.Clientset.CoreV1().Pods(ns).Delete(ctx, p.Name, metav1.DeleteOptions{}); err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("restart %s: %w", p.Name, err)
		}
	}
	return nil
}

// podsDisagree reports whether a running pod was started with another value
// than its Secret holds now.
func (s *Service) podsDisagree(ctx context.Context, ns, fqn string, spec kube.KusoAddonSpec) bool {
	for _, c := range credentialsOf(spec) {
		for k := range c.keys {
			if v := s.fromPodEnv(ctx, ns, fqn, fqn+c.suffix, k); v != "" && v != string(s.secretValue(ctx, ns, fqn+c.suffix, k)) {
				return true
			}
		}
	}
	return false
}
