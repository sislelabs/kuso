package projects

import (
	"maps"
	"reflect"
	"slices"
	"strings"

	"kuso/server/internal/kube"
)

// Field groups an environment can keep as its own instead of following its
// service (docs/design/ENVIRONMENTS.md 3.3). They are the values of
// KusoEnvironmentSpec.Overrides.Fields.
const (
	OverrideFiles           = "files"
	OverrideScale           = "scale"
	OverrideResources       = "resources"
	OverrideRequestLimits   = "requestLimits"
	OverrideSecurityContext = "securityContext"
	OverrideSleep           = "sleep"
	OverrideStopped         = "stopped"
	OverridePlacement       = "placement"
	OverrideCommand         = "command"
	OverridePort            = "port"
	OverrideHealthcheck     = "healthcheck"
	OverrideRelease         = "release"
	OverrideSnapshot        = "snapshot"
	OverrideVolumes         = "volumes"
	OverrideEgress          = "egress"
	OverrideInternal        = "internal"
	OverrideSubscriptions   = "subscriptions"
)

// OverrideFieldGroups lists every group, in the order the API shows them.
var OverrideFieldGroups = []string{
	OverrideScale, OverrideResources, OverrideRequestLimits, OverrideSecurityContext,
	OverrideSleep, OverrideStopped, OverridePlacement, OverrideCommand, OverridePort,
	OverrideHealthcheck, OverrideRelease, OverrideSnapshot, OverrideVolumes,
	OverrideEgress, OverrideInternal, OverrideSubscriptions, OverrideFiles,
}

// Classes of KusoEnvironmentSpec fields that are not an override group.
const (
	// fieldIdentity: who the env is (project, service, kind, scope).
	fieldIdentity = "identity"
	// fieldPerEnv: always the env's own (branch, image, hosts, access).
	fieldPerEnv = "per-env"
	// fieldServiceOnly: mirrored from the service, never per env (runtime).
	fieldServiceOnly = "service-only"
	// fieldVars: variables and mounts, resolved by propagation with
	// envOverrides and overrides.varsUnset.
	fieldVars = "vars"
	// fieldBookkeeping: server-managed markers that render no setting.
	fieldBookkeeping = "bookkeeping"
)

// envSpecFieldClass says, for every KusoEnvironmentSpec JSON field, where
// its value comes from. TestEnvSpecFieldClass_CoversEveryField fails when a
// new field is added without a class, so the field can't silently fall out
// of create, propagate and drift (the hand-maintained-list rot).
var envSpecFieldClass = map[string]string{
	"project": fieldIdentity, "service": fieldIdentity, "kind": fieldIdentity, "envScope": fieldIdentity,
	"workloadLabels": fieldIdentity,

	"disableServiceLinks": fieldPerEnv, "ephemeralStorageLimit": fieldPerEnv,
	"basicAuthSecret": fieldPerEnv, "basicAuthMarker": fieldPerEnv, "ipAllowList": fieldPerEnv,
	"maintenance": fieldPerEnv, "branch": fieldPerEnv, "pullRequest": fieldPerEnv, "ttl": fieldPerEnv,
	"image": fieldPerEnv, "pendingImage": fieldPerEnv, "host": fieldPerEnv, "additionalHosts": fieldPerEnv,
	"tlsHosts": fieldPerEnv, "wildcardDomains": fieldPerEnv, "domainRoutes": fieldPerEnv,
	"tlsEnabled": fieldPerEnv, "clusterIssuer": fieldPerEnv, "ingressClassName": fieldPerEnv,
	"autoSleep": fieldPerEnv, "activatorBypass": fieldPerEnv,
	"minReadySeconds": fieldPerEnv, "revisionHistoryLimit": fieldPerEnv,

	"runtime": fieldServiceOnly, "publicEnv": fieldServiceOnly,

	"envVars": fieldVars, "envOverrides": fieldVars, "envFromSecrets": fieldVars,

	"secretsRev": fieldBookkeeping, "serviceConfig": fieldBookkeeping, "overrides": fieldBookkeeping,

	"port":                 OverridePort,
	"healthcheck":          OverrideHealthcheck,
	"tcpLiveness":          OverrideHealthcheck,
	"replicaCount":         OverrideScale,
	"autoscaling":          OverrideScale,
	"spreadPolicy":         OverrideScale,
	"requestLimits":        OverrideRequestLimits,
	"sleep":                OverrideSleep,
	"internal":             OverrideInternal,
	"privateEgress":        OverrideEgress,
	"platformApiEgress":    OverrideEgress,
	"stopped":              OverrideStopped,
	"sharedEnvKeys":        OverrideSubscriptions,
	"subscribedAddons":     OverrideSubscriptions,
	"resources":            OverrideResources,
	"securityContext":      OverrideSecurityContext,
	"placement":            OverridePlacement,
	"files":                OverrideFiles,
	"volumes":              OverrideVolumes,
	"command":              OverrideCommand,
	"release":              OverrideRelease,
	"snapshotBeforeDeploy": OverrideSnapshot,
}

