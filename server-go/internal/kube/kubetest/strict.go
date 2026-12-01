// Package kubetest makes client-go fakes keep the promises concurrent code
// relies on: every write gets a new resourceVersion, a stale one is refused,
// and delete preconditions are honoured. The stock fakes ignore all three.
package kubetest

import (
	"fmt"
	"strconv"
	"sync"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	k8stesting "k8s.io/client-go/testing"
)

// Fake is a client-go fake clientset or dynamic client.
type Fake interface {
	Tracker() k8stesting.ObjectTracker
	PrependReactor(verb, resource string, reaction k8stesting.ReactionFunc)
}

// Strict installs the behaviour on f. Reactors added later run first, so a
// test can still interleave a write or fail a call.
func Strict(f Fake) {
	var (
		mu  sync.Mutex
		seq = 1000
	)
	tr := f.Tracker()
	react := k8stesting.ObjectReaction(tr)
	stamp := func(obj runtime.Object) error {
		m, err := meta.Accessor(obj)
		if err != nil {
			return err
		}
		seq++
		m.SetResourceVersion(strconv.Itoa(seq))
		if m.GetUID() == "" {
			m.SetUID(types.UID("uid-" + strconv.Itoa(seq)))
		}
		return nil
	}
	stored := func(a k8stesting.Action, name string) (uid types.UID, rv string, err error) {
		obj, err := tr.Get(a.GetResource(), a.GetNamespace(), name)
		if err != nil {
			return "", "", err
		}
		m, err := meta.Accessor(obj)
		if err != nil {
			return "", "", err
		}
		return m.GetUID(), m.GetResourceVersion(), nil
	}
	conflict := func(a k8stesting.Action, name string) error {
		return apierrors.NewConflict(a.GetResource().GroupResource(), name, fmt.Errorf("the object has been modified"))
	}
	f.PrependReactor("*", "*", func(a k8stesting.Action) (bool, runtime.Object, error) {
		mu.Lock()
		defer mu.Unlock()
		switch act := a.(type) {
		case k8stesting.DeleteActionImpl:
			if p := act.DeleteOptions.Preconditions; p != nil {
				uid, rv, err := stored(a, act.Name)
				if err != nil {
					return true, nil, err
				}
				if (p.UID != nil && *p.UID != uid) || (p.ResourceVersion != nil && *p.ResourceVersion != rv) {
					return true, nil, conflict(a, act.Name)
				}
			}
			return react(a)
		case k8stesting.PatchActionImpl:
			handled, obj, err := react(a)
			if err != nil || obj == nil {
				return handled, obj, err
			}
			if err := stamp(obj); err != nil {
				return true, nil, err
			}
			return true, obj, tr.Update(a.GetResource(), obj, a.GetNamespace())
		case k8stesting.UpdateActionImpl:
			obj := act.Object.DeepCopyObject()
			m, err := meta.Accessor(obj)
			if err != nil {
				return true, nil, err
			}
			uid, rv, err := stored(a, m.GetName())
			if err != nil {
				return true, nil, err
			}
			if want := m.GetResourceVersion(); want != "" && want != rv {
				return true, nil, conflict(a, m.GetName())
			}
			m.SetUID(uid)
			if err := stamp(obj); err != nil {
				return true, nil, err
			}
			act.Object = obj
			return react(act)
		case k8stesting.CreateActionImpl:
			obj := act.Object.DeepCopyObject()
			if err := stamp(obj); err != nil {
				return true, nil, err
			}
			act.Object = obj
			return react(act)
		}
		return false, nil, nil
	})
}
