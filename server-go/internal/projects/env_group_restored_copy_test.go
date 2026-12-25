package projects

import (
	"context"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addons"
	"kuso/server/internal/kube"
)

func seedRestoredCopy(short string) seed {
	return typedSeed(kube.GVRAddons, "KusoAddon", "acme-"+short, &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{Name: "acme-" + short, Namespace: "kuso", Labels: map[string]string{labelProject: "acme"}},
		Spec:       kube.KusoAddonSpec{Project: "acme", Kind: "postgres", RestoreFrom: &kube.KusoAddonRestoreFrom{ID: "r1"}},
	})
}

// ISO-03: a mount-all service must not get a restore copy, or its clone,
// from an env group: it publishes the real database's DATABASE_URL.
func TestCreateEnvGroup_RestoredCopyNeedsASubscription(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for name, tc := range map[string]struct {
		apiSubs   []string
		policy    map[string]AddonPolicy
		wantClone bool
	}{
		"nobody subscribes":                 {apiSubs: []string{}},
		"nobody subscribes, shared by name": {apiSubs: []string{}, policy: map[string]AddonPolicy{"pg-restored": AddonShared}},
		"one service subscribes":            {apiSubs: []string{"pg-restored"}, wantClone: true},
	} {
		t.Run(name, func(t *testing.T) {
			s := fakeServiceWithSecrets(t, nil,
				seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
				seedService("acme", "web", kube.KusoServiceSpec{Project: "acme", Port: 8080}),
				seedEnv("acme", "web", "production", "main", "acme-web-production"),
				seedService("acme", "api", kube.KusoServiceSpec{Project: "acme", Port: 8080, SubscribedAddons: tc.apiSubs}),
				seedEnv("acme", "api", "production", "main", "acme-api-production"),
				seedAddon("acme", "db", "postgres"),
				seedRestoredCopy("pg-restored"),
			)
			ad := addons.New(s.Kube, "kuso")
			s.AddonConnSecrets = ad.ConnSecretsForProject
			s.AutoMountConnSecrets = ad.AutoMountConnSecrets
			sum, err := s.CreateEnvGroup(ctx, "acme", CreateEnvGroupRequest{Name: "staging", AddonPolicy: tc.policy})
			if err != nil {
				t.Fatal(err)
			}
			warned := slices.ContainsFunc(sum.Warnings, func(w string) bool { return strings.HasPrefix(w, "addon pg-restored: not copied") })
			if want := !tc.wantClone && tc.policy == nil; warned != want {
				t.Errorf("warned about the addon left out = %v, want %v: %q", warned, want, sum.Warnings)
			}
			clone, _ := s.Kube.GetKusoAddon(ctx, "kuso", "acme-pg-restored-staging")
			if (clone != nil) != tc.wantClone {
				t.Errorf("clone exists = %v, want %v", clone != nil, tc.wantClone)
			}
			checkWeb := func(when string) {
				t.Helper()
				env, err := s.Kube.GetKusoEnvironment(ctx, "kuso", "acme-web-staging-production")
				if err != nil {
					t.Fatal(err)
				}
				if efs := env.Spec.EnvFromSecrets; slices.Contains(efs, "acme-pg-restored-conn") || slices.Contains(efs, "acme-pg-restored-staging-conn") || !slices.Contains(efs, "acme-db-staging-conn") {
					t.Errorf("%s: web mounts %v", when, efs)
				}
			}
			checkWeb("created")
			if err := ad.RefreshEnvSecrets(ctx, "acme"); err != nil {
				t.Fatal(err)
			}
			checkWeb("addon refresh")
			svc, err := s.GetService(ctx, "acme", "web-staging")
			if err != nil {
				t.Fatal(err)
			}
			if err := s.propagateChangedToEnvs(ctx, "kuso", "acme", "web-staging", svc, changedFields{EnvVars: true}); err != nil {
				t.Fatal(err)
			}
			checkWeb("propagation")
			if tc.wantClone {
				env, _ := s.Kube.GetKusoEnvironment(ctx, "kuso", "acme-api-staging-production")
				if !slices.Contains(env.Spec.EnvFromSecrets, "acme-pg-restored-staging-conn") {
					t.Errorf("subscriber lost its copy: %v", env.Spec.EnvFromSecrets)
				}
			}
		})
	}
}
