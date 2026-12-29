package kube

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// fromUnstructured decodes a single unstructured object into out.
//
// runtime.DefaultUnstructuredConverter handles json struct tags correctly,
// so the typed structs in types.go round-trip without any manual mapping.
func fromUnstructured(u *unstructured.Unstructured, out any) error {
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(u.Object, out); err != nil {
		return fmt.Errorf("kube: decode %s/%s: %w", u.GetKind(), u.GetName(), err)
	}
	foldMounts(out)
	return nil
}

func decodeList[T any](list *unstructured.UnstructuredList, gvr schema.GroupVersionResource) ([]T, error) {
	out := make([]T, 0, len(list.Items))
	for i := range list.Items {
		var item T
		if err := fromUnstructured(&list.Items[i], &item); err != nil {
			return nil, fmt.Errorf("kube: decode %s item %d: %w", gvr.Resource, i, err)
		}
		out = append(out, item)
	}
	return out, nil
}

// list is the generic dynamic-client → typed-slice helper.
//
// When c.Cache is set and synced for gvr the list is served from the
// local informer cache. LabelSelector is parsed and applied
// client-side against the in-memory index, which is far cheaper than
// a live LIST — the indexer is already fully resident, the selector
// is just a filter pass over a Go slice. FieldSelector still goes to
// the live API because field indices vary by resource version.
func list[T any](ctx context.Context, c *Client, gvr schema.GroupVersionResource, namespace string, opts metav1.ListOptions) ([]T, error) {
	if c.Cache != nil && opts.FieldSelector == "" {
		// A selector that doesn't parse goes to the apiserver, which says why.
		if sel, err := labels.Parse(opts.LabelSelector); err == nil {
			if items, ok := c.Cache.ListFromCacheShared(gvr, namespace, sel); ok {
				out := make([]T, 0, len(items))
				for _, u := range items {
					var item T
					if err := fromUnstructured(u.DeepCopy(), &item); err != nil {
						return nil, fmt.Errorf("kube: decode cached %s: %w", gvr.Resource, err)
					}
					out = append(out, item)
				}
				return out, nil
			}
		}
	}
	raw, err := c.Dynamic.Resource(gvr).Namespace(namespace).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("kube: list %s in %q: %w", gvr.Resource, namespace, err)
	}
	return decodeList[T](raw, gvr)
}

