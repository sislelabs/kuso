package kubetest

import (
	"context"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"
)

// HookFunc sees a call before it is made; an error replaces the call.
type HookFunc func(verb, resource, name string) error

// Hook calls f before every write through d. Unlike a reactor, f may use the
// same client: the fake holds its lock while reactors run.
func Hook(d dynamic.Interface, f HookFunc) dynamic.Interface { return &hooked{d, f} }

type hooked struct {
	dynamic.Interface
	f HookFunc
}

func (h *hooked) Resource(gvr schema.GroupVersionResource) dynamic.NamespaceableResourceInterface {
	r := h.Interface.Resource(gvr)
	return &hookedResource{hookedNS{r, gvr.Resource, h.f}, r}
}

type hookedResource struct {
	hookedNS
	ns dynamic.NamespaceableResourceInterface
}

func (h *hookedResource) Namespace(ns string) dynamic.ResourceInterface {
	return &hookedNS{h.ns.Namespace(ns), h.name, h.f}
}

type hookedNS struct {
	dynamic.ResourceInterface
	name string
	f    HookFunc
}

func (h *hookedNS) Create(ctx context.Context, o *unstructured.Unstructured, opts metav1.CreateOptions, sub ...string) (*unstructured.Unstructured, error) {
	if err := h.f("create", h.name, o.GetName()); err != nil {
		return nil, err
	}
	return h.ResourceInterface.Create(ctx, o, opts, sub...)
}

func (h *hookedNS) Update(ctx context.Context, o *unstructured.Unstructured, opts metav1.UpdateOptions, sub ...string) (*unstructured.Unstructured, error) {
	if err := h.f("update", h.name, o.GetName()); err != nil {
		return nil, err
	}
	return h.ResourceInterface.Update(ctx, o, opts, sub...)
}

func (h *hookedNS) Delete(ctx context.Context, name string, opts metav1.DeleteOptions, sub ...string) error {
	if err := h.f("delete", h.name, name); err != nil {
		return err
	}
	return h.ResourceInterface.Delete(ctx, name, opts, sub...)
}
