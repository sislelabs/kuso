package backuphealth

import (
	"context"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"

	"kuso/server/internal/kube"
	"kuso/server/internal/volbackup"
)

// sweep reads what one health evaluation needs: CronJobs and PVCs with one
// LIST each, Jobs and Secrets from the informers. Asking per addon cost
// hundreds of API requests each time somebody opened the home page.
type sweep struct {
	kc *kube.Client
	// ns is the only namespace the sweep looks at, "" for all of them.
	ns string

	crons    map[string]*batchv1.CronJob
	cronsErr error
	pvcs     map[string]bool
	pvcsErr  error
	jobs     map[string][]batchv1.Job
	jobsErr  error
}

func newSweep(kc *kube.Client) *sweep { return &sweep{kc: kc} }

func newSweepIn(kc *kube.Client, ns string) *sweep { return &sweep{kc: kc, ns: ns} }

// cronJob returns nil when there is none of that name.
func (s *sweep) cronJob(ctx context.Context, ns, name string) (*batchv1.CronJob, error) {
	if s.crons == nil && s.cronsErr == nil {
		list, err := s.kc.Clientset.BatchV1().CronJobs(s.ns).List(ctx, metav1.ListOptions{})
		if err != nil {
			s.cronsErr = err
			return nil, err
		}
		s.crons = make(map[string]*batchv1.CronJob, len(list.Items))
		for i := range list.Items {
			s.crons[list.Items[i].Namespace+"/"+list.Items[i].Name] = &list.Items[i]
		}
	}
	return s.crons[ns+"/"+name], s.cronsErr
}

func (s *sweep) jobsIn(ctx context.Context, ns string) ([]batchv1.Job, error) {
	if s.jobs == nil && s.jobsErr == nil {
		if cached, ok := s.kc.Cache.ListJobs(s.ns, labels.Everything()); ok {
			s.jobs = map[string][]batchv1.Job{}
			for _, j := range cached {
				s.jobs[j.Namespace] = append(s.jobs[j.Namespace], *j)
			}
		} else {
			list, err := s.kc.Clientset.BatchV1().Jobs(s.ns).List(ctx, metav1.ListOptions{})
			if err != nil {
				s.jobsErr = err
				return nil, err
			}
			s.jobs = map[string][]batchv1.Job{}
			for _, j := range list.Items {
				s.jobs[j.Namespace] = append(s.jobs[j.Namespace], j)
			}
		}
	}
	return s.jobs[ns], s.jobsErr
}

// volumeJobsIn is jobsIn narrowed to volume backups and restores.
func (s *sweep) volumeJobsIn(ctx context.Context, ns string) ([]batchv1.Job, error) {
	all, err := s.jobsIn(ctx, ns)
	if err != nil {
		return nil, err
	}
	var out []batchv1.Job
	for _, j := range all {
		if r := j.Labels[volbackup.LabelRole]; r == volbackup.RoleBackup || r == volbackup.RoleRestore {
			out = append(out, j)
		}
	}
	return out, nil
}

func (s *sweep) volumeBound(ctx context.Context, ns, name string) (bool, error) {
	if s.pvcs == nil && s.pvcsErr == nil {
		list, err := s.kc.Clientset.CoreV1().PersistentVolumeClaims(s.ns).List(ctx, metav1.ListOptions{LabelSelector: volbackup.LabelVolume})
		if err != nil {
			s.pvcsErr = err
			return false, err
		}
		s.pvcs = make(map[string]bool, len(list.Items))
		for i := range list.Items {
			p := &list.Items[i]
			s.pvcs[p.Namespace+"/"+p.Name] = p.Status.Phase == corev1.ClaimBound
		}
	}
	return s.pvcs[ns+"/"+name], s.pvcsErr
}

func (s *sweep) secretExists(ctx context.Context, ns, name string) (bool, error) {
	if exists, ok := s.kc.Cache.SecretExists(ns, name); ok {
		return exists, nil
	}
	_, err := s.kc.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}
