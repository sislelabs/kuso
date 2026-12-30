package kube

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
)

// What a running rollout was configured with: the env chart copies the env's
// values onto its Deployment (AnnRolloutConfig), the deployment controller
// copies that onto the ReplicaSet, and env.spec.serviceConfig names the
// service config they came from. The earlier service configs and managed
// Secret values are kept here, each stored when something is about to
// replace it.

// AnnRolloutConfig is the env chart's values a Deployment (and so a
// ReplicaSet) was rendered from, as base64 JSON, file contents hashed.
const AnnRolloutConfig = "kuso.sislelabs.com/rollout-config"

const (
	configHistoryMaxEntries = 48
	configHistoryMaxBytes   = 700 << 10

	configKeyPrefix  = "config."
	secretsKeyPrefix = "secrets."
	configMetaKey    = "meta"
	// liveSecretsKey is what each managed Secret of the service holds now,
	// kept by internal/secretguard so one deleted outside kuso can be put
	// back. AnnLiveSecretKeys lists its key names per Secret, readable from
	// the data-stripped informer cache.
	liveSecretsKey = "live"
	// liveSecretMetaKey is each copied Secret's kuso annotations
	// (env-value-kinds, generated markers), so a restore keeps which values
	// are plain. A separate key: older records hold data only.
	liveSecretMetaKey = "live-meta"
	// liveSecretDeletedKey is {secret name: UID} of the managed Secrets kuso
	// deleted on purpose. A copy of that UID taken by a sweep that read the
	// Secret just before the delete is not kept, and none is restored.
	liveSecretDeletedKey = "live-deleted"
)

// AnnLiveSecretKeys is a JSON object {secret name: [key names]} on the
// config-history Secret: the variables each managed Secret is known to hold.
const AnnLiveSecretKeys = "kuso.sislelabs.com/live-secret-keys"

// ConfigHistorySecretName holds a service's earlier configs. Never mounted
// and not referenceable from an env var, like VarHistorySecretName.
func ConfigHistorySecretName(project, service string) string {
	return project + "-" + service + "-config-history"
}

// ServiceHistorySecretNames are the Secrets that go with a service name.
func ServiceHistorySecretNames(project, service string) []string {
	return []string{VarHistorySecretName(project, service), ConfigHistorySecretName(project, service)}
}

// serviceConfigFields says for every field of KusoServiceSpec whether it is
// part of what a rollout runs. A test fails for a field that isn't here.
var serviceConfigFields = map[string]bool{
	"Command": true, "EnvVars": true, "Files": true, "Healthcheck": true, "Image": true, "Placement": true,
	"PlatformAPIEgress": true, "Port": true, "PrivateEgress": true, "PublicEnv": true, "Release": true,
	"Resources": true, "Runtime": true, "Scale": true, "SecurityContext": true, "SharedEnvKeys": true,
	"StopGraceSeconds": true, "SubscribedAddons": true, "TCPLiveness": true, "Volumes": true,

	// Who and where it is, not how its pods run.
	"Project": false, "DisplayName": false, "FromService": false, "Previews": false, "DependencyUpdates": false, "Stopped": false, "Sleep": false, "Uptime": false, "Verify": false,
	// The ingress in front.
	"Domains": false, "Internal": false, "RequestLimits": false,
	// The build and deploy before.
	"AutoDeployPaused": false, "BuildArgs": false, "Buildpacks": false, "Dockerfile": false, "Github": false, "Repo": false,
	"SnapshotBeforeDeploy": false, "Static": false, "StrictBuildSecrets": false, "WaitForCI": false, "WatchPaths": false,
}

