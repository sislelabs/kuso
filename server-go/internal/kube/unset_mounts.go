package kube

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
)

// envFrom mounts a Secret whole, so a variable an env unsets
// (spec.overrides.varsUnset) can only be kept out of its pods by mounting a
// copy of the Secret without that key. The stored CR, which the chart
// renders, names the copies, and so do the CRs of crons and runs made from
// the env. Everything that decodes one through this package sees the original
// names, so what judges or changes the mounts needn't know of the copies;
// PodMounts gives what a pod of the env must mount.

// annUnsetMounts is a JSON object {Secret: unsetMount} on an env, cron or
// run: the Secrets its pods get a copy of.
const annUnsetMounts = "kuso.sislelabs.com/unset-mounts"

// annCopyOf names, on a copy, the Secret it was made from.
const annCopyOf = "kuso.sislelabs.com/copy-of"

type unsetMount struct {
	Copy string `json:"copy"`
	// Anchor is a key the env also reads from the original by reference: the
	// charts derive the label that lets a pod reach an addon from the conn
	// Secret's name, which a copy doesn't carry.
	Anchor string `json:"anchor,omitempty"`
}

// UnsetVars are the variables env keeps out of its pods. One set for the env
// itself is not among them.
func (e *KusoEnvironment) UnsetVars() []string {
	if e.Spec.Overrides == nil {
		return nil
	}
	return slices.DeleteFunc(slices.Clone(e.Spec.Overrides.VarsUnset), func(n string) bool {
		return slices.Contains(e.Spec.EnvOverrides, n)
	})
}

// Unsets reports whether env leaves key out of what it mounts of secret. The
// env's own Secret holds only what was set for this env, so it is mounted
// as it is.
func (e *KusoEnvironment) Unsets(secret, key string) bool {
	return slices.Contains(e.UnsetVars(), key) && !e.ownSecret(secret)
}

func (e *KusoEnvironment) ownSecret(name string) bool {
	return name != ServiceSecretName(e.Spec.Project, e.Labels[LabelService]) && slices.Contains(EnvManagedSecrets(e.Spec.Project, e), name)
}

func unsetMountsOf(anns map[string]string) map[string]unsetMount {
	raw := anns[annUnsetMounts]
	if raw == "" {
		return nil
	}
	var out map[string]unsetMount
	if json.Unmarshal([]byte(raw), &out) != nil {
		return nil
	}
	return out
}

func shortSum(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:4])
}

// copyPrefix is what every copy of secret made for env starts with.
func copyPrefix(env, secret string) string { return env + "-" + shortSum(secret) + "-" }

// copyName changes with the unset list, so a change of it rolls the pods.
func copyName(env, secret string, unset []string) string {
	names := slices.Sorted(slices.Values(unset))
	return copyPrefix(env, secret) + shortSum(strings.Join(names, "\n")) + "-secrets"
}

// mountVar is a variable of an env, or of a cron or run made from one.
type mountVar interface{ KusoEnvVar | KusoRunEnv }

func varParts[V mountVar](v V) (name string, valueFrom map[string]any) {
	switch v := any(v).(type) {
	case KusoEnvVar:
		return v.Name, v.ValueFrom
	case KusoRunEnv:
		return v.Name, v.ValueFrom
	}
	return "", nil
}

func refVar[V mountVar](name, secret string) V {
	from := map[string]any{"secretKeyRef": map[string]any{"name": secret, "key": name}}
	var out V
	switch v := any(&out).(type) {
	case *KusoEnvVar:
		v.Name, v.ValueFrom = name, from
	case *KusoRunEnv:
		v.Name, v.ValueFrom = name, from
	}
	return out
}

func secretRef[V mountVar](v V) (secret, key string) {
	_, from := varParts(v)
	ref, _ := from["secretKeyRef"].(map[string]any)
	secret, _ = ref["name"].(string)
	key, _ = ref["key"].(string)
	return secret, key
}

func isAnchor[V mountVar](v V, secret, key string) bool {
	name, _ := varParts(v)
	n, k := secretRef(v)
	return key != "" && name == key && k == key && n == secret
}

