package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/kube"
	"kuso/server/internal/projects"
)

// importArchive is an export decoded in full, so an import finds out what
// is wrong with it before it changes anything.
type importArchive struct {
	project  kube.KusoProject
	services []kube.KusoService
	envs     []kube.KusoEnvironment
	addons   []archivedAddon
	// By the name the archive files them under.
	shared         map[string]string
	envSecrets     map[string]map[string]string
	serviceSecrets map[string]map[string]string
}

type archivedAddon struct {
	kube.KusoAddon
	// source is the external addon's credentials as archived, nil for none.
	source []byte
}

// decodeArchive reads every file of an export.
func decodeArchive(files map[string][]byte, manifest exportManifest) (*importArchive, error) {
	a := &importArchive{envSecrets: map[string]map[string]string{}, serviceSecrets: map[string]map[string]string{}}
	raw, ok := files["project.json"]
	if !ok {
		return nil, errors.New("project.json missing from tarball")
	}
	if err := json.Unmarshal(raw, &a.project); err != nil {
		return nil, fmt.Errorf("project decode: %w", err)
	}
	stripServerMeta(&a.project.ObjectMeta)
	if a.project.Name != manifest.Project {
		return nil, fmt.Errorf("manifest.json is of project %q, project.json of %q", manifest.Project, a.project.Name)
	}
	for _, path := range slices.Sorted(maps.Keys(files)) {
		dir, file, _ := strings.Cut(path, "/")
		name, isJSON := strings.CutSuffix(file, ".json")
		if !isJSON {
			continue
		}
		raw := files[path]
		var err error
		switch dir {
		case "services":
			var s kube.KusoService
			if err = json.Unmarshal(raw, &s); err == nil {
				err = ofProject(a.project.Name, s.Name, s.Spec.Project)
			}
			stripServerMeta(&s.ObjectMeta)
			a.services = append(a.services, s)
		case "envs":
			var e kube.KusoEnvironment
			if err = json.Unmarshal(raw, &e); err == nil {
				err = ofProject(a.project.Name, e.Name, e.Spec.Project)
			}
			stripServerMeta(&e.ObjectMeta)
			a.envs = append(a.envs, e)
		case "addons":
			ad := archivedAddon{source: files["secrets/external/"+file]}
			if err = json.Unmarshal(raw, &ad.KusoAddon); err == nil {
				err = ofProject(a.project.Name, ad.Name, ad.Spec.Project)
			}
			stripServerMeta(&ad.ObjectMeta)
			a.addons = append(a.addons, ad)
		case "secrets":
			kind, owner, _ := strings.Cut(name, "/")
			switch {
			case name == "project":
				err = json.Unmarshal(raw, &a.shared)
			case kind == "envs":
				err = decodeSecret(raw, a.envSecrets, owner)
			case kind == "services":
				err = decodeSecret(raw, a.serviceSecrets, owner)
			}
		}
		if err != nil {
			return nil, fmt.Errorf("decode %s: %w", path, err)
		}
	}
	// An export cut short is still a readable tar.
	for _, c := range []struct {
		what      string
		has, want int
	}{
		{"services", len(a.services), manifest.Services},
		{"environments", len(a.envs), manifest.Environments},
		{"addons", len(a.addons), manifest.Addons},
	} {
		if c.has < c.want {
			return nil, fmt.Errorf("the archive is incomplete: its manifest counts %d %s and it holds %d; export the project again", c.want, c.what, c.has)
		}
	}
	return a, nil
}

func decodeSecret(raw []byte, into map[string]map[string]string, name string) error {
	var data map[string]string
	if err := json.Unmarshal(raw, &data); err != nil {
		return err
	}
	into[name] = data
	return nil
}

func ofProject(project, name, specProject string) error {
	switch {
	case name == "":
		return errors.New("it has no name")
	case specProject != "" && specProject != project:
		return fmt.Errorf("%s is of project %q, not %q", name, specProject, project)
	}
	return nil
}

// archivedCR is one object of an archive about to be created.
type archivedCR struct {
	gvr        schema.GroupVersionResource
	kind, name string
	obj        any
}

func (a *importArchive) crs() []archivedCR {
	var out []archivedCR
	for i := range a.services {
		out = append(out, archivedCR{kube.GVRServices, "KusoService", a.services[i].Name, &a.services[i]})
	}
	for i := range a.envs {
		out = append(out, archivedCR{kube.GVREnvironments, "KusoEnvironment", a.envs[i].Name, &a.envs[i]})
	}
	for i := range a.addons {
		out = append(out, archivedCR{kube.GVRAddons, "KusoAddon", a.addons[i].Name, &a.addons[i].KusoAddon})
	}
	return out
}