// get is the generic dynamic-client → typed helper.
func get[T any](ctx context.Context, c *Client, gvr schema.GroupVersionResource, namespace, name string) (*T, error) {
	raw, err := c.Dynamic.Resource(gvr).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil, fmt.Errorf("kube: get %s/%s in %q: %w", gvr.Resource, name, namespace, err)
	}
	var out T
	if err := fromUnstructured(raw, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// ---- Per-kind public API. Phase 1 ships read-only — Get + List. Writes
// land in Phase 3 onward, where each call site needs the right verb.

// ListKusoProjects returns all KusoProject CRs in namespace.
func (c *Client) ListKusoProjects(ctx context.Context, namespace string) ([]KusoProject, error) {
	return list[KusoProject](ctx, c, GVRProjects, namespace, metav1.ListOptions{})
}

// GetKusoProject fetches one KusoProject by name.
func (c *Client) GetKusoProject(ctx context.Context, namespace, name string) (*KusoProject, error) {
	return get[KusoProject](ctx, c, GVRProjects, namespace, name)
}

// ListKusoServices returns all KusoService CRs in namespace.
func (c *Client) ListKusoServices(ctx context.Context, namespace string) ([]KusoService, error) {
	return list[KusoService](ctx, c, GVRServices, namespace, metav1.ListOptions{})
}

// GetKusoService fetches one KusoService by name.
func (c *Client) GetKusoService(ctx context.Context, namespace, name string) (*KusoService, error) {
	return get[KusoService](ctx, c, GVRServices, namespace, name)
}

// ListKusoServicesByLabels returns KusoService CRs in namespace matching
// the supplied label pairs. Mirrors ListKusoAddonsByLabels /
// ListKusoEnvironmentsByLabels: the selector is encoded through
// kube.LabelSelector and routes through the cached typed-list helper,
// so a warm informer serves this as a client-side slice filter instead
// of a live apiserver LIST. Used by the per-project service rollup on
// the dashboard Describe hot path. NOT for destructive cascades:
// delete-path enumerations (DeleteEnvGroup, deleteEnvironment reclaim)
// deliberately issue live Dynamic LISTs — informer lag or a degraded
// cache would silently skip children and orphan PVCs/credentials.
func (c *Client) ListKusoServicesByLabels(ctx context.Context, namespace string, labels map[string]string) ([]KusoService, error) {
	return list[KusoService](ctx, c, GVRServices, namespace, metav1.ListOptions{
		LabelSelector: LabelSelector(labels),
	})
}

// ListKusoEnvironments returns all KusoEnvironment CRs in namespace.
func (c *Client) ListKusoEnvironments(ctx context.Context, namespace string) ([]KusoEnvironment, error) {
	return list[KusoEnvironment](ctx, c, GVREnvironments, namespace, metav1.ListOptions{})
}

// GetKusoEnvironment fetches one KusoEnvironment by name.
func (c *Client) GetKusoEnvironment(ctx context.Context, namespace, name string) (*KusoEnvironment, error) {
	return get[KusoEnvironment](ctx, c, GVREnvironments, namespace, name)
}

// ListKusoAddons returns all KusoAddon CRs in namespace.
func (c *Client) ListKusoAddons(ctx context.Context, namespace string) ([]KusoAddon, error) {
	return list[KusoAddon](ctx, c, GVRAddons, namespace, metav1.ListOptions{})
}

// ListKusoAddonsByLabels returns KusoAddon CRs in namespace matching
// the supplied label pairs. The selector is encoded through
// kube.LabelSelector so user-controlled values can't reshape the
// selector at the apiserver. Routes through the cached typed-list
// helper, so when the informer is warm this is a slice filter, not
// a network call.
func (c *Client) ListKusoAddonsByLabels(ctx context.Context, namespace string, labels map[string]string) ([]KusoAddon, error) {
	return list[KusoAddon](ctx, c, GVRAddons, namespace, metav1.ListOptions{
		LabelSelector: LabelSelector(labels),
	})
}

// ListKusoAddonsLive is ListKusoAddonsByLabels from the apiserver: for a
// rewrite that would drop what a lagging informer hasn't seen yet.
func (c *Client) ListKusoAddonsLive(ctx context.Context, namespace string, labels map[string]string) ([]KusoAddon, error) {
	return listLive[KusoAddon](ctx, c, GVRAddons, namespace, labels)
}

// ListKusoProjectsLive is ListKusoProjects from the apiserver.
func (c *Client) ListKusoProjectsLive(ctx context.Context, namespace string) ([]KusoProject, error) {
	return listLive[KusoProject](ctx, c, GVRProjects, namespace, nil)
}

// ListKusoServicesLive is ListKusoServicesByLabels from the apiserver.
func (c *Client) ListKusoServicesLive(ctx context.Context, namespace string, labels map[string]string) ([]KusoService, error) {
	return listLive[KusoService](ctx, c, GVRServices, namespace, labels)
}

// ListKusoCronsLive lists KusoCron CRs from the apiserver.
func (c *Client) ListKusoCronsLive(ctx context.Context, namespace string, labels map[string]string) ([]KusoCron, error) {
	return listLive[KusoCron](ctx, c, GVRCrons, namespace, labels)
}

// ListKusoEnvironmentsLive is ListKusoEnvironmentsByLabels from the
// apiserver: for a walk that must not miss an env created a moment ago.
func (c *Client) ListKusoEnvironmentsLive(ctx context.Context, namespace string, labels map[string]string) ([]KusoEnvironment, error) {
	return listLive[KusoEnvironment](ctx, c, GVREnvironments, namespace, labels)
}

func listLive[T any](ctx context.Context, c *Client, gvr schema.GroupVersionResource, namespace string, labels map[string]string) ([]T, error) {
	raw, err := c.Dynamic.Resource(gvr).Namespace(namespace).List(ctx, metav1.ListOptions{LabelSelector: LabelSelector(labels)})
	if err != nil {
		return nil, fmt.Errorf("kube: list %s in %q: %w", gvr.Resource, namespace, err)
	}
	return decodeList[T](raw, gvr)
}

// GetKusoAddon fetches one KusoAddon by name.
func (c *Client) GetKusoAddon(ctx context.Context, namespace, name string) (*KusoAddon, error) {
	return get[KusoAddon](ctx, c, GVRAddons, namespace, name)
}

// ListKusoEnvironmentsByLabels returns KusoEnvironment CRs in
// namespace matching the supplied label pairs. Routes through the
// cached typed-list helper — warm informer = slice filter, cold =
// network call. Used by every "list envs for a service" hot path:
// propagateChangedToEnvs, drift detection, env-rename, pod
// enumeration, the build poller. Before this helper existed, all
// those sites went through Dynamic.Resource(GVREnvironments).List
// directly and bypassed the cache (pass-4 P1-1).
func (c *Client) ListKusoEnvironmentsByLabels(ctx context.Context, namespace string, labels map[string]string) ([]KusoEnvironment, error) {
	return list[KusoEnvironment](ctx, c, GVREnvironments, namespace, metav1.ListOptions{
		LabelSelector: LabelSelector(labels),
	})
}

// ListKusoBuilds returns all KusoBuild CRs in namespace.
func (c *Client) ListKusoBuilds(ctx context.Context, namespace string) ([]KusoBuild, error) {
	return list[KusoBuild](ctx, c, GVRBuilds, namespace, metav1.ListOptions{})
}

// ListKusoBuildsByLabels returns KusoBuild CRs in namespace matching
// the supplied label pairs. Cache-friendly; used by the build
// poller's tick (was previously per-namespace Dynamic.Resource list,
// bypassing the cache) and the find-recent-by-branch lookup.
func (c *Client) ListKusoBuildsByLabels(ctx context.Context, namespace string, labels map[string]string) ([]KusoBuild, error) {
	return list[KusoBuild](ctx, c, GVRBuilds, namespace, metav1.ListOptions{
		LabelSelector: LabelSelector(labels),
	})
}

// ListKusoBuildsFiltered lists builds matching selector (full selector
// syntax, e.g. "kuso.sislelabs.com/build-state!=done"), decoding only
// those keep accepts. keep sees the raw object and must not mutate it;
// nil keeps everything. Served from the informer when warm, so rejected
// objects cost neither a DeepCopy nor a reflect decode.
func (c *Client) ListKusoBuildsFiltered(ctx context.Context, namespace, selector string, keep func(*unstructured.Unstructured) bool) ([]KusoBuild, error) {
	return listFiltered[KusoBuild](ctx, c, GVRBuilds, namespace, selector, keep)
}

// ListKusoEnvironmentsFiltered is ListKusoBuildsFiltered for environments.
func (c *Client) ListKusoEnvironmentsFiltered(ctx context.Context, namespace, selector string, keep func(*unstructured.Unstructured) bool) ([]KusoEnvironment, error) {
	return listFiltered[KusoEnvironment](ctx, c, GVREnvironments, namespace, selector, keep)
}

// ListKusoProjectsFiltered is ListKusoBuildsFiltered for projects.
func (c *Client) ListKusoProjectsFiltered(ctx context.Context, namespace, selector string, keep func(*unstructured.Unstructured) bool) ([]KusoProject, error) {
	return listFiltered[KusoProject](ctx, c, GVRProjects, namespace, selector, keep)
}

// ListKusoAddonsFiltered is ListKusoBuildsFiltered for addons.
func (c *Client) ListKusoAddonsFiltered(ctx context.Context, namespace string, keep func(*unstructured.Unstructured) bool) ([]KusoAddon, error) {
	return listFiltered[KusoAddon](ctx, c, GVRAddons, namespace, "", keep)
}

func listFiltered[T any](ctx context.Context, c *Client, gvr schema.GroupVersionResource, namespace, selector string, keep func(*unstructured.Unstructured) bool) ([]T, error) {
	sel, err := labels.Parse(selector)
	if err != nil {
		return nil, fmt.Errorf("kube: parse %s selector %q: %w", gvr.Resource, selector, err)
	}
	var items []*unstructured.Unstructured
	cached := false
	if c.Cache != nil {
		items, cached = c.Cache.ListFromCacheShared(gvr, namespace, sel)
	}
	if !cached {
		raw, err := c.Dynamic.Resource(gvr).Namespace(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
		if err != nil {
			return nil, fmt.Errorf("kube: list %s in %q: %w", gvr.Resource, namespace, err)
		}
		items = make([]*unstructured.Unstructured, len(raw.Items))
		for i := range raw.Items {
			items[i] = &raw.Items[i]
		}
	}
	out := []T{} // not sized for items: most are dropped
	for _, u := range items {
		if keep != nil && !keep(u) {
			continue
		}
		var item T
		src := u
		if cached {
			src = u.DeepCopy()
		}
		if err := fromUnstructured(src, &item); err != nil {
			return nil, fmt.Errorf("kube: decode %s: %w", gvr.Resource, err)
		}
		out = append(out, item)
	}
	return out, nil
}

// GetKusoBuild fetches one KusoBuild by name.
func (c *Client) GetKusoBuild(ctx context.Context, namespace, name string) (*KusoBuild, error) {
	return get[KusoBuild](ctx, c, GVRBuilds, namespace, name)
}

// GetKuso fetches the singleton Kuso config CR by name (typically "kuso").
// The spec is preserve-unknown-fields, so callers index into Spec[...] directly.
func (c *Client) GetKuso(ctx context.Context, namespace, name string) (*Kuso, error) {
	return get[Kuso](ctx, c, GVRKuso, namespace, name)
}

// ListKusoes lists all Kuso config CRs in namespace. Should usually return
// at most one item, but we list rather than get-by-fixed-name so the
// caller can decide what to do when the cluster is bare.
func (c *Client) ListKusoes(ctx context.Context, namespace string) ([]Kuso, error) {
	return list[Kuso](ctx, c, GVRKuso, namespace, metav1.ListOptions{})
}

// ---- Write ops -----------------------------------------------------------

// toUnstructured serialises a typed CRD struct into the unstructured shape
// the dynamic client requires, attaching the proper apiVersion + kind.
func toUnstructured(obj any, gvr schema.GroupVersionResource, kind string) (*unstructured.Unstructured, error) {
	// Single choke point for every typed env write. updateWithRetry runs
	// this on its "before" copy too, so the stamp alone never turns a
	// no-op update into a write (which would roll pods on its own).
	if e, ok := obj.(*KusoEnvironment); ok && e != nil {
		e.Spec.EnvScope = e.Labels[LabelEnv]
	}
	m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(storedForm(obj))
	if err != nil {
		return nil, fmt.Errorf("kube: encode %s: %w", kind, err)
	}
	u := &unstructured.Unstructured{Object: m}
	u.SetGroupVersionKind(schema.GroupVersionKind{Group: gvr.Group, Version: gvr.Version, Kind: kind})
	return u, nil
}

// create is the generic typed → dynamic create helper.
func create[T any](ctx context.Context, c *Client, gvr schema.GroupVersionResource, kind, namespace string, obj *T) (*T, error) {
	u, err := toUnstructured(obj, gvr, kind)
	if err != nil {
		return nil, err
	}
	created, err := c.guardCreate(ctx, gvr, namespace, u, func() (*unstructured.Unstructured, error) {
		return c.Dynamic.Resource(gvr).Namespace(namespace).Create(ctx, u, metav1.CreateOptions{})
	})
	if err != nil {
		return nil, fmt.Errorf("kube: create %s in %q: %w", gvr.Resource, namespace, err)
	}
	var out T
	if err := fromUnstructured(created, &out); err != nil {
		return nil, err
	}
	return &out, nil
}

// preserveUnknownSpec copies every spec key the live object carries but
// the typed struct dropped on decode back into out. A server older than
// the CRD (downgrade, auto-revert after a failed leader gate) otherwise
// deletes newer spec fields on its first PUT. typedLive is live after a
// typed round-trip, so "unknown" means "this binary has no field for it";
// a key the caller's mutation set or cleared is known and left alone.
// List elements are paired by mergeUnknownList; elements the caller added
// or removed are never touched or brought back.
func preserveUnknownSpec(live, typedLive, out map[string]any) {
	ls, ok := live["spec"].(map[string]any)
	if !ok {
		return
	}
	ts, _ := typedLive["spec"].(map[string]any)
	dst, ok := out["spec"].(map[string]any)
	if !ok {
		dst = map[string]any{}
		out["spec"] = dst
	}
	mergeUnknown(ls, ts, dst)
}

func mergeUnknown(live, typed, out map[string]any) {
	for k, lv := range live {
		tv, known := typed[k]
		if !known {
			if _, set := out[k]; !set {
				out[k] = runtime.DeepCopyJSONValue(lv)
			}
			continue
		}
		lm, lok := lv.(map[string]any)
		tm, tok := tv.(map[string]any)
		om, ook := out[k].(map[string]any)
		if lok && tok && ook {
			mergeUnknown(lm, tm, om)
			continue
		}
		ll, lok := lv.([]any)
		tl, tok := tv.([]any)
		ol, ook := out[k].([]any)
		if lok && tok && ook {
			mergeUnknownList(ll, tl, ol)
		}
	}
}

// listIdentityKeys are the fields that identify an element in the spec's
// object lists (volumes/envVars by name, domains by host, files by path).
var listIdentityKeys = []string{"name", "host", "path"}

// mergeUnknownList pairs each live element with the out element that is
// the same item and merges unknown keys into it. typed is live after the
// typed round-trip, so it lines up with live by index. Out elements are
// paired by the first identity key that is set and unique on both sides;
// with no such key, by index only when the caller kept the length, since
// after an add or remove index pairing grafts fields onto the wrong item.
func mergeUnknownList(live, typed, out []any) {
	if len(typed) != len(live) {
		return
	}
	pair := func(i int) int { return -1 }
	if key, ok := listItemKey(live, out); ok {
		at := make(map[string]int, len(out))
		for j, o := range out {
			at[o.(map[string]any)[key].(string)] = j
		}
		pair = func(i int) int {
			if j, ok := at[live[i].(map[string]any)[key].(string)]; ok {
				return j
			}
			return -1
		}
	} else if len(out) == len(live) {
		pair = func(i int) int { return i }
	}
	for i, lv := range live {
		j := pair(i)
		if j < 0 {
			continue
		}
		lm, lok := lv.(map[string]any)
		tm, tok := typed[i].(map[string]any)
		om, ook := out[j].(map[string]any)
		if lok && tok && ook {
			mergeUnknown(lm, tm, om)
		}
	}
}

// listItemKey returns the first identity key that every element of both
// lists carries as a non-empty string unique within its list.
func listItemKey(a, b []any) (string, bool) {
	unique := func(l []any, key string) bool {
		seen := make(map[string]bool, len(l))
		for _, e := range l {
			m, ok := e.(map[string]any)
			if !ok {
				return false
			}
			v, ok := m[key].(string)
			if !ok || v == "" || seen[v] {
				return false
			}
			seen[v] = true
		}
		return true
	}
	for _, key := range listIdentityKeys {
		if unique(a, key) && unique(b, key) {
			return key, true
		}
	}
	return "", false
}

func deleteCR(ctx context.Context, c *Client, gvr schema.GroupVersionResource, namespace, name string) error {
	if err := c.Dynamic.Resource(gvr).Namespace(namespace).Delete(ctx, name, metav1.DeleteOptions{}); err != nil {
		return fmt.Errorf("kube: delete %s/%s in %q: %w", gvr.Resource, name, namespace, err)
	}
	return nil
}

// ErrAbortRetry signals updateWithRetry to bail out cleanly without
// writing — for the "the desired state is already present" / "the
// mutation discovered a conflict on its own terms" path. The caller
// sees a nil object back and decides what HTTP status to map.
var ErrAbortRetry = fmt.Errorf("kube: abort retry")

// updateWithRetry runs `mutate` against a freshly-fetched copy of the
// CR and retries on conflict. helm-operator continuously patches
// .status; without retry, a Spec write that arrives during a status
// reconcile silently 409s. The mutate callback re-runs against the
// fresh object on every retry, so multi-step ops (read latest, check
// invariants, mutate) get correct read-modify-write semantics across
// kube optimistic concurrency.
//
// Returns ErrAbortRetry when the callback explicitly aborts (no write
// performed, error wrapped). Anything else goes through standard
// RetryOnConflict.
func updateWithRetry[T any](
	ctx context.Context,
	c *Client,
	gvr schema.GroupVersionResource,
	kind, namespace, name string,
	mutate func(*T) error,
) (*T, error) {
	return updateWithRetryAs(ctx, c, gvr, kind, namespace, name, "", mutate)
}

// updateWithRetryAs is updateWithRetry recording the write under
// fieldManager ("" keeps the client default).
func updateWithRetryAs[T any](
	ctx context.Context,
	c *Client,
	gvr schema.GroupVersionResource,
	kind, namespace, name, fieldManager string,
	mutate func(*T) error,
) (*T, error) {
	var out T
	var refused error
	var roll bool
	err := RetryOnConflict(DefaultBackoff, func() error {
		refused = nil
		raw, gerr := c.Dynamic.Resource(gvr).Namespace(namespace).Get(ctx, name, metav1.GetOptions{})
		if gerr != nil {
			return fmt.Errorf("kube: get %s/%s in %q: %w", gvr.Resource, name, namespace, gerr)
		}
		latest := new(T)
		if derr := fromUnstructured(raw, latest); derr != nil {
			return derr
		}
		before, berr := toUnstructured(latest, gvr, kind)
		if berr != nil {
			return berr
		}
		if merr := mutate(latest); merr != nil {
			// Don't retry — the callback decided this op is done.
			refused = merr
			return merr
		}
		if e, ok := any(latest).(*KusoEnvironment); ok {
			filled, perr := c.planUnsetMounts(ctx, namespace, e)
			if perr != nil {
				return perr
			}
			if roll = roll || filled; roll {
				e.Spec.SecretsRev = strconv.FormatInt(time.Now().UnixMilli(), 10)
			}
		}
		u, terr := toUnstructured(latest, gvr, kind)
		if terr != nil {
			return terr
		}
		if equality.Semantic.DeepEqual(before.Object, u.Object) && sameMounts(raw.Object, u.Object) {
			// Nothing changed: skip the write. Callers like the addon
			// env refresh run this per env on every event.
			return fromUnstructured(u, &out)
		}
		preserveUnknownSpec(raw.Object, before.Object, u.Object)
		updated, uerr := c.Dynamic.Resource(gvr).Namespace(namespace).Update(ctx, u, metav1.UpdateOptions{FieldManager: fieldManager})
		if uerr != nil {
			return uerr
		}
		return fromUnstructured(updated, &out)
	})
	if err != nil && refused != nil {
		return nil, refused // its own words, not this function's
	}
	if err != nil {
		return nil, fmt.Errorf("kube: update with retry %s/%s in %q: %w", gvr.Resource, name, namespace, err)
	}
	return &out, nil
}

// UpdateKusoServiceWithRetry is the read-modify-write entry point for
// concurrent service-spec edits. mutate runs against the freshly-
// fetched CR and is re-run on every conflict, so a stale-rv check
// inside the callback survives mid-flight helm-operator status
// patches.
func (c *Client) UpdateKusoServiceWithRetry(ctx context.Context, namespace, name string, mutate func(*KusoService) error) (*KusoService, error) {
	// The config it had is kept once the write went through: a write
	// refused for the caller changes nothing.
	var replaced *KusoService
	out, err := updateWithRetry[KusoService](ctx, c, GVRServices, "KusoService", namespace, name, func(s *KusoService) error {
		replaced = nil
		if err := ServiceWritable(s); err != nil {
			return err
		}
		raw, err := json.Marshal(s)
		if err != nil {
			return err
		}
		if err := mutate(s); err != nil {
			return err
		}
		var before KusoService
		if err := json.Unmarshal(raw, &before); err != nil {
			return err
		}
		if ServiceConfigHash(before.Spec) != ServiceConfigHash(s.Spec) {
			replaced = &before
		}
		return nil
	})
	if err == nil && replaced != nil {
		c.keepServiceConfig(ctx, replaced)
	}
	return out, err
}

// AnnotationRenamedTo marks a service whose copy under that name is in use.
// Its settings can't be changed any more; it is about to be deleted.
const AnnotationRenamedTo = "kuso.sislelabs.com/renamed-to"

// ErrServiceRenamed refuses a write to a service marked AnnotationRenamedTo.
var ErrServiceRenamed = errors.New("the service is being renamed; repeat the change on its new name")

// ServiceWritable is ErrServiceRenamed for a service marked renamed.
func ServiceWritable(s *KusoService) error {
	if to := s.Annotations[AnnotationRenamedTo]; to != "" {
		return fmt.Errorf("%w (to %s)", ErrServiceRenamed, to)
	}
	return nil
}

// MarkServiceRenamed stamps AnnotationRenamedTo on svc, or returns the
// apiserver's conflict when svc is no longer what is stored.
func (c *Client) MarkServiceRenamed(ctx context.Context, namespace string, svc *KusoService, to string) error {
	raw, err := c.Dynamic.Resource(GVRServices).Namespace(namespace).Get(ctx, svc.Name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if raw.GetResourceVersion() != svc.ResourceVersion {
		return apierrors.NewConflict(GVRServices.GroupResource(), svc.Name, errors.New("the service changed"))
	}
	anns := raw.GetAnnotations()
	if anns == nil {
		anns = map[string]string{}
	}
	anns[AnnotationRenamedTo] = to
	raw.SetAnnotations(anns)
	_, err = c.Dynamic.Resource(GVRServices).Namespace(namespace).Update(ctx, raw, metav1.UpdateOptions{})
	return err
}

// ClearServiceRenamed drops the mark if it names to.
func (c *Client) ClearServiceRenamed(ctx context.Context, namespace, name, to string) (*KusoService, error) {
	return updateWithRetry[KusoService](ctx, c, GVRServices, "KusoService", namespace, name, func(s *KusoService) error {
		if s.Annotations[AnnotationRenamedTo] == to {
			delete(s.Annotations, AnnotationRenamedTo)
		}
		return nil
	})
}

// UpdateKusoEnvironmentWithRetry — RMW variant for env CRs. Used by
// the propagation path (propagateChangedToEnvs) so a helm-operator
// status patch landing mid-loop doesn't overwrite our new spec with
// the stale snapshot the caller assembled before the loop started.
// Without this, a service-spec change that fans out to N envs has
// an N% chance of losing one or more env writes whenever the
// operator is reconciling at the same time.
func (c *Client) UpdateKusoEnvironmentWithRetry(ctx context.Context, namespace, name string, mutate func(*KusoEnvironment) error) (*KusoEnvironment, error) {
	if err := c.paceEnvWrite(ctx); err != nil {
		return nil, err
	}
	return updateWithRetry[KusoEnvironment](ctx, c, GVREnvironments, "KusoEnvironment", namespace, name, keepHeldEnvStopped(mutate))
}

// keepHeldEnvStopped makes every env write leave a held env stopped: only
// the write that drops AnnVolumeHold may start it. Its volume Job may be
// replacing the files under the app.
func keepHeldEnvStopped(mutate func(*KusoEnvironment) error) func(*KusoEnvironment) error {
	return func(e *KusoEnvironment) error {
		if err := mutate(e); err != nil {
			return err
		}
		if e.Annotations[AnnVolumeHold] != "" {
			e.Spec.Stopped = true
		}
		return nil
	}
}

// FieldManagerBookkeeping owns kuso-server env CR writes that change
// nothing the chart renders (activity stamps, live-image lists, sleep
// tuning). Drift reads the "kuso-server" managedFields time as the last
// spec edit, and the helm-operator writes nothing back for a no-op
// render, so under that name each such write showed "Applying changes…"
// for two minutes on a service that was not changing.
const FieldManagerBookkeeping = "kuso-server-annotations"

// UpdateKusoEnvironmentBookkeeping is UpdateKusoEnvironmentWithRetry for
// writes that leave the rendered chart unchanged.
func (c *Client) UpdateKusoEnvironmentBookkeeping(ctx context.Context, namespace, name string, mutate func(*KusoEnvironment) error) (*KusoEnvironment, error) {
	if err := c.paceEnvWrite(ctx); err != nil {
		return nil, err
	}
	return updateWithRetryAs[KusoEnvironment](ctx, c, GVREnvironments, "KusoEnvironment", namespace, name, FieldManagerBookkeeping, keepHeldEnvStopped(mutate))
}

// UpdateKusoAddonWithRetry — same shape for addon CRs. Addon settings
// edits (placement, size, version) race against the operator's
// helm-release status patches; without RMW retry, a Settings → Save
// from the UI that lands during a reconcile silently reverts.
func (c *Client) UpdateKusoAddonWithRetry(ctx context.Context, namespace, name string, mutate func(*KusoAddon) error) (*KusoAddon, error) {
	return updateWithRetry[KusoAddon](ctx, c, GVRAddons, "KusoAddon", namespace, name, mutate)
}

// UpdateKusoCronWithRetry — same shape for cron CRs. Cron schedule /
// command edits race against the operator's status patches.
func (c *Client) UpdateKusoCronWithRetry(ctx context.Context, namespace, name string, mutate func(*KusoCron) error) (*KusoCron, error) {
	return updateWithRetry[KusoCron](ctx, c, GVRCrons, "KusoCron", namespace, name, func(k *KusoCron) error {
		if err := mutate(k); err != nil {
			return err
		}
		k.Spec.DropInheritedEnv()
		return nil
	})
}

// CreateKusoProject creates a new KusoProject CR.
func (c *Client) CreateKusoProject(ctx context.Context, namespace string, p *KusoProject) (*KusoProject, error) {
	return create[KusoProject](ctx, c, GVRProjects, "KusoProject", namespace, p)
}

// UpdateKusoProjectWithRetry — RMW variant for project CRs. Project
// settings edits (baseDomain, previews, github) race against the
// operator's status patches and, on a multi-replica control plane,
// against a concurrent edit on another pod. The mutate callback re-runs
// against the freshly-fetched CR on every 409 so no write is lost.
func (c *Client) UpdateKusoProjectWithRetry(ctx context.Context, namespace, name string, mutate func(*KusoProject) error) (*KusoProject, error) {
	return updateWithRetry[KusoProject](ctx, c, GVRProjects, "KusoProject", namespace, name, mutate)
}

// DeleteKusoProject deletes a KusoProject by name.
func (c *Client) DeleteKusoProject(ctx context.Context, namespace, name string) error {
	return deleteCR(ctx, c, GVRProjects, namespace, name)
}

// CreateKusoService creates a new KusoService CR.
func (c *Client) CreateKusoService(ctx context.Context, namespace string, s *KusoService) (*KusoService, error) {
	return create[KusoService](ctx, c, GVRServices, "KusoService", namespace, s)
}

// DeleteKusoService deletes a KusoService by name.
func (c *Client) DeleteKusoService(ctx context.Context, namespace, name string) error {
	return deleteCR(ctx, c, GVRServices, namespace, name)
}

// DeleteKusoEnvironment deletes a KusoEnvironment by name. Used by
// preview-cleanup and the explicit DELETE endpoint.
func (c *Client) DeleteKusoEnvironment(ctx context.Context, namespace, name string) error {
	return deleteCR(ctx, c, GVREnvironments, namespace, name)
}

// DefaultEphemeralStorageLimit is generous: it exists to stop a runaway log
// or upload directory, not to size an app's scratch space.
const DefaultEphemeralStorageLimit = "10Gi"

// CurrentWaitScript is the newest wait-for-addons script the charts carry.
const CurrentWaitScript = 2

// CreateKusoEnvironment creates a new KusoEnvironment CR. Used by the
// preview-env flow.
func (c *Client) CreateKusoEnvironment(ctx context.Context, namespace string, e *KusoEnvironment) (*KusoEnvironment, error) {
	if e.Spec.Service != "" {
		if svc, err := c.GetKusoService(ctx, namespace, e.Spec.Service); err == nil {
			return c.CreateKusoEnvironmentOf(ctx, namespace, svc, e)
		}
	}
	return c.CreateKusoEnvironmentOf(ctx, namespace, nil, e)
}

// CreateKusoEnvironmentOf is CreateKusoEnvironment with the service e was made
// from, nil when there is none.
func (c *Client) CreateKusoEnvironmentOf(ctx context.Context, namespace string, svc *KusoService, e *KusoEnvironment) (*KusoEnvironment, error) {
	e.Spec.DisableServiceLinks = true
	if e.Spec.EphemeralStorageLimit == "" {
		e.Spec.EphemeralStorageLimit = DefaultEphemeralStorageLimit
	}
	e.Spec.WaitScript = CurrentWaitScript
	// Its own rev, so the values it starts with are told apart from what
	// another env ran before them (config_history.go).
	e.Spec.SecretsRev = strconv.FormatInt(time.Now().UnixMilli(), 10)
	if svc != nil {
		e.Spec.ServiceConfig = ServiceConfigHash(svc.Spec)
	}
	if _, err := c.planUnsetMounts(ctx, namespace, e); err != nil {
		return nil, err
	}
	out, err := create[KusoEnvironment](ctx, c, GVREnvironments, "KusoEnvironment", namespace, e)
	if err != nil {
		c.dropUnownedCopies(ctx, namespace, e)
		return out, err
	}
	if len(unsetMountsOf(out.Annotations)) == 0 {
		return out, err
	}
	// Again, now that there is an env to own the copies. The repair loop
	// does it when this fails.
	if _, err := c.planUnsetMounts(ctx, namespace, out); err != nil {
		slog.WarnContext(ctx, "own the filtered secrets of a new env", "env", out.Name, "err", err)
	}
	return out, nil
}

// CreateKusoBuild creates a new KusoBuild CR.
func (c *Client) CreateKusoBuild(ctx context.Context, namespace string, b *KusoBuild) (*KusoBuild, error) {
	return create[KusoBuild](ctx, c, GVRBuilds, "KusoBuild", namespace, b)
}

// DeleteKusoBuild removes a KusoBuild by name.
func (c *Client) DeleteKusoBuild(ctx context.Context, namespace, name string) error {
	return deleteCR(ctx, c, GVRBuilds, namespace, name)
}

// CreateKusoAddon creates a new KusoAddon CR. Used by the env-group
// clone flow when the user picks "fresh" for an addon — the existing
// addons.Service.Add path goes through HTTP-handler validation that
// over-restricts the allowed kinds; here we just need to mirror an
// already-validated production addon's spec into a new env's namespace.
func (c *Client) CreateKusoAddon(ctx context.Context, namespace string, a *KusoAddon) (*KusoAddon, error) {
	a.Spec.PodHardening = true
	StampAddonEnvScope(a)
	return create[KusoAddon](ctx, c, GVRAddons, "KusoAddon", namespace, a)
}

// StampAddonEnvScope copies a non-production env label onto spec.envScope,
// where the addon chart can see it. Create paths only.
func StampAddonEnvScope(a *KusoAddon) {
	if sc := a.Labels[LabelEnv]; sc != "" && sc != "production" {
		a.Spec.EnvScope = sc
	}
}

// DeleteKusoAddon removes the CR. Helm-operator's release uninstall
// cascades the StatefulSet, the data PVC, and the <addon>-conn Secret.
func (c *Client) DeleteKusoAddon(ctx context.Context, namespace, name string) error {
	return deleteCR(ctx, c, GVRAddons, namespace, name)
}

// ---- KusoCron CRUD --------------------------------------------------

func (c *Client) ListKusoCrons(ctx context.Context, namespace string) ([]KusoCron, error) {
	return list[KusoCron](ctx, c, GVRCrons, namespace, metav1.ListOptions{})
}

func (c *Client) GetKusoCron(ctx context.Context, namespace, name string) (*KusoCron, error) {
	return get[KusoCron](ctx, c, GVRCrons, namespace, name)
}

func (c *Client) CreateKusoCron(ctx context.Context, namespace string, k *KusoCron) (*KusoCron, error) {
	k.Spec.DropInheritedEnv()
	return create[KusoCron](ctx, c, GVRCrons, "KusoCron", namespace, k)
}

func (c *Client) DeleteKusoCron(ctx context.Context, namespace, name string) error {
	return deleteCR(ctx, c, GVRCrons, namespace, name)
}

// ---- KusoRun CRUD ---------------------------------------------------
//
// One-shot task pods. Same shape as the other CR wrappers; the
// run-phase + run-completedAt lifecycle annotations are read by the
// runs domain service from .metadata.annotations on the live CR.

func (c *Client) ListKusoRuns(ctx context.Context, namespace string) ([]KusoRun, error) {
	return list[KusoRun](ctx, c, GVRRuns, namespace, metav1.ListOptions{})
}

// ListKusoRunsSelector lists runs matching a label selector; served from
// the informer cache, which filters before copying and decoding.
func (c *Client) ListKusoRunsSelector(ctx context.Context, namespace, selector string) ([]KusoRun, error) {
	return list[KusoRun](ctx, c, GVRRuns, namespace, metav1.ListOptions{LabelSelector: selector})
}

func (c *Client) GetKusoRun(ctx context.Context, namespace, name string) (*KusoRun, error) {
	return get[KusoRun](ctx, c, GVRRuns, namespace, name)
}

func (c *Client) CreateKusoRun(ctx context.Context, namespace string, k *KusoRun) (*KusoRun, error) {
	return create[KusoRun](ctx, c, GVRRuns, "KusoRun", namespace, k)
}

func (c *Client) DeleteKusoRun(ctx context.Context, namespace, name string) error {
	return deleteCR(ctx, c, GVRRuns, namespace, name)
}

// StampKusoEnvironmentScope merge-patches the env label and its spec
// mirror together. A patch, not an update: the typed update paths stamp
// their no-op baseline too, so they would skip an env whose only gap is
// the missing spec field.
func (c *Client) StampKusoEnvironmentScope(ctx context.Context, namespace, name, scope string) error {
	body, err := json.Marshal(map[string]any{
		"metadata": map[string]any{"labels": map[string]string{LabelEnv: scope}},
		"spec":     map[string]any{"envScope": scope},
	})
	if err != nil {
		return err
	}
	if _, err := c.Dynamic.Resource(GVREnvironments).Namespace(namespace).Patch(ctx, name, types.MergePatchType, body, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("kube: stamp env scope %s/%s: %w", namespace, name, err)
	}
	return nil
}

// OwnerRefForService returns a metav1.OwnerReference pointing at the
// given KusoService — meant to be attached to child env/cron CRs so
// kube's GC reaps them automatically when the service is deleted.
//
// Why this matters: without an owner ref, deleting a service relies on
// our application-level cascade (DeleteService walks envs + crons +
// per-env secrets). That cascade can be skipped or partial — for
// example when an operator restart races with a DELETE request and
// part of the cascade fails, the children leak. With ownerReferences,
// kube's GC handles the cascade in-cluster on the next reconcile pass
// regardless of what the server-go side does. The application-level
// cascade still runs (it does the helm release cleanup the kube GC
// doesn't), but it's now belt-and-suspenders rather than the only
// safety net.
//
// `BlockOwnerDeletion=true` makes kube refuse to release the service
// finalizer until the child is gone — keeps the deletion ordering
// sane. `Controller=true` so only one ref per child claims control.
func OwnerRefForService(s *KusoService) metav1.OwnerReference {
	tru := true
	return metav1.OwnerReference{
		APIVersion:         GroupName + "/" + Version,
		Kind:               "KusoService",
		Name:               s.Name,
		UID:                s.UID,
		Controller:         &tru,
		BlockOwnerDeletion: &tru,
	}
}

// OwnerRefForEnvironment makes a same-namespace child go with its env.
// Not a controller ref, and it doesn't hold up the env's deletion.
func OwnerRefForEnvironment(e *KusoEnvironment) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: GroupName + "/" + Version,
		Kind:       "KusoEnvironment",
		Name:       e.Name,
		UID:        e.UID,
	}
}

// OwnerRefForAddon ties a Secret's lifetime to its addon CR.
func OwnerRefForAddon(a *KusoAddon) metav1.OwnerReference {
	return metav1.OwnerReference{
		APIVersion: GroupName + "/" + Version,
		Kind:       "KusoAddon",
		Name:       a.Name,
		UID:        a.UID,
	}
}

// ProjectOwnerRefsForChild returns the KusoProject ownerReference to
// stamp on a project-scoped child CR (KusoService / KusoAddon), gated on
// namespace. Kubernetes ownerReferences CANNOT cross namespaces: the GC
// resolves the owner in the CHILD's namespace, so a child in a custom
// execution namespace (kuso-<proj>) pointing at a KusoProject CR that
// lives in the home namespace is invalid — the GC sees the owner as
// non-existent, marks the child dangling, and deletes it within seconds
// (event: OwnerRefInvalidNamespace). That silently churns every service
// and addon in a custom-namespace project.
//
// So we stamp the ref ONLY when the child lands in the same namespace as
// the project CR (childNS == projectNS, i.e. both in home). When they
// differ we return no owner ref and rely on the explicit list-and-delete
// cascade in projects.DeleteWithOptions, which already tears down every
// child CR by namespace + label and does NOT depend on GC.
//
// projectUID empty → no ref (project CR not yet resolved). Block/
// Controller are both false: project deletion shouldn't wait on child GC
// (BlockOwnerDeletion=nil is treated as true by the GC during foreground
// cascades and would deadlock the terminating project behind every helm
// finalizer), and helm-operator owns reconciliation (Controller).
func ProjectOwnerRefsForChild(projectName, projectUID, childNS, projectNS string) []metav1.OwnerReference {
	if projectUID == "" || childNS != projectNS {
		return []metav1.OwnerReference{}
	}
	blockFalse := false
	controllerFalse := false
	return []metav1.OwnerReference{{
		APIVersion:         GroupName + "/" + Version,
		Kind:               "KusoProject",
		Name:               projectName,
		UID:                types.UID(projectUID),
		BlockOwnerDeletion: &blockFalse,
		Controller:         &controllerFalse,
	}}
}