// IsOverrideFieldGroup reports whether g names an override group.
func IsOverrideFieldGroup(g string) bool {
	return slices.Contains(OverrideFieldGroups, g)
}

// envSpecInputs is what computeEnvSpec needs beyond the service and the
// env, read by the caller once per pass.
type envSpecInputs struct {
	// Changed selects the field groups to re-stamp (healthcheck and
	// securityContext are always mirrored).
	Changed changedFields
	// PlacementProject resolves the placement; nil keeps the raw service
	// placement.
	PlacementProject *kube.KusoProject
	// ProjectRequestLimits is the project's default request limits.
	ProjectRequestLimits *kube.KusoRequestLimits
	// SpreadPolicy is resolveSpreadPolicy's answer for a scale change.
	SpreadPolicy string
}

// computeEnvSpec returns env's spec with the service-derived field groups
// re-stamped from svc: every group in in.Changed (and the always-mirrored
// ones) except those the env lists in spec.overrides.fields. It reads and
// writes nothing; propagation, create and drift share it so the field list
// lives in one place. Variables, mounts, files and the image need reads
// and stay with the caller.
func computeEnvSpec(svc *kube.KusoService, env *kube.KusoEnvironment, in envSpecInputs) kube.KusoEnvironmentSpec {
	spec := env.Spec
	keep := spec.Overrides.HasField
	ch := in.Changed
	if !keep(OverrideHealthcheck) {
		spec.Healthcheck = svc.Spec.Healthcheck
		spec.TCPLiveness = svc.Spec.TCPLiveness
	}
	if !keep(OverrideSecurityContext) {
		spec.SecurityContext = svc.Spec.SecurityContext
	}
	if ch.Placement && !keep(OverridePlacement) {
		if in.PlacementProject != nil {
			spec.Placement = ResolvePlacement(in.PlacementProject.Spec.Placement, svc.Spec.Placement)
		} else {
			spec.Placement = svc.Spec.Placement
		}
	}
	if ch.Volumes && !keep(OverrideVolumes) {
		spec.Volumes = kube.VolumesForEnv(svc.Spec.Volumes, kube.IsProductionEnv(env))
	}
	if ch.Resources && !keep(OverrideResources) {
		spec.Resources = svc.Spec.Resources
	}
	if ch.RequestLimits && !keep(OverrideRequestLimits) {
		spec.RequestLimits = kube.ResolveRequestLimits(in.ProjectRequestLimits, svc.Spec.RequestLimits)
	}
	if ch.Port && !keep(OverridePort) {
		port := svc.Spec.Port
		if port == 0 {
			port = 8080
		}
		spec.Port = port
	}
	// Previews are pinned to one replica with no HPA (ensurePreviewEnv).
	if ch.Scale && spec.Kind != "preview" && !keep(OverrideScale) {
		spec.SetReplicaCount(effectiveScaleMin(svc))
		spec.Autoscaling = autoscalingFromScale(svc.Spec.Scale)
		spec.SpreadPolicy = in.SpreadPolicy
	}
	if ch.Internal && !keep(OverrideInternal) {
		spec.Internal = svc.Spec.Internal
	}
	if !keep(OverrideEgress) {
		if ch.PrivateEgress {
			spec.PrivateEgress = svc.Spec.PrivateEgress
		}
		if ch.PlatformAPIEgress {
			spec.PlatformAPIEgress = svc.Spec.PlatformAPIEgress
		}
	}
	if ch.Stopped && !keep(OverrideStopped) {
		spec.Stopped = svc.Spec.Stopped || kube.InBin(env.Annotations)
	}
	if ch.Sleep && !keep(OverrideSleep) {
		spec.Sleep = envSleepFrom(svc.Spec.Sleep)
	}
	if ch.Release && !keep(OverrideRelease) {
		spec.Release = svc.Spec.Release
	}
	if ch.Snapshot && !keep(OverrideSnapshot) {
		spec.SnapshotBeforeDeploy = svc.Spec.SnapshotBeforeDeploy
	}
	if ch.Command && !keep(OverrideCommand) {
		spec.Command = svc.Spec.Command
	}
	return spec
}

// previewOwnGroups are the settings a preview has a value of its own for.
var previewOwnGroups = []string{OverrideScale, OverrideSleep, OverrideStopped, OverridePlacement, OverrideVolumes, OverrideFiles}

