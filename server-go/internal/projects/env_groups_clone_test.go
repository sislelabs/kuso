package projects

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	k8stesting "k8s.io/client-go/testing"

	"kuso/server/internal/kube"
)

// TestCreateEnvGroup_ProvisionsInstanceAddonClone guards the novella
// env-group clone crash: when the source addon is instance-shared
// (spec.useInstanceAddon — a per-project DB on a shared server, NOT a
// StatefulSet), the fresh-clone loop writes the CR via CreateKusoAddon
// directly, which does NOT create the per-project DB or the <addon>-conn
// secret. The cloned service's DATABASE_URL secretKeyRef into that conn
// secret then fails (CreateContainerConfigError, 0/N ready). CreateEnvGroup
// must call ProvisionInstanceAddon for the fresh clone, passing the CLONED
// short name (short-<group>) and the source's UseInstanceAddon instance.
func TestCreateEnvGroup_ProvisionsInstanceAddonClone(t *testing.T) {
	t.Parallel()

	// Source addon is instance-shared: kind=postgres + UseInstanceAddon="pg".
	srcAddon := typedSeed(kube.GVRAddons, "KusoAddon", "acme-db", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "acme-db",
			Namespace: "kuso",
			Labels:    map[string]string{labelProject: "acme"},
		},
		Spec: kube.KusoAddonSpec{Project: "acme", Kind: "postgres", UseInstanceAddon: "pg"},
	})

	s := fakeService(t,
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		seedService("acme", "web", kube.KusoServiceSpec{Project: "acme", Port: 8080}),
		seedEnv("acme", "web", "production", "main", "acme-web-production"),
		srcAddon,
	)

	var got struct {
		project      string
		addonShort   string
		instanceName string
		calls        int
	}
	s.ProvisionInstanceAddon = func(ctx context.Context, project, addonShort, instanceName string) error {
		got.project = project
		got.addonShort = addonShort
		got.instanceName = instanceName
		got.calls++
		return nil
	}

	// No policy override → the "db" addon defaults to fresh, so it's cloned.
	if _, err := s.CreateEnvGroup(context.Background(), "acme", CreateEnvGroupRequest{Name: "staging"}); err != nil {
		t.Fatalf("CreateEnvGroup: %v", err)
	}

	if got.calls != 1 {
		t.Fatalf("ProvisionInstanceAddon called %d times, want 1", got.calls)
	}
	if got.project != "acme" {
		t.Errorf("ProvisionInstanceAddon project = %q, want %q", got.project, "acme")
	}
	// The cloned addon's short name is "<source-short>-<group>" = "db-staging".
	if got.addonShort != "db-staging" {
		t.Errorf("ProvisionInstanceAddon addonShort = %q, want %q (cloned short name)", got.addonShort, "db-staging")
	}
	// The shared instance the clone points at is inherited from the source's
	// spec.useInstanceAddon.
	if got.instanceName != "pg" {
		t.Errorf("ProvisionInstanceAddon instanceName = %q, want %q", got.instanceName, "pg")
	}
}

// TestCreateEnvGroup_RollbackCleansUpProvisionedInstanceAddon guards the
// orphan-leak fix: once ProvisionInstanceAddon has landed a per-project DB +
// login role + <addon>-conn secret on the shared server, a LATER-step failure
// (here a service-clone name conflict) must roll them back via
// CleanupInstanceAddon — otherwise a mid-clone abort leaks an empty DB + a live
// credential + an ownerless secret, unbounded across retries. Deleting the
// addon CR alone (raw DeleteKusoAddon) does NOT reclaim any of that.
func TestCreateEnvGroup_RollbackCleansUpProvisionedInstanceAddon(t *testing.T) {
	t.Parallel()

	// Source addon is instance-shared (spec.useInstanceAddon), so the fresh
	// clone loop calls ProvisionInstanceAddon.
	srcAddon := typedSeed(kube.GVRAddons, "KusoAddon", "acme-db", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "acme-db",
			Namespace: "kuso",
			Labels:    map[string]string{labelProject: "acme"},
		},
		Spec: kube.KusoAddonSpec{Project: "acme", Kind: "postgres", UseInstanceAddon: "pg"},
	})

	s := fakeService(t,
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		seedService("acme", "web", kube.KusoServiceSpec{Project: "acme", Port: 8080}),
		seedEnv("acme", "web", "production", "main", "acme-web-production"),
		srcAddon,
	)
	// The service clone fails AFTER the addon has been provisioned.
	s.Kube.Dynamic.(*dynamicfake.FakeDynamicClient).PrependReactor("create", "kusoservices", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, nil, errors.New("injected service create failure")
	})

	var provisioned int
	s.ProvisionInstanceAddon = func(ctx context.Context, project, addonShort, instanceName string) error {
		provisioned++
		return nil
	}
	var cleanup struct {
		calls      int
		project    string
		addonShort string
	}
	s.CleanupInstanceAddon = func(ctx context.Context, project, addonShort string) error {
		cleanup.calls++
		cleanup.project = project
		cleanup.addonShort = addonShort
		return nil
	}

	// CreateEnvGroup fails AFTER the instance addon was provisioned.
	_, err := s.CreateEnvGroup(context.Background(), "acme", CreateEnvGroupRequest{Name: "staging"})
	if err == nil {
		t.Fatal("CreateEnvGroup succeeded, want failure from service-clone conflict")
	}

	if provisioned != 1 {
		t.Fatalf("ProvisionInstanceAddon called %d times, want 1 (provision must land before the failure)", provisioned)
	}
	if cleanup.calls != 1 {
		t.Fatalf("CleanupInstanceAddon called %d times, want 1 (rollback must reclaim the provisioned instance addon)", cleanup.calls)
	}
	if cleanup.project != "acme" {
		t.Errorf("CleanupInstanceAddon project = %q, want %q", cleanup.project, "acme")
	}
	// Cleanup must target the CLONED short name ("db-staging"), the same name
	// ProvisionInstanceAddon was given.
	if cleanup.addonShort != "db-staging" {
		t.Errorf("CleanupInstanceAddon addonShort = %q, want %q (cloned short name)", cleanup.addonShort, "db-staging")
	}
}

