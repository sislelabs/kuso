package trash

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/db"
	"kuso/server/internal/kube"
)

// binKinds are the CRs a move marks, in the order a rebuilt item records
// them: undo runs last first, so the project is unmarked before what it
// stopped, and a service is started before its crons are resumed.
var binKinds = []struct {
	gvr  schema.GroupVersionResource
	kind string
}{
	{kube.GVRCrons, kindCron},
	{kube.GVRServices, KindService},
	{kube.GVREnvironments, KindEnvironment},
	{kube.GVRAddons, KindAddon},
	{kube.GVRProjects, KindProject},
}

type orphan struct {
	id      string
	mark    *binMark
	objects []binObject
}

type binObject struct {
	gvr        schema.GroupVersionResource
	ns, name   string
	change     db.TrashChange
	unreadable bool
}

// Recover puts back the bin item of every object marked in the bin whose
// item is gone, which a control-plane database restored to a time before
// the delete leaves behind: the object stays stopped, hidden and refused,
// and nothing can restore or purge it. The rebuilt item gets a full
// retention from now, so the user can restore it or let it go.
func (s *Service) Recover(ctx context.Context) {
	orphans, err := s.orphans(ctx)
	if err != nil {
		s.logger().Warn("trash: list objects in the bin", "err", err)
	}
	for _, o := range orphans {
		if err := s.rebuild(ctx, o); err != nil {
			s.logger().Warn("trash: rebuild bin item", "item", o.id, "err", err)
		}
	}
}

func (s *Service) orphans(ctx context.Context) ([]*orphan, error) {
	namespaces := []string{s.Namespace}
	projects, err := s.Kube.Dynamic.Resource(kube.GVRProjects).Namespace(s.Namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list projects: %w", err)
	}
	seen := map[string]bool{s.Namespace: true}
	for _, p := range projects.Items {
		ns, _, _ := unstructured.NestedString(p.Object, "spec", "namespace")
		if ns != "" && !seen[ns] {
			seen[ns] = true
			namespaces = append(namespaces, ns)
		}
	}
	byID := map[string]*orphan{}
	var order []*orphan
	var errs []error
	for _, k := range binKinds {
		nss := namespaces
		if k.kind == KindProject {
			nss = []string{s.Namespace}
		}
		for _, ns := range nss {
			list, err := s.Kube.Dynamic.Resource(k.gvr).Namespace(ns).List(ctx, metav1.ListOptions{})
			if err != nil {
				errs = append(errs, fmt.Errorf("list %s in %s: %w", k.gvr.Resource, ns, err))
				continue
			}
			for _, u := range list.Items {
				ann := u.GetAnnotations()
				id := ann[kube.AnnInBin]
				if id == "" {
					continue
				}
				o := byID[id]
				if o == nil {
					o = &orphan{id: id}
					byID[id] = o
					order = append(order, o)
				}
				var m binMark
				if err := json.Unmarshal([]byte(ann[kube.AnnInBinItem]), &m); err != nil {
					o.objects = append(o.objects, binObject{gvr: k.gvr, ns: ns, name: u.GetName(), unreadable: true})
					continue
				}
				if o.mark == nil {
					o.mark = &m
				}
				o.objects = append(o.objects, binObject{gvr: k.gvr, ns: ns, name: u.GetName(),
					change: db.TrashChange{Kind: k.kind, Name: u.GetName(), Was: m.Was}})
			}
		}
	}
	var out []*orphan
	for _, o := range order {
		_, err := s.DB.GetTrashItem(ctx, o.id)
		if err == nil {
			continue
		}
		if !errors.Is(err, sql.ErrNoRows) {
			errs = append(errs, fmt.Errorf("read bin item %s: %w", o.id, err))
			continue
		}
		out = append(out, o)
	}
	return out, errors.Join(errs...)
}

// rebuild re-reads each object live after finding the item gone: a restore
// unmarks before it drops the item and a purge deletes before it does, so
// an object still marked now really has no item.
func (s *Service) rebuild(ctx context.Context, o *orphan) error {
	if o.mark == nil {
		return fmt.Errorf("%d objects carry no record of the item", len(o.objects))
	}
	var changes []db.TrashChange
	for _, ob := range o.objects {
		u, err := s.Kube.Dynamic.Resource(ob.gvr).Namespace(ob.ns).Get(ctx, ob.name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		if u.GetAnnotations()[kube.AnnInBin] != o.id {
			continue
		}
		if ob.unreadable {
			return fmt.Errorf("%s %s carries no readable record of the item", ob.gvr.Resource, ob.name)
		}
		changes = append(changes, ob.change)
	}
	if len(changes) == 0 {
		return nil
	}
	m, now := o.mark, s.clock()
	it := &db.TrashItem{ID: o.id, Kind: m.Kind, Project: m.Project, Name: m.Name, Namespace: m.Namespace,
		PurgeData: m.PurgeData, Changes: changes, DeletedBy: m.DeletedBy, DeletedAt: m.DeletedAt, PurgeAt: now.Add(s.Retention)}
	if err := s.DB.InsertTrashItem(ctx, it); err != nil {
		return err
	}
	s.logger().Info("trash: rebuilt a bin item the control-plane database had lost",
		"item", it.ID, "kind", it.Kind, "project", it.Project, "name", it.Name, "purgeAt", it.PurgeAt)
	return nil
}
