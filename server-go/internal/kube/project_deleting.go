package kube

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// AnnotationProjectDeleting, on a project: its delete has started. Nothing
// may be created for it from then on, and no background work taken up.
const AnnotationProjectDeleting = "kuso.sislelabs.com/deleting"

// ErrProjectDeleting: what was to be created belongs to a project that is
// being deleted.
var ErrProjectDeleting = errors.New("the project is being deleted")

type projectDeletingError struct{ project string }

func (e *projectDeletingError) Error() string {
	return fmt.Sprintf("project %s is being deleted", e.project)
}

func (e *projectDeletingError) Is(target error) bool { return target == ErrProjectDeleting }

// Status makes it a 409 for every caller that maps kube errors.
func (e *projectDeletingError) Status() metav1.Status {
	return metav1.Status{Status: metav1.StatusFailure, Code: http.StatusConflict, Reason: metav1.StatusReasonConflict, Message: e.Error()}
}

// ProjectDeleting reports whether p's delete has started.
func ProjectDeleting(p *KusoProject) bool {
	return p != nil && (p.DeletionTimestamp != nil || p.Annotations[AnnotationProjectDeleting] != "")
}

// projectState reads project live: whether it exists, and
// ErrProjectDeleting once its delete has started.
func (c *Client) projectState(ctx context.Context, project string) (bool, error) {
	p, err := c.GetKusoProject(ctx, c.ProjectNamespace, project)
	switch {
	case apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, err
	case ProjectDeleting(p):
		return true, &projectDeletingError{project}
	}
	return true, nil
}

// GuardProjectCreate runs create, which makes an object of project, kept
// apart from the project's delete: refused once the delete has started, and
// undone when it started while create ran. A project that did not exist
// before is not checked (ProjectNamespace unset, or the object predates it).
//
// The delete marks the project before it lists what to remove, both live, so
// an object either sees the mark here or is in that list.
func (c *Client) GuardProjectCreate(ctx context.Context, project string, create func() error, undo func(context.Context) error) error {
	if project == "" || c.ProjectNamespace == "" {
		return create()
	}
	existed, err := c.projectState(ctx, project)
	if err != nil {
		return err
	}
	if err := create(); err != nil || !existed {
		return err
	}
	// Unreadable now, the object stands: the delete's last live list finds
	// it if one has started.
	exists, err := c.projectState(ctx, project)
	if err == nil && exists || err != nil && !errors.Is(err, ErrProjectDeleting) {
		return nil
	}
	err = &projectDeletingError{project}
	uctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if uerr := undo(uctx); uerr != nil && !apierrors.IsNotFound(uerr) {
		return errors.Join(err, fmt.Errorf("remove what was created: %w", uerr))
	}
	return err
}

// CreateProjectSecret creates sec, a Secret of the project its project
// label names, under GuardProjectCreate. Every Secret kuso-server makes for a
// project goes through here (TestProjectSecretCreatesAreGuarded).
func (c *Client) CreateProjectSecret(ctx context.Context, namespace string, sec *corev1.Secret) (*corev1.Secret, error) {
	var made *corev1.Secret
	err := c.GuardProjectCreate(ctx, sec.Labels[LabelProject], func() error {
		var err error
		made, err = c.Clientset.CoreV1().Secrets(namespace).Create(ctx, sec, metav1.CreateOptions{})
		return err
	}, func(ctx context.Context) error {
		uid := made.UID
		return c.Clientset.CoreV1().Secrets(namespace).Delete(ctx, made.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &uid}})
	})
	if err != nil {
		return nil, err
	}
	return made, nil
}

// guardCreate is GuardProjectCreate for a CR create: the undo deletes
// exactly the object that was made.
func (c *Client) guardCreate(ctx context.Context, gvr schema.GroupVersionResource, namespace string, u *unstructured.Unstructured, create func() (*unstructured.Unstructured, error)) (*unstructured.Unstructured, error) {
	if gvr == GVRProjects {
		return create()
	}
	var made *unstructured.Unstructured
	err := c.GuardProjectCreate(ctx, u.GetLabels()[LabelProject], func() error {
		var err error
		made, err = create()
		return err
	}, func(ctx context.Context) error {
		uid := made.GetUID()
		var pre *metav1.Preconditions
		if uid != "" {
			pre = &metav1.Preconditions{UID: &uid}
		}
		return c.Dynamic.Resource(gvr).Namespace(namespace).Delete(ctx, made.GetName(), metav1.DeleteOptions{Preconditions: pre})
	})
	if err != nil {
		return nil, err
	}
	return made, nil
}