// ServiceConfigFieldNames lists the fields a rollout runs, sorted.
func ServiceConfigFieldNames() []string {
	var out []string
	for name, rolls := range serviceConfigFields {
		if rolls {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// ServiceConfigOf is spec reduced to what a rollout runs.
func ServiceConfigOf(spec KusoServiceSpec) KusoServiceSpec {
	v := reflect.ValueOf(&spec).Elem()
	for i := range v.NumField() {
		if !serviceConfigFields[v.Type().Field(i).Name] {
			v.Field(i).SetZero()
		}
	}
	return spec
}

// ServiceConfigHash names a service config.
func ServiceConfigHash(spec KusoServiceSpec) string {
	b, _ := json.Marshal(ServiceConfigOf(spec))
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:8])
}

type storedConfig struct {
	LeftAt time.Time       `json:"leftAt"`
	Spec   KusoServiceSpec `json:"spec"`
}

type storedSecrets struct {
	LeftAt time.Time                    `json:"leftAt"`
	Values map[string]map[string][]byte `json:"values"`
}

type configMeta struct {
	// Base is the first config ever stored: what envs without a
	// spec.serviceConfig ran.
	Base string `json:"base,omitempty"`
	// SecretsLost is the newest secretsRev whose values were dropped.
	SecretsLost int64 `json:"secretsLost,omitempty"`
}

// ConfigHistory is a service's earlier configs.
type ConfigHistory struct {
	meta    configMeta
	configs map[string]storedConfig
	secrets map[int64]storedSecrets
	live    map[string]map[string][]byte
	liveAnn map[string]map[string]string
	deleted map[string]string
}

// LiveSecret is what the managed Secret name held when kuso last saw it;
// nothing for one kuso deleted on purpose.
func (h *ConfigHistory) LiveSecret(name string) (map[string][]byte, bool) {
	if _, gone := h.deleted[name]; gone {
		return nil, false
	}
	v, ok := h.live[name]
	return v, ok && len(v) > 0
}

// LiveSecretAnnotations are the kuso annotations name carried when kuso
// last saw it; nil for a copy recorded before they were kept.
func (h *ConfigHistory) LiveSecretAnnotations(name string) map[string]string {
	return h.liveAnn[name]
}

// LiveSecretNames are the managed Secrets kuso holds a copy of.
func (h *ConfigHistory) LiveSecretNames() []string {
	out := make([]string, 0, len(h.live))
	for n := range h.live {
		out = append(out, n)
	}
	sort.Strings(out)
	return out
}

// Config is the stored service config named hash; "" names the one envs ran
// before they recorded any.
func (h *ConfigHistory) Config(hash string) (KusoServiceSpec, bool) {
	if hash == "" {
		hash = h.meta.Base
	}
	c, ok := h.configs[hash]
	return c.Spec, ok
}

// HasBase reports whether any config was ever replaced.
func (h *ConfigHistory) HasBase() bool { return h.meta.Base != "" }

// Secrets is what the service's managed Secrets held while envs ran with
// secretsRev. changed is false when nothing replaced those values since; ok
// is false when they are no longer stored.
func (h *ConfigHistory) Secrets(secretsRev string) (values map[string]map[string][]byte, changed, ok bool) {
	rev := parseSecretsRev(secretsRev)
	if h.meta.SecretsLost > 0 && rev <= h.meta.SecretsLost {
		return nil, true, false
	}
	// Revs that changed no managed value (a restart, a shared secret) store
	// nothing, so the values at rev are the ones stored at the next change.
	next, found := int64(0), false
	for r := range h.secrets {
		if r >= rev && (!found || r < next) {
			next, found = r, true
		}
	}
	if !found {
		return nil, false, true
	}
	return h.secrets[next].Values, true, true
}

func parseSecretsRev(s string) int64 {
	n, _ := strconv.ParseInt(s, 10, 64)
	return n
}

func packHistory(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	w := gzip.NewWriter(&buf)
	if _, err := w.Write(raw); err != nil {
		return nil, err
	}
	if err := w.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

func unpackHistory(b []byte, v any) error {
	r, err := gzip.NewReader(bytes.NewReader(b))
	if err != nil {
		return err
	}
	raw, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	return json.Unmarshal(raw, v)
}

func decodeConfigHistory(data map[string][]byte) *ConfigHistory {
	h := &ConfigHistory{configs: map[string]storedConfig{}, secrets: map[int64]storedSecrets{}}
	_ = json.Unmarshal(data[configMetaKey], &h.meta)
	if raw, ok := data[liveSecretsKey]; ok {
		_ = unpackHistory(raw, &h.live)
	}
	if raw, ok := data[liveSecretMetaKey]; ok {
		_ = unpackHistory(raw, &h.liveAnn)
	}
	if raw, ok := data[liveSecretDeletedKey]; ok {
		_ = unpackHistory(raw, &h.deleted)
	}
	for k, raw := range data {
		if hash, ok := strings.CutPrefix(k, configKeyPrefix); ok {
			var c storedConfig
			if unpackHistory(raw, &c) == nil {
				h.configs[hash] = c
			}
		}
		if rev, ok := strings.CutPrefix(k, secretsKeyPrefix); ok {
			var s storedSecrets
			if unpackHistory(raw, &s) == nil {
				h.secrets[parseSecretsRev(rev)] = s
			}
		}
	}
	return h
}

// EmptyConfigHistory is the history of a service nothing was stored for.
func EmptyConfigHistory() *ConfigHistory { return decodeConfigHistory(nil) }

// LoadConfigHistory reads what is stored for a service; empty when nothing is.
func (c *Client) LoadConfigHistory(ctx context.Context, ns, project, service string) (*ConfigHistory, error) {
	sec, err := c.GetOwnedSecret(ctx, ns, project, ConfigHistorySecretName(project, service))
	if apierrors.IsNotFound(err) || errors.Is(err, ErrNotOwned) {
		return decodeConfigHistory(nil), nil
	}
	if err != nil {
		return nil, fmt.Errorf("read config history: %w", err)
	}
	return decodeConfigHistory(sec.Data), nil
}

// keepServiceConfig stores the config svc has now; called before it is
// replaced. Best-effort: without it a revert is not offered.
func (c *Client) keepServiceConfig(ctx context.Context, svc *KusoService) {
	if c.Clientset == nil || svc.Spec.Project == "" {
		return
	}
	hash := ServiceConfigHash(svc.Spec)
	short := ServiceShort(svc.Spec.Project, svc.Name)
	err := c.editConfigHistory(ctx, svc.Namespace, svc.Spec.Project, short, func(data map[string][]byte, meta *configMeta) (bool, error) {
		if meta.Base == "" {
			meta.Base = hash
		}
		raw, err := packHistory(storedConfig{LeftAt: time.Now().UTC(), Spec: ServiceConfigOf(svc.Spec)})
		data[configKeyPrefix+hash] = raw
		return true, err
	})
	if err != nil {
		slog.WarnContext(ctx, "config history: earlier service config not kept", "service", svc.Name, "err", err)
	}
}

// KeepSecretValues stores what the service's managed Secrets hold now, under
// the secretsRev its envs run with. Call it before changing one.
func (c *Client) KeepSecretValues(ctx context.Context, ns, project, service string) {
	if c == nil || c.Clientset == nil || c.Dynamic == nil {
		return
	}
	if err := c.keepSecretValues(ctx, ns, project, service); err != nil {
		slog.WarnContext(ctx, "config history: earlier secret values not kept", "project", project, "service", service, "err", err)
	}
}

func (c *Client) keepSecretValues(ctx context.Context, ns, project, service string) error {
	envs, err := c.ListKusoEnvironmentsLive(ctx, ns, map[string]string{LabelProject: project, LabelService: service})
	if err != nil {
		return err
	}
	revs := map[int64]bool{}
	names := []string{ServiceSecretName(project, service)}
	for i := range envs {
		revs[parseSecretsRev(envs[i].Spec.SecretsRev)] = true
		if _, listed := envs[i].Annotations[AnnManagedSecrets]; listed {
			owned, err := c.WithOwnedSecrets(ctx, ns, project, &envs[i])
			if err != nil {
				return err
			}
			names = append(names, EnvOwnSecrets(project, owned)...)
		} else if scope := envs[i].Labels[LabelEnv]; scope != "" {
			names = append(names, EnvScopeSecretName(project, service, scope))
		}
	}
	if len(revs) == 0 {
		return nil
	}
	values := map[string]map[string][]byte{}
	for _, name := range names {
		sec, err := c.GetOwnedSecret(ctx, ns, project, name)
		if apierrors.IsNotFound(err) || errors.Is(err, ErrNotOwned) {
			continue
		}
		if err != nil {
			return err
		}
		values[name] = sec.Data
	}
	return c.editConfigHistory(ctx, ns, project, service, func(data map[string][]byte, _ *configMeta) (bool, error) {
		changed := false
		for rev := range revs {
			key := secretsKeyPrefix + strconv.FormatInt(rev, 10)
			if _, kept := data[key]; kept {
				continue
			}
			raw, err := packHistory(storedSecrets{LeftAt: time.Now().UTC(), Values: values})
			if err != nil {
				return false, err
			}
			data[key], changed = raw, true
		}
		return changed, nil
	})
}

// KeepLiveSecret records what the managed Secret name holds now, with its
// kuso annotations; a nil sec forgets it. A no-op when the record already
// says so, or when sec is the Secret DeleteManagedSecret deleted.
func (c *Client) KeepLiveSecret(ctx context.Context, ns, project, service, name string, sec *corev1.Secret) error {
	return c.editLiveSecret(ctx, ns, project, service, name, sec, "")
}

// editLiveSecret is KeepLiveSecret; a non-empty deletedUID also marks that
// Secret as deleted by kuso.
func (c *Client) editLiveSecret(ctx context.Context, ns, project, service, name string, sec *corev1.Secret, deletedUID types.UID) error {
	var data map[string][]byte
	var ann map[string]string
	var uid types.UID
	if sec != nil {
		data, ann, uid = sec.Data, liveSecretAnnotations(sec.Annotations), sec.UID
	}
	return c.editConfigHistory(ctx, ns, project, service, func(raw map[string][]byte, _ *configMeta) (bool, error) {
		live := map[string]map[string][]byte{}
		meta := map[string]map[string]string{}
		deleted := map[string]string{}
		for key, m := range map[string]any{liveSecretsKey: &live, liveSecretMetaKey: &meta, liveSecretDeletedKey: &deleted} {
			if b, ok := raw[key]; ok {
				_ = unpackHistory(b, m)
			}
		}
		changed := false
		if deletedUID != "" && deleted[name] != string(deletedUID) {
			deleted[name], changed = string(deletedUID), true
		}
		if len(data) > 0 {
			if gone, ok := deleted[name]; ok {
				if uid != "" && gone == string(uid) {
					return false, nil
				}
				delete(deleted, name)
				changed = true
			}
		}
		old, had := live[name]
		if len(data) == 0 {
			if had || meta[name] != nil {
				delete(live, name)
				delete(meta, name)
				changed = true
			}
		} else if !had || !reflect.DeepEqual(old, data) || !reflect.DeepEqual(meta[name], ann) {
			live[name] = data
			if ann == nil {
				delete(meta, name)
			} else {
				meta[name] = ann
			}
			changed = true
		}
		if !changed {
			return false, nil
		}
		if err := putPacked(raw, liveSecretsKey, live); err != nil {
			return false, err
		}
		if err := putPacked(raw, liveSecretMetaKey, meta); err != nil {
			return false, err
		}
		return true, putPacked(raw, liveSecretDeletedKey, deleted)
	})
}

func putPacked[V any](raw map[string][]byte, key string, m map[string]V) error {
	if len(m) == 0 {
		delete(raw, key)
		return nil
	}
	b, err := packHistory(m)
	raw[key] = b
	return err
}

// liveSecretAnnotations are the annotations a restore must carry over: the
// ones kuso itself writes on a managed Secret.
func liveSecretAnnotations(in map[string]string) map[string]string {
	var out map[string]string
	for k, v := range in {
		if strings.Contains(k, "kuso.sislelabs.com/") {
			if out == nil {
				out = map[string]string{}
			}
			out[k] = v
		}
	}
	return out
}

// RecordLiveSecret refreshes kuso's copy of a managed Secret right after
// kuso wrote it, so a delete moments later is restored with that write
// rather than the copy secretguard took before it. Best-effort.
func (c *Client) RecordLiveSecret(ctx context.Context, ns, project, service, name string) {
	if c == nil || c.Clientset == nil {
		return
	}
	sec, err := c.GetOwnedSecret(ctx, ns, project, name)
	if err == nil {
		err = c.KeepLiveSecret(ctx, ns, project, service, name, sec)
	}
	if err != nil && !apierrors.IsNotFound(err) && !errors.Is(err, ErrNotOwned) {
		slog.WarnContext(ctx, "config history: copy of a variables Secret not refreshed", "secret", name, "err", err)
	}
}

// DeleteManagedSecret deletes a service's managed variables Secret on
// purpose: kuso's copy goes first, and the Secret's UID is marked deleted so
// a secretguard sweep that read it a moment earlier can't write the copy
// back and have the next sweep put the Secret back.
func (c *Client) DeleteManagedSecret(ctx context.Context, ns, project, service, name string, opts metav1.DeleteOptions) error {
	var uid types.UID
	if sec, err := c.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{}); err == nil {
		uid = sec.UID
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("read %s: %w", name, err)
	}
	// No history yet: secretguard never copied this service's Secrets, so
	// only its very first sweep racing this delete could; marking would
	// create a history Secret behind a service being torn down.
	if _, err := c.Clientset.CoreV1().Secrets(ns).Get(ctx, ConfigHistorySecretName(project, service), metav1.GetOptions{}); apierrors.IsNotFound(err) {
		uid = ""
	}
	if err := c.editLiveSecret(ctx, ns, project, service, name, nil, uid); err != nil {
		return fmt.Errorf("forget the copy of %s: %w", name, err)
	}
	return c.Clientset.CoreV1().Secrets(ns).Delete(ctx, name, opts)
}

func liveSecretKeysAnnotation(raw []byte) (string, error) {
	live := map[string]map[string][]byte{}
	if err := unpackHistory(raw, &live); err != nil {
		return "", err
	}
	keys := make(map[string][]string, len(live))
	for name, data := range live {
		ks := make([]string, 0, len(data))
		for k := range data {
			ks = append(ks, k)
		}
		sort.Strings(ks)
		keys[name] = ks
	}
	b, err := json.Marshal(keys)
	return string(b), err
}

// LiveSecretKeys reads AnnLiveSecretKeys off a config-history Secret.
func LiveSecretKeys(sec *corev1.Secret) map[string][]string {
	out := map[string][]string{}
	if sec != nil {
		_ = json.Unmarshal([]byte(sec.Annotations[AnnLiveSecretKeys]), &out)
	}
	return out
}

func (c *Client) editConfigHistory(ctx context.Context, ns, project, service string, edit func(data map[string][]byte, meta *configMeta) (bool, error)) error {
	// The change it precedes must not be lost to a caller that went away.
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	name := ConfigHistorySecretName(project, service)
	secrets := c.Clientset.CoreV1().Secrets(ns)
	return RetryOnError(DefaultBackoff, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		sec, err := c.GetOwnedSecret(ctx, ns, project, name)
		missing := apierrors.IsNotFound(err)
		if missing {
			sec = &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{
					ManagedByLabel: "kuso-server", LabelProject: project, LabelService: service,
				}},
				Type: corev1.SecretTypeOpaque,
			}
		} else if err != nil {
			return err
		}
		sec = sec.DeepCopy()
		if sec.Data == nil {
			sec.Data = map[string][]byte{}
		}
		var meta configMeta
		_ = json.Unmarshal(sec.Data[configMetaKey], &meta)
		changed, err := edit(sec.Data, &meta)
		if err != nil || !changed {
			return err
		}
		trimConfigHistory(sec.Data, &meta)
		if sec.Data[configMetaKey], err = json.Marshal(meta); err != nil {
			return err
		}
		if raw, ok := sec.Data[liveSecretsKey]; ok {
			ann, err := liveSecretKeysAnnotation(raw)
			if err != nil {
				return err
			}
			if sec.Annotations == nil {
				sec.Annotations = map[string]string{}
			}
			sec.Annotations[AnnLiveSecretKeys] = ann
		} else {
			delete(sec.Annotations, AnnLiveSecretKeys)
		}
		if missing {
			_, err = secrets.Create(ctx, sec, metav1.CreateOptions{})
		} else {
			_, err = secrets.Update(ctx, sec, metav1.UpdateOptions{})
		}
		return err
	})
}

func trimConfigHistory(data map[string][]byte, meta *configMeta) {
	type row struct {
		key string
		at  time.Time
	}
	h := decodeConfigHistory(data)
	var rows []row
	for hash, c := range h.configs {
		rows = append(rows, row{configKeyPrefix + hash, c.LeftAt})
	}
	for rev, s := range h.secrets {
		rows = append(rows, row{secretsKeyPrefix + strconv.FormatInt(rev, 10), s.LeftAt})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].at.After(rows[j].at) })
	size := 0
	for i, r := range rows {
		size += len(data[r.key])
		if i == 0 || (i < configHistoryMaxEntries && size <= configHistoryMaxBytes) {
			continue
		}
		size -= len(data[r.key])
		delete(data, r.key)
		if rev, ok := strings.CutPrefix(r.key, secretsKeyPrefix); ok {
			meta.SecretsLost = max(meta.SecretsLost, parseSecretsRev(rev))
		}
	}
}

// ServiceConfigFieldClassified reports whether serviceConfigFields decides name.
func ServiceConfigFieldClassified(name string) bool {
	_, ok := serviceConfigFields[name]
	return ok
}
