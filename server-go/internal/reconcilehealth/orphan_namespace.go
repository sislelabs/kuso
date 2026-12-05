package reconcilehealth

import (
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/backup"
	"kuso/server/internal/kube"
)

// KindOrphanNamespace: the namespace kuso created for a project that is
// gone, holding nothing but what kuso left there (addon admin passwords,
// backup keys). A project deleted without its data keeps its namespace for
// the retained volumes; once those and their credentials are deleted as
// orphans, this is what remains.
const KindOrphanNamespace Kind = "orphan_project_namespace"

// namespaceCRs are the kuso CRs that make a namespace live.
var namespaceCRs = []schema.GroupVersionResource{
	kube.GVRAddons, kube.GVRServices, kube.GVREnvironments, kube.GVRCrons, kube.GVRRuns, kube.GVRBuilds,
}

// leftoverBlocker reads the live cluster and returns why ns is not a
// leftover project namespace, or "" when it is one: created by kuso, not the
// home namespace, named by no KusoProject, and holding no kuso CR, volume,
// running pod or credential the orphan scan lists on its own. nsObj is the
// Namespace as read.
func leftoverBlocker(ctx context.Context, k *kube.Client, homeNS, ns string) (why string, nsObj *corev1.Namespace, err error) {
	if ns == "" || ns == homeNS {
		return "it is kuso's home namespace", nil, nil
	}
	nsObj, err = k.Clientset.CoreV1().Namespaces().Get(ctx, ns, metav1.GetOptions{})
	if err != nil {
		return "", nil, err
	}
	why, err = leftoverContents(ctx, k, homeNS, nsObj)
	return why, nsObj, err
}

func leftoverContents(ctx context.Context, k *kube.Client, homeNS string, nsObj *corev1.Namespace) (string, error) {
	ns := nsObj.Name
	if !kube.NamespaceCreatedByKuso(nsObj) {
		return "kuso did not create it", nil
	}
	if nsObj.DeletionTimestamp != nil {
		return "it is already being deleted", nil
	}
	projects, err := k.Dynamic.Resource(kube.GVRProjects).Namespace(homeNS).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("list projects: %w", err)
	}
	for _, p := range projects.Items {
		if pns, _, _ := unstructured.NestedString(p.Object, "spec", "namespace"); pns == ns {
			return "project " + p.GetName() + " uses it", nil
		}
	}
	for _, gvr := range namespaceCRs {
		list, err := k.Dynamic.Resource(gvr).Namespace(ns).List(ctx, metav1.ListOptions{Limit: 1})
		if err != nil {
			return "", fmt.Errorf("list %s: %w", gvr.Resource, err)
		}
		if len(list.Items) > 0 {
			return fmt.Sprintf("it still holds %s %s", gvr.Resource, list.Items[0].GetName()), nil
		}
	}
	pvcs, err := k.Clientset.CoreV1().PersistentVolumeClaims(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("list volumes: %w", err)
	}
	for _, p := range pvcs.Items {
		if p.DeletionTimestamp == nil {
			return "volume " + p.Name + " still holds data; delete it first", nil
		}
	}
	pods, err := k.Clientset.CoreV1().Pods(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("list pods: %w", err)
	}
	for _, p := range pods.Items {
		if p.Status.Phase != corev1.PodSucceeded && p.Status.Phase != corev1.PodFailed {
			return "pod " + p.Name + " is still running", nil
		}
	}
	secrets, err := k.Clientset.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{})
	if err != nil {
		return "", fmt.Errorf("list secrets: %w", err)
	}
	for i := range secrets.Items {
		s := &secrets.Items[i]
		if (strings.HasSuffix(s.Name, connSecretSuffix) && !platformConnSecrets[s.Name]) || isS3CredentialSecret(s) {
			return "credentials " + s.Name + " are listed as an orphan; delete them first", nil
		}
	}
	return "", nil
}

// orphanNamespaceIssue reports ns when it is a leftover project namespace.
// Best-effort: a read error leaves it out of the report.
func (s *Scanner) orphanNamespaceIssue(ctx context.Context, homeNS, ns string) (Issue, bool) {
	if s.Kube == nil || s.Kube.Clientset == nil || s.Kube.Dynamic == nil {
		return Issue{}, false
	}
	why, _, err := leftoverBlocker(ctx, s.Kube, homeNS, ns)
	if err != nil || why != "" {
		return Issue{}, false
	}
	return Issue{
		Resource:  ns,
		Namespace: ns,
		Type:      "project",
		Kind:      KindOrphanNamespace,
		Severity:  SeverityInfo,
		Summary:   fmt.Sprintf("Namespace %s belonged to a deleted project and holds only leftover credentials.", ns),
		Detail: "Its volumes are gone. What remains are database admin passwords and backup keys; " +
			"deleting the namespace copies the backup keys to kuso's own namespace first, so old backups still restore.",
		Action:     ActionNone,
		Safe:       false,
		Fix:        "Delete the namespace.",
		RunbookCmd: fmt.Sprintf("kuso health orphans delete --kind %s --namespace %s --name %s", KindOrphanNamespace, ns, ns),
	}, true
}

// DeleteOrphanNamespace re-checks that ns is a leftover project namespace,
// copies its backup keys into homeNS (as project delete does) and deletes
// it. A failed copy keeps the namespace.
func DeleteOrphanNamespace(ctx context.Context, k *kube.Client, homeNS, ns string) error {
	if k == nil || k.Clientset == nil || k.Dynamic == nil {
		return fmt.Errorf("kube client not wired")
	}
	why, nsObj, err := leftoverBlocker(ctx, k, homeNS, ns)
	if err != nil {
		return err
	}
	if why != "" {
		return fmt.Errorf("%w: namespace %s: %s", ErrNotOrphan, ns, why)
	}
	keys, err := k.Clientset.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{LabelSelector: backup.KeyRoleSelector()})
	if err != nil {
		return fmt.Errorf("list backup keys: %w", err)
	}
	home := k.Clientset.CoreV1().Secrets(homeNS)
	for i := range keys.Items {
		if err := backup.ArchiveKey(ctx, home, homeNS, &keys.Items[i]); err != nil {
			return fmt.Errorf("copy backup key %s out of %s (namespace kept): %w", keys.Items[i].Name, ns, err)
		}
	}
	// Only the namespace that was checked, unchanged since.
	return k.Clientset.CoreV1().Namespaces().Delete(ctx, ns, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &nsObj.UID, ResourceVersion: &nsObj.ResourceVersion},
	})
}
