package secretflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"reflect"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
	"k8s.io/client-go/util/retry"
)

// A request is judged write by write, so a refusal can come after writes of
// the same request that passed. Each write is journalled with what puts the
// object back, and the refusal puts the request back as a whole before it
// returns: the request answers 403 having changed nothing, even when its
// work goes on after the answer.

type undoStep struct {
	what string
	do   func(context.Context) error
}

// stopped is the refusal that ends the request's writes: nothing is written
// after it, and what was is undone.
func stopped(ctx context.Context) error {
	c := callerOf(ctx)
	if c == nil {
		return nil
	}
	if r := c.Refused(); r != nil {
		return r
	}
	return nil
}

func journal(ctx context.Context, what string, do func(context.Context) error) {
	c := callerOf(ctx)
	if c == nil {
		return
	}
	c.mu.Lock()
	late := c.rolledBack
	if !late {
		c.undo = append(c.undo, undoStep{what, do})
	}
	c.mu.Unlock()
	// A write that passed while the refusal was being made.
	if late {
		putBack(ctx, []undoStep{{what, do}})
	}
}

// Rollback puts back, newest first, every object a refused request wrote.
// It runs once, detached from the request, and does nothing for a request
// that was not refused.
func (c *Caller) Rollback(ctx context.Context) error {
	c.mu.Lock()
	if c.refusal == nil || c.rolledBack {
		c.mu.Unlock()
		return nil
	}
	c.rolledBack = true
	steps := c.undo
	c.undo = nil
	c.mu.Unlock()
	return putBack(ctx, steps)
}

func putBack(ctx context.Context, steps []undoStep) error {
	if len(steps) == 0 {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	var errs []error
	what := make([]string, len(steps))
	for i := range steps {
		what[i] = steps[i].what
	}
	slog.InfoContext(ctx, "secretflow: putting back a refused request", "writes", what)
	for i := len(steps) - 1; i >= 0; i-- {
		if err := steps[i].do(ctx); err != nil {
			errs = append(errs, fmt.Errorf("undo %s: %w", steps[i].what, err))
		}
	}
	err := errors.Join(errs...)
	if err != nil {
		slog.ErrorContext(ctx, "secretflow: a refused request could not be put back", "err", err)
	}
	return err
}

// recreatable is o as a new object: what the cluster set is dropped.
func recreatable(m *metav1.ObjectMeta) {
	m.ResourceVersion, m.UID, m.Generation = "", "", 0
	m.CreationTimestamp, m.DeletionTimestamp, m.DeletionGracePeriodSeconds = metav1.Time{}, nil, nil
	m.ManagedFields = nil
}

func uidPrecondition(uid string) metav1.DeleteOptions {
	if uid == "" {
		return metav1.DeleteOptions{}
	}
	u := types.UID(uid)
	return metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &u}}
}

