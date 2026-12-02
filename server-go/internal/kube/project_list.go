package kube

import (
	"context"
	"fmt"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/kubernetes"
)

// Work under way that a server takes up again is recorded in annotations.
// They mean nothing on another cluster.
const (
	// AnnotationAddonMountsPending, on a project: its envs lag its addons.
	AnnotationAddonMountsPending = "kuso.sislelabs.com/addon-mounts-pending"
	// AnnotationEnvGroupOpPrefix and the group's name, on a project: the
	// create or delete of the group.
	AnnotationEnvGroupOpPrefix = "kuso.sislelabs.com/env-group-op."
)

// Most installs run every project in one namespace, so a list without a
// project is the whole cluster: decoding 1,500 environments takes 30 MB, and
// a request must not. What serves requests lists through this file (or a
// project label); TestNoRequestPathListsTheCluster holds it to that.

// InProject accepts a CR of project by its label, or by spec.project for one
// written before every CR had the label.
func InProject(project string) func(*unstructured.Unstructured) bool {
	return func(u *unstructured.Unstructured) bool {
		meta, _ := u.Object["metadata"].(map[string]any)
		lbls, _ := meta["labels"].(map[string]any)
		if lbls[LabelProject] == project {
			return true
		}
		spec, _ := u.Object["spec"].(map[string]any)
		return spec["project"] == project
	}
}

// ListProjectServices returns project's services in namespace.
func (c *Client) ListProjectServices(ctx context.Context, namespace, project string) ([]KusoService, error) {
	return listFiltered[KusoService](ctx, c, GVRServices, namespace, "", InProject(project))
}

// ListProjectEnvironments returns project's environments in namespace.
func (c *Client) ListProjectEnvironments(ctx context.Context, namespace, project string) ([]KusoEnvironment, error) {
	return listFiltered[KusoEnvironment](ctx, c, GVREnvironments, namespace, "", InProject(project))
}

// ListProjectAddons returns project's addons in namespace.
func (c *Client) ListProjectAddons(ctx context.Context, namespace, project string) ([]KusoAddon, error) {
	return listFiltered[KusoAddon](ctx, c, GVRAddons, namespace, "", InProject(project))
}

// ListProjectCrons returns project's crons in namespace.
func (c *Client) ListProjectCrons(ctx context.Context, namespace, project string) ([]KusoCron, error) {
	return listFiltered[KusoCron](ctx, c, GVRCrons, namespace, "", InProject(project))
}

// ListProjectRuns returns project's runs in namespace.
func (c *Client) ListProjectRuns(ctx context.Context, namespace, project string) ([]KusoRun, error) {
	return listFiltered[KusoRun](ctx, c, GVRRuns, namespace, "", InProject(project))
}

// EachCR calls f for every CR of gvr in namespace ("" = the cluster), from the
// informer when it is warm. f sees the informer's own objects: read only.
func (c *Client) EachCR(ctx context.Context, gvr schema.GroupVersionResource, namespace string, f func(*unstructured.Unstructured)) error {
	if items, warm := c.Cache.ListFromCacheShared(gvr, namespace, labels.Everything()); warm {
		for _, u := range items {
			f(u)
		}
		return nil
	}
	return c.EachLive(ctx, gvr, namespace, func(u *unstructured.Unstructured) error { f(u); return nil })
}

// LiveProjectCRs reads project's CRs of gvr from the apiserver, for a teardown
// that must not miss one created seconds ago. One without the project label is
// older than the label and is found in the informer.
func (c *Client) LiveProjectCRs(ctx context.Context, gvr schema.GroupVersionResource, namespace, project string) ([]unstructured.Unstructured, error) {
	opts := metav1.ListOptions{LabelSelector: LabelSelector(map[string]string{LabelProject: project})}
	cached, warm := c.Cache.ListFromCacheShared(gvr, namespace, labels.Everything())
	if !warm {
		opts.LabelSelector = ""
	}
	list, err := c.Dynamic.Resource(gvr).Namespace(namespace).List(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("kube: list %s in %q: %w", gvr.Resource, namespace, err)
	}
	in := InProject(project)
	out := make([]unstructured.Unstructured, 0, len(list.Items))
	for i := range list.Items {
		if in(&list.Items[i]) {
			out = append(out, list.Items[i])
		}
	}
	for _, u := range cached {
		if in(u) && u.GetLabels()[LabelProject] != project {
			out = append(out, *u.DeepCopy())
		}
	}
	return out, nil
}

// LiveProjectList is LiveProjectCRs decoded.
func LiveProjectList[T any](ctx context.Context, c *Client, gvr schema.GroupVersionResource, namespace, project string) ([]T, error) {
	items, err := c.LiveProjectCRs(ctx, gvr, namespace, project)
	if err != nil {
		return nil, err
	}
	out := make([]T, len(items))
	for i := range items {
		if err := fromUnstructured(&items[i], &out[i]); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// SecretsMeta returns the Secrets of namespace without their values, and
// without helm's release Secrets. From the informer when it is warm: callers
// must not change them.
func (c *Client) SecretsMeta(ctx context.Context, namespace string) ([]*corev1.Secret, error) {
	if secs, warm := c.Cache.ListSecrets(namespace); warm {
		return secs, nil
	}
	var out []*corev1.Secret
	opts := metav1.ListOptions{FieldSelector: "type!=helm.sh/release.v1", Limit: listPage}
	for {
		list, err := c.Clientset.CoreV1().Secrets(namespace).List(ctx, opts)
		if err != nil {
			return nil, fmt.Errorf("kube: list secrets in %q: %w", namespace, err)
		}
		for i := range list.Items {
			out = append(out, &corev1.Secret{ObjectMeta: list.Items[i].ObjectMeta, Type: list.Items[i].Type})
		}
		if opts.Continue = list.Continue; opts.Continue == "" {
			return out, nil
		}
	}
}

// EachJob calls f for every Job in namespace ("" = the cluster), read from the
// apiserver a page at a time. f may keep the Job.
func EachJob(ctx context.Context, cs kubernetes.Interface, namespace string, f func(*batchv1.Job)) error {
	opts := metav1.ListOptions{Limit: listPage}
	for {
		list, err := cs.BatchV1().Jobs(namespace).List(ctx, opts)
		if err != nil {
			return fmt.Errorf("list jobs: %w", err)
		}
		for i := range list.Items {
			f(&list.Items[i])
		}
		if opts.Continue = list.Continue; opts.Continue == "" {
			return nil
		}
	}
}

// listPage is how much of the cluster EachLive holds at a time.
const listPage = 100

// EachLive calls f for every CR of gvr in namespace ("" = the cluster), read
// from the apiserver a page at a time.
func (c *Client) EachLive(ctx context.Context, gvr schema.GroupVersionResource, namespace string, f func(*unstructured.Unstructured) error) error {
	opts := metav1.ListOptions{Limit: listPage}
	for {
		list, err := c.Dynamic.Resource(gvr).Namespace(namespace).List(ctx, opts)
		if err != nil {
			return fmt.Errorf("kube: list %s in %q: %w", gvr.Resource, namespace, err)
		}
		for i := range list.Items {
			if err := f(&list.Items[i]); err != nil {
				return err
			}
		}
		if opts.Continue = list.GetContinue(); opts.Continue == "" {
			return nil
		}
	}
}
