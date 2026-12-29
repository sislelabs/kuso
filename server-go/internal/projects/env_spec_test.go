package projects

import (
	"context"
	"reflect"
	"slices"
	"testing"

	"kuso/server/internal/kube"
)

// R11: every KusoEnvironmentSpec field has a class, so a new field can't
// fall out of create, propagate and drift unnoticed.
func TestEnvSpecFieldClass_CoversEveryField(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeOf(kube.KusoEnvironmentSpec{})
	seen := map[string]bool{}
	for i := 0; i < typ.NumField(); i++ {
		name := jsonName(typ.Field(i))
		seen[name] = true
		class, ok := envSpecFieldClass[name]
		if !ok {
			t.Errorf("KusoEnvironmentSpec.%s (%q) has no class in envSpecFieldClass: is it per env, from the service (which override group), or bookkeeping?", typ.Field(i).Name, name)
			continue
		}
		switch class {
		case fieldIdentity, fieldPerEnv, fieldServiceOnly, fieldVars, fieldBookkeeping:
		default:
			if !IsOverrideFieldGroup(class) {
				t.Errorf("%s: class %q is neither a field class nor an override group", name, class)
			}
		}
	}
	for name := range envSpecFieldClass {
		if !seen[name] {
			t.Errorf("envSpecFieldClass lists %q, which KusoEnvironmentSpec doesn't have", name)
		}
	}
	covered := map[string]bool{}
	for _, c := range envSpecFieldClass {
		covered[c] = true
	}
	for _, g := range OverrideFieldGroups {
		if !covered[g] {
			t.Errorf("override group %q covers no field", g)
		}
	}
}

func intp(n int) *int { return &n }

func TestComputeEnvSpec_KeepsOverriddenGroups(t *testing.T) {
	t.Parallel()
	svc := &kube.KusoService{Spec: kube.KusoServiceSpec{
		Port: 8080, Command: []string{"svc"}, Scale: &kube.KusoScaleSpec{Min: intp(3), Max: 3},
		Resources: map[string]any{"limits": map[string]any{"memory": "1Gi"}},
	}}
	in := envSpecInputs{Changed: allServiceFields()}
	mk := func(fields ...string) *kube.KusoEnvironment {
		e := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{
			Kind: "custom", Port: 3000, Command: []string{"own"},
			Resources: map[string]any{"limits": map[string]any{"memory": "256Mi"}},
			Overrides: &kube.KusoEnvOverrides{Fields: fields},
		}}
		e.Spec.SetReplicaCount(1)
		return e
	}

	env := mk(OverrideScale, OverridePort)
	got := computeEnvSpec(svc, env, in)
	if got.ReplicaCountValue() != 1 || got.Port != 3000 {
		t.Errorf("overridden scale/port re-stamped: replicas=%d port=%d", got.ReplicaCountValue(), got.Port)
	}
	if !slices.Equal(got.Command, []string{"svc"}) || !reflect.DeepEqual(got.Resources, svc.Spec.Resources) {
		t.Errorf("groups without an override must follow the service: command=%v resources=%v", got.Command, got.Resources)
	}
	if env.Spec.Port != 3000 || env.Spec.Command[0] != "own" {
		t.Error("computeEnvSpec mutated its input")
	}

	got = computeEnvSpec(svc, mk(), in)
	if got.ReplicaCountValue() != 3 || got.Port != 8080 {
		t.Errorf("no overrides: replicas=%d port=%d, want the service's 3/8080", got.ReplicaCountValue(), got.Port)
	}
}

