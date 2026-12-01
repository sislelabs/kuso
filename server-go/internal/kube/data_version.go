package kube

import (
	"strconv"
	"sync"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/client-go/tools/cache"
)

// dataVersions counts the changes the informers have seen, per namespace and
// project label, so something derived from the cache can be reused until its
// inputs change.
type dataVersions struct {
	mu sync.Mutex
	n  map[string]uint64
}

func (d *dataVersions) bump(obj any) {
	if t, ok := obj.(cache.DeletedFinalStateUnknown); ok {
		obj = t.Obj
	}
	m, err := meta.Accessor(obj)
	if err != nil {
		return
	}
	key := m.GetNamespace() + "/" + m.GetLabels()[LabelProject]
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.n == nil {
		d.n = map[string]uint64{}
	}
	d.n[key]++
}

// watch counts inf's changes. Call it before the informer starts.
func (d *dataVersions) watch(inf cache.SharedIndexInformer) {
	_, _ = inf.AddEventHandler(cache.ResourceEventHandlerFuncs{
		AddFunc: d.bump,
		UpdateFunc: func(old, cur any) {
			o, oerr := meta.Accessor(old)
			c, cerr := meta.Accessor(cur)
			if oerr == nil && cerr == nil {
				// A resync repeats objects that haven't changed.
				if o.GetResourceVersion() != "" && o.GetResourceVersion() == c.GetResourceVersion() {
					return
				}
				if o.GetLabels()[LabelProject] != c.GetLabels()[LabelProject] {
					d.bump(old)
				}
			}
			d.bump(cur)
		},
		DeleteFunc: d.bump,
	})
}

// ProjectDataVersion changes whenever a CR, Pod, Deployment or Secret that
// belongs to the project changes: what carries its label, plus everything
// unlabelled in its namespace. It moves just after the cache does, so read
// it before the data it stamps. "" while the informers are still syncing.
func (c *Cache) ProjectDataVersion(namespace, project string) string {
	if c == nil || !c.AllSynced() || !c.SecretsSynced() {
		return ""
	}
	d := &c.versions
	d.mu.Lock()
	defer d.mu.Unlock()
	return strconv.FormatUint(d.n[namespace+"/"+project], 10) + "." + strconv.FormatUint(d.n[namespace+"/"], 10)
}
