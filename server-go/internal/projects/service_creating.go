package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

// annCreating, on a service, says that its create is under way: set with the
// service, removed once its production environment exists. A server that dies
// in between leaves it behind, and what it made is then removed.
const annCreating = "kuso.sislelabs.com/creating"

// serviceCreateBudget is how long a create may take when nothing says whether
// its server is alive.
const serviceCreateBudget = 5 * time.Minute

// serviceGoneWait is how long a retried create waits for the operator to let
// go of the service it replaces.
const serviceGoneWait = 10 * time.Second

type serviceCreating struct {
	At time.Time `json:"at"`
	By string    `json:"by,omitempty"`
	// Keys are the variables the create stores in the service's Secret.
	Keys []string `json:"keys,omitempty"`
}

func markCreating(svc *kube.KusoService, vals []EnvValue) {
	c := serviceCreating{At: time.Now().UTC(), By: addonop.Process()}
	for _, v := range vals {
		c.Keys = append(c.Keys, v.Name)
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return
	}
	if svc.Annotations == nil {
		svc.Annotations = map[string]string{}
	}
	svc.Annotations[annCreating] = string(raw)
}

// createCut reports whether svc is what a create left that will not go on.
func (s *Service) createCut(ctx context.Context, svc *kube.KusoService) (serviceCreating, bool) {
	var c serviceCreating
	raw := svc.Annotations[annCreating]
	if raw == "" || kube.InBin(svc.Annotations) || svc.DeletionTimestamp != nil || json.Unmarshal([]byte(raw), &c) != nil {
		return c, false
	}
	return c, time.Since(c.At) > serviceCreateBudget || s.Kube.Clientset != nil && addonop.ProcessGone(ctx, s.Kube.Clientset, c.By)
}

// undoCreate removes what a create of service made before its environment.
// The service goes last: it keeps the name taken until the Secrets are gone.
func (s *Service) undoCreate(ctx context.Context, ns, project, service string, keys []string) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	var errs []error
	if s.Kube.Clientset != nil {
		for _, k := range keys {
			roll, err := s.removeManagedSecretKey(ctx, ns, project, service, k)
			errs = append(errs, err)
			s.settleSecretRolls(ctx, ns, project, service, roll)
		}
		errs = append(errs, s.deleteRepoTokenSecret(ctx, ns, project, service))
	}
	if err := s.Kube.DeleteKusoService(ctx, ns, serviceCRName(project, service)); err != nil && !apierrors.IsNotFound(err) {
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

// poll asks until done says yes; false when ctx ends first.
func poll(ctx context.Context, done func() bool) bool {
	for {
		if done() {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(250 * time.Millisecond):
		}
	}
}

func (s *Service) doneCreating(ctx context.Context, ns, name string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_, err := s.Kube.UpdateKusoServiceWithRetry(ctx, ns, name, func(svc *kube.KusoService) error {
		if svc.Annotations[annCreating] == "" {
			return kube.ErrAbortRetry
		}
		delete(svc.Annotations, annCreating)
		return nil
	})
	if err != nil && !errors.Is(err, kube.ErrAbortRetry) && !apierrors.IsNotFound(err) {
		slog.WarnContext(ctx, "create service: could not clear the marker; the repair loop will", "service", name, "err", err)
	}
}

// settleCreate ends a create that was cut short: a service with its
// production environment is complete, one without it is removed. It reports
// whether the name is free now.
func (s *Service) settleCreate(ctx context.Context, ns, project, service string) (bool, error) {
	fqn := serviceCRName(project, service)
	ctx, unlock, err := s.lockEnv(ctx, ns, fqn+"-create", "service create")
	if err != nil {
		return false, err
	}
	defer unlock()
	svc, err := s.Kube.GetKusoService(ctx, ns, fqn)
	if apierrors.IsNotFound(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	c, cut := s.createCut(ctx, svc)
	if !cut {
		return false, nil
	}
	if _, err := s.Kube.GetKusoEnvironment(ctx, ns, productionEnvName(project, service)); err == nil {
		s.doneCreating(ctx, ns, fqn)
		return false, nil
	} else if !apierrors.IsNotFound(err) {
		return false, err
	}
	if err := s.undoCreate(ctx, ns, project, service, c.Keys); err != nil {
		return false, fmt.Errorf("remove what a create that was cut short left: %w", err)
	}
	slog.InfoContext(ctx, "removed a service whose create was cut short", "project", project, "service", service)
	wctx, stop := context.WithTimeout(ctx, serviceGoneWait)
	defer stop()
	if !poll(wctx, func() bool { _, err := s.Kube.GetKusoService(wctx, ns, fqn); return apierrors.IsNotFound(err) }) {
		return false, fmt.Errorf("%w: what an earlier try to create %s/%s left is still being removed; try again in a minute", ErrConflict, project, service)
	}
	return true, nil
}

// settleCreates is settleCreate for every listed service. Leader-only.
func (s *Service) settleCreates(ctx context.Context, svcs []kube.KusoService) {
	for i := range svcs {
		svc := &svcs[i]
		if _, cut := s.createCut(ctx, svc); !cut {
			continue
		}
		short := svc.Labels[labelService]
		if short == "" {
			short = shortServiceName(svc.Spec.Project, svc.Name)
		}
		if _, err := s.settleCreate(ctx, svc.Namespace, svc.Spec.Project, short); err != nil {
			slog.WarnContext(ctx, "service create repair; retrying next round", "service", svc.Name, "err", err)
		}
	}
}
