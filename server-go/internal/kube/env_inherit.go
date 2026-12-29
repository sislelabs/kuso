package kube

// InheritService copies onto s the service settings every kind of
// environment is born with: production, custom, env-group clone and
// preview. The chart renders from the environment alone, so one missing
// here is missing from the pods: no PrivateEgress is public egress, no
// PublicEnv serves the build's placeholders to browsers. Settings that
// differ per kind (stopped, sleep, placement, volumes, files,
// subscriptions) stay with the caller.
func (s *KusoEnvironmentSpec) InheritService(project *KusoProjectSpec, svc *KusoServiceSpec) {
	s.Internal = svc.Internal
	s.PrivateEgress = svc.PrivateEgress
	s.PlatformAPIEgress = svc.PlatformAPIEgress
	s.Runtime = svc.Runtime
	s.Command = svc.Command
	s.PublicEnv = svc.PublicEnv
	s.Resources = svc.Resources
	s.RequestLimits = ResolveRequestLimits(project.RequestLimits, svc.RequestLimits)
	s.SecurityContext = svc.SecurityContext
	s.Healthcheck = svc.Healthcheck
	s.TCPLiveness = svc.TCPLiveness
	s.StopGraceSeconds = svc.StopGraceSeconds
	s.Release = svc.Release
	s.SnapshotBeforeDeploy = svc.SnapshotBeforeDeploy
}