// PodMounts is the variables and envFrom Secrets a pod of env gets.
func PodMounts(env *KusoEnvironment) (vars []KusoEnvVar, envFrom []string) {
	return podMounts(env.Annotations, env.Spec.EnvVars, env.Spec.EnvFromSecrets)
}

func podMounts[V mountVar](anns map[string]string, vars []V, envFrom []string) ([]V, []string) {
	mounts := unsetMountsOf(anns)
	if len(mounts) == 0 {
		return vars, envFrom
	}
	envFrom = slices.Clone(envFrom)
	vars = slices.Clone(vars)
	for i, name := range envFrom {
		m, ok := mounts[name]
		if !ok {
			continue
		}
		envFrom[i] = m.Copy
		if m.Anchor != "" && !slices.ContainsFunc(vars, func(v V) bool { n, _ := varParts(v); return n == m.Anchor }) {
			vars = append(vars, refVar[V](m.Anchor, name))
		}
	}
	return vars, envFrom
}

// foldUnsetMounts turns what podMounts gave back to the original names.
func foldUnsetMounts[V mountVar](anns map[string]string, vars []V, envFrom []string) ([]V, []string) {
	mounts := unsetMountsOf(anns)
	for _, name := range slices.Sorted(maps.Keys(mounts)) {
		m := mounts[name]
		vars, envFrom = foldMount(vars, envFrom, name, func(n string) bool { return n == m.Copy }, m.Anchor)
	}
	return vars, envFrom
}

func foldMount[V mountVar](vars []V, envFrom []string, name string, isCopy func(string) bool, anchor string) ([]V, []string) {
	i := slices.IndexFunc(envFrom, isCopy)
	if i < 0 {
		return vars, envFrom
	}
	envFrom = slices.Clone(envFrom)
	envFrom[i] = name
	return slices.DeleteFunc(slices.Clone(vars), func(v V) bool { return isAnchor(v, name, anchor) }), envFrom
}

// foldMounts gives a decoded object the original Secret names.
func foldMounts(obj any) {
	switch o := obj.(type) {
	case *KusoEnvironment:
		o.Spec.EnvVars, o.Spec.EnvFromSecrets = foldUnsetMounts(o.Annotations, o.Spec.EnvVars, o.Spec.EnvFromSecrets)
	case *KusoCron:
		o.Spec.Env, o.Spec.EnvFromSecrets = foldUnsetMounts(o.Annotations, o.Spec.Env, o.Spec.EnvFromSecrets)
	case *KusoRun:
		o.Spec.Env, o.Spec.EnvFromSecrets = foldUnsetMounts(o.Annotations, o.Spec.Env, o.Spec.EnvFromSecrets)
	}
}

// storedForm is obj as its chart must read it: mounting the copies.
func storedForm(obj any) any {
	switch o := obj.(type) {
	case *KusoEnvironment:
		c := *o
		c.Spec.EnvVars, c.Spec.EnvFromSecrets = PodMounts(o)
		return &c
	case *KusoCron:
		c := *o
		c.Spec.Env, c.Spec.EnvFromSecrets = podMounts(o.Annotations, o.Spec.Env, o.Spec.EnvFromSecrets)
		return &c
	case *KusoRun:
		c := *o
		c.Spec.Env, c.Spec.EnvFromSecrets = podMounts(o.Annotations, o.Spec.Env, o.Spec.EnvFromSecrets)
		return &c
	}
	return obj
}

// WithUnsetMounts is anns, of a cron or run that mounts what env does, with
// the copies env's pods get in place of the Secrets it unsets variables of.
func WithUnsetMounts(anns map[string]string, env *KusoEnvironment) map[string]string {
	raw := env.Annotations[annUnsetMounts]
	if raw == anns[annUnsetMounts] {
		return anns
	}
	anns = maps.Clone(anns)
	if raw == "" {
		delete(anns, annUnsetMounts)
		return anns
	}
	if anns == nil {
		anns = map[string]string{}
	}
	anns[annUnsetMounts] = raw
	return anns
}