// checkOverwrite refuses an overwrite that could not finish, while the old
// project is still whole: oldNS is where it runs, ns where the archive's
// will. Every object is offered to the apiserver as a dry run, which checks
// it against the CRD even when its name is taken.
func (h *ExportHandler) checkOverwrite(ctx context.Context, a *importArchive, oldNS, ns string) error {
	project := a.project.Name
	if oldNS != ns {
		return fmt.Errorf("project %q runs in namespace %q and the archive's in %q, where its addon data would not be found; import it with policy=rename", project, oldNS, ns)
	}
	mine := kube.InProject(project)
	for _, c := range a.crs() {
		live, err := h.Kube.Dynamic.Resource(c.gvr).Namespace(ns).Get(ctx, c.name, metav1.GetOptions{})
		switch {
		case apierrors.IsNotFound(err):
		case err != nil:
			return fmt.Errorf("look up %s %s: %w", c.gvr.Resource, c.name, err)
		case !mine(live):
			return fmt.Errorf("%s %s of the archive exists and belongs to another project", c.gvr.Resource, c.name)
		case c.gvr == kube.GVRAddons:
			was, _, _ := unstructured.NestedString(live.Object, "spec", "kind")
			if is := c.obj.(*kube.KusoAddon).Spec.Kind; was != is {
				return fmt.Errorf("addon %s is %s now and %s in the archive, which cannot use the data it keeps; delete that addon with its data first, or import with policy=rename", c.name, was, is)
			}
		}
		m, err := runtime.DefaultUnstructuredConverter.ToUnstructured(c.obj)
		if err != nil {
			return fmt.Errorf("encode %s: %w", c.name, err)
		}
		u := &unstructured.Unstructured{Object: m}
		u.SetGroupVersionKind(c.gvr.GroupVersion().WithKind(c.kind))
		u.SetNamespace(ns)
		_, err = h.Kube.Dynamic.Resource(c.gvr).Namespace(ns).Create(ctx, u, metav1.CreateOptions{DryRun: []string{metav1.DryRunAll}})
		if err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("%s %s of the archive is refused: %w", c.gvr.Resource, c.name, err)
		}
	}
	return nil
}

// replaceProject deletes the archive's project as `kuso project delete`
// does, without its data, and waits until nothing of it is left.
func (h *ExportHandler) replaceProject(ctx context.Context, a *importArchive, ns string) (warnings []string, err error) {
	project := a.project.Name
	addons, err := h.Kube.LiveProjectCRs(ctx, kube.GVRAddons, ns, project)
	if err != nil {
		return nil, err
	}
	for i := range addons {
		name := addons[i].GetName()
		if !slices.ContainsFunc(a.addons, func(ad archivedAddon) bool { return ad.Name == name }) {
			warnings = append(warnings, fmt.Sprintf("addon %s is not in the archive and was removed; its data was kept", name))
		}
	}
	services, err := h.Kube.LiveProjectCRs(ctx, kube.GVRServices, ns, project)
	if err != nil {
		return nil, err
	}
	returning := make([]string, 0, len(a.services))
	for i := range a.services {
		returning = append(returning, a.services[i].Name)
	}
	for i := range services {
		if name := services[i].GetName(); !slices.Contains(returning, name) {
			warnings = append(warnings, fmt.Sprintf("service %s is not in the archive and was removed", name))
		}
	}
	err = h.Projects.DeleteWithOptions(ctx, project, projects.DeleteProjectOptions{Replace: true, Returning: returning})
	switch {
	case errors.Is(err, projects.ErrCleanupOrphans):
		warnings = append(warnings, err.Error())
	case err != nil:
		return nil, fmt.Errorf("delete the existing project: %w", err)
	}
	deadline := time.Now().Add(importOverwriteWait)
	for {
		left, err := h.remains(ctx, project, ns)
		switch {
		case err == nil && len(left) == 0:
			return warnings, nil
		case time.Now().After(deadline):
			if err != nil {
				return nil, err
			}
			return nil, fmt.Errorf("%s of the old project are still being removed", strings.Join(left, ", "))
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

// remains names the project, its services, environments and addons that
// still exist, read live.
func (h *ExportHandler) remains(ctx context.Context, project, ns string) ([]string, error) {
	var left []string
	_, err := h.Kube.Dynamic.Resource(kube.GVRProjects).Namespace(h.Namespace).Get(ctx, project, metav1.GetOptions{})
	switch {
	case err == nil:
		left = append(left, "project "+project)
	case !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("look up project %s: %w", project, err)
	}
	for _, gvr := range []schema.GroupVersionResource{kube.GVRServices, kube.GVREnvironments, kube.GVRAddons} {
		items, err := h.Kube.LiveProjectCRs(ctx, gvr, ns, project)
		if err != nil {
			return nil, err
		}
		for i := range items {
			left = append(left, gvr.Resource+"/"+items[i].GetName())
		}
	}
	return left, nil
}