// TestDeleteEnvGroup_CleansUpInstanceAddon guards the symmetric leak on
// teardown: DeleteEnvGroup raw-deletes the cloned addon CRs, which does NOT
// reclaim an instance-shared addon's per-project DB + role + conn secret. It
// must call CleanupInstanceAddon for each instance-shared addon in the group
// (while the CR still exists, so the instance can be resolved).
func TestDeleteEnvGroup_CleansUpInstanceAddon(t *testing.T) {
	t.Parallel()

	// A cloned instance-shared addon living in env-group "staging".
	cloned := typedSeed(kube.GVRAddons, "KusoAddon", "acme-db-staging", &kube.KusoAddon{
		ObjectMeta: metav1.ObjectMeta{
			Name:      "acme-db-staging",
			Namespace: "kuso",
			Labels:    map[string]string{labelProject: "acme", labelEnv: "staging"},
		},
		Spec: kube.KusoAddonSpec{Project: "acme", Kind: "postgres", UseInstanceAddon: "pg"},
	})

	s := fakeService(t,
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		cloned,
	)

	var cleanup struct {
		calls      int
		addonShort string
	}
	s.CleanupInstanceAddon = func(ctx context.Context, project, addonShort string) error {
		cleanup.calls++
		cleanup.addonShort = addonShort
		return nil
	}

	if err := s.DeleteEnvGroup(context.Background(), "acme", "staging"); err != nil {
		t.Fatalf("DeleteEnvGroup: %v", err)
	}
	if cleanup.calls != 1 {
		t.Fatalf("CleanupInstanceAddon called %d times, want 1", cleanup.calls)
	}
	if cleanup.addonShort != "db-staging" {
		t.Errorf("CleanupInstanceAddon addonShort = %q, want %q", cleanup.addonShort, "db-staging")
	}
}

// TestCreateEnvGroup_ClonedServiceCarriesServiceLabel guards the production-
// canvas duplicate bug: the cloned KusoService MUST carry the
// kuso.sislelabs.com/service label (=its own short name), or the canvas +
// resolvers can't scope it to its env and it leaks into the production view.
func TestCreateEnvGroup_ClonedServiceCarriesServiceLabel(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		seedService("acme", "web", kube.KusoServiceSpec{Project: "acme", Port: 8080}),
		seedEnv("acme", "web", "production", "main", "acme-web-production"),
	)
	if _, err := s.CreateEnvGroup(context.Background(), "acme", CreateEnvGroupRequest{Name: "staging"}); err != nil {
		t.Fatalf("CreateEnvGroup: %v", err)
	}
	svc, err := s.Kube.GetKusoService(context.Background(), "kuso", "acme-web-staging")
	if err != nil {
		t.Fatalf("get cloned service: %v", err)
	}
	if got := svc.Labels[kube.LabelService]; got != "web-staging" {
		t.Errorf("cloned service label kuso.sislelabs.com/service = %q, want web-staging (unlabeled -> leaks into prod canvas): labels=%v", got, svc.Labels)
	}
	if svc.Labels[kube.LabelEnv] != "staging" {
		t.Errorf("cloned service env label = %q, want staging", svc.Labels[kube.LabelEnv])
	}
}

// TestCreateEnvGroup_CloneDropsDomainsAndSuffixesDisplayName guards the
// novella confusion (2026-08-12): the service clone copied production's
// spec verbatim, so the staging service carried production's custom
// domains (a re-armed traffic-hijack hazard — any domains propagation
// on the clone would push prod hostnames onto the staging env) and an
// identical displayName (canvas node + Discord build cards for staging
// were indistinguishable from production's).
func TestCreateEnvGroup_CloneDropsDomainsAndSuffixesDisplayName(t *testing.T) {
	t.Parallel()
	s := fakeService(t,
		seedProject("acme", kube.KusoProjectSpec{BaseDomain: "apps.example.com"}),
		seedService("acme", "web", kube.KusoServiceSpec{
			Project:     "acme",
			Port:        8080,
			DisplayName: "webby",
			Domains: []kube.KusoDomain{
				{Host: "acme.example.com", TLS: true},
				{Host: "www.acme.example.com", TLS: true},
			},
		}),
		seedEnv("acme", "web", "production", "main", "acme-web-production"),
	)

	if _, err := s.CreateEnvGroup(context.Background(), "acme", CreateEnvGroupRequest{Name: "staging"}); err != nil {
		t.Fatalf("CreateEnvGroup: %v", err)
	}
	clone, err := s.Kube.GetKusoService(context.Background(), "kuso", "acme-web-staging")
	if err != nil {
		t.Fatalf("get clone: %v", err)
	}
	if len(clone.Spec.Domains) != 0 {
		t.Errorf("clone inherited custom domains: %+v", clone.Spec.Domains)
	}
	if clone.Spec.DisplayName != "webby-staging" {
		t.Errorf("clone displayName = %q, want %q", clone.Spec.DisplayName, "webby-staging")
	}
	// The source must be untouched.
	src, _ := s.Kube.GetKusoService(context.Background(), "kuso", "acme-web")
	if len(src.Spec.Domains) != 2 || src.Spec.DisplayName != "webby" {
		t.Errorf("source service mutated: displayName=%q domains=%+v", src.Spec.DisplayName, src.Spec.Domains)
	}
}