// FoldRolloutMounts gives ran, the spec an earlier rollout of env was
// rendered from, the original names of the Secrets env mounts now. The
// copies ran names can be of an older unset list than env's.
func FoldRolloutMounts(env *KusoEnvironment, ran *KusoEnvironmentSpec) {
	for _, name := range env.Spec.EnvFromSecrets {
		prefix := copyPrefix(env.Name, name)
		if !slices.ContainsFunc(ran.EnvFromSecrets, func(n string) bool { return strings.HasPrefix(n, prefix) }) {
			continue
		}
		var anchor string
		for _, v := range ran.EnvVars {
			if isAnchor(v, name, v.Name) && !slices.ContainsFunc(env.Spec.EnvVars, func(e KusoEnvVar) bool { return e.Name == v.Name }) {
				anchor = v.Name
			}
		}
		ran.EnvVars, ran.EnvFromSecrets = foldMount(ran.EnvVars, ran.EnvFromSecrets, name, func(n string) bool { return strings.HasPrefix(n, prefix) }, anchor)
	}
}

// DecodeEnvironment decodes an env read through the dynamic client.
func DecodeEnvironment(u *unstructured.Unstructured) (*KusoEnvironment, error) {
	out := new(KusoEnvironment)
	if err := fromUnstructured(u, out); err != nil {
		return nil, err
	}
	return out, nil
}

// Decode decodes a CR read through the dynamic client.
func Decode(u *unstructured.Unstructured, out any) error { return fromUnstructured(u, out) }

// UnfilteredEnv is the env u with the original Secret names; u itself when it
// mounts no copy.
func UnfilteredEnv(u *unstructured.Unstructured) *unstructured.Unstructured {
	if u == nil || u.GetAnnotations()[annUnsetMounts] == "" {
		return u
	}
	env, err := DecodeEnvironment(u)
	if err != nil {
		return u
	}
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(env)
	if err != nil {
		return u
	}
	return &unstructured.Unstructured{Object: m}
}

// planUnsetMounts settles which Secrets env's pods get a copy of and writes
// the copies, before the env that names them is written. roll reports a copy
// that was empty and now isn't: its Secret came after the env, whose pods
// started without the values.
func (c *Client) planUnsetMounts(ctx context.Context, ns string, env *KusoEnvironment) (roll bool, err error) {
	unset := env.UnsetVars()
	had := unsetMountsOf(env.Annotations)
	if len(unset) == 0 || c.Clientset == nil {
		if len(unset) == 0 {
			delete(env.Annotations, annUnsetMounts)
		}
		return false, nil
	}
	data := map[string]map[string][]byte{}
	last := map[string]string{} // key -> the Secret the pod takes it from
	for _, name := range env.Spec.EnvFromSecrets {
		sec, err := c.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			// Mounted as an empty copy, or it would come up whole.
			data[name] = map[string][]byte{}
			continue
		}
		if err != nil {
			return false, fmt.Errorf("read what %s unsets from secret %s: %w", env.Name, name, err)
		}
		data[name] = map[string][]byte{}
		for k, v := range sec.Data {
			if !env.Unsets(name, k) {
				data[name][k] = v
				last[k] = name
			}
		}
		if len(data[name]) == len(sec.Data) && had[name].Copy == "" {
			delete(data, name)
		}
	}
	mounts := map[string]unsetMount{}
	for _, name := range env.Spec.EnvFromSecrets {
		if env.ownSecret(name) {
			continue
		}
		// A copy stays once made: going back to the original when its key is
		// removed would only roll the pods.
		if _, ok := data[name]; !ok && had[name].Copy == "" {
			continue
		}
		m := unsetMount{Copy: copyName(env.Name, name, unset)}
		if strings.HasSuffix(name, "-conn") || strings.HasSuffix(name, "-readonly") {
			m.Anchor = anchorFor(env, name, had[name].Anchor, data[name], last)
		}
		mounts[name] = m
		filled, err := c.writeUnsetCopy(ctx, ns, env, name, m.Copy, data[name])
		if err != nil {
			return false, fmt.Errorf("write the copy of %s without what %s unsets: %w", name, env.Name, err)
		}
		roll = roll || filled
	}
	if len(mounts) == 0 {
		delete(env.Annotations, annUnsetMounts)
		return false, nil
	}
	raw, err := json.Marshal(mounts)
	if err != nil {
		return false, err
	}
	if env.Annotations == nil {
		env.Annotations = map[string]string{}
	}
	env.Annotations[annUnsetMounts] = string(raw)
	return roll, nil
}