// Every group on its own: the env that overrides it keeps all of the
// group's fields, and each other field still follows the service.
func TestComputeEnvSpec_GuardsEveryOverrideGroup(t *testing.T) {
	t.Parallel()
	on := true
	svc := &kube.KusoService{Spec: kube.KusoServiceSpec{
		Port: 8080, Command: []string{"svc"}, Scale: &kube.KusoScaleSpec{Min: intp(3), Max: 5},
		Resources:            map[string]any{"limits": map[string]any{"memory": "1Gi"}},
		RequestLimits:        &kube.KusoRequestLimits{RatePerSecond: 5},
		Healthcheck:          &kube.KusoHealthcheck{Path: "/healthz"},
		TCPLiveness:          true,
		SecurityContext:      &kube.KusoSecurityContext{AllowPrivilegeEscalation: &on},
		Placement:            &kube.KusoPlacement{Nodes: []string{"n1"}},
		Volumes:              []kube.KusoVolume{{Name: "data", MountPath: "/data", SizeGi: 1}},
		Internal:             true,
		PrivateEgress:        true,
		PlatformAPIEgress:    true,
		Stopped:              true,
		Sleep:                &kube.KusoServiceSleep{Enabled: true},
		Release:              &kube.KusoReleaseSpec{Command: []string{"migrate"}},
		SnapshotBeforeDeploy: true,
	}}
	in := envSpecInputs{Changed: allServiceFields(), SpreadPolicy: "spread"}
	mk := func(groups ...string) *kube.KusoEnvironment {
		return &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{Kind: "custom", Overrides: &kube.KusoEnvOverrides{Fields: groups}}}
	}
	own := mk().Spec
	stamped := computeEnvSpec(svc, mk(), in)
	for _, g := range OverrideFieldGroups {
		if g == OverrideFiles || g == OverrideSubscriptions {
			continue // resolved with reads, not by computeEnvSpec
		}
		t.Run(g, func(t *testing.T) {
			got := computeEnvSpec(svc, mk(g), in)
			for name, class := range envSpecFieldClass {
				if !IsOverrideFieldGroup(class) || class == OverrideFiles || class == OverrideSubscriptions {
					continue
				}
				ownV, svcV, gotV := specField(&own, name), specField(&stamped, name), specField(&got, name)
				if reflect.DeepEqual(ownV, svcV) {
					t.Fatalf("%s: the test service sets no value, so its guard isn't tested", name)
				}
				if class == g && !reflect.DeepEqual(gotV, ownV) {
					t.Errorf("%s is overridden but became the service's %#v", name, gotV)
				}
				if class != g && !reflect.DeepEqual(gotV, svcV) {
					t.Errorf("%s = %#v, want the service's %#v", name, gotV, svcV)
				}
			}
		})
	}
}

func TestDropUnsetVars_KeepsPinnedNames(t *testing.T) {
	t.Parallel()
	env := &kube.KusoEnvironment{Spec: kube.KusoEnvironmentSpec{
		EnvOverrides: []string{"PINNED"},
		Overrides:    &kube.KusoEnvOverrides{VarsUnset: []string{"ONLY_PROD", "PINNED"}},
	}}
	got := dropUnsetVars([]kube.KusoEnvVar{{Name: "ONLY_PROD"}, {Name: "PINNED"}, {Name: "SHARED"}}, env)
	var names []string
	for _, v := range got {
		names = append(names, v.Name)
	}
	if !slices.Equal(names, []string{"PINNED", "SHARED"}) {
		t.Fatalf("vars = %v", names)
	}
}

