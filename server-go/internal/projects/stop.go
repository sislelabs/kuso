package projects

import (
	"context"
	"errors"
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"kuso/server/internal/kube"
)

// StopService hard-stops a service: sets spec.stopped=true, which pins
// every owned environment to 0 replicas AND tells the activator NOT to
// wake it on traffic. Unlike sleep (auto scale-to-zero, woken by the
// next request), a stopped service stays down until StartService is
// called. Visitors get a "service stopped" 503 in the meantime.
//
// Implemented on top of PatchService so it reuses the single
// service→env propagation chokepoint (the env CRs the operator +
// activator read are updated in lockstep). Idempotent: stopping an
// already-stopped service is a no-op patch.
func (s *Service) StopService(ctx context.Context, project, service string) error {
	stopped := true
	_, err := s.PatchService(ctx, project, service, PatchServiceRequest{Stopped: &stopped})
	return err
}

// StartService clears the hard-stop (spec.stopped=false). The operator
// then scales the deployment back to its configured replica count on
// the next reconcile, and the activator resumes normal wake-on-traffic
// behaviour. Idempotent.
func (s *Service) StartService(ctx context.Context, project, service string) error {
	stopped := false
	_, err := s.PatchService(ctx, project, service, PatchServiceRequest{Stopped: &stopped})
	return err
}

// StopProject hard-stops EVERY service in a project. Best-effort: it
// tries all services and returns a combined error naming any that
// failed, rather than aborting on the first — a partial stop is still
// better than none, and the caller (UI) can re-run to retry stragglers.
// Idempotent per service.
func (s *Service) StopProject(ctx context.Context, project string) error {
	return s.setProjectStopped(ctx, project, true)
}

// StartProject clears the hard-stop on every service in a project.
// Best-effort with the same combined-error semantics as StopProject.
func (s *Service) StartProject(ctx context.Context, project string) error {
	return s.setProjectStopped(ctx, project, false)
}

func (s *Service) setProjectStopped(ctx context.Context, project string, stopped bool) error {
	svcs, err := s.ListServices(ctx, project)
	if err != nil {
		return fmt.Errorf("list services: %w", err)
	}
	verb := "start"
	if stopped {
		verb = "stop"
	}
	var failed []string
	var causes []error
	for i := range svcs {
		// In the recycle bin it is stopped, and stays so until it is restored.
		if kube.InBin(svcs[i].Annotations) || svcs[i].DeletionTimestamp != nil {
			continue
		}
		// ListServices returns FQN names (<project>-<service>); the
		// per-service methods take the short name and re-prefix, so strip
		// the project prefix here to avoid double-prefixing.
		short := strings.TrimPrefix(svcs[i].Name, project+"-")
		var perr error
		if stopped {
			perr = s.StopService(ctx, project, short)
		} else {
			perr = s.StartService(ctx, project, short)
		}
		if perr == nil || s.gone(ctx, &svcs[i]) {
			continue
		}
		failed = append(failed, short)
		causes = append(causes, fmt.Errorf("%s: %w", short, perr))
	}
	if len(failed) > 0 {
		return &ServicesFailedError{Verb: verb, Services: failed, err: errors.Join(causes...)}
	}
	return nil
}

// gone reports a service that was deleted, or moved to the recycle bin,
// after it was listed.
func (s *Service) gone(ctx context.Context, listed *kube.KusoService) bool {
	svc, err := s.Kube.GetKusoService(ctx, listed.Namespace, listed.Name)
	if err != nil {
		return apierrors.IsNotFound(err)
	}
	return svc.DeletionTimestamp != nil || kube.InBin(svc.Annotations)
}

// ServicesFailedError names the services a project-wide stop or start did
// not reach. The causes hold kube errors, so only the log gets them (Cause).
type ServicesFailedError struct {
	Verb     string
	Services []string
	err      error
}

func (e *ServicesFailedError) Error() string {
	return fmt.Sprintf("%s failed for %d service(s): %s; the others are done, try again", e.Verb, len(e.Services), strings.Join(e.Services, ", "))
}

// Cause is why each of them failed.
func (e *ServicesFailedError) Cause() error { return e.err }

// envSleepFrom maps a service's sleep spec to the env's slimmer sleep
// spec (the kusoenvironment chart only reads sleep.enabled, to route the
// ingress at the activator for scale-to-zero). Nil / disabled → nil, so
// the env's ingress points at the app's own Service. Shared by the env-
// creation sites and the propagation chokepoint so they can't diverge.
//
// HIGH-5c: when wakeOn.excludePaths is set, the service is deliberately
// kept warm (sleepEligible returns false for it, so it never scales to
// zero). Routing its ingress through the activator anyway gained nothing
// and made the activator a hard dependency for 100% of that service's
// traffic — so a brief activator outage 502'd the very webhook/payment
// paths excludePaths exists to protect. Treat excludePaths as "never
// activator-route": return nil so the env's ingress points straight at
// the app's own Service.
//
// ServeStale is carried even when Enabled is false: non-production envs
// reach the activator through autoSleep, not sleep.enabled, and the chart
// only routes on sleep.enabled, so {serveStale:true} alone changes no
// routing.
func envSleepFrom(s *kube.KusoServiceSleep) *kube.KusoEnvSleep {
	if s == nil || (!s.Enabled && !s.ServeStale) {
		return nil
	}
	if s.WakeOn != nil && len(s.WakeOn.ExcludePaths) > 0 {
		return nil
	}
	return &kube.KusoEnvSleep{Enabled: s.Enabled, ServeStale: s.ServeStale}
}
