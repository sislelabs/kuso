// Package helmrelease reads what the operator last deployed for a CR. The
// release Secret next to the CR holds the rendered manifest, so it is both
// the list of objects that should exist and a copy of every Secret the chart
// generated.
package helmrelease

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/yaml"
)

// ErrNone: no release of that name holds a manifest.
var ErrNone = errors.New("no helm release")

// maxRelease bounds the decompressed release.
const maxRelease = 32 << 20

// ForceAnnotation makes the operator reconcile a CR whose spec is unchanged.
const ForceAnnotation = "kuso.sislelabs.com/force-reconcile"

// Release is one decoded revision.
type Release struct {
	Namespace string
	Name      string
	Version   int
	Status    string
	// Chart is the chart's name, "kusoaddon" for an addon.
	Chart   string
	Objects []unstructured.Unstructured
}

var documentBreak = regexp.MustCompile(`(?m)^---[ \t]*(?:#.*)?$`)

// Parse decodes a helm release Secret.
func Parse(sec *corev1.Secret) (*Release, error) {
	raw, err := base64.StdEncoding.DecodeString(string(sec.Data["release"]))
	if err != nil {
		return nil, fmt.Errorf("release %s: %w", sec.Name, err)
	}
	if bytes.HasPrefix(raw, []byte{0x1f, 0x8b}) {
		zr, err := gzip.NewReader(bytes.NewReader(raw))
		if err != nil {
			return nil, fmt.Errorf("release %s: %w", sec.Name, err)
		}
		if raw, err = io.ReadAll(io.LimitReader(zr, maxRelease)); err != nil {
			return nil, fmt.Errorf("release %s: %w", sec.Name, err)
		}
	}
	var body struct {
		Name    string `json:"name"`
		Version int    `json:"version"`
		Info    struct {
			Status string `json:"status"`
		} `json:"info"`
		Manifest string `json:"manifest"`
		Chart    struct {
			Metadata struct {
				Name string `json:"name"`
			} `json:"metadata"`
		} `json:"chart"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		return nil, fmt.Errorf("release %s: %w", sec.Name, err)
	}
	r := &Release{Namespace: sec.Namespace, Name: body.Name, Version: body.Version, Status: body.Info.Status, Chart: body.Chart.Metadata.Name}
	for _, doc := range documentBreak.Split(body.Manifest, -1) {
		var u unstructured.Unstructured
		if err := yaml.Unmarshal([]byte(doc), &u.Object); err != nil {
			return nil, fmt.Errorf("release %s: manifest: %w", sec.Name, err)
		}
		if u.Object == nil || u.GetKind() == "" || u.GetName() == "" {
			continue
		}
		if u.GetNamespace() == "" {
			u.SetNamespace(sec.Namespace)
		}
		r.Objects = append(r.Objects, u)
	}
	return r, nil
}

// Deployed is the newest deployed revision of a release, else the newest.
func Deployed(ctx context.Context, cs kubernetes.Interface, ns, name string) (*Release, error) {
	list, err := cs.CoreV1().Secrets(ns).List(ctx, metav1.ListOptions{LabelSelector: "owner=helm,name=" + name})
	if err != nil {
		return nil, fmt.Errorf("list releases of %s/%s: %w", ns, name, err)
	}
	var best *corev1.Secret
	rank := func(s *corev1.Secret) int {
		v, _ := strconv.Atoi(s.Labels["version"])
		if s.Labels["status"] == "deployed" {
			v += 1 << 40
		}
		return v
	}
	for i := range list.Items {
		if s := &list.Items[i]; len(s.Data["release"]) > 0 && (best == nil || rank(s) > rank(best)) {
			best = s
		}
	}
	if best == nil {
		return nil, fmt.Errorf("%w: %s/%s", ErrNone, ns, name)
	}
	return Parse(best)
}

// Secrets returns the release's Secrets as the operator would create them.
func (r *Release) Secrets() ([]corev1.Secret, error) {
	var out []corev1.Secret
	for i := range r.Objects {
		if r.Objects[i].GetKind() != "Secret" || r.Objects[i].GetAPIVersion() != "v1" {
			continue
		}
		var sec corev1.Secret
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(r.Objects[i].Object, &sec); err != nil {
			return nil, fmt.Errorf("release %s/%s: secret %s: %w", r.Namespace, r.Name, r.Objects[i].GetName(), err)
		}
		Own(&sec.ObjectMeta, r.Namespace, r.Name)
		out = append(out, sec)
	}
	return out, nil
}

// Own marks an object as the release's, so helm adopts it.
func Own(m *metav1.ObjectMeta, ns, release string) {
	metav1.SetMetaDataLabel(m, "app.kubernetes.io/managed-by", "Helm")
	metav1.SetMetaDataAnnotation(m, "meta.helm.sh/release-name", release)
	metav1.SetMetaDataAnnotation(m, "meta.helm.sh/release-namespace", ns)
}

// RestoreSecrets puts back every Secret of the release that is missing, with
// the values it was deployed with, and returns their names.
func RestoreSecrets(ctx context.Context, cs kubernetes.Interface, r *Release) ([]string, error) {
	secs, err := r.Secrets()
	if err != nil {
		return nil, err
	}
	var out []string
	for i := range secs {
		api := cs.CoreV1().Secrets(secs[i].Namespace)
		if _, err := api.Get(ctx, secs[i].Name, metav1.GetOptions{}); err == nil {
			continue
		} else if !apierrors.IsNotFound(err) {
			return out, fmt.Errorf("read %s: %w", secs[i].Name, err)
		}
		if _, err := api.Create(ctx, &secs[i], metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
			return out, fmt.Errorf("restore %s: %w", secs[i].Name, err)
		}
		out = append(out, secs[i].Name)
	}
	return out, nil
}
