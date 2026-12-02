package secretflow

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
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

// undoWrite puts was back: everything but its metadata and status, and its
// labels and annotations.
func undoWrite(ri dynamic.ResourceInterface, was *unstructured.Unstructured) func(context.Context) error {
	was = was.DeepCopy()
	return func(ctx context.Context) error {
		return retry.RetryOnConflict(retry.DefaultRetry, func() error {
			now, err := ri.Get(ctx, was.GetName(), metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return undoDelete(ri, was)(ctx)
			}
			if err != nil {
				return err
			}
			next := now.DeepCopy()
			for k := range next.Object {
				if _, ok := was.Object[k]; !ok && k != "metadata" && k != "status" {
					delete(next.Object, k)
				}
			}
			for k, v := range was.Object {
				if k != "metadata" && k != "status" {
					next.Object[k] = runtime.DeepCopyJSONValue(v)
				}
			}
			next.SetLabels(was.GetLabels())
			next.SetAnnotations(was.GetAnnotations())
			_, err = ri.Update(ctx, next, metav1.UpdateOptions{})
			return err
		})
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

func undoSecretWrite(si typedcorev1.SecretInterface, was *corev1.Secret) func(context.Context) error {
	was = was.DeepCopy()
	return func(ctx context.Context) error {
		return retry.RetryOnConflict(retry.DefaultRetry, func() error {
			now, err := si.Get(ctx, was.Name, metav1.GetOptions{})
			if apierrors.IsNotFound(err) {
				return undoSecretDelete(si, was)(ctx)
			}
			if err != nil {
				return err
			}
			next := now.DeepCopy()
			next.Data, next.StringData = was.Data, nil
			next.Labels, next.Annotations = was.Labels, was.Annotations
			_, err = si.Update(ctx, next, metav1.UpdateOptions{})
			return err
		})
	}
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
