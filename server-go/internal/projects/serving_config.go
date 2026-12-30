package projects

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/builds"
	"kuso/server/internal/kube"
)

// Going back to the config the version still serving runs: which ReplicaSet
// serves and what it was rendered from come from the cluster, never from the
// order of past changes.

// envConfigFields says for every field of KusoEnvironmentSpec whether it
// shapes the pods. A test fails for a field that isn't here.
var envConfigFields = map[string]bool{
	"Autoscaling": true, "Command": true, "DisableServiceLinks": true, "EnvFromSecrets": true, "EnvOverrides": true,
	"EnvVars": true, "EphemeralStorageLimit": true, "Files": true, "Healthcheck": true, "Image": true, "Placement": true,
	"PlatformAPIEgress": true, "Port": true, "PrivateEgress": true, "PublicEnv": true, "Release": true, "ReplicaCount": true,
	"Resources": true, "Runtime": true, "SecretsRev": true, "SecurityContext": true, "ServiceConfig": true,
	"SharedEnvKeys": true, "SpreadPolicy": true, "StopGraceSeconds": true, "SubscribedAddons": true, "TCPLiveness": true, "Volumes": true,

	"ActivatorBypass": false, "AdditionalHosts": false, "AutoSleep": false, "BasicAuthMarker": false, "BasicAuthSecret": false, "Branch": false,
	"ClusterIssuer": false, "DomainRoutes": false, "EnvScope": false, "Host": false, "IPAllowList": false,
	"IngressClassName": false, "Internal": false, "Kind": false, "Maintenance": false, "MinReadySeconds": false,
	"PendingImage": false, "Project": false, "PullRequest": false, "RequestLimits": false, "RevisionHistoryLimit": false,
	"Service": false, "Sleep": false, "SnapshotBeforeDeploy": false, "Stopped": false, "TLSEnabled": false,
	"TLSHosts": false, "TTL": false, "WildcardDomains": false, "Overrides": false, "WorkloadLabels": false,
	// The start-up wait, not the app's config.
	"WaitScript": false,
}

// envFieldsByHand are restored by their own rules below.
var envFieldsByHand = map[string]bool{
	"EnvFromSecrets": true, "EnvVars": true, "EnvOverrides": true, "Files": true, "Volumes": true,
	"SecretsRev": true, "ServiceConfig": true, "SharedEnvKeys": true, "SubscribedAddons": true,
}

// serviceFieldFlags are the changedFields flags of the service fields whose
// flag isn't their own name.
var serviceFieldFlags = map[string]string{
	"SharedEnvKeys": "EnvVars", "SubscribedAddons": "EnvVars", "TCPLiveness": "Healthcheck", "StopGraceSeconds": "Healthcheck",
}

// envChartDefaults are the kusoenvironment chart's non-empty default values:
// a ReplicaSet's recorded values have them filled in, an env's spec doesn't.
const envChartDefaults = `{
	"kind": "production",
	"image": {"tag": "latest", "pullPolicy": "IfNotPresent"},
	"port": 8080,
	"replicaCount": 1,
	"autoscaling": {"minReplicas": 1, "maxReplicas": 5, "targetCPUUtilizationPercentage": 70, "scaleUpStabilizationSeconds": 120, "scaleDownStabilizationSeconds": 300}
}`

