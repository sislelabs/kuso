package kube

import (
	"strings"
	"sync/atomic"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// serviceNames is the informer ServiceFQN looks names up in.
var serviceNames atomic.Pointer[Cache]

// UseForServiceNames makes ServiceFQN consult c. Called once at boot.
func UseForServiceNames(c *Cache) { serviceNames.Store(c) }

// ServiceFQN is the KusoService CR name of service in project, which callers
// give as a short name ("web") or as the CR name itself ("shop-web").
//
// A short name may start with the project's name too: the staging copy of
// service "shop" in project "shop" is "shop-staging" (CR
// "shop-shop-staging"). Such a name is taken as a CR name unless only the
// short reading exists.
func ServiceFQN(project, service string) string {
	if !strings.HasPrefix(service, project+"-") {
		return project + "-" + service
	}
	if c := serviceNames.Load(); c != nil && !c.hasService(project, service) && c.hasService(project, project+"-"+service) {
		return project + "-" + service
	}
	return service
}

// ServiceShort is the short name of service in project, given either form.
func ServiceShort(project, service string) string {
	return strings.TrimPrefix(ServiceFQN(project, service), project+"-")
}

const serviceByNameIndexKey = "service-by-name"

func serviceNameIndexFunc(obj any) ([]string, error) {
	u, ok := obj.(*unstructured.Unstructured)
	if !ok || u.GetKind() != "KusoService" {
		return nil, nil
	}
	project, _, _ := unstructured.NestedString(u.Object, "spec", "project")
	if project == "" {
		project = u.GetLabels()[LabelProject]
	}
	return []string{project + "/" + u.GetName()}, nil
}

func (c *Cache) hasService(project, crName string) bool {
	entry, ok := c.informers[GVRServices]
	if !ok || !entry.synced() {
		return false
	}
	keys, err := entry.indexer.IndexKeys(serviceByNameIndexKey, project+"/"+crName)
	return err == nil && len(keys) > 0
}
