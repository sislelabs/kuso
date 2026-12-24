package kube

import (
	"context"
	"encoding/json"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// CRPatch is a merge patch of a CR's metadata and spec. A nil value deletes
// its key. Don't write such a patch with fmt's %q: Go escapes control and
// unprintable characters as \x1b or \U000e0067, which is not JSON, and the
// apiserver then rejects the whole patch.
type CRPatch struct {
	// ResourceVersion makes the patch fail with a conflict when the object
	// changed since it was read.
	ResourceVersion string
	Annotations     map[string]any
	Labels          map[string]any
	Spec            map[string]any
}

// JSON encodes the patch.
func (p CRPatch) JSON() ([]byte, error) {
	type meta struct {
		ResourceVersion string         `json:"resourceVersion,omitempty"`
		Annotations     map[string]any `json:"annotations,omitempty"`
		Labels          map[string]any `json:"labels,omitempty"`
	}
	body, err := json.Marshal(struct {
		Metadata meta           `json:"metadata"`
		Spec     map[string]any `json:"spec,omitempty"`
	}{meta{p.ResourceVersion, p.Annotations, p.Labels}, p.Spec})
	if err != nil {
		return nil, fmt.Errorf("encode patch: %w", err)
	}
	return body, nil
}

// PatchCR merge-patches one CR.
func (c *Client) PatchCR(ctx context.Context, gvr schema.GroupVersionResource, namespace, name string, p CRPatch) error {
	body, err := p.JSON()
	if err != nil {
		return err
	}
	_, err = c.Dynamic.Resource(gvr).Namespace(namespace).Patch(ctx, name, types.MergePatchType, body, metav1.PatchOptions{})
	return err
}