// ServingChange is one thing going back to the serving config changes. Values
// are only given for settings that can't hold a secret.
type ServingChange struct {
	Field string `json:"field"`
	// Name is the variable or file path, for those fields.
	Name string `json:"name,omitempty"`
	// Action is what the revert does: "change", "add" (it comes back) or "remove".
	Action string `json:"action"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	// Scope is "service" when every environment of the service gets it.
	Scope string `json:"scope"`
}

// ServingRevert is the plan to go back to what the version still serving runs.
type ServingRevert struct {
	Environment string `json:"environment"`
	// Available: Apply would change something. Reason says why not.
	Available bool   `json:"available"`
	Reason    string `json:"reason,omitempty"`
	// Token names exactly this plan; Apply refuses any other.
	Token        string          `json:"token,omitempty"`
	ServingSince string          `json:"servingSince,omitempty"`
	ServingImage string          `json:"servingImage,omitempty"`
	Changes      []ServingChange `json:"changes"`
	// Kept is what differs and stays as it is.
	Kept []string `json:"kept"`
	// OtherEnvironments also roll, because a service setting changes.
	OtherEnvironments []string `json:"otherEnvironments"`
	// Target is the ReplicaSet that serves.
	Target string `json:"target,omitempty"`

	exec []string
	st   *servingState
}

// ExecFields are the execution-bearing fields the revert would change.
func (r *ServingRevert) ExecFields() []string { return r.exec }

// ServiceWide reports whether environments other than the one reverted change.
func (r *ServingRevert) ServiceWide() bool { return len(r.OtherEnvironments) > 0 }

type servingState struct {
	ns, project, service string
	svc                  *kube.KusoService
	env                  *kube.KusoEnvironment
	others               []string // env CR names
	ran, cur             kube.KusoEnvironmentSpec
	svcSpec              *kube.KusoServiceSpec // nil: the service stays
	svcFields            []string
	envFields            []string
	envFrom              []string
	volumes              []kube.KusoVolume
	files                []kube.KusoEnvFile
	secrets              map[string]map[string][]byte // managed Secret name → what it held
	secretKeys           map[string]map[string]string // managed Secret name → key that differs → action
}

var errNoServing = errors.New("no serving version")

// PlanServingRevert works out what going back to the config of the version
// still serving would change in env. A plan that isn't available says why.
func (s *Service) PlanServingRevert(ctx context.Context, project, service, env string) (*ServingRevert, error) {
	cur, err := s.ResolveDeployEnv(ctx, project, service, env)
	if err != nil {
		return nil, err
	}
	return s.planServingRevert(ctx, project, cur.Namespace, cur.Name, false)
}

// planServingRevert plans going back to the ReplicaSet still serving or,
// with previous, to the one before the current, which no longer has pods
// once a rollout finished.
func (s *Service) planServingRevert(ctx context.Context, project, ns, envCR string, previous bool) (*ServingRevert, error) {
	env, err := s.Kube.GetKusoEnvironment(ctx, ns, envCR)
	if err != nil {
		return nil, fmt.Errorf("get env: %w", err)
	}
	if !envOwnedByProject(env, project) {
		return nil, fmt.Errorf("%w: environment %s", ErrNotFound, envCR)
	}
	short := kube.ServiceShort(project, env.Spec.Service)
	out := &ServingRevert{Environment: envGroupOf(env), Changes: []ServingChange{}, Kept: []string{}, OtherEnvironments: []string{}}
	no := func(format string, args ...any) (*ServingRevert, error) {
		out.Reason = fmt.Sprintf(format, args...)
		return out, nil
	}
	if env.Spec.Kind == "preview" || addons.IsPreviewEnv(env) {
		return no("a preview's config comes from its pull request")
	}
	if s.Kube.Clientset == nil {
		return no("no cluster")
	}
	svc, err := s.getOwnedService(ctx, ns, project, short)
	if err != nil {
		return nil, err
	}
	rs, err := s.servingReplicaSet(ctx, ns, envCR, previous)
	if errors.Is(err, errNoServing) {
		return no("no earlier version of %s is serving", short)
	}
	if err != nil {
		return nil, err
	}
	out.Target, out.ServingSince = rs.Name, rs.CreationTimestamp.UTC().Format(time.RFC3339)
	raw := rs.Annotations[kube.AnnRolloutConfig]
	if raw == "" {
		return no("the version still serving started before kuso recorded what a rollout runs; change the setting back by hand")
	}
	// The Secrets the env lists as its own are read and written back below.
	if env, err = s.Kube.WithOwnedSecrets(ctx, ns, project, env); err != nil {
		return nil, err
	}
	st := &servingState{ns: ns, project: project, service: short, svc: svc, env: env}
	out.st = st
	var ranSums map[string]string
	if st.ran, ranSums, err = decodeRolloutConfig(raw); err != nil {
		return nil, fmt.Errorf("decode the serving config of %s: %w", envCR, err)
	}
	kube.FoldRolloutMounts(env, &st.ran)
	if st.cur, err = withChartDefaults(env.Spec); err != nil {
		return nil, err
	}
	if st.ran.Image != nil && st.ran.Image.Repository != "" {
		out.ServingImage = st.ran.Image.TagRef()
	}

	hist, err := s.Kube.LoadConfigHistory(ctx, ns, project, short)
	if err != nil {
		return nil, err
	}
	if err := s.planServiceConfig(st, hist); err != nil {
		return no("%s", err)
	}
	if err := s.planServingSecrets(ctx, st, hist); err != nil {
		return no("%s", err)
	}
	if err := s.planServingFiles(ctx, st, ranSums); err != nil {
		return no("%s", err)
	}
	if err := s.checkServingRefs(ctx, st); err != nil {
		return no("%s", err)
	}
	kept, err := s.planServingMounts(ctx, st)
	if err != nil {
		return nil, err
	}
	out.Kept = append(out.Kept, kept...)
	s.planServingEnv(st)
	out.Changes = st.changes()
	out.exec = s.servingExecFields(ctx, st)

	if st.svcSpec != nil || len(st.secrets) > 0 {
		envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{labelProject: project, labelService: short})
		if err != nil {
			return nil, fmt.Errorf("list envs: %w", err)
		}
		for i := range envs {
			if envs[i].Name != env.Name && envs[i].Spec.Service == svc.Name {
				st.others = append(st.others, envs[i].Name)
				if st.serviceWide() {
					out.OtherEnvironments = append(out.OtherEnvironments, envGroupOf(&envs[i]))
				}
			}
		}
		sort.Strings(out.OtherEnvironments)
	}
	if st.ran.SecretsRev != st.cur.SecretsRev && len(st.secrets) == 0 {
		out.Kept = append(out.Kept, "values of shared variables or addon credentials, if they changed")
	}
	if len(out.Changes) == 0 {
		if len(out.Kept) > 0 {
			return no("what changed is not a setting of %s: %s", short, strings.Join(out.Kept, "; "))
		}
		return no("the failing version runs the same settings as the one still serving")
	}
	out.Available = true
	out.Token = st.token(rs.Name)
	return out, nil
}

// servingReplicaSet is the newest ReplicaSet of env's Deployment, other than
// the one being rolled out, that has ready pods; with previous, the newest
// older than the current one, ready pods or not.
func (s *Service) servingReplicaSet(ctx context.Context, ns, envCR string, previous bool) (*appsv1.ReplicaSet, error) {
	const revAnno = "deployment.kubernetes.io/revision"
	dep, err := s.Kube.Clientset.AppsV1().Deployments(ns).Get(ctx, envCR, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return nil, errNoServing
	}
	if err != nil {
		return nil, fmt.Errorf("get deployment: %w", err)
	}
	list, err := s.Kube.Clientset.AppsV1().ReplicaSets(ns).List(ctx, metav1.ListOptions{LabelSelector: "app.kubernetes.io/instance=" + envCR})
	if err != nil {
		return nil, fmt.Errorf("list replicasets: %w", err)
	}
	var best *appsv1.ReplicaSet
	rev := func(r *appsv1.ReplicaSet) int64 {
		n, _ := strconv.ParseInt(r.Annotations[revAnno], 10, 64)
		return n
	}
	for i := range list.Items {
		r := &list.Items[i]
		if owner := metav1.GetControllerOf(r); owner == nil || owner.UID != dep.UID {
			continue
		}
		if r.Annotations[revAnno] == dep.Annotations[revAnno] {
			continue
		}
		if previous {
			if cur, _ := strconv.ParseInt(dep.Annotations[revAnno], 10, 64); rev(r) >= cur {
				continue
			}
		} else if r.Status.ReadyReplicas == 0 {
			continue
		}
		if best == nil || rev(r) > rev(best) {
			best = r
		}
	}
	if best == nil {
		return nil, errNoServing
	}
	return best, nil
}

// decodeRolloutConfig reads AnnRolloutConfig; file contents come as sums.
func decodeRolloutConfig(raw string) (spec kube.KusoEnvironmentSpec, fileSums map[string]string, err error) {
	plain, err := base64.StdEncoding.DecodeString(raw)
	if err != nil {
		return spec, nil, err
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(plain, &m); err != nil {
		return spec, nil, err
	}
	var files []struct {
		Path      string `json:"path"`
		Secret    string `json:"secret"`
		SecretKey string `json:"secretKey"`
		Mode      int    `json:"mode"`
		SHA256    string `json:"sha256"`
	}
	if f, ok := m["files"]; ok {
		if err := json.Unmarshal(f, &files); err != nil {
			return spec, nil, err
		}
		delete(m, "files")
	}
	b, err := json.Marshal(m)
	if err != nil {
		return spec, nil, err
	}
	if err := json.Unmarshal(b, &spec); err != nil {
		return spec, nil, err
	}
	dropEmptyHealthcheck(&spec)
	fileSums = map[string]string{}
	for _, f := range files {
		sum := f.SHA256
		if f.Secret != "" {
			sum = "secret/" + f.SecretKey
		}
		fileSums[f.Path] = sum + "/" + strconv.Itoa(f.Mode)
	}
	return spec, fileSums, nil
}

func envFileSums(files []kube.KusoEnvFile) map[string]string {
	out := map[string]string{}
	for _, f := range files {
		h := sha256.Sum256([]byte(f.Content))
		sum := hex.EncodeToString(h[:])
		if f.Secret != "" {
			sum = "secret/" + f.SecretKey
		}
		mode := int(f.Mode)
		if mode == 0 {
			mode = 0o444
		}
		out[f.Path] = sum + "/" + strconv.Itoa(mode)
	}
	return out
}

func withChartDefaults(spec kube.KusoEnvironmentSpec) (kube.KusoEnvironmentSpec, error) {
	var out kube.KusoEnvironmentSpec
	b, err := json.Marshal(spec)
	if err != nil {
		return out, err
	}
	var have, defaults map[string]any
	if err := json.Unmarshal(b, &have); err != nil {
		return out, err
	}
	if err := json.Unmarshal([]byte(envChartDefaults), &defaults); err != nil {
		return out, err
	}
	mergeDefaults(have, defaults)
	if b, err = json.Marshal(have); err != nil {
		return out, err
	}
	err = json.Unmarshal(b, &out)
	dropEmptyHealthcheck(&out)
	return out, err
}

// dropEmptyHealthcheck: a check without a path renders like none.
func dropEmptyHealthcheck(spec *kube.KusoEnvironmentSpec) {
	if spec.Healthcheck != nil && spec.Healthcheck.Path == "" {
		spec.Healthcheck = nil
	}
}

func mergeDefaults(have, defaults map[string]any) {
	for k, d := range defaults {
		h, ok := have[k]
		if !ok || h == nil {
			have[k] = d
			continue
		}
		hm, hok := h.(map[string]any)
		dm, dok := d.(map[string]any)
		if hok && dok {
			mergeDefaults(hm, dm)
		}
	}
}

// sameConfig compares field values the way the chart does: unset, null and
// empty render the same.
func sameConfig(a, b any) bool {
	return reflect.DeepEqual(normConfig(a), normConfig(b))
}

func normConfig(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	var out any
	if json.Unmarshal(b, &out) != nil {
		return nil
	}
	return dropEmpty(out)
}

func dropEmpty(v any) any {
	switch t := v.(type) {
	case map[string]any:
		for k, x := range t {
			if x = dropEmpty(x); x == nil {
				delete(t, k)
			} else {
				t[k] = x
			}
		}
		if len(t) == 0 {
			return nil
		}
	case []any:
		if len(t) == 0 {
			return nil
		}
		for i := range t {
			t[i] = dropEmpty(t[i])
		}
	}
	return v
}

func (s *Service) planServiceConfig(st *servingState, hist *kube.ConfigHistory) error {
	now := kube.ServiceConfigHash(st.svc.Spec)
	old := kube.ServiceConfigOf(st.svc.Spec)
	if st.ran.ServiceConfig != now && (st.ran.ServiceConfig != "" || hist.HasBase()) {
		var ok bool
		if old, ok = hist.Config(st.ran.ServiceConfig); !ok {
			return errors.New("kuso no longer holds the settings the serving version runs; change them back by hand")
		}
	}
	old.Volumes = restoredVolumes(old.Volumes, st.svc.Spec.Volumes)
	// "Never chosen" mounts everything; a list chosen since is not undone to that.
	if old.SubscribedAddons == nil {
		old.SubscribedAddons = st.svc.Spec.SubscribedAddons
	}
	if old.SharedEnvKeys == nil {
		old.SharedEnvKeys = st.svc.Spec.SharedEnvKeys
	}
	// A deploy to the env that owns the service's image moves both without a
	// new service config.
	if st.svc.Spec.RegistryImage() && primaryEnv(st.env) && st.ran.Image != nil {
		old.Image = st.svc.Spec.Image
		if !sameTag(st.svc.Spec.Image, st.ran.Image) {
			old.Image = &kube.KusoImage{Repository: st.ran.Image.Repository, Tag: st.ran.Image.Tag, PullSecret: st.ran.Image.PullSecret}
			if st.svc.Spec.Image != nil {
				old.Image.PullPolicy = st.svc.Spec.Image.PullPolicy
			}
		}
	}
	was, is := reflect.ValueOf(old), reflect.ValueOf(st.svc.Spec)
	for _, f := range kube.ServiceConfigFieldNames() {
		if !reflect.DeepEqual(was.FieldByName(f).Interface(), is.FieldByName(f).Interface()) {
			st.svcFields = append(st.svcFields, f)
		}
	}
	if len(st.svcFields) > 0 {
		st.svcSpec = &old
	}
	return nil
}

// restoredVolumes are the mounts of ran with what today's volumes of the same
// name were grown and set up to: a disk can't shrink back.
func restoredVolumes(ran, cur []kube.KusoVolume) []kube.KusoVolume {
	out := slices.Clone(ran)
	for i := range out {
		if j := slices.IndexFunc(cur, func(v kube.KusoVolume) bool { return v.Name == out[i].Name }); j >= 0 {
			mount := out[i].MountPath
			out[i] = cur[j]
			out[i].MountPath = mount
		}
	}
	return out
}

func (s *Service) planServingSecrets(ctx context.Context, st *servingState, hist *kube.ConfigHistory) error {
	if st.ran.SecretsRev == st.cur.SecretsRev {
		return nil
	}
	old, changed, ok := hist.Secrets(st.ran.SecretsRev)
	if !ok {
		return errors.New("kuso no longer holds the secret values the serving version runs; set them by hand")
	}
	if !changed {
		return nil
	}
	names := servingSecretNames(st.project, st.service, st.env)
	st.secrets, st.secretKeys = map[string]map[string][]byte{}, map[string]map[string]string{}
	for _, name := range names {
		var now map[string][]byte
		sec, err := s.Kube.GetOwnedSecret(ctx, st.ns, st.project, name)
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("read secret %s: %w", name, err)
		}
		if err == nil {
			now = sec.Data
		}
		keys := map[string]string{}
		for k, v := range now {
			if was, ok := old[name][k]; !ok {
				keys[k] = "remove"
			} else if string(was) != string(v) {
				keys[k] = "change"
			}
		}
		for k := range old[name] {
			if _, ok := now[k]; !ok {
				keys[k] = "add"
			}
		}
		if len(keys) == 0 {
			continue
		}
		st.secretKeys[name] = keys
		st.secrets[name] = maps.Clone(old[name])
	}
	return nil
}

// servingSecretNames are the managed Secrets whose values env runs with.
func servingSecretNames(project, service string, env *kube.KusoEnvironment) []string {
	if _, listed := env.Annotations[kube.AnnManagedSecrets]; listed {
		return kube.EnvManagedSecrets(project, env)
	}
	names := []string{kube.ServiceSecretName(project, service)}
	if scope := env.Labels[labelEnv]; scope != "" {
		names = append(names, kube.EnvScopeSecretName(project, service, scope))
	}
	return names
}

// serviceWide: something every env of the service reads changes.
func (st *servingState) serviceWide() bool {
	return st.svcSpec != nil || len(st.secretKeys[kube.ServiceSecretName(st.project, st.service)]) > 0
}

func (st *servingState) targetService() kube.KusoServiceSpec {
	if st.svcSpec != nil {
		return *st.svcSpec
	}
	return st.svc.Spec
}

// planServingFiles resolves the files from the service config they came from
// and checks they are the ones the serving version mounts.
func (s *Service) planServingFiles(ctx context.Context, st *servingState, want map[string]string) error {
	if maps.Equal(want, envFileSums(st.env.Spec.Files)) {
		st.files = st.env.Spec.Files
		return nil
	}
	files, err := s.envFiles(ctx, st.ns, st.project, st.service, st.targetService().Files, st.env)
	if err != nil {
		return err
	}
	got := envFileSums(files)
	for p := range got {
		if _, ok := want[p]; !ok {
			return fmt.Errorf("the mounted files differ from the serving version's (%s); change them back by hand", p)
		}
	}
	for p, sum := range want {
		if got[p] == sum {
			continue
		}
		// A secret's key is being put back by the same revert.
		if strings.HasPrefix(sum, "secret/") && len(st.secrets) > 0 {
			return fmt.Errorf("the file %s is mounted from a secret that was removed since; set it and the file by hand", p)
		}
		return fmt.Errorf("kuso no longer holds the content of %s the serving version mounts; change it back by hand", p)
	}
	st.files = files
	return nil
}

// checkServingRefs re-validates the Secret refs that would come back: the
// addon one points at may be gone or out of reach now.
func (s *Service) checkServingRefs(ctx context.Context, st *servingState) error {
	var conns []string
	check := func(vars, cur []kube.KusoEnvVar) error {
		for _, e := range vars {
			if e.ValueFrom == nil || slices.ContainsFunc(cur, func(c kube.KusoEnvVar) bool {
				return c.Name == e.Name && reflect.DeepEqual(c.ValueFrom, e.ValueFrom)
			}) {
				continue
			}
			conn, key := secretRefNameOf(e.ValueFrom)
			if conn == "" {
				return fmt.Errorf("%s points at something kuso can't check", e.Name)
			}
			if err := s.validateSecretRefName(ctx, st.project, st.service, conn); err != nil {
				return fmt.Errorf("%s can't come back: %w", e.Name, err)
			}
			if err := rejectHiddenSharedKeyRef(conn, key); err != nil {
				return err
			}
			sec, err := s.Kube.Clientset.CoreV1().Secrets(st.ns).Get(ctx, conn, metav1.GetOptions{})
			if apierrors.IsNotFound(err) || err == nil && len(sec.Data[key]) == 0 && len(st.secrets[conn][key]) == 0 {
				return fmt.Errorf("%s can't come back: %s/%s no longer exists", e.Name, conn, key)
			}
			if err != nil {
				return fmt.Errorf("read secret %s: %w", conn, err)
			}
			conns = append(conns, conn)
		}
		return nil
	}
	if err := check(st.ran.EnvVars, st.env.Spec.EnvVars); err != nil {
		return err
	}
	if st.svcSpec != nil {
		if err := check(st.svcSpec.EnvVars, st.svc.Spec.EnvVars); err != nil {
			return err
		}
	}
	if len(conns) > 0 {
		if err := s.checkCallerGroupRefs(ctx, st.ns, st.project, st.service, serviceGroup(st.svc), conns); err != nil {
			return err
		}
	}
	scope := st.env.Labels[labelEnv]
	if scope == "" || scope == "production" {
		return nil
	}
	all, err := s.Kube.ListKusoAddonsByLabels(ctx, st.ns, map[string]string{labelProject: st.project})
	if err != nil {
		return fmt.Errorf("list addons: %w", err)
	}
	if _, withheld := addons.WithholdProductionConnRefs(st.ran.EnvVars, st.env.Spec.EnvVars, st.env.Spec.EnvFromSecrets, all, scope, false, addons.OwnsAddons(st.env.Annotations)); len(withheld) > 0 {
		return fmt.Errorf("%s would point %s at production again", strings.Join(withheld, ", "), envGroupOf(st.env))
	}
	return nil
}

// planServingMounts works out which whole Secrets the env mounts after the
// revert: today's, filtered by the restored addon subscription, in the
// serving version's order. Returned is what it can't put back.
func (s *Service) planServingMounts(ctx context.Context, st *servingState) (kept []string, err error) {
	cur := st.env.Spec.EnvFromSecrets
	target := st.targetService()
	next := slices.Clone(cur)
	if target.SubscribedAddons != nil {
		conns, err := s.listProjectAddonConnSecrets(ctx, st.project)
		if err != nil {
			return nil, err
		}
		next = filterEnvFromForSubscription(next, target.SubscribedAddons, conns, st.project)
	}
	next = addons.DropExcludedAddonConns(next, st.env.Annotations)
	own := func(name string) bool {
		return slices.Contains(servingSecretNames(st.project, st.service, st.env), name)
	}
	var ordered []string
	for _, name := range st.ran.EnvFromSecrets {
		if slices.Contains(next, name) || own(name) {
			ordered = append(ordered, name)
		} else {
			kept = append(kept, name+" is no longer connected")
		}
	}
	for _, name := range next {
		if !slices.Contains(ordered, name) {
			ordered = append(ordered, name)
			if !own(name) {
				kept = append(kept, strings.TrimSuffix(strings.TrimPrefix(name, st.project+"-"), "-conn")+" was connected since")
			}
		}
	}
	st.envFrom = ordered
	return kept, nil
}

func (s *Service) planServingEnv(st *servingState) {
	st.volumes = restoredVolumes(st.ran.Volumes, st.env.Spec.Volumes)
	if len(st.volumes) > 0 {
		st.volumes = kube.VolumesForEnv(st.volumes, kube.IsProductionEnv(st.env))
	}
	ran, cur := reflect.ValueOf(st.ran), reflect.ValueOf(st.cur)
	t := ran.Type()
	for i := range t.NumField() {
		name := t.Field(i).Name
		if !envConfigFields[name] || envFieldsByHand[name] {
			continue
		}
		if !sameConfig(ran.Field(i).Interface(), cur.Field(i).Interface()) {
			st.envFields = append(st.envFields, name)
		}
	}
	sort.Strings(st.envFields)
}

var configLabels = map[string]string{
	"Autoscaling": "autoscaling", "Command": "start command", "DisableServiceLinks": "service links", "EphemeralStorageLimit": "disk limit",
	"Healthcheck": "health check", "Image": "image", "Placement": "placement", "PlatformAPIEgress": "access to the kuso API",
	"Port": "port", "PrivateEgress": "private networking", "PublicEnv": "public variables", "Release": "release command",
	"ReplicaCount": "replicas", "Resources": "size", "Runtime": "runtime", "Scale": "scaling", "SecurityContext": "security settings",
	"SpreadPolicy": "node spread", "StopGraceSeconds": "time to finish on stop", "TCPLiveness": "TCP liveness check",
}

// changes lists the plan, one row per setting, variable, file and volume.
func (st *servingState) changes() []ServingChange {
	out := []ServingChange{}
	scope := func(fields ...string) string {
		for _, f := range fields {
			if slices.Contains(st.svcFields, f) {
				return "service"
			}
		}
		return "environment"
	}
	ran, cur := reflect.ValueOf(st.ran), reflect.ValueOf(st.cur)
	for _, f := range st.envFields {
		c := ServingChange{Field: configLabels[f], Action: "change", Scope: scope(f)}
		if f == "ReplicaCount" || f == "Autoscaling" || f == "SpreadPolicy" {
			c.Scope = scope("Scale")
		}
		c.From, c.To = plainValue(f, cur.FieldByName(f).Interface()), plainValue(f, ran.FieldByName(f).Interface())
		out = append(out, c)
	}
	names := func(field, sc string, was, is map[string]any) {
		keys := slices.Collect(maps.Keys(was))
		for k := range is {
			if _, ok := was[k]; !ok {
				keys = append(keys, k)
			}
		}
		sort.Strings(keys)
		for _, k := range keys {
			w, had := was[k]
			n, has := is[k]
			switch {
			case had && has && sameConfig(w, n):
			case had && has:
				out = append(out, ServingChange{Field: field, Name: k, Action: "change", Scope: sc})
			case had:
				out = append(out, ServingChange{Field: field, Name: k, Action: "add", Scope: sc})
			default:
				out = append(out, ServingChange{Field: field, Name: k, Action: "remove", Scope: sc})
			}
		}
	}
	vars := func(list []kube.KusoEnvVar) map[string]any {
		m := map[string]any{}
		for _, e := range list {
			m[e.Name] = e
		}
		return m
	}
	names("variable", scope("EnvVars", "SharedEnvKeys"), vars(st.ran.EnvVars), vars(st.env.Spec.EnvVars))
	for _, name := range slices.Sorted(maps.Keys(st.secretKeys)) {
		sc := "environment"
		if name == kube.ServiceSecretName(st.project, st.service) {
			sc = "service"
		}
		for _, k := range slices.Sorted(maps.Keys(st.secretKeys[name])) {
			if slices.ContainsFunc(out, func(c ServingChange) bool { return c.Field == "variable" && c.Name == k }) {
				continue
			}
			out = append(out, ServingChange{Field: "variable", Name: k, Action: st.secretKeys[name][k], Scope: sc})
		}
	}
	files := func(list []kube.KusoEnvFile) map[string]any {
		m := map[string]any{}
		for p, sum := range envFileSums(list) {
			m[p] = sum
		}
		return m
	}
	names("file", scope("Files"), files(st.files), files(st.env.Spec.Files))
	vols := func(list []kube.KusoVolume) map[string]any {
		m := map[string]any{}
		for _, v := range list {
			m[v.Name] = v.MountPath
		}
		return m
	}
	names("volume", scope("Volumes"), vols(st.volumes), vols(st.env.Spec.Volumes))
	if st.svcSpec != nil && !sameConfig(st.svcSpec.SubscribedAddons, st.svc.Spec.SubscribedAddons) {
		out = append(out, ServingChange{Field: "connected addons", Action: "change", Scope: "service",
			From: strings.Join(st.svc.Spec.SubscribedAddons, ", "), To: strings.Join(st.svcSpec.SubscribedAddons, ", ")})
	}
	return out
}

// plainValue shows a setting that is never a secret; "" for the rest.
func plainValue(field string, v any) string {
	switch t := v.(type) {
	case *kube.KusoImage:
		if t != nil && t.Repository != "" {
			return t.TagRef()
		}
	case int32:
		return strconv.Itoa(int(t))
	case *int:
		if t != nil {
			return strconv.Itoa(*t)
		}
	case string:
		if field == "Runtime" {
			return t
		}
	case bool:
		return strconv.FormatBool(t)
	case *kube.KusoHealthcheck:
		if t != nil && t.Path != "" {
			return "GET " + t.Path
		}
		return "port check"
	case map[string]any:
		if field == "Resources" {
			return resourcesText(t)
		}
	}
	return ""
}

// resourcesText is a size as its limits ("cpu 500m, memory 512Mi"), or
// its requests when it sets no limits; "default" when it sets neither.
func resourcesText(res map[string]any) string {
	for _, k := range []string{"limits", "requests"} {
		m, _ := res[k].(map[string]any)
		var parts []string
		for _, r := range []string{"cpu", "memory"} {
			if v, ok := m[r]; ok {
				parts = append(parts, fmt.Sprintf("%s %v", r, v))
			}
		}
		if len(parts) > 0 {
			return strings.Join(parts, ", ")
		}
	}
	return "default"
}

func (s *Service) servingExecFields(ctx context.Context, st *servingState) []string {
	var out []string
	for _, f := range st.envFields {
		switch f {
		case "Runtime":
			out = append(out, ExecFieldRuntime)
		case "Command":
			out = append(out, ExecFieldCommand)
		case "Release":
			if st.ran.Release != nil && len(st.ran.Release.Command) > 0 {
				out = append(out, ExecFieldRelease)
			}
		case "PublicEnv":
			if publishesSecret(st.env.Spec.EnvVars, st.env.Spec.PublicEnv, st.ran.PublicEnv) {
				out = append(out, ExecFieldPublicEnv)
			}
		case "Image":
			if st.ran.Image == nil || st.cur.Image == nil || st.ran.Image.Repository != st.cur.Image.Repository {
				out = append(out, ExecFieldImage)
			}
		}
	}
	if !maps.Equal(envFileSums(st.files), envFileSums(st.env.Spec.Files)) {
		out = append(out, ExecFieldFiles)
	}
	sets := make([]EnvVar, 0, len(st.ran.EnvVars))
	for _, e := range st.ran.EnvVars {
		sets = append(sets, EnvVar{Name: e.Name, Value: e.Value, ValueFrom: e.ValueFrom})
	}
	out = append(out, ExecEnvSetFields(st.env.Spec.EnvVars, st.env.Spec.PublicEnv, sets, nil)...)
	for _, keys := range st.secretKeys {
		out = append(out, ExecEnvNameFields(slices.Collect(maps.Keys(keys))...)...)
	}
	if st.svcSpec != nil {
		next := []VolumePatch{}
		for _, v := range st.svcSpec.Volumes {
			next = append(next, VolumePatch{Name: v.Name, MountPath: v.MountPath, SizeGi: v.SizeGi, StorageClass: v.StorageClass, AccessMode: v.AccessMode})
		}
		out = append(out, VolumeExecFields(ctx, s.Kube, st.svc, &next)...)
	}
	return out
}

// token covers everything the plan was worked out from and would write.
func (st *servingState) token(target string) string {
	b, _ := json.Marshal([]any{
		target, kube.ServiceConfigHash(st.svc.Spec), st.env.UID, st.envConfig(), st.ran, st.svcSpec, st.envFrom, st.files, st.secrets, st.secretKeys,
	})
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:16])
}

// envConfig is the env's spec reduced to what shapes its pods.
func (st *servingState) envConfig() kube.KusoEnvironmentSpec { return envConfigOf(st.env.Spec) }

func envConfigOf(spec kube.KusoEnvironmentSpec) kube.KusoEnvironmentSpec {
	v := reflect.ValueOf(&spec).Elem()
	for i := range v.NumField() {
		if !envConfigFields[v.Type().Field(i).Name] {
			v.Field(i).SetZero()
		}
	}
	return spec
}

// ApplyServingRevert carries out the plan token names. The whole set goes
// back in one pass: the service's settings and secret values, and the
// environment's exact config, so its pods are the ones already serving.
func (s *Service) ApplyServingRevert(ctx context.Context, project, service, envName, token string) (*ServingRevert, error) {
	cur, err := s.ResolveDeployEnv(ctx, project, service, envName)
	if err != nil {
		return nil, err
	}
	return s.applyServingRevert(ctx, project, cur, func() (*ServingRevert, error) {
		plan, err := s.planServingRevert(ctx, project, cur.Namespace, cur.Name, false)
		if err != nil {
			return nil, err
		}
		if !plan.Available {
			return nil, fmt.Errorf("%w: %s", ErrNotRevertable, plan.Reason)
		}
		if plan.Token != token {
			return nil, fmt.Errorf("%w: the settings or the serving version changed since this was previewed; look at it again", ErrConflict)
		}
		return plan, nil
	})
}

// GuardRevert takes an environment back to the version that served before
// its current one, for the deploy check's guard. It is refused when the
// environment no longer runs image (someone deployed since the verdict).
func (s *Service) GuardRevert(ctx context.Context, project, ns, envCR, image string) (*ServingRevert, error) {
	cur, err := s.Kube.GetKusoEnvironment(ctx, ns, envCR)
	if err != nil {
		return nil, fmt.Errorf("get env: %w", err)
	}
	if !envOwnedByProject(cur, project) {
		return nil, fmt.Errorf("%w: environment %s", ErrNotFound, envCR)
	}
	return s.applyServingRevert(ctx, project, cur, func() (*ServingRevert, error) {
		plan, err := s.planServingRevert(ctx, project, cur.Namespace, cur.Name, true)
		if err != nil {
			return nil, err
		}
		if !plan.Available {
			return nil, fmt.Errorf("%w: %s", ErrNotRevertable, plan.Reason)
		}
		if img := plan.st.env.Spec.Image; img == nil || img.TagRef() != image {
			return nil, fmt.Errorf("%w: the environment no longer runs %s", ErrConflict, image)
		}
		return plan, nil
	})
}

// applyServingRevert plans under the service lock, then carries the plan out.
func (s *Service) applyServingRevert(ctx context.Context, project string, cur *kube.KusoEnvironment, planned func() (*ServingRevert, error)) (*ServingRevert, error) {
	short := kube.ServiceShort(project, cur.Spec.Service)
	mu := s.lockService(project, short)
	defer mu.Unlock()
	plan, err := planned()
	if err != nil {
		return nil, err
	}
	st := plan.st
	ctx, rev := s.beginRevision(ctx)
	ctx, done := s.captureServiceVars(ctx, st.ns, project, short)
	defer done()

	restoreSecrets, err := s.writeServingSecrets(ctx, st)
	if err != nil {
		return nil, err
	}
	owed, svc, err := s.writeServingService(ctx, st)
	if err != nil {
		return nil, errors.Join(err, restoreSecrets())
	}
	if err := s.writeServingEnv(ctx, st, svc); err != nil {
		// The service is back and marked; the repair loop brings the env level.
		if owed != nil {
			return nil, fmt.Errorf("%w: %w", ErrPropagationPending, err)
		}
		return nil, errors.Join(err, restoreSecrets())
	}
	s.recordServingRevert(ctx, rev, st, plan)
	var followErr error
	if slices.Contains(st.envFields, "Image") && s.Promotions != nil {
		if err := s.Promotions.FollowImage(ctx, st.env, *st.ran.Image, ""); err != nil {
			followErr = fmt.Errorf("%w: %w", builds.ErrFollowersBehind, err)
		}
	}
	if owed != nil {
		if len(st.others) == 0 {
			s.clearPropagation(ctx, st.ns, svc.Name, owed)
		} else {
			rest := *owed
			rest.Envs = st.others
			if err := s.propagate(ctx, st.ns, project, short, svc, changedFields{}, &rest); err != nil {
				return nil, errors.Join(err, followErr)
			}
		}
	}
	if followErr != nil {
		return nil, followErr
	}
	return plan, nil
}

func (s *Service) writeServingSecrets(ctx context.Context, st *servingState) (undo func() error, err error) {
	undo = func() error { return nil }
	if len(st.secrets) == 0 {
		return undo, nil
	}
	s.Kube.KeepSecretValues(ctx, st.ns, st.project, st.service)
	before := map[string]map[string][]byte{}
	undo = func() error {
		uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		var errs []error
		for name, data := range before {
			if _, err := s.putSecretKeys(uctx, st, name, data, st.secretKeys[name]); err != nil {
				errs = append(errs, fmt.Errorf("secret %s was changed and could not be changed back: %w", name, err))
			}
		}
		return errors.Join(errs...)
	}
	for _, name := range slices.Sorted(maps.Keys(st.secrets)) {
		old, err := s.putSecretKeys(ctx, st, name, st.secrets[name], st.secretKeys[name])
		if err != nil {
			return undo, errors.Join(fmt.Errorf("write secret %s: %w", name, err), undo())
		}
		before[name] = old
	}
	return undo, nil
}

// putSecretKeys gives the managed Secret name the value want has for each of
// keys, removing a key want lacks, and leaves every other key as it is now:
// one another request set meanwhile stays. old is what those keys held.
func (s *Service) putSecretKeys(ctx context.Context, st *servingState, name string, want map[string][]byte, keys map[string]string) (old map[string][]byte, err error) {
	apply := func(data map[string][]byte) map[string][]byte {
		out := maps.Clone(data)
		if out == nil {
			out = map[string][]byte{}
		}
		for k := range keys {
			if v, ok := want[k]; ok {
				out[k] = v
			} else {
				delete(out, k)
			}
		}
		return out
	}
	err = kube.RetryOnConflict(kube.DefaultBackoff, func() error {
		old = map[string][]byte{}
		sec, err := s.Kube.GetOwnedSecret(ctx, st.ns, st.project, name)
		if apierrors.IsNotFound(err) {
			_, err = s.Kube.CreateProjectSecret(ctx, st.ns, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: st.ns, Labels: map[string]string{
					kube.ManagedByLabel: "kuso-server", kube.LabelProject: st.project, kube.LabelService: st.service,
				}},
				Type: corev1.SecretTypeOpaque,
				Data: apply(nil),
			})
			if apierrors.IsAlreadyExists(err) {
				return apierrors.NewConflict(corev1.Resource("secrets"), name, err)
			}
			return err
		}
		if err != nil {
			return err
		}
		for k := range keys {
			if v, ok := sec.Data[k]; ok {
				old[k] = v
			}
		}
		sec = sec.DeepCopy()
		sec.Data = apply(sec.Data)
		_, err = s.Kube.Clientset.CoreV1().Secrets(st.ns).Update(ctx, sec, metav1.UpdateOptions{})
		return err
	})
	return old, err
}

// servingFlags are the propagation flags of the service fields that change.
func (st *servingState) servingFlags() changedFields {
	var c changedFields
	v := reflect.ValueOf(&c).Elem()
	for _, f := range st.svcFields {
		name := f
		if flag, ok := serviceFieldFlags[f]; ok {
			name = flag
		}
		v.FieldByName(name).SetBool(true)
	}
	if len(st.secretKeys[kube.ServiceSecretName(st.project, st.service)]) > 0 {
		c.SecretsRev = strconv.FormatInt(time.Now().UnixMilli(), 10)
	}
	return c
}

func (s *Service) writeServingService(ctx context.Context, st *servingState) (*pendingPropagation, *kube.KusoService, error) {
	flags := st.servingFlags()
	if flags.none() {
		return nil, st.svc, nil
	}
	want := kube.ServiceConfigHash(st.svc.Spec)
	svc, err := s.updateOwnedServiceWithRetry(ctx, st.ns, st.project, st.service, func(live *kube.KusoService) error {
		if kube.ServiceConfigHash(live.Spec) != want {
			return fmt.Errorf("%w: the service changed meanwhile; look at the revert again", ErrConflict)
		}
		if st.svcSpec != nil {
			dst, src := reflect.ValueOf(&live.Spec).Elem(), reflect.ValueOf(*st.svcSpec)
			for _, f := range st.svcFields {
				dst.FieldByName(f).Set(src.FieldByName(f))
			}
		}
		markPropagation(live, flags)
		return nil
	})
	if err != nil {
		return nil, nil, fmt.Errorf("update service: %w", err)
	}
	return readPropagation(svc), svc, nil
}

func (s *Service) writeServingEnv(ctx context.Context, st *servingState, svc *kube.KusoService) error {
	want, _ := json.Marshal(st.envConfig())
	_, err := s.updateOwnedEnvWithRetry(ctx, st.ns, st.project, st.env.Name, func(e *kube.KusoEnvironment) error {
		if have, _ := json.Marshal(envConfigOf(e.Spec)); string(have) != string(want) {
			return fmt.Errorf("%w: the environment changed meanwhile; look at the revert again", ErrConflict)
		}
		dst, src := reflect.ValueOf(&e.Spec).Elem(), reflect.ValueOf(st.ran)
		for _, f := range st.envFields {
			dst.FieldByName(f).Set(src.FieldByName(f))
		}
		e.Spec.EnvVars, e.Spec.EnvOverrides = st.ran.EnvVars, st.ran.EnvOverrides
		e.Spec.SharedEnvKeys, e.Spec.SubscribedAddons = svc.Spec.SharedEnvKeys, svc.Spec.SubscribedAddons
		e.Spec.EnvFromSecrets, e.Spec.Files, e.Spec.Volumes = st.envFrom, st.files, st.volumes
		e.Spec.SecretsRev = st.ran.SecretsRev
		e.Spec.ServiceConfig = kube.ServiceConfigHash(svc.Spec)
		if slices.Contains(st.envFields, "Image") {
			kube.ClearPendingImage(e)
			delete(e.Annotations, kube.AnnPromotedBuild)
			if b := s.buildOfImage(ctx, st, e.Spec.Image); b != "" {
				setAnn(e, kube.AnnPromotedBuild, b)
			}
			kube.StampPromotedAt(e, time.Now())
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("update env: %w", err)
	}
	return nil
}

func (s *Service) buildOfImage(ctx context.Context, st *servingState, img *kube.KusoImage) string {
	if img == nil || st.svc.Spec.RegistryImage() {
		return ""
	}
	builds, err := s.Kube.ListKusoBuildsByLabels(ctx, st.ns, map[string]string{labelProject: st.project})
	if err != nil {
		return ""
	}
	for i := range builds {
		if b := builds[i].Spec.Image; b != nil && b.Repository == img.Repository && b.Tag == img.Tag {
			return builds[i].Name
		}
	}
	return ""
}

func (s *Service) recordServingRevert(ctx context.Context, rev *revisionScope, st *servingState, plan *ServingRevert) {
	var vars, other []string
	for _, c := range plan.Changes {
		if c.Field == "variable" {
			vars = append(vars, c.Name)
		} else {
			other = append(other, strings.TrimSpace(c.Field+" "+c.Name))
		}
	}
	summary := "back to the serving config"
	if len(other) > 0 {
		summary += ": " + strings.Join(other, ", ")
	}
	if len(other) > 0 || len(vars) == 0 {
		rev.record(ctx, st.project, "service", st.service, summary, revisionSnapshot{Op: revOpServingRevert, Informational: true, Env: plan.Environment})
	}
	if len(vars) > 0 {
		rev.record(ctx, st.project, "service", st.service, "back to the serving config: "+strings.Join(vars, ", "),
			revisionSnapshot{Op: revOpEnvSecret, Informational: true, Keys: vars})
	}
}