// The env AddEnvironment creates must already be what propagation would
// stamp for every service-derived field group: the create literal and
// computeEnvSpec can't drift apart without this failing.
func TestAddEnvironment_AgreesWithComputeEnvSpec(t *testing.T) {
	t.Parallel()
	on := true
	svcSpec := kube.KusoServiceSpec{
		Project: "alpha", Runtime: "dockerfile", Port: 3000, Command: []string{"serve"},
		Scale:           &kube.KusoScaleSpec{Min: intp(2), Max: 4, TargetCPU: 60},
		Resources:       map[string]any{"limits": map[string]any{"memory": "512Mi"}},
		Healthcheck:     &kube.KusoHealthcheck{Path: "/healthz"},
		Internal:        true,
		PrivateEgress:   true,
		Release:         &kube.KusoReleaseSpec{Command: []string{"migrate"}},
		Volumes:         []kube.KusoVolume{{Name: "data", MountPath: "/data", SizeGi: 1}},
		SecurityContext: &kube.KusoSecurityContext{AllowPrivilegeEscalation: &on},
	}
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{DefaultRepo: &kube.KusoRepoRef{URL: "x"}}),
		seedService("alpha", "web", svcSpec),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
	)
	ctx := context.Background()
	env, err := s.AddEnvironment(ctx, "alpha", "web", CreateEnvRequest{Name: "staging", Branch: "staging"})
	if err != nil {
		t.Fatalf("AddEnvironment: %v", err)
	}
	svc, _ := s.Kube.GetKusoService(ctx, "kuso", "alpha-web")
	proj, _ := s.Kube.GetKusoProject(ctx, "kuso", "alpha")
	in := envSpecInputs{Changed: allServiceFields(), PlacementProject: proj, ProjectRequestLimits: proj.Spec.RequestLimits, SpreadPolicy: env.Spec.SpreadPolicy}
	for _, g := range OverrideFieldGroups {
		if g == OverrideFiles || g == OverrideSubscriptions {
			continue // resolved with reads, not by computeEnvSpec
		}
		if envSpecGroupDiffers(svc, env, in, g) {
			want := computeEnvSpec(svc, env, in)
			for name, class := range envSpecFieldClass {
				if class == g {
					t.Errorf("group %s: AddEnvironment set %s = %#v, computeEnvSpec = %#v", g, name, specField(&env.Spec, name), specField(&want, name))
				}
			}
		}
	}
}

// Propagation through the real write path: a scale and variable change
// reaches the envs that follow the service, skips the scale of the env that
// overrides it, and never hands it a variable it unset.
func TestPropagate_HonoursEnvOverrides(t *testing.T) {
	t.Parallel()
	svcSpec := kube.KusoServiceSpec{Project: "alpha", Port: 8080, SharedEnvKeys: []string{},
		Scale:   &kube.KusoScaleSpec{Min: intp(2), Max: 2},
		EnvVars: []kube.KusoEnvVar{{Name: "ONLY_PROD", Value: "x"}, {Name: "EVERYWHERE", Value: "y"}}}
	s := fakeServiceWithSecrets(t, nil,
		seedProject("alpha", kube.KusoProjectSpec{}),
		seedService("alpha", "web", svcSpec),
		seedEnv("alpha", "web", "production", "main", "alpha-web-production"),
		seedEnvSpec("alpha", "web", "staging", "alpha-web-staging", kube.KusoEnvironmentSpec{Kind: "custom",
			Overrides: &kube.KusoEnvOverrides{Fields: []string{OverrideScale}, VarsUnset: []string{"ONLY_PROD"}}}),
		seedEnv("alpha", "web", "qa", "main", "alpha-web-qa"),
	)
	ctx := context.Background()
	svc, err := s.Kube.GetKusoService(ctx, "kuso", "alpha-web")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.propagateChangedToEnvs(ctx, "kuso", "alpha", "web", svc, changedFields{Scale: true, EnvVars: true}); err != nil {
		t.Fatalf("propagate: %v", err)
	}
	for name, want := range map[string]int{"alpha-web-production": 2, "alpha-web-qa": 2, "alpha-web-staging": 1} {
		e, err := s.Kube.GetKusoEnvironment(ctx, "kuso", name)
		if err != nil {
			t.Fatal(err)
		}
		if e.Spec.ReplicaCountValue() != want {
			t.Errorf("%s replicas = %d, want %d", name, e.Spec.ReplicaCountValue(), want)
		}
		hasVar := func(n string) bool {
			return slices.ContainsFunc(e.Spec.EnvVars, func(v kube.KusoEnvVar) bool { return v.Name == n })
		}
		if !hasVar("EVERYWHERE") {
			t.Errorf("%s lost EVERYWHERE: %v", name, e.Spec.EnvVars)
		}
		if got, want := hasVar("ONLY_PROD"), name != "alpha-web-staging"; got != want {
			t.Errorf("%s has ONLY_PROD = %v, want %v", name, got, want)
		}
	}
}