// InheritOverrides gives a preview what its base environment keeps as its
// own instead of following the service. Subscriptions follow the base with
// or without an override; the caller resolves them.
func InheritOverrides(preview, base *kube.KusoEnvironmentSpec) {
	if base.Overrides == nil {
		return
	}
	out := kube.KusoEnvOverrides{VarsUnset: slices.Clone(base.Overrides.VarsUnset), BuildArgs: maps.Clone(base.Overrides.BuildArgs)}
	// previewEnvVars can give previews a variable the base goes without.
	out.VarsUnset = slices.DeleteFunc(out.VarsUnset, func(n string) bool {
		return slices.ContainsFunc(preview.EnvVars, func(v kube.KusoEnvVar) bool { return v.Name == n })
	})
	for _, g := range base.Overrides.Fields {
		if !IsOverrideFieldGroup(g) || slices.Contains(previewOwnGroups, g) {
			continue
		}
		out.Fields = append(out.Fields, g)
	}
	to, from := reflect.ValueOf(preview).Elem(), reflect.ValueOf(base).Elem()
	for i := range to.NumField() {
		name, _, _ := strings.Cut(to.Type().Field(i).Tag.Get("json"), ",")
		if g := envSpecFieldClass[name]; g != OverrideSubscriptions && out.HasField(g) {
			to.Field(i).Set(from.Field(i))
		}
	}
	if len(out.Fields)+len(out.VarsUnset)+len(out.BuildArgs) > 0 {
		preview.Overrides = &out
	}
}

// driftFieldGroup is the override group a drift field name belongs to, or
// "" when it can't be overridden.
func driftFieldGroup(f string) string {
	if f == OverrideScale {
		return OverrideScale
	}
	if g := envSpecFieldClass[f]; IsOverrideFieldGroup(g) {
		return g
	}
	return ""
}

// envSubscriptions is the shared-key and addon subscription an env
// resolves its variables and mounts with: the service's, or its own when it
// overrides them.
func envSubscriptions(svc *kube.KusoService, env *kube.KusoEnvironment) (sharedEnvKeys, subscribedAddons []string) {
	if env.Spec.Overrides.HasField(OverrideSubscriptions) {
		return env.Spec.SharedEnvKeys, env.Spec.SubscribedAddons
	}
	return svc.Spec.SharedEnvKeys, svc.Spec.SubscribedAddons
}

// dropUnsetVars removes the service variables env opted out of
// (overrides.varsUnset). A name the env pinned itself stays.
func dropUnsetVars(vars []kube.KusoEnvVar, env *kube.KusoEnvironment) []kube.KusoEnvVar {
	if env.Spec.Overrides == nil || len(env.Spec.Overrides.VarsUnset) == 0 {
		return vars
	}
	return slices.DeleteFunc(slices.Clone(vars), func(v kube.KusoEnvVar) bool {
		return slices.Contains(env.Spec.Overrides.VarsUnset, v.Name) && !slices.Contains(env.Spec.EnvOverrides, v.Name)
	})
}

// envSpecGroupDiffers reports whether the env's value of group g differs
// from what computeEnvSpec would stamp with every group changed.
func envSpecGroupDiffers(svc *kube.KusoService, env *kube.KusoEnvironment, in envSpecInputs, g string) bool {
	want := computeEnvSpec(svc, env, in)
	for name, class := range envSpecFieldClass {
		if class != g {
			continue
		}
		if !reflect.DeepEqual(specField(&env.Spec, name), specField(&want, name)) {
			return true
		}
	}
	return false
}

// specField returns the KusoEnvironmentSpec field whose JSON name is name.
func specField(spec *kube.KusoEnvironmentSpec, name string) any {
	v := reflect.ValueOf(spec).Elem()
	t := v.Type()
	for i := 0; i < t.NumField(); i++ {
		if jsonName(t.Field(i)) == name {
			return v.Field(i).Interface()
		}
	}
	return nil
}

func jsonName(f reflect.StructField) string {
	tag := f.Tag.Get("json")
	for i := 0; i < len(tag); i++ {
		if tag[i] == ',' {
			return tag[:i]
		}
	}
	return tag
}

// allServiceFields is a changedFields with every computeEnvSpec group set.
func allServiceFields() changedFields {
	return changedFields{
		Placement: true, Volumes: true, Resources: true, RequestLimits: true, Port: true, Scale: true,
		Internal: true, PrivateEgress: true, PlatformAPIEgress: true, Stopped: true, Sleep: true,
		Release: true, Snapshot: true, Command: true, Healthcheck: true, SecurityContext: true,
	}
}