// anchorFor picks a variable the pod takes from secret anyway, so that
// reading it by reference changes nothing. None is needed when the env
// references the Secret already.
func anchorFor(env *KusoEnvironment, secret, had string, data map[string][]byte, last map[string]string) string {
	inline := map[string]bool{}
	for _, v := range env.Spec.EnvVars {
		if n, _ := secretRef(v); n == secret {
			return ""
		}
		inline[v.Name] = true
	}
	fits := func(k string) bool { return data[k] != nil && last[k] == secret && !inline[k] }
	if fits(had) {
		return had
	}
	for _, k := range slices.Sorted(maps.Keys(data)) {
		if fits(k) {
			return k
		}
	}
	return ""
}

func (c *Client) writeUnsetCopy(ctx context.Context, ns string, env *KusoEnvironment, of, name string, data map[string][]byte) (filled bool, err error) {
	ctx = WithServerValues(ctx)
	api := c.Clientset.CoreV1().Secrets(ns)
	var owners []metav1.OwnerReference
	if env.UID != "" {
		owners = []metav1.OwnerReference{OwnerRefForEnvironment(env)}
	}
	err = RetryOnConflict(DefaultRetry, func() error {
		cur, err := api.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			_, err = api.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Name: name, Namespace: ns, OwnerReferences: owners,
					Labels:      map[string]string{"app.kubernetes.io/managed-by": "kuso-server"},
					Annotations: map[string]string{annCopyOf: of},
				},
				Type: corev1.SecretTypeOpaque, Data: data,
			}, metav1.CreateOptions{})
			return err
		}
		if err != nil {
			return err
		}
		if cur.Annotations[annCopyOf] != of {
			return fmt.Errorf("secret %s exists and is not a copy of %s", name, of)
		}
		if maps.EqualFunc(cur.Data, data, bytes.Equal) && (owners == nil || reflect.DeepEqual(cur.OwnerReferences, owners)) {
			return nil
		}
		filled = len(cur.Data) == 0 && len(data) > 0
		cur.Data = data
		if owners != nil {
			cur.OwnerReferences = owners
		}
		_, err = api.Update(ctx, cur, metav1.UpdateOptions{})
		return err
	})
	return filled, err
}

// RenewUnsetMounts is env with its filtered copies level with what the
// Secrets hold now, for a Job about to mount them.
func (c *Client) RenewUnsetMounts(ctx context.Context, env *KusoEnvironment) (*KusoEnvironment, error) {
	if len(env.UnsetVars()) == 0 {
		return env, nil
	}
	live, err := c.UpdateKusoEnvironmentWithRetry(ctx, env.Namespace, env.Name, func(*KusoEnvironment) error { return nil })
	if err != nil {
		return nil, err
	}
	out := *env
	out.Annotations = live.Annotations
	return &out, nil
}

// BumpSecretsRev rolls env's pods after a value of a Secret they mount
// changed.
func (c *Client) BumpSecretsRev(ctx context.Context, ns string, env *KusoEnvironment) error {
	rev := strconv.FormatInt(time.Now().UnixMilli(), 10)
	if len(env.UnsetVars()) > 0 {
		// The full write renews the filtered copies first.
		_, err := c.UpdateKusoEnvironmentWithRetry(ctx, ns, env.Name, func(e *KusoEnvironment) error {
			e.Spec.SecretsRev = rev
			return nil
		})
		return err
	}
	patch := fmt.Sprintf(`{"spec":{"secretsRev":%q}}`, rev)
	_, err := c.Dynamic.Resource(GVREnvironments).Namespace(ns).
		Patch(ctx, env.Name, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
	return err
}
