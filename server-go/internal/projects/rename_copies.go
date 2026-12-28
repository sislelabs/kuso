package projects

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"kuso/server/internal/kube"
)

// envGroupClone is group's copy of service. It is found by what it was copied
// from: a rename of the source leaves the copy's own name as it is.
func (s *Service) envGroupClone(ctx context.Context, project, group, service string) (*kube.KusoService, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	svcs, err := s.Kube.ListProjectServices(ctx, ns, project)
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	for i := range svcs {
		if svcs[i].Labels[labelEnv] == group && svcs[i].Annotations[annEnvGroupSource] == serviceCRName(project, service) {
			return &svcs[i], nil
		}
	}
	return s.GetService(ctx, project, service+"-"+group)
}

// repointCopies records the renamed service as the source of the copies env
// groups made of old.
func (r *rename) repointCopies(ctx context.Context, old *kube.KusoService) error {
	copies, err := r.s.envGroupCopies(ctx, r.project, old)
	if err != nil {
		return err
	}
	for i := range copies {
		if err := r.s.setCopySource(ctx, r.ns, r.project, &copies[i], serviceCRName(r.project, r.newN)); err != nil {
			return err
		}
	}
	return nil
}

// setCopySource writes the envs first: the copy still names the old source
// until all of it is done, which is what a second try looks for.
func (s *Service) setCopySource(ctx context.Context, ns, project string, svc *kube.KusoService, source string) error {
	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return fmt.Errorf("list environments of %s: %w", svc.Name, err)
	}
	for i := range envs {
		if envs[i].Spec.Service != svc.Name || envs[i].Annotations[annEnvGroupSource] == source {
			continue
		}
		if err := s.annotate(ctx, kube.GVREnvironments, ns, envs[i].Name, annEnvGroupSource, source); err != nil {
			return err
		}
	}
	return s.annotate(ctx, kube.GVRServices, ns, svc.Name, annEnvGroupSource, source)
}

func (s *Service) annotate(ctx context.Context, gvr schema.GroupVersionResource, ns, name, key, value string) error {
	patch, err := json.Marshal(map[string]any{"metadata": map[string]any{"annotations": map[string]string{key: value}}})
	if err != nil {
		return err
	}
	if _, err := s.Kube.Dynamic.Resource(gvr).Namespace(ns).Patch(ctx, name, types.MergePatchType, patch, metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("annotate %s: %w", name, err)
	}
	return nil
}

// ServiceRename is one recorded rename; short names.
type ServiceRename struct {
	From, To string
	At       time.Time
}

// repairStrandedCopies gives a service its copies back that a rename left
// behind: every rename once did, and one during an env group's create may. Only the
// recorded history says where the service went; without a record a copy stays
// as it is.
func (s *Service) repairStrandedCopies(ctx context.Context, ns, project string, svcs []kube.KusoService) error {
	byName := make(map[string]*kube.KusoService, len(svcs))
	for i := range svcs {
		byName[svcs[i].Name] = &svcs[i]
	}
	var stranded []*kube.KusoService
	for i := range svcs {
		src, group := svcs[i].Annotations[annEnvGroupSource], svcs[i].Labels[labelEnv]
		if src == "" || group == "" || group == "production" {
			continue
		}
		if cur := byName[src]; cur == nil || !kube.IsEnvGroupCopyOf(&svcs[i], cur) {
			stranded = append(stranded, &svcs[i])
		}
	}
	if len(stranded) == 0 || s.ServiceRenames == nil {
		return nil
	}
	renames, err := s.ServiceRenames(ctx, project)
	if err != nil {
		return fmt.Errorf("read renames: %w", err)
	}
	for _, c := range stranded {
		source := renamedSource(project, c, renames, byName)
		if source == nil || groupHasCopy(svcs, source.Name, c.Labels[labelEnv]) {
			continue
		}
		if kube.ServiceSince(source).After(c.CreationTimestamp.Time) {
			if err := s.annotate(ctx, kube.GVRServices, ns, source.Name, kube.AnnFirstCreated, c.CreationTimestamp.UTC().Format(time.RFC3339)); err != nil {
				return err
			}
		}
		if err := s.setCopySource(ctx, ns, project, c, source.Name); err != nil {
			return err
		}
		slog.InfoContext(ctx, "rename repair: gave a copy back to its renamed service", "project", project, "copy", c.Name, "service", source.Name)
	}
	return nil
}

// renamedSource follows the renames made since the copy c was. nil unless
// they end at a service that is still the one the last of them made, and is
// not in the recycle bin: its next sweep would take the copy along.
func renamedSource(project string, c *kube.KusoService, renames []ServiceRename, byName map[string]*kube.KusoService) *kube.KusoService {
	cur, at := shortServiceName(project, c.Annotations[annEnvGroupSource]), c.CreationTimestamp.Time
	moved := false
	for _, r := range renames {
		if r.From == cur && !r.At.Before(at) {
			cur, at, moved = r.To, r.At, true
		}
	}
	svc := byName[serviceCRName(project, cur)]
	if !moved || svc == nil || svc.Name == c.Name || svc.DeletionTimestamp != nil || kube.InBin(svc.Annotations) || svc.CreationTimestamp.Time.After(at) {
		return nil
	}
	return svc
}

func groupHasCopy(svcs []kube.KusoService, source, group string) bool {
	for i := range svcs {
		if svcs[i].Annotations[annEnvGroupSource] == source && svcs[i].Labels[labelEnv] == group {
			return true
		}
	}
	return false
}