func ignoreNotFound(err error) error {
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// ---- custom resources -----------------------------------------------

func undoCreate(ri dynamic.ResourceInterface, made *unstructured.Unstructured) func(context.Context) error {
	name, uid := made.GetName(), string(made.GetUID())
	return func(ctx context.Context) error {
		return ignoreNotFound(ri.Delete(ctx, name, uidPrecondition(uid)))
	}
}

// undoWrite takes back what the write of was to wrote changed: each field of
// its spec (and the rest but metadata and status), label and annotation the
// write changed goes back to was's value. What other writers changed since
// stays.
func undoWrite(ri dynamic.ResourceInterface, was, wrote *unstructured.Unstructured) func(context.Context) error {
	was = was.DeepCopy()
	before, after := undoView(was.Object), undoView(wrote.Object)
	var paths [][]string
	changedPaths(before, after, nil, &paths)
	return func(ctx context.Context) error {
		if len(paths) == 0 {
			return nil
		}
		return retry.RetryOnConflict(retry.DefaultRetry, func() error {
			now, err := ri.Get(ctx, was.GetName(), metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return undoDelete(ri, was)(ctx)
			}
			if err != nil {
				return err
			}
			next := now.DeepCopy()
			for _, p := range paths {
				if v, ok, _ := unstructured.NestedFieldNoCopy(was.Object, p...); ok {
					if err := unstructured.SetNestedField(next.Object, runtime.DeepCopyJSONValue(v), p...); err != nil {
						return fmt.Errorf("put back %v: %w", p, err)
					}
				} else {
					unstructured.RemoveNestedField(next.Object, p...)
					// A map the write brought in goes with its last key.
					for up := p[:len(p)-1]; len(up) > 0; up = up[:len(up)-1] {
						v, _, _ := unstructured.NestedFieldNoCopy(next.Object, up...)
						m, isMap := v.(map[string]any)
						if _, had, _ := unstructured.NestedFieldNoCopy(was.Object, up...); had || !isMap || len(m) > 0 {
							break
						}
						unstructured.RemoveNestedField(next.Object, up...)
					}
				}
			}
			_, err = ri.Update(ctx, next, metav1.UpdateOptions{})
			return err
		})
	}
}

// undoView is the part of o a write's undo compares: all but metadata and
// status, and its labels and annotations.
func undoView(o map[string]any) map[string]any {
	out := map[string]any{}
	for k, v := range o {
		if k != "metadata" && k != "status" {
			out[k] = v
		}
	}
	meta := map[string]any{"labels": map[string]any{}, "annotations": map[string]any{}}
	for k := range meta {
		if v, ok, _ := unstructured.NestedFieldNoCopy(o, "metadata", k); ok && v != nil {
			meta[k] = v
		}
	}
	out["metadata"] = meta
	return out
}

// changedPaths appends the paths where a and b differ, going into the
// objects both hold; a list counts as one value.
func changedPaths(a, b map[string]any, prefix []string, out *[][]string) {
	at := func(k string) []string { return append(slices.Clone(prefix), k) }
	for k, av := range a {
		bv, ok := b[k]
		if !ok {
			*out = append(*out, at(k))
			continue
		}
		am, aok := av.(map[string]any)
		bm, bok := bv.(map[string]any)
		if aok && bok {
			changedPaths(am, bm, at(k), out)
		} else if !reflect.DeepEqual(av, bv) {
			*out = append(*out, at(k))
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			*out = append(*out, at(k))
		}
	}
}

// undoDelete creates was again. One still being deleted can't be: what
// depends on it is going with it.
func undoDelete(ri dynamic.ResourceInterface, was *unstructured.Unstructured) func(context.Context) error {
	was = was.DeepCopy()
	return func(ctx context.Context) error {
		o := was.DeepCopy()
		for _, f := range []string{"resourceVersion", "uid", "generation", "creationTimestamp", "deletionTimestamp", "deletionGracePeriodSeconds", "managedFields"} {
			unstructured.RemoveNestedField(o.Object, "metadata", f)
		}
		delete(o.Object, "status")
		_, err := ri.Create(ctx, o, metav1.CreateOptions{})
		return err
	}
}

// ---- Secrets --------------------------------------------------------

func undoSecretCreate(si typedcorev1.SecretInterface, made *corev1.Secret) func(context.Context) error {
	name, uid := made.Name, string(made.UID)
	return func(ctx context.Context) error {
		return ignoreNotFound(si.Delete(ctx, name, uidPrecondition(uid)))
	}
}

// undoSecretWrite is undoWrite for a Secret, key by key of its data,
// labels and annotations.
func undoSecretWrite(si typedcorev1.SecretInterface, was, wrote *corev1.Secret) func(context.Context) error {
	was = was.DeepCopy()
	data, labels, annos := changedKeys(was.Data, wrote.Data), changedKeys(was.Labels, wrote.Labels), changedKeys(was.Annotations, wrote.Annotations)
	return func(ctx context.Context) error {
		if len(data)+len(labels)+len(annos) == 0 {
			return nil
		}
		return retry.RetryOnConflict(retry.DefaultRetry, func() error {
			now, err := si.Get(ctx, was.Name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return undoSecretDelete(si, was)(ctx)
			}
			if err != nil {
				return err
			}
			next := now.DeepCopy()
			next.StringData = nil
			next.Data = putBackKeys(next.Data, was.Data, data)
			next.Labels = putBackKeys(next.Labels, was.Labels, labels)
			next.Annotations = putBackKeys(next.Annotations, was.Annotations, annos)
			_, err = si.Update(ctx, next, metav1.UpdateOptions{})
			return err
		})
	}
}

func changedKeys[V any](a, b map[string]V) []string {
	var out []string
	for k, av := range a {
		if bv, ok := b[k]; !ok || !reflect.DeepEqual(av, bv) {
			out = append(out, k)
		}
	}
	for k := range b {
		if _, ok := a[k]; !ok {
			out = append(out, k)
		}
	}
	return out
}

func putBackKeys[V any](now, was map[string]V, keys []string) map[string]V {
	for _, k := range keys {
		if v, ok := was[k]; ok {
			if now == nil {
				now = map[string]V{}
			}
			now[k] = v
		} else {
			delete(now, k)
		}
	}
	return now
}

func undoSecretDelete(si typedcorev1.SecretInterface, was *corev1.Secret) func(context.Context) error {
	was = was.DeepCopy()
	return func(ctx context.Context) error {
		s := was.DeepCopy()
		recreatable(&s.ObjectMeta)
		_, err := si.Create(ctx, s, metav1.CreateOptions{})
		return err
	}
}
