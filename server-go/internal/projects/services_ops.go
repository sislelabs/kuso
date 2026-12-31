package projects

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/publicsuffix"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"kuso/server/internal/addons"
	"kuso/server/internal/builds"
	"kuso/server/internal/config"
	"kuso/server/internal/kube"
	"kuso/server/internal/placement"
	"kuso/server/internal/registryauth"
)

// toStaticSpec maps the wire-shape into the kube CR shape, dropping
// nil-valued requests. Empty pointer = use chart defaults.
func toStaticSpec(in *ServiceStaticSpec) *kube.KusoStaticSpec {
	if in == nil {
		return nil
	}
	return &kube.KusoStaticSpec{
		BuilderImage: in.BuilderImage,
		RuntimeImage: in.RuntimeImage,
		BuildCmd:     in.BuildCmd,
		OutputDir:    in.OutputDir,
	}
}

// NewStaticBuilderImage is the builder a NEW static service is created
// with. Services without a builder image fall back to the build
// controller's default at build time; stamping the image on create keeps a
// later bump of that default from changing an existing site's next build.
const NewStaticBuilderImage = "node:22-alpine"

// newServiceStaticSpec is toStaticSpec for a service being created.
func newServiceStaticSpec(runtime string, in *ServiceStaticSpec) *kube.KusoStaticSpec {
	s := toStaticSpec(in)
	if runtime != "static" {
		return s
	}
	if s == nil {
		s = &kube.KusoStaticSpec{}
	}
	if s.BuilderImage == "" {
		s.BuilderImage = NewStaticBuilderImage
	}
	return s
}

func toBuildpacksSpec(in *ServiceBuildpacksSpec) *kube.KusoBuildpacksSpec {
	if in == nil {
		return nil
	}
	return &kube.KusoBuildpacksSpec{
		BuilderImage:   in.BuilderImage,
		LifecycleImage: in.LifecycleImage,
	}
}

// validateRuntime rejects runtimes the operator's kusobuild chart can't
// actually render. The chart supports four strategies:
//   - dockerfile: kaniko reads <path>/Dockerfile (default).
//   - nixpacks: init container emits Dockerfile + .nixpacks/, kaniko builds.
//   - buildpacks: CNB lifecycle creator runs the full daemonless flow.
//   - static: init container runs an optional buildCmd then synthesizes
//     a tiny nginx Dockerfile that COPYs outputDir as the site root.
//
// Empty string is accepted and treated as dockerfile.
// normalizeAccessMode maps a volume accessMode onto the PVC value the
// apiserver accepts. The kube types document the RWO/RWX shorthand, which
// the chart used to emit verbatim into a PVC the apiserver rejects.
// Empty stays empty (the chart defaults it to ReadWriteOnce).
func normalizeAccessMode(m string) (string, error) {
	switch strings.ToLower(m) {
	case "":
		return "", nil
	case "rwo", "readwriteonce":
		return "ReadWriteOnce", nil
	case "rwx", "readwritemany":
		return "ReadWriteMany", nil
	case "rox", "readonlymany":
		return "ReadOnlyMany", nil
	case "readwriteoncepod":
		return "ReadWriteOncePod", nil
	default:
		return "", fmt.Errorf("%w: volume accessMode %q (supported: ReadWriteOnce/RWO, ReadWriteMany/RWX, ReadOnlyMany/ROX, ReadWriteOncePod)", ErrInvalid, m)
	}
}

func validateRuntime(rt string) error {
	switch rt {
	case "", "dockerfile", "nixpacks", "static", "worker", "image":
		return nil
	case "buildpacks":
		// The build Job runs the CNB lifecycle with no buildpacks or
		// builder, so such a service could never produce an image.
		return fmt.Errorf("%w: runtime \"buildpacks\" is not supported (its builds cannot produce an image); use nixpacks or dockerfile", ErrInvalid)
	default:
		return fmt.Errorf("%w: unknown runtime %q (supported: dockerfile, nixpacks, static, worker, image)", ErrInvalid, rt)
	}
}

// repoPathRE is the allow-list for a service's spec.repo.path. The
// value is interpolated into shell strings inside the build chart
// (`SRC="/workspace/src/{{ repo.path }}"`); anything outside this
// character set could break out of the quotes via `";` or invoke
// command substitution via `$(...)`. The legitimate values are
// directory-style paths: letters, digits, slash, underscore, dot,
// dash. No leading slash (server prefixes), no `..` traversal, no
// shell metacharacters.
//
// Empty value is allowed (means "repo root"); the chart applies its
// own default of `.` when empty.
var repoPathRE = regexp.MustCompile(`^[a-zA-Z0-9._/-]+$`)

func validateRepoPath(p string) error {
	if p == "" {
		return nil
	}
	if strings.Contains(p, "..") {
		return fmt.Errorf("%w: repo.path must not contain .. (traversal)", ErrInvalid)
	}
	if strings.HasPrefix(p, "/") {
		return fmt.Errorf("%w: repo.path must be a relative path", ErrInvalid)
	}
	if !repoPathRE.MatchString(p) {
		return fmt.Errorf("%w: repo.path may only contain letters, digits, dot, slash, underscore, dash", ErrInvalid)
	}
	return nil
}

// validateDockerfile guards spec.dockerfile, which is interpolated into
// a shell string in the build chart (DF="..."). Same shell-injection
// risk + same allow-list as repo.path: reject `..`, absolute paths, and
// any character outside [A-Za-z0-9._/-]. Empty is allowed (chart
// defaults to "Dockerfile").
func validateDockerfile(p string) error {
	if p == "" {
		return nil
	}
	if strings.Contains(p, "..") {
		return fmt.Errorf("%w: dockerfile must not contain .. (traversal)", ErrInvalid)
	}
	if strings.HasPrefix(p, "/") {
		return fmt.Errorf("%w: dockerfile must be a relative path", ErrInvalid)
	}
	if !repoPathRE.MatchString(p) {
		return fmt.Errorf("%w: dockerfile may only contain letters, digits, dot, slash, underscore, dash", ErrInvalid)
	}
	return nil
}

// ociImageRE is the allow-list for an OCI image reference. Used to
// validate every user-supplied image string (static.runtimeImage,
// static.builderImage, buildpacks.builderImage,
// buildpacks.lifecycleImage). The build controller interpolates
// these into the static-plan init container's heredoc:
//
//	cat > .kuso-static.Dockerfile <<EOF
//	FROM $RUNTIME_IMAGE
//	COPY $OUTPUT_DIR /usr/share/nginx/html
//	EOF
//
// A value with embedded newlines breaks out of the heredoc and the
// following lines run as shell commands. Restricting to the OCI
// reference grammar (no whitespace, no newlines, just registry +
// path + tag/digest characters) closes the heredoc-injection path.
//
// Grammar: ASCII letters, digits, dot, dash, underscore, slash,
// colon (tag separator), at sign (digest separator). Empty allowed
// (chart applies its default). Length capped at 255 (OCI cap) so a
// 10MB value can't be smuggled in.
var ociImageRE = regexp.MustCompile(`^[a-zA-Z0-9._/:@-]+$`)

func validateImageRef(field, v string) error {
	if v == "" {
		return nil
	}
	if len(v) > 255 {
		return fmt.Errorf("%w: %s must be ≤ 255 characters", ErrInvalid, field)
	}
	if !ociImageRE.MatchString(v) {
		return fmt.Errorf("%w: %s contains characters outside the OCI reference grammar (letters, digits, ./_-:@)", ErrInvalid, field)
	}
	return nil
}

// validateStaticSpec checks every user-supplied field on the static
// runtime block. outputDir reuses the repo.path validator (same
// shell-context risk + same allow-list); the three image fields
// route through validateImageRef.
func validateStaticSpec(s *ServiceStaticSpec) error {
	if s == nil {
		return nil
	}
	if err := validateImageRef("static.builderImage", s.BuilderImage); err != nil {
		return err
	}
	if err := validateImageRef("static.runtimeImage", s.RuntimeImage); err != nil {
		return err
	}
	// outputDir is interpolated as `COPY $OUTPUT_DIR ...` — same
	// shell-context risk as repo.path. buildCmd stays unvalidated
	// (it IS a shell command by design).
	if s.OutputDir != "" {
		if strings.Contains(s.OutputDir, "..") {
			return fmt.Errorf("%w: static.outputDir must not contain .. (traversal)", ErrInvalid)
		}
		if strings.HasPrefix(s.OutputDir, "/") {
			return fmt.Errorf("%w: static.outputDir must be a relative path", ErrInvalid)
		}
		if !repoPathRE.MatchString(s.OutputDir) {
			return fmt.Errorf("%w: static.outputDir may only contain letters, digits, dot, slash, underscore, dash", ErrInvalid)
		}
	}
	return nil
}

// validateBuildpacksSpec checks the buildpacks-runtime user inputs.
// Both image fields are user-overridable so both need the OCI ref
// allow-list.
func validateBuildpacksSpec(s *ServiceBuildpacksSpec) error {
	if s == nil {
		return nil
	}
	if err := validateImageRef("buildpacks.builderImage", s.BuilderImage); err != nil {
		return err
	}
	return validateImageRef("buildpacks.lifecycleImage", s.LifecycleImage)
}

// validateServiceImageSpec covers runtime=image deploys. Repository
// + Tag are both user-supplied.
func validateServiceImageSpec(s *ServiceImageSpec) error {
	if s == nil {
		return nil
	}
	if err := validateImageRef("image.repository", s.Repository); err != nil {
		return err
	}
	return validateImageRef("image.tag", s.Tag)
}

// validateBuildArgs checks the service's BuildArgs keys are POSIX env-var
// identifiers. BuildArgs is the explicit non-secret build-time value channel:
// each key becomes a KUSO_BA_<KEY> container env var, a `--opt build-arg:KEY=`
// flag (dockerfile), and an `ENV KEY VALUE` line in the generated Dockerfile
// (nixpacks). A non-identifier key would either be silently dropped at the
// render boundary (buildArgsContainerVars re-validates via envKeyRE) or, worse,
// be a malformed-ENV / shell-var vector — so we reject it at the API boundary
// with a clean 400 rather than let the value vanish between write and build.
// Mirrors how buildEnv keys are validated in builds.buildEnvFromVars. Values
// are NOT validated (they are free-form build-time constants; the kubelet
// escapes them and the render never shell-parses them). Nil/empty is fine.
func validateBuildArgs(args map[string]string) error {
	for k := range args {
		if !envNameValid(k) {
			return fmt.Errorf("%w: buildArg key %q must be a POSIX env-var identifier ([A-Za-z_][A-Za-z0-9_]*)", ErrInvalid, k)
		}
	}
	return nil
}

// ListServices returns every service in the project, label-filtered.
func (s *Service) ListServices(ctx context.Context, project string) ([]kube.KusoService, error) {
	return s.listServicesForProject(ctx, project)
}

// GetService loads a single service by FQN <project>-<service>. The
// fetched CR is verified to belong to project (see getOwnedService) so
// a pre-qualified name can't reach a sibling project's CR.
func (s *Service) GetService(ctx context.Context, project, service string) (*kube.KusoService, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	return s.getOwnedService(ctx, ns, project, service)
}

// AddService validates + persists a new KusoService and auto-creates its
// production KusoEnvironment.
//
// Name + DisplayName policy:
//   - DisplayName (when supplied) is the canonical label and gets
//     validated against displayNameRE.
//   - Name is the slug. When the caller sends only Name (legacy CLI
//     path), we slugify it; the original input becomes the display
//     name unless DisplayName is also supplied.
//   - When both are sent and the slug doesn't match the display name's
//     slugified form, we trust the caller's slug. Lets advanced users
//     pick "Todo API" + "todo-svc-v2" without us second-guessing.
func (s *Service) AddService(ctx context.Context, project string, req CreateServiceRequest) (*kube.KusoService, error) {
	return s.addService(ctx, project, req, false)
}

// CheckService reports what AddService would refuse req for, without
// creating anything.
func (s *Service) CheckService(ctx context.Context, project string, req CreateServiceRequest) error {
	_, err := s.addService(ctx, project, req, true)
	return err
}

func (s *Service) addService(ctx context.Context, project string, req CreateServiceRequest, checkOnly bool) (*kube.KusoService, error) {
	if req.Name == "" && req.DisplayName == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalid)
	}
	rawInput := req.Name
	if rawInput == "" {
		rawInput = req.DisplayName
	}
	slug := slugify(rawInput)
	if slug == "" {
		return nil, fmt.Errorf("%w: name has no alphanumeric characters", ErrInvalid)
	}
	if err := CheckServiceName(slug); err != nil {
		return nil, err
	}
	displayName := strings.TrimSpace(req.DisplayName)
	if displayName == "" {
		// Default display name = original input minus surrounding
		// whitespace. If the caller sent an already-slugified Name
		// like "todo-api" we keep that as the display name; the UI
		// can decide whether to show it as-is or title-case it.
		displayName = strings.TrimSpace(req.Name)
	}
	if displayName != "" && !displayNameRE.MatchString(displayName) {
		if strings.TrimSpace(req.DisplayName) == "" {
			return nil, fmt.Errorf("%w: service name %q must be letters, digits, spaces and hyphens only; %q would work", ErrInvalid, displayName, slug)
		}
		return nil, fmt.Errorf("%w: display name must be 1-60 letters/digits/spaces/hyphens", ErrInvalid)
	}
	// Hand off the slug to the rest of the flow. req.Name was the
	// only place "service short name" came from, so we rebind it
	// rather than threading slug everywhere.
	req.Name = slug
	if err := validateRuntime(req.Runtime); err != nil {
		return nil, err
	}
	if err := validatePort(req.Port, true); err != nil {
		return nil, err
	}
	if len(req.Domains) > 0 {
		doms, err := normalizeServiceDomains(req.Domains)
		if err != nil {
			return nil, err
		}
		req.Domains = doms
	}
	if err := validateDockerfile(req.Dockerfile); err != nil {
		return nil, err
	}
	createWatchPaths, err := normalizeWatchPaths(req.WatchPaths)
	if err != nil {
		return nil, err
	}
	// Static / Buildpacks / Image specs all carry user-supplied
	// strings that the build controller interpolates into shell
	// contexts (the static heredoc, the buildpacks creator argv,
	// the runtime=image env CR stamp). Validate at the wire
	// boundary so a malformed value gets a clean 400 rather than
	// the build pod failing in a confusing way an hour later (or
	// worse, the heredoc breakout described in pass-4 Sec F-03).
	if err := validateStaticSpec(req.Static); err != nil {
		return nil, err
	}
	if err := validateBuildpacksSpec(req.Buildpacks); err != nil {
		return nil, err
	}
	if err := validateServiceImageSpec(req.Image); err != nil {
		return nil, err
	}
	if req.Image != nil && registryauth.ForeignRepo(project, req.Image.Repository) {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, registryauth.ForeignRepoReason("image.repository", project))
	}
	if err := validateBuildArgs(req.BuildArgs); err != nil {
		return nil, err
	}
	if _, err := (PatchServiceRequest{Command: &req.Command, Release: req.Release, Static: req.Static, Previews: req.Previews}).WithKeptCommands(&kube.KusoServiceSpec{}); err != nil {
		return nil, err
	}
	if _, err := unmaskBuildArgs(req.BuildArgs, nil); err != nil {
		return nil, err
	}
	files, err := NormalizeFiles(req.Files)
	if err != nil {
		return nil, err
	}
	var healthcheck *kube.KusoHealthcheck
	if req.Healthcheck != nil {
		hc, err := editedHealthcheck(nil, *req.Healthcheck)
		if err != nil {
			return nil, err
		}
		healthcheck = hc
	}
	if err := validateStopGrace(req.StopGraceSeconds); err != nil {
		return nil, err
	}
	if err := validateVolumes(req.Volumes); err != nil {
		return nil, err
	}
	createVolumes, err := newServiceVolumes(req.Volumes)
	if err != nil {
		return nil, err
	}
	if err := checkFilesAndVolumes(files, createVolumes); err != nil {
		return nil, err
	}
	if err := validateRequestLimits(req.RequestLimits); err != nil {
		return nil, err
	}
	var createRequestLimits *kube.KusoRequestLimits
	if req.RequestLimits != nil {
		createRequestLimits = applyRequestLimits(nil, req.RequestLimits)
	}
	var createUptime *kube.KusoServiceUptime
	if req.Uptime != nil {
		up := kube.KusoServiceUptime{}
		if req.Uptime.Disabled != nil {
			up.Disabled = *req.Uptime.Disabled
		}
		if req.Uptime.Path != nil {
			path, err := normalizeUptimePath(*req.Uptime.Path)
			if err != nil {
				return nil, err
			}
			up.Path = path
		}
		if up != (kube.KusoServiceUptime{}) {
			createUptime = &up
		}
	}
	var createVerify *kube.KusoServiceVerify
	if req.Verify != nil {
		v, err := applyVerify(nil, req.Verify)
		if err != nil {
			return nil, err
		}
		createVerify = v
	}
	if req.Placement != nil {
		if err := s.validatePlacement(ctx, req.Placement); err != nil {
			return nil, err
		}
	}
	proj, err := s.Get(ctx, project)
	if err != nil {
		return nil, err
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	fqn := serviceCRName(project, req.Name)
	if err := validateServiceNames(project, req.Name); err != nil {
		return nil, err
	}
	if existing, err := s.Kube.GetKusoService(ctx, ns, fqn); err == nil && existing != nil {
		_, free := s.createCut(ctx, existing)
		if free && !checkOnly {
			if free, err = s.settleCreate(ctx, ns, project, req.Name); err != nil {
				return nil, err
			}
		}
		if !free {
			return nil, fmt.Errorf("%w: service %s/%s already exists", ErrConflict, project, req.Name)
		}
	} else if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("preflight: %w", err)
	}
	if err := s.checkReleaseNameFree(ctx, ns, fqn, fqn+"-production"); err != nil {
		return nil, err
	}
	if !checkOnly && len(req.Domains) > 0 {
		hosts := make([]string, len(req.Domains))
		for i, d := range req.Domains {
			hosts[i] = d.Host
		}
		var unlock func()
		if ctx, unlock, err = s.lockHosts(ctx, ns, fqn+"-production", hosts...); err != nil {
			return nil, err
		}
		defer unlock()
	}
	var generated []string
	if req.Runtime != "worker" {
		generated = []string{defaultHost(req.Name, project, proj.Spec.BaseDomain)}
	}
	if err := s.checkNewHostsFree(ctx, project, req.Name, "", generated, req.Domains); err != nil {
		return nil, err
	}

	// Create-time env vars go through the SAME pipeline as SetEnv —
	// name validation, ${{ … }} rewrite, unsupported-valueFrom
	// rejection, and validateSecretRefName on every secretKeyRef.
	// Pre-fix, raw valueFrom input was copied verbatim onto the
	// service AND its production env CR, so an editor could mount
	// another project's `-conn`/`-shared` Secret at create time,
	// bypassing the ownership guard the update path enforces.
	// AllowPending matches the declarative-create posture (`kuso
	// apply` creates services whose refs may point at an addon still
	// mid-provisioning; SetEnvPending has the same tolerance) — the
	// ownership guard runs on the resolved output regardless.
	secretValues, err := splitCreateEnvValues(&req)
	if err != nil {
		return nil, err
	}
	if len(secretValues) > 0 && s.Kube.Clientset == nil {
		return nil, fmt.Errorf("store variables: no kube clientset")
	}
	envVars, err := s.validateAndRewriteEnvVars(ctx, ns, project, req.Name, req.EnvVars, SetEnvOpts{AllowPending: true})
	if err != nil {
		return nil, err
	}
	req.EnvVars = envVars

	repoURL := ""
	repoPath := "."
	repoProvider := ""
	repoBranch := ""
	repoLogin := kube.RepoLogin{}
	if req.Repo != nil {
		repoURL = req.Repo.URL
		repoLogin.Token = req.Repo.Token
		repoProvider = req.Repo.Provider
		repoBranch = req.Repo.DefaultBranch
		if req.Repo.Path != "" {
			// Validate before stamping onto the CR — the chart
			// interpolates this into shell strings, so a value like
			// `."; rm -rf / #` would break out of the quotes and
			// run arbitrary commands in the build container. Same
			// validator covers PatchService below.
			if err := validateRepoPath(req.Repo.Path); err != nil {
				return nil, err
			}
			repoPath = req.Repo.Path
		}
	}
	if repoURL == "" && proj.Spec.DefaultRepo != nil {
		repoURL = proj.Spec.DefaultRepo.URL
	}
	// A clone token supplied on create (GitLab token, GitHub PAT), alone or
	// inside the URL, is stored in a per-service Secret,
	// but only once every validation below has passed.
	if repoURL, repoLogin, err = takeRepoLogin(repoURL, repoLogin.Token); err != nil {
		return nil, err
	}
	storeToken := repoLogin.Token != ""

	scale, err := newServiceScale(req, createVolumes)
	if err != nil {
		return nil, err
	}
	sleep := &kube.KusoServiceSleep{Enabled: false, AfterMinutes: 30}
	if req.Sleep != nil {
		if err := validateSleepNonProduction(req.Sleep.NonProduction); err != nil {
			return nil, err
		}
		sleep.Enabled = req.Sleep.Enabled
		if req.Sleep.AfterMinutes > 0 {
			sleep.AfterMinutes = req.Sleep.AfterMinutes
		}
		sleep.NonProduction = req.Sleep.NonProduction
		sleep.ServeStale = req.Sleep.ServeStale
		sleep.WakeOn = wakeOn(req.Sleep.ExcludePaths)
	}
	if err := validateSleepScale(sleep, scale); err != nil {
		return nil, err
	}

	// Cascade-delete the service CR when the project is deleted — but
	// ONLY when the child lands in the same namespace as the project CR.
	// A cross-namespace ownerRef (custom execution namespace ≠ home) is
	// invalid and makes the GC churn the child; DeleteWithOptions does
	// the explicit cascade in that case. See kube.ProjectOwnerRefsForChild.
	var projUID string
	if proj != nil {
		projUID = string(proj.UID)
	}
	owners := kube.ProjectOwnerRefsForChild(project, projUID, ns, s.Namespace)

	// runtime=image services bypass the build pipeline entirely. The
	// caller supplies an existing registry image; we stamp it onto the
	// service spec so the env CR can pick it up at create time without
	// waiting for a kaniko build to land. Validation: Repository is
	// required; Tag defaults to "latest" (with the usual mutable-tag
	// caveat — users can redeploy with a fresh ref to roll forward).
	// runtime=worker semantics. FromService is required (the worker
	// has no repo of its own) and Command should usually be set
	// (otherwise the pod runs the image's default ENTRYPOINT, which
	// for most apps is the web server). We don't enforce Command —
	// some images do dispatch on argv-zero and the user might know
	// what they're doing — but we require FromService, or an image of
	// its own (a headless process from a registry: no port, no probes).
	imageWorker := req.Runtime == "worker" && req.Image != nil && strings.TrimSpace(req.Image.Repository) != ""
	if req.Runtime == "worker" {
		hasFrom := strings.TrimSpace(req.FromService) != ""
		if hasFrom == imageWorker {
			return nil, fmt.Errorf("%w: runtime=worker needs exactly one of fromService (the sibling service whose image to reuse) or image.repository (an image from a registry)", ErrInvalid)
		}
	} else if strings.TrimSpace(req.FromService) != "" {
		return nil, fmt.Errorf("%w: fromService is only valid with runtime=worker (got runtime=%q)", ErrInvalid, req.Runtime)
	}

	var imgSpec *kube.KusoImage
	if req.Runtime == "image" || imageWorker {
		if imgSpec, err = s.newServiceImage(ctx, project, req); err != nil {
			return nil, err
		}
	}
	// Release hook (migrations etc.) at create time. Mirror the patch-path
	// semantics: a non-empty Command sets the hook (default timeout 900s);
	// an empty/omitted Command leaves it nil (no hook).
	var releaseSpec *kube.KusoReleaseSpec
	if req.Release != nil && !req.Release.Clear && len(req.Release.Command) > 0 {
		timeout, terr := releaseTimeoutSeconds(req.Release.TimeoutSeconds, nil)
		if terr != nil {
			return nil, terr
		}
		releaseSpec = &kube.KusoReleaseSpec{Command: req.Release.Command, TimeoutSeconds: timeout, Rehearse: req.Release.Rehearse != nil && *req.Release.Rehearse}
	}
	snapshotBeforeDeploy := req.SnapshotBeforeDeploy != nil && *req.SnapshotBeforeDeploy
	resources, err := s.newServiceResources(ctx, project, req)
	if err != nil {
		return nil, err
	}
	if err := validateResources(resources, scale); err != nil {
		if req.Resources == nil {
			return nil, fmt.Errorf("%w (from the pod size; an admin can correct it: kuso instance-config podsize list)", err)
		}
		return nil, err
	}
	if err := s.checkDefaultLimits(proj, nil, resources); err != nil {
		return nil, err
	}
	if err := validateScaleCeiling(scale, resources); err != nil {
		return nil, err
	}
	if err := kube.ValidateSecurityContext(req.SecurityContext); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	svc := &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{
			Name: fqn,
			Labels: map[string]string{
				labelProject: project,
				labelService: req.Name,
			},
			OwnerReferences: owners,
		},
		Spec: kube.KusoServiceSpec{
			Project:     project,
			DisplayName: displayName,
			Repo:        &kube.KusoRepoRef{URL: repoURL, DefaultBranch: repoBranch, Path: repoPath, Provider: repoProvider},
			Runtime:     req.Runtime,
			Dockerfile:  req.Dockerfile,
			WatchPaths:  createWatchPaths,
			Command:     req.Command,
			// FromService: only meaningful for runtime=worker, where
			// the worker reuses a sibling's built image. The build
			// poller's promoteToFromServiceConsumers walks this field
			// on every successful build to propagate the new image
			// tag. Set blindly here; the create validator above is
			// responsible for catching combinations that don't make
			// sense (e.g. fromService set with runtime=dockerfile).
			FromService:          req.FromService,
			Port:                 req.Port,
			Domains:              convertDomains(req.Domains),
			EnvVars:              convertEnvVars(req.EnvVars),
			Scale:                scale,
			Sleep:                sleep,
			Static:               newServiceStaticSpec(req.Runtime, req.Static),
			Buildpacks:           toBuildpacksSpec(req.Buildpacks),
			Image:                imgSpec,
			Release:              releaseSpec,
			SnapshotBeforeDeploy: snapshotBeforeDeploy,
			Healthcheck:          healthcheck,
			StopGraceSeconds:     req.StopGraceSeconds,
			Files:                files,
			BuildArgs:            req.BuildArgs,
			PublicEnv:            req.PublicEnv,
			SecurityContext:      req.SecurityContext,
			Resources:            resources,
			Internal:             req.Internal,
			PrivateEgress:        req.PrivateEgress,
			PlatformAPIEgress:    req.PlatformAPIEgress,
			WaitForCI:            req.WaitForCI,
			StrictBuildSecrets:   req.StrictBuildSecrets == nil || *req.StrictBuildSecrets,
			Placement:            req.Placement,
			Volumes:              createVolumes,
			Uptime:               createUptime,
			Verify:               createVerify,
			RequestLimits:        createRequestLimits,
			// New services only: existing ones keep their probes (and
			// pods) until they opt in through PatchService.
			TCPLiveness: req.Runtime != "worker",
		},
	}
	if req.GitHub != nil && req.GitHub.InstallationID > 0 {
		svc.Spec.Github = &kube.KusoServiceGithubSpec{InstallationID: req.GitHub.InstallationID}
	}
	if req.SubscribedAddons != nil {
		svc.Spec.SubscribedAddons = cleanAddonNames(*req.SubscribedAddons)
	} else {
		// A list from the start, of what the service mounts now. Left unset
		// it would also take every addon added later, until the next leader
		// start froze the list (MigrateLegacySubscribedAddons).
		auto, err := s.seedConnSecrets(ctx, project, nil)
		if err != nil {
			return nil, err
		}
		svc.Spec.SubscribedAddons = shortConnNames(project, auto)
	}
	if req.Previews != nil {
		svc.Spec.Previews = applyPreviews(nil, req.Previews)
	}
	if err := validateDependencyUpdates(req.DependencyUpdates); err != nil {
		return nil, err
	}
	if req.DependencyUpdates != nil {
		svc.Spec.DependencyUpdates = applyDependencyUpdates(nil, req.DependencyUpdates)
	}
	// Seed the subscription with every key the shared secrets carry now —
	// the per-key equivalent of the old mount-all, minus the instance-addon
	// admin DSN. A nil list meant the env blanket-mounted kuso-instance-shared
	// (admin DSN included) until the next boot migration.
	if req.SharedEnvKeys != nil {
		svc.Spec.SharedEnvKeys = cleanAddonNames(*req.SharedEnvKeys)
	} else if s.Kube.Clientset != nil {
		keys, kerr := s.collectAvailableSharedKeys(ctx, ns, project)
		if kerr != nil {
			return nil, fmt.Errorf("list shared keys: %w", kerr)
		}
		svc.Spec.SharedEnvKeys = keys
	}
	if storeToken {
		svc.Spec.Repo.TokenSecret = repoTokenSecretName(project, req.Name)
	}
	if checkOnly {
		return svc, nil
	}
	// The CR first: it is what makes the name this call's, and with it every
	// Secret below.
	markCreating(svc, secretValues)
	created, err := s.Kube.CreateKusoService(ctx, ns, svc)
	if err != nil {
		if apierrors.IsAlreadyExists(err) {
			return nil, fmt.Errorf("%w: service %s/%s already exists", ErrConflict, project, req.Name)
		}
		return nil, fmt.Errorf("create service: %w", err)
	}
	// Best effort: the marker lets the repair loop remove what is left.
	stored := 0
	undo := func() {
		keys := make([]string, stored)
		for i := range keys {
			keys[i] = secretValues[i].Name
		}
		if err := s.undoCreate(ctx, ns, project, req.Name, keys); err != nil {
			slog.WarnContext(ctx, "create service: could not undo a failed create", "service", fqn, "err", err)
		}
	}
	if storeToken {
		if _, err := s.storeRepoToken(ctx, project, req.Name, repoLogin); err != nil {
			undo()
			return nil, err
		}
	}
	// Secret-stored create values land before the production env exists,
	// so its first pod already reads them (the env mounts <svc>-secrets).
	var rolls []kube.SecretRoll
	for _, v := range secretValues {
		roll, err := s.upsertManagedSecretKey(ctx, ns, project, req.Name, v.Name, v.Value, plainUnlessCredential(v.Name, v.Value))
		if err != nil {
			undo()
			return nil, fmt.Errorf("store variables: %w", err)
		}
		rolls = append(rolls, roll)
		stored++
	}
	if len(rolls) > 0 {
		s.settleSecretRolls(ctx, ns, project, req.Name, rolls...)
	}

	// Auto-create production env. Image is left blank — first build
	// (Phase 5 webhook flow) populates it. envFromSecrets stays empty
	// until Phase 5 addons land.
	defaultBranch := "main"
	if proj.Spec.DefaultRepo != nil && proj.Spec.DefaultRepo.DefaultBranch != "" {
		defaultBranch = proj.Spec.DefaultRepo.DefaultBranch
	}
	if repoBranch != "" {
		defaultBranch = repoBranch
	}
	port := req.Port
	if port == 0 {
		port = 8080
	}
	envFromSecrets, prodEnvVars, err := s.newServiceMounts(ctx, ns, project, req.Name, created)
	if err != nil {
		undo()
		return nil, err
	}
	// Workers have no HTTP surface — the env chart drops the
	// Service+Ingress for runtime=worker. Stamping a Host anyway
	// produces a dangling KusoEnvironment.spec.host that some chart
	// paths still emit ingresses + certs for; cert-manager then tries
	// to mint LE certs for a hostname nothing answers on. Leave
	// Host/TLSHosts empty for workers; computed for every other runtime.
	envHost := defaultHost(req.Name, project, proj.Spec.BaseDomain)
	envAdditionalHosts := domainHosts(created.Spec.Domains)
	envTLSHosts := computeTLSHosts(envHost, envAdditionalHosts)
	envWildcardDomains := wildcardDomainsOf(created.Spec.Domains)
	envDomainRoutes := domainRoutesOf(created.Spec.Domains)
	if created.Spec.Runtime == "worker" {
		envHost = ""
		envAdditionalHosts = nil
		envTLSHosts = nil
		envWildcardDomains = nil
		envDomainRoutes = nil
	}
	// Pre-build holding state: a build-based service is born with no image
	// (the build pipeline patches spec.image on the first successful build).
	// If we stamp replicaCount>=1 now, the chart renders image ":latest",
	// the kubelet rejects it (InvalidImageName), and the Deployment
	// crash-loops a placeholder pod that the dashboard paints red —
	// indistinguishable from a real failure on every first deploy. Hold
	// replicas at 0 until an image lands so the env sits in a clean
	// "awaiting first build" state; promoteImage bumps it back to the
	// service's min on the first promote. runtime=image services carry a
	// real image from the start, so they skip the hold.
	// A fromService worker starts on the image its sibling runs in production,
	// if there is one yet; the sibling's next build may be weeks away.
	sibling, err := s.siblingImage(ctx, ns, project, created.Spec.FromService)
	if err != nil {
		undo()
		return nil, err
	}
	initialReplicas := scale.MinValue()
	if created.Spec.Image == nil && sibling == nil {
		initialReplicas = 0
	}
	// Withhold the image when a release hook must run first (runtime=image
	// only — built runtimes start imageless and the build poller promotes
	// after release). The imagerelease watcher runs the migration Job and
	// promotes pendingImage→image on success. Preview envs are excluded
	// (their migrations are owned by the seed path).
	var envImage, envPendingImage *kube.KusoImage
	if created.Spec.Image != nil &&
		created.Spec.Release != nil && len(created.Spec.Release.Command) > 0 &&
		created.Spec.RegistryImage() {
		envPendingImage = created.Spec.Image
	} else {
		envImage = created.Spec.Image
	}
	env := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name: productionEnvName(project, req.Name),
			Labels: map[string]string{
				labelProject: project,
				labelService: req.Name,
				labelEnv:     "production",
			},
			OwnerReferences: []metav1.OwnerReference{kube.OwnerRefForService(created)},
		},
		Spec: kube.KusoEnvironmentSpec{
			Project:          project,
			Service:          fqn,
			Kind:             "production",
			Branch:           defaultBranch,
			Port:             port,
			ReplicaCount:     intPtr(initialReplicas),
			Autoscaling:      autoscalingFromScale(scale),
			SpreadPolicy:     s.resolveSpreadPolicy(ctx),
			Host:             envHost,
			AdditionalHosts:  envAdditionalHosts,
			TLSHosts:         envTLSHosts,
			WildcardDomains:  envWildcardDomains,
			DomainRoutes:     envDomainRoutes,
			TLSEnabled:       true,
			ClusterIssuer:    "letsencrypt-prod",
			IngressClassName: "traefik",
			EnvFromSecrets:   envFromSecrets,
			// Per-service env vars are stamped onto the env CR
			// directly because the kusoenvironment chart reads only
			// .Values.envVars (no merge from KusoService at reconcile
			// time, contrary to a stale comment in values.yaml). Any
			// later SetEnv / PatchService call propagates updates via
			// propagateChangedToEnvs to keep them in lockstep.
			EnvVars:          prodEnvVars,
			SharedEnvKeys:    created.Spec.SharedEnvKeys,
			SubscribedAddons: created.Spec.SubscribedAddons,
			// Effective placement: service overrides project. Both
			// nil = schedule anywhere (chart leaves nodeSelector
			// blank, no affinity).
			Placement: ResolvePlacement(proj.Spec.Placement, created.Spec.Placement),
			// runtime=image: skip the build pipeline entirely. The
			// chart sees a populated env.spec.image at first reconcile
			// and pulls it directly. Build poller filters services by
			// runtime and ignores "image".
			Image:        envImage,
			PendingImage: envPendingImage,
			// Stopped / Sleep / Volumes were absent from this literal
			// while the AddEnvironment and env-group literals both
			// carried them. Sleep in particular is computed above and
			// stamped onto the SERVICE spec but never reached the env CR,
			// so a service created with sleep.enabled would miss the
			// activator ingress route until the first propagation healed
			// it. Keep all three in lockstep with the sibling literals —
			// see TestEnvLiteralsShareServiceDerivedFields.
			Stopped: created.Spec.Stopped,
			Sleep:   envSleepFrom(created.Spec.Sleep),
			Volumes: created.Spec.Volumes,
		},
	}
	env.Spec.InheritService(&proj.Spec, &created.Spec)
	if env.Spec.Files, err = s.envFiles(ctx, ns, project, req.Name, created.Spec.Files, env); err != nil {
		undo()
		return nil, err
	}
	if sibling != nil {
		build := sibling.Annotations[kube.AnnPromotedBuild]
		if created.Spec.Release != nil && len(created.Spec.Release.Command) > 0 {
			kube.SetPendingImage(env, sibling.Spec.Image, build, time.Now())
		} else {
			env.Spec.Image = sibling.Spec.Image
			if build != "" {
				setAnn(env, kube.AnnPromotedBuild, build)
			}
			// Dated with the sibling's own deploy, so any newer one of it
			// still moves the worker.
			at, terr := time.Parse(time.RFC3339Nano, sibling.Annotations[kube.AnnPromotedAt])
			if terr != nil {
				at = sibling.CreationTimestamp.Time
			}
			kube.StampPromotedAt(env, at)
		}
	} else if envPendingImage != nil {
		kube.SetPendingImage(env, envPendingImage, "", time.Now())
	} else if envImage != nil && created.Spec.RegistryImage() {
		kube.StampPromotedAt(env, time.Now())
	}
	if _, err := s.createEnvWithHost(ctx, ns, project, env, s.checkHostsFree, s.Kube.CreateKusoEnvironment); err != nil {
		undo()
		return nil, fmt.Errorf("create production env: %w", err)
	}
	s.doneCreating(ctx, ns, fqn)
	delete(created.Annotations, annCreating)
	s.levelNewEnv(ctx, ns, project, req.Name, env, created.Spec, nil)
	// An image service's first tag is the oldest release it can roll back
	// to, so it gets a replayable revision like every later tag change.
	if created.Spec.RegistryImage() && created.Spec.Image != nil && s.RecordRevision != nil {
		patch := PatchServiceRequest{Image: &ServiceImageSpec{
			Repository: created.Spec.Image.Repository,
			Tag:        created.Spec.Image.Tag,
		}}
		if snap, err := json.Marshal(map[string]any{"patch": patch}); err == nil {
			s.RecordRevision(ctx, project, "service", req.Name, "create", snap)
		}
	}
	return created, nil
}

// siblingImage is the production env of the service a worker takes its image
// from, nil when that one has not been deployed yet.
func (s *Service) siblingImage(ctx context.Context, ns, project, fromService string) (*kube.KusoEnvironment, error) {
	if fromService == "" {
		return nil, nil
	}
	env, err := s.Kube.HomeEnvOf(ctx, ns, project, kube.ServiceFQN(project, fromService))
	if kube.IsNotFoundOrNotOwned(err) || errors.Is(err, kube.ErrEnvNotFound) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read what %s runs: %w", fromService, err)
	}
	if env.Spec.Image == nil || env.Spec.Image.Tag == "" {
		return nil, nil
	}
	return env, nil
}

func newServiceVolumes(volumes []VolumePatch) ([]kube.KusoVolume, error) {
	createVolumes := make([]kube.KusoVolume, 0, len(volumes))
	for _, v := range volumes {
		mode, err := normalizeAccessMode(v.AccessMode)
		if err != nil {
			return nil, err
		}
		bk := v.Backup.Normalized()
		if err := checkVolumeBackupAllowed(&kube.KusoService{}, v, bk); err != nil {
			return nil, err
		}
		createVolumes = append(createVolumes, kube.KusoVolume{
			Name: v.Name, MountPath: v.MountPath, SizeGi: v.SizeGi, StorageClass: v.StorageClass, AccessMode: mode,
			Backup: bk,
		})
	}
	if len(createVolumes) == 0 {
		createVolumes = nil
	}
	return createVolumes, nil
}

func newServiceScale(req CreateServiceRequest, createVolumes []kube.KusoVolume) (*kube.KusoScaleSpec, error) {
	scale := &kube.KusoScaleSpec{Max: 5, TargetCPU: 70}
	scale.SetMin(1)
	if req.Scale != nil {
		if req.Scale.Min != nil {
			if *req.Scale.Min < 0 {
				return nil, fmt.Errorf("%w: scale.min must be >= 0", ErrInvalid)
			}
			scale.SetMin(*req.Scale.Min)
		}
		if req.Scale.Max > 0 {
			scale.Max = req.Scale.Max
			if scale.MinValue() > scale.Max {
				return nil, fmt.Errorf("%w: scale.min (%d) must not exceed scale.max (%d)", ErrInvalid, scale.MinValue(), scale.Max)
			}
		} else if scale.MinValue() > scale.Max {
			scale.Max = scale.MinValue()
		}
		if err := validateTargetCPU(req.Scale.TargetCPU); err != nil {
			return nil, err
		}
		if req.Scale.TargetCPU > 0 {
			scale.TargetCPU = req.Scale.TargetCPU
		}
		if err := validateScaleSpeed(req.Scale.ScaleUpStabilizationSeconds, req.Scale.ScaleUpPods, req.Scale.ScaleUpPercent, req.Scale.ScaleDownStabilizationSeconds); err != nil {
			return nil, err
		}
		scale.ScaleUpStabilizationSeconds = req.Scale.ScaleUpStabilizationSeconds
		scale.ScaleUpPods = req.Scale.ScaleUpPods
		scale.ScaleUpPercent = req.Scale.ScaleUpPercent
		scale.ScaleDownStabilizationSeconds = req.Scale.ScaleDownStabilizationSeconds
	}
	// The default autoscale ceiling would put a second pod on a
	// single-writer volume; with one, the default is a single replica.
	if SingleWriterVolume(createVolumes) != "" && (req.Scale == nil || req.Scale.Max == 0) {
		scale.Max = scale.MinValue()
	}
	if err := ValidateVolumeScale(createVolumes, scale); err != nil {
		return nil, err
	}
	return scale, nil
}

func (s *Service) newServiceImage(ctx context.Context, project string, req CreateServiceRequest) (*kube.KusoImage, error) {
	if req.Image == nil || strings.TrimSpace(req.Image.Repository) == "" {
		return nil, fmt.Errorf("%w: runtime=image requires image.repository", ErrInvalid)
	}
	tag := strings.TrimSpace(req.Image.Tag)
	if tag == "" {
		tag = "latest"
	}
	imgSpec := &kube.KusoImage{
		Repository: strings.TrimSpace(req.Image.Repository),
		Tag:        tag,
	}
	if req.Image.PullSecret != nil && strings.TrimSpace(*req.Image.PullSecret) != "" {
		name, err := s.resolvePullSecret(ctx, project, *req.Image.PullSecret)
		if err != nil {
			return nil, err
		}
		imgSpec.PullSecret = name
	}
	if err := s.setImageArchs(ctx, project, imgSpec, nil); err != nil {
		return nil, err
	}
	return imgSpec, nil
}

// newServiceResources returns the resources to create req with.
// Without requests the scheduler packs pods blind and an idle app can
// grow unbounded, so a service created without resources gets the
// instance default pod size. A lookup failure must not block the
// create; the service just starts unsized, as before.
func (s *Service) newServiceResources(ctx context.Context, project string, req CreateServiceRequest) (map[string]any, error) {
	var resources map[string]any
	sized := false
	if req.Resources == nil && req.Size != "" && s.PodSizeResources != nil {
		res, ok, err := s.PodSizeResources(ctx, req.Size)
		switch {
		case err != nil:
			slog.WarnContext(ctx, "add service: pod size lookup failed; using default",
				"project", project, "service", req.Name, "size", req.Size, "err", err)
		case !ok:
			slog.WarnContext(ctx, "add service: unknown pod size; using default",
				"project", project, "service", req.Name, "size", req.Size)
		default:
			resources, sized = res, true
		}
	}
	switch {
	case sized:
	case req.Resources != nil:
		if len(*req.Resources) > 0 {
			resources = *req.Resources
		}
	case s.DefaultPodResources != nil:
		if def, err := s.DefaultPodResources(ctx); err == nil {
			resources = def
		} else {
			slog.WarnContext(ctx, "add service: default pod size lookup failed; creating without resources",
				"project", project, "service", req.Name, "err", err)
		}
	}
	return resources, nil
}

// newServiceMounts returns the Secrets and variables the first production env
// of created starts with.
func (s *Service) newServiceMounts(ctx context.Context, ns, project, service string, created *kube.KusoService) ([]string, []kube.KusoEnvVar, error) {
	// Pre-populate envFromSecrets with whatever addon conn-secrets the
	// project already has. Without this, a service added AFTER an addon
	// boots without the addon's env vars (DATABASE_URL etc.) and the
	// app crashloops with "DATABASE_URL not set". The addons package
	// also fans out attach to envs on its own when an addon is added,
	// but that path runs on the OPPOSITE order (addon before service).
	envFromSecrets, err := s.seedConnSecrets(ctx, project, created.Spec.SubscribedAddons)
	if err != nil {
		return nil, nil, err
	}
	// Always include the project's shared secret. The Secret may not
	// exist yet — the env helm chart marks the entry optional:true so
	// the pod boots cleanly even when no shared secret has been set.
	envFromSecrets = append(envFromSecrets, kube.SharedSecretNames(project)...)
	// And the managed <project>-<service>-secrets Secret, where the
	// unified env write stores plain values. Also optional:true-safe to
	// mount before it exists; without this seed, literals written before
	// any attach-triggering write never reached the pod (orchid bug).
	envFromSecrets = append(envFromSecrets, kube.ServiceSecretName(project, service))
	// Apply subscription filters at create time (B2.1+B3.1 from the
	// v0.17.0 audit). Pre-v0.17.1 the production env was created with
	// every addon-conn + both shared secrets blanket-mounted, and the
	// subscription guarantee only kicked in on the next save. New
	// services were silently over-subscribed until then.
	if created.Spec.SubscribedAddons != nil {
		projectAddons, err := s.listProjectAddonConnSecrets(ctx, project)
		if err != nil {
			return nil, nil, err
		}
		envFromSecrets = filterEnvFromForSubscription(envFromSecrets, created.Spec.SubscribedAddons, projectAddons, project)
	}
	prodEnvVars := created.Spec.EnvVars
	if created.Spec.SharedEnvKeys != nil {
		merged, prunedFrom, err := s.resolveSharedEnvKeysForEnv(
			ctx, ns, project,
			created.Spec.SharedEnvKeys,
			created.Spec.EnvVars,
			nil,
			envFromSecrets,
			nil, // brand-new env: no deliberate per-env overrides yet
		)
		if err == nil {
			prodEnvVars = merged
			envFromSecrets = prunedFrom
		} else {
			// Fail closed: a blanket shared mount would hand the pod every
			// shared key, the instance-addon admin DSN included. The next
			// env-var save re-resolves the per-key refs.
			slog.WarnContext(ctx, "add service: resolve sharedEnvKeys failed; shared vars not mounted",
				"project", project, "service", service, "err", err)
			envFromSecrets = pruneSharedSecretsFromEnvFrom(project, envFromSecrets)
		}
	}
	return envFromSecrets, prodEnvVars, nil
}

// envNameRE matches a kube-friendly env short name. Same rules
// users get on Group/User/etc names elsewhere in the API.
var envNameRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$`)

// serviceNameRE constrains the user-typed service short name to the
// same kube-friendly shape: lowercase alpha-numeric + dash, ≤32
// chars, must start + end with an alpha-numeric. The full CR name
// is "<project>-<service>" so we leave room for a project prefix
// without busting kube's 253-char limit.
var serviceNameRE = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,30}[a-z0-9])?$`)

// displayNameRE constrains the free-form service display name. We
// allow letters/digits/spaces/hyphens — enough for "Todo API" or
// "Auth-Service v2" — but reject the wild west (slashes, colons,
// emojis, control chars) so the canvas + page titles don't have to
// defend against weird inputs at every render. ≤60 chars keeps the
// canvas label legible; longer names truncate at render anyway.
var displayNameRE = regexp.MustCompile(`^[A-Za-z0-9 \-]{1,60}$`)

// SlugifyServiceName turns a free-form display name into a kube-safe
// slug. Lowercases, replaces runs of separators (space/_/. /-) with
// a single dash, drops non-alphanumeric characters, trims leading +
// trailing dashes, caps at 30 chars (room for the "<project>-" CR
// prefix). Returns "" when the input has no alphanumerics — callers
// reject that with a clear error rather than letting kube fail on an
// empty Name.
func SlugifyServiceName(in string) string {
	out := slugify(in)
	if len(out) > maxServiceSlug {
		out = strings.TrimRight(out[:maxServiceSlug], "-")
	}
	return out
}

const maxServiceSlug = 30

// CheckServiceName is the rule for a service's short name, wherever one is
// chosen: at create and at rename.
func CheckServiceName(name string) error {
	if len(name) > maxServiceSlug {
		return fmt.Errorf("%w: service name %q is %d characters, the most is %d; pick a shorter name (the display name can stay long)", ErrInvalid, name, len(name), maxServiceSlug)
	}
	if !serviceNameRE.MatchString(name) {
		return fmt.Errorf("%w: service name %q must be lowercase letters, digits and dashes, starting and ending with a letter or digit", ErrInvalid, name)
	}
	// A service named "new" would collide with the
	// /projects/<p>/services/new create page, and the other segments are
	// stripped by the SPA's pathname-based param extraction.
	if reservedRouteNames[name] {
		return fmt.Errorf("%w: %q is reserved — it collides with a web route segment (new, projects, services, addons, envs, logs, settings, invite)", ErrInvalid, name)
	}
	return nil
}

// slugify is SlugifyServiceName without the cap.
func slugify(in string) string {
	in = strings.ToLower(strings.TrimSpace(in))
	var b strings.Builder
	prevDash := true // treat start as a dash so a leading separator is suppressed
	for _, r := range in {
		switch {
		case (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9'):
			b.WriteRune(r)
			prevDash = false
		case r == '-' || r == ' ' || r == '_' || r == '.':
			if !prevDash {
				b.WriteByte('-')
				prevDash = true
			}
		default:
			// drop anything else (diacritics, punctuation, emojis)
		}
	}
	return strings.TrimRight(b.String(), "-")
}

// envNameRE_pod is the POSIX env-var name rule the kubelet actually
// enforces when it materializes pod env. Names that don't match are
// silently dropped from the pod, so we refuse them up-front.
var envNameRE_pod = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func envNameValid(name string) bool { return envNameRE_pod.MatchString(name) }

// reservedEnvNames are env-var names the kuso runtime owns.
//
// PORT is the canonical footgun. The runtime container port comes
// from KusoService.spec.port — the chart wires that into the kube
// Service's targetPort + the Deployment's containerPort. If a user
// also sets PORT=<something else> via env vars (e.g. by accidentally
// connecting an addon's POSTGRES_PORT to a variable named PORT in
// the canvas), the app boots listening on the addon port, the kube
// Service forwards traffic to the configured port, and every
// request 502s. We hit this on the v0.7.49 demo: PORT got set to
// 5432 from a postgres conn-secret reference and the API silently
// listened on the database port.
//
// HOSTNAME is set by the kubelet to the pod name; user override is
// always wrong (breaks distributed tracing, in-cluster service
// discovery, etc).
//
// KUBERNETES_* are reserved by the kubelet for the in-cluster
// service-account ambient env. Overriding them breaks API access
// from the pod.
var reservedEnvNames = map[string]string{
	"PORT":     "kuso owns the pod's HTTP port — set it with kuso service set <project> <service> --port N (web: Settings → Networking → Port)",
	"HOSTNAME": "kubelet stamps HOSTNAME from the pod name; overriding breaks service discovery",
}

// envNameReserved reports whether the env-var name conflicts with a
// kuso-managed or kube-managed name. Returns the human-readable
// reason on conflict; empty string when allowed. Names matching
// `KUBERNETES_*` are also rejected (catch-all for the in-cluster
// service-account env).
// splitCreateEnvValues applies SetEnvValue's storage choice to the create
// request's EnvValues: refs and build-time names are appended to EnvVars
// (so they go through the same rewrite and validation), and the values
// bound for the managed Secret are returned.
func splitCreateEnvValues(req *CreateServiceRequest) ([]EnvValue, error) {
	if len(req.EnvValues) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(req.EnvVars)+len(req.EnvValues))
	for _, e := range req.EnvVars {
		seen[e.Name] = true
	}
	build := &kube.KusoService{Spec: kube.KusoServiceSpec{PublicEnv: req.PublicEnv, BuildArgs: req.BuildArgs}}
	var secrets []EnvValue
	for _, v := range req.EnvValues {
		name := strings.TrimSpace(v.Name)
		if !validEnvVarName(name) {
			return nil, fmt.Errorf("%w: env var name %q must match [A-Za-z_][A-Za-z0-9_]*", ErrInvalid, name)
		}
		if reason := envNameReserved(name); reason != "" {
			return nil, fmt.Errorf("%w: %q is reserved — %s", ErrInvalid, name, reason)
		}
		if seen[name] {
			return nil, fmt.Errorf("%w: env var %q is listed twice", ErrInvalid, name)
		}
		seen[name] = true
		if chooseEnvStorage(name, v.Value, build) == StorageSecret {
			secrets = append(secrets, EnvValue{Name: name, Value: v.Value})
		} else {
			req.EnvVars = append(req.EnvVars, EnvVar{Name: name, Value: v.Value})
		}
	}
	return secrets, nil
}

func envNameReserved(name string) string {
	if msg, ok := reservedEnvNames[name]; ok {
		return msg
	}
	if strings.HasPrefix(name, "KUBERNETES_") {
		return "KUBERNETES_* is reserved by the kubelet for in-cluster API access"
	}
	return ""
}

// CreateEnvRequest is the body of POST /api/projects/{p}/services/{s}/envs.
// Used to add a custom environment (e.g. "staging" tracking a branch
// other than the default). Production envs are auto-created with the
// service; preview envs are PR-driven; this is the third case — a
// long-lived branch with its own URL.
type CreateEnvRequest struct {
	Name         string `json:"name"`
	Branch       string `json:"branch"`
	HostOverride string `json:"host,omitempty"`
	// ShareAddons opts the env OUT of per-env addon provisioning: it shares the
	// project's addons with production (the legacy behavior). Default false → the
	// env gets its own DB/redis/s3.
	ShareAddons bool `json:"shareAddons,omitempty"`
	// SeedFrom, when set, seeds the env's new postgres DB from the named source
	// env's database (pg_dump|psql). Empty = the env's DB starts empty.
	SeedFrom string `json:"seedFrom,omitempty"`
	// Addons overrides which stateful addon kinds get a per-env instance.
	// Empty = every stateful kind the project has (postgres, redis, s3).
	Addons []string `json:"addons,omitempty"`
	// S3ReadWrite lets a ShareAddons env write the production buckets.
	// Default: it mounts each shared s3 addon read-only (BLOB-R9).
	S3ReadWrite bool `json:"s3ReadWrite,omitempty"`
}

var previewSuffixRE = regexp.MustCompile(`-pr-[0-9]+$`)

// AddEnvironment creates a custom KusoEnvironment for a service.
func (s *Service) AddEnvironment(ctx context.Context, project, service string, req CreateEnvRequest) (*kube.KusoEnvironment, error) {
	if req.Name == "" {
		return nil, fmt.Errorf("%w: env name required", ErrInvalid)
	}
	// "activator" / "*-activator": the env's own Service would share the
	// shape of the chart's per-env activator ExternalName mirror.
	// "x-pr-1" on service "web" is the CR name of service "web-x"'s PR 1.
	if req.Name == "production" || strings.HasPrefix(req.Name, "pr-") || previewSuffixRE.MatchString(req.Name) ||
		req.Name == "activator" || strings.HasSuffix(req.Name, "-activator") {
		return nil, fmt.Errorf("%w: name %q is reserved", ErrInvalid, req.Name)
	}
	if !envNameRE.MatchString(req.Name) {
		return nil, fmt.Errorf("%w: env name must be lowercase letters/digits/dashes", ErrInvalid)
	}
	ctx, rev := s.beginRevision(ctx)

	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return nil, err
	}
	if err := kube.ServiceWritable(svc); err != nil {
		return nil, err
	}
	if kube.InBin(svc.Annotations) {
		return nil, fmt.Errorf("%w: service %s is in the recycle bin; restore it first (kuso trash restore %s service/%s)", ErrConflict, service, project, service)
	}
	readSpec := svc.Spec
	proj, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}
	if req.Branch, err = newEnvBranch(proj, svc, req.Branch); err != nil {
		return nil, err
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	readConns, err := s.addonConnsLive(ctx, ns, project)
	if err != nil {
		return nil, fmt.Errorf("list addons: %w", err)
	}

	envCRName := fmt.Sprintf("%s-%s-%s", project, service, req.Name)
	if err := kube.ValidateReleaseName(envCRName); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	ctx, done, err := s.lockEnv(ctx, ns, envCRName, "environment create")
	if err != nil {
		return nil, err
	}
	defer done()
	// Runs before any addon provisioning: covers a duplicate env (409, not
	// a 500 from Create) and env "worker" on "api" colliding with service
	// "api-worker" (same CR name, same <name>-secrets).
	if err := s.checkReleaseNameFree(ctx, ns, envCRName); err != nil {
		return nil, err
	}
	// The copy of a renamed service is under another name.
	group, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{labelProject: project, labelEnv: req.Name})
	if err != nil {
		return nil, fmt.Errorf("list environments: %w", err)
	}
	if slices.ContainsFunc(group, func(e kube.KusoEnvironment) bool { return kube.IsGroupEnvOf(&e, svc.Name, req.Name) }) {
		return nil, fmt.Errorf("%w: %s already has environment %s", ErrConflict, service, req.Name)
	}
	host := strings.ToLower(strings.TrimSpace(req.HostOverride))
	if host != "" && !validHostname(host) {
		return nil, fmt.Errorf("%w: %q is not a valid hostname", ErrInvalid, host)
	}
	generated := customEnvHost(service, project, req.Name, proj.Spec.BaseDomain)
	check := s.checkClaimedHostsFree
	if host == "" || host == generated {
		host, check = generated, s.checkHostsFree
	}
	if svc.Spec.Runtime != "worker" {
		if err := check(ctx, project, "", host); err != nil {
			return nil, err
		}
	}
	// Workers have no HTTP surface — strip any computed/override host
	// so we don't ship a dangling KusoEnvironment.spec.host (would
	// trigger LE cert orders for a hostname nothing answers on). The
	// production-env path does the same in AddService.
	if svc.Spec.Runtime == "worker" {
		host = ""
	}

	port := svc.Spec.Port
	if port == 0 {
		port = 8080
	}
	scaleMin := effectiveScaleMin(svc)

	// Same addon-attach as AddService — keep custom envs reachable to
	// project addons from boot. Plus the shared project secret. Then
	// filter by the service's SubscribedAddons (v0.16.23+) so a new
	// env doesn't blanket-mount every addon when the service has
	// opted into a subset. Without this filter, AddEnvironment used
	// to bypass the entire subscription guarantee on day-1 of every
	// staging/qa env (B2.1+B3.1 from the v0.17.0 audit).
	envFromSecrets, err := s.seedConnSecrets(ctx, project, svc.Spec.SubscribedAddons)
	if err != nil {
		return nil, err
	}
	envFromSecrets = append(envFromSecrets, kube.SharedSecretNames(project)...)
	// Managed <project>-<service>-secrets mount — same seed as the
	// AddService production env (optional:true, safe pre-creation).
	envFromSecrets = append(envFromSecrets, kube.ServiceSecretName(project, service))
	projectAddons, err := s.listProjectAddonConnSecrets(ctx, project)
	if err != nil {
		return nil, err
	}
	if svc.Spec.SubscribedAddons != nil {
		envFromSecrets = filterEnvFromForSubscription(envFromSecrets, svc.Spec.SubscribedAddons, projectAddons, project)
	}

	// Per-env addons: by default a named env gets its OWN addons (own DB, redis,
	// s3) so staging/qa never touch production data — the same isolation PR
	// previews already get. --share-addons opts out (keeps the shared project
	// addons assembled above).
	// envCloneByOrigin lets the env-var rescope below rewrite explicit
	// secretKeyRef entries (e.g. DATABASE_URL -> <project>-db-conn) onto
	// this env's clone conns. Captured here so it's visible after the
	// per-env-addon block.
	var envCloneByOrigin map[string]string
	var excludedConns []string
	created := false
	if !req.ShareAddons && s.EnvAddons == nil && s.EnvAddonsFrom == nil {
		// Nothing can be copied here, so every ref to a project addon would
		// read production's.
		leaked, err := s.unclonedAddonRefs(ctx, project, svc.Spec.EnvVars, nil)
		if err != nil {
			return nil, err
		}
		if len(leaked) > 0 {
			return nil, fmt.Errorf("%w: %s would still point at production addons that env %q can't get its own copy of here (%s); pass --share-addons to share them deliberately",
				ErrInvalid, service, req.Name, strings.Join(leaked, ", "))
		}
	}
	if !req.ShareAddons && (s.EnvAddons != nil || s.EnvAddonsFrom != nil) {
		// Resolve the seed source's postgres conn-secret if --seed-from was given.
		var seedAll bool
		if req.SeedFrom != "" {
			if _, ok := s.postgresConnForEnv(ctx, project, req.SeedFrom); !ok {
				return nil, fmt.Errorf("%w: --seed-from %q: no postgres database found for that env", ErrInvalid, req.SeedFrom)
			}
			seedAll = true
		}
		// Default kinds = every stateful kind the project has; an explicit --addons list overrides.
		kinds := req.Addons
		if len(kinds) == 0 {
			kinds = s.statefulAddonKinds(ctx, project)
		}
		// Refuse before provisioning anything: an explicit ref the rescope
		// below can't redirect wins over envFrom, so the env would run (and
		// migrate) against the production datastore.
		leaked, err := s.unclonedAddonRefs(ctx, project, svc.Spec.EnvVars, kinds)
		if err != nil {
			return nil, err
		}
		if len(leaked) > 0 {
			return nil, fmt.Errorf("%w: %s would still point at production addons that env %q does not get its own copy of (%s); pass --share-addons to share them deliberately, or reference an addon kuso can clone",
				ErrInvalid, service, req.Name, strings.Join(leaked, ", "))
		}
		before, err := s.envScopeClones(ctx, ns, project, req.Name)
		if err != nil {
			return nil, fmt.Errorf("list addons of env %s: %w", req.Name, err)
		}
		if len(before) == 0 {
			defer func() {
				if !created {
					s.undoEnvClones(ctx, ns, project, req.Name)
				}
			}()
		}
		var clones []string
		var cloneByOrigin map[string]string
		if s.EnvAddonsFrom != nil {
			clones, cloneByOrigin, err = s.EnvAddonsFrom(ctx, project, req.Name, kinds, seedAll, req.SeedFrom)
		} else {
			clones, cloneByOrigin, err = s.EnvAddons(ctx, project, req.Name, kinds, seedAll)
		}
		if err != nil {
			return nil, fmt.Errorf("provision env addons: %w", err)
		}
		// Drop the PROJECT addon conn-secrets from envFromSecrets (keep shared /
		// instance / per-service / foo-conn secrets), then append the clones so the
		// env's DATABASE_URL/REDIS_URL/etc. resolve to its OWN addons. Every
		// stateful addon gets a clone, but only clones of subscribed sources
		// are mounted — the subscription filter above never saw them.
		envFromSecrets = dropProjectAddonConns(envFromSecrets, projectAddons)
		envFromSecrets = append(envFromSecrets, subscribedClones(clones, cloneByOrigin, svc.Spec.SubscribedAddons, project)...)
		// Rescope only refs to conns this env stopped mounting (the project
		// addon conns dropped above), keyed by EnvAddons' authoritative
		// source→clone pairing: a renamed or replaced source defeats
		// deriving the clone from the name.
		dropped := make(map[string]bool, len(projectAddons))
		for _, c := range projectAddons {
			dropped[c] = true
		}
		envCloneByOrigin = make(map[string]string, len(cloneByOrigin))
		for src, clone := range cloneByOrigin {
			if dropped[src] {
				envCloneByOrigin[src] = clone
			}
		}
		for _, c := range projectAddons {
			if _, cloned := cloneByOrigin[c]; !cloned {
				excludedConns = append(excludedConns, c)
			}
		}
	}

	// Re-scope service-ref literals to THIS env before adopting them.
	// svc.Spec.EnvVars carries production-scoped resolved values (e.g.
	// API_URL=http://<svc>-production.<ns>.svc...), set at SetEnv time
	// against the production env. Without rescoping, a new staging env
	// would inherit the PRODUCTION service URL and its SSR calls would
	// hit the production sibling. Mirror propagate.go's rescope so a
	// staging env's API_URL targets <svc>-staging instead. (production
	// is a no-op in rescopeServiceRefLiterals.)
	siblings, err := s.scopeSiblingEnvs(ctx, ns, project, req.Name)
	if err != nil {
		return nil, err
	}
	scopedSvcEnvVars := rescopeServiceRefLiterals(svc.Spec.EnvVars, ns, req.Name, siblings)
	if serviceGroup(svc) == "production" {
		hosts, err := s.namedEnvPublicHosts(ctx, ns, project, req.Name, svc.Name, host)
		if err != nil {
			return nil, err
		}
		scopedSvcEnvVars = rescopePublicHosts(scopedSvcEnvVars, hosts)
	}
	s.warnMissingServiceRefTargets(ctx, ns, project, envCRName, scopedSvcEnvVars)
	// Re-scope explicit addon secretKeyRef env-vars (e.g. DATABASE_URL ->
	// <project>-db-conn) onto this env's clone conns. An explicit env entry
	// wins over envFromSecrets on key collision, so without this a staging
	// env's DATABASE_URL would still resolve to the PRODUCTION database even
	// though envFromSecrets was correctly swapped above.
	scopedSvcEnvVars = rescopeAddonConnRefsByOrigin(scopedSvcEnvVars, envCloneByOrigin)
	// A shared env reads production buckets through the read-only user.
	var s3ReadOnly bool
	if req.ShareAddons && !req.S3ReadWrite {
		all, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project})
		if err != nil {
			return nil, fmt.Errorf("list addons: %w", err)
		}
		if swaps := addons.ReadOnlyS3Swaps(all); len(swaps) > 0 {
			s3ReadOnly = true
			envFromSecrets = addons.SwapToReadOnlyS3(envFromSecrets, swaps, nil)
			scopedSvcEnvVars = rescopeAddonConnRefsByOrigin(scopedSvcEnvVars, swaps)
		}
	}
	// Same treatment for inline envVars: expand the subscription into
	// explicit valueFrom entries + drop shared-secret names from
	// envFromSecrets so per-key gating actually works at create
	// time, not just on the next propagation save.
	mergedEnvVars := scopedSvcEnvVars
	if svc.Spec.SharedEnvKeys == nil {
		seeded, serr := s.seedSharedEnvKeys(ctx, ns, project, svc)
		if serr != nil {
			return nil, fmt.Errorf("seed sharedEnvKeys: %w", serr)
		}
		svc = seeded
	}
	if svc.Spec.SharedEnvKeys != nil {
		merged, prunedFrom, err := s.resolveSharedEnvKeysForEnv(
			ctx, ns, project,
			svc.Spec.SharedEnvKeys,
			scopedSvcEnvVars,
			nil, // no existing env entries to preserve — this is create
			envFromSecrets,
			nil, // brand-new env: no deliberate per-env overrides yet
		)
		if err != nil {
			return nil, fmt.Errorf("resolve sharedEnvKeys: %w", err)
		}
		mergedEnvVars = merged
		envFromSecrets = prunedFrom
	}

	// runtime=image services carry a real image from the service spec —
	// a custom env must be born with it (built runtimes start imageless
	// and the build poller promotes on the first build). Withhold the
	// image behind PendingImage when a release hook must run first, exactly
	// like the production-env path in AddService, so an un-migrated image
	// never serves. Dropped pre-fix: a custom env of a runtime=image
	// service came up imageless (0 replicas, "awaiting first build" that
	// never comes) because Image was never copied off the service.
	var envImage, envPendingImage *kube.KusoImage
	if svc.Spec.Image != nil &&
		svc.Spec.Release != nil && len(svc.Spec.Release.Command) > 0 &&
		svc.Spec.RegistryImage() {
		envPendingImage = svc.Spec.Image
	} else if svc.Spec.RegistryImage() {
		envImage = svc.Spec.Image
	}

	if prod, err := s.Kube.GetKusoEnvironment(ctx, ns, productionEnvName(project, service)); err == nil {
		envFromSecrets = orderLikeProduction(prod, envFromSecrets, envCloneByOrigin)
	}
	envFromSecrets = kube.CloneConnsLast(envFromSecrets, req.Name, kube.ServiceSecretName(project, service))
	env := &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{
			Name: envCRName,
			Labels: map[string]string{
				labelProject: project,
				labelService: service,
				labelEnv:     req.Name,
			},
			OwnerReferences: []metav1.OwnerReference{kube.OwnerRefForService(svc)},
		},
		Spec: kube.KusoEnvironmentSpec{
			Project: project,
			Service: svc.Name,
			// User-created envs (staging, qa, demo) carry Kind="custom".
			// "production" is reserved for the auto-created env in
			// CreateService; "preview" for PR-driven ephemerals. The
			// dashboard's env-switcher filters by this field, so
			// setting it to "production" here would route a staging
			// env into the production tab (and switching the URL to
			// ?env=staging would render an empty project view because
			// the switcher's filter then matches zero envs).
			Kind:         "custom",
			Branch:       req.Branch,
			Port:         port,
			ReplicaCount: intPtr(scaleMin),
			Autoscaling:  autoscalingFromScale(svc.Spec.Scale),
			SpreadPolicy: s.resolveSpreadPolicy(ctx),
			Host:         host,
			// Custom envs (staging, qa, client-demo) get ONLY their
			// own host — never the service-level custom domains.
			// Those domains belong to production; copying them onto
			// staging causes two harms:
			//   1. Host collision: a request to gadgets.example could land
			//      on the staging Deployment if its Ingress is
			//      reconciled after production's. Routing becomes
			//      non-deterministic.
			//   2. cert-manager issues an extra-cert for each shared
			//      host on each env; staging then races production
			//      for the same Let's Encrypt cert, hitting rate
			//      limits without giving the user anything.
			//
			// Users who want a staging-specific extra domain
			// (staging.example.com mirrored at qa.example.com) can
			// add it via `kuso domains add` after env creation —
			// that's an explicit opt-in, not silent inheritance.
			AdditionalHosts:  nil,
			TLSHosts:         computeTLSHosts(host, nil),
			Stopped:          svc.Spec.Stopped,
			Sleep:            envSleepFrom(svc.Spec.Sleep),
			TLSEnabled:       true,
			ClusterIssuer:    "letsencrypt-prod",
			IngressClassName: "traefik",
			EnvFromSecrets:   envFromSecrets,
			EnvVars:          mergedEnvVars,
			SharedEnvKeys:    svc.Spec.SharedEnvKeys,
			SubscribedAddons: svc.Spec.SubscribedAddons,
			Placement:        ResolvePlacement(proj.Spec.Placement, svc.Spec.Placement),
			Volumes:          kube.VolumesForEnv(svc.Spec.Volumes, false),
			// runtime=image carries a real image; withheld behind
			// PendingImage when a release hook must run first (see above).
			Image:        envImage,
			PendingImage: envPendingImage,
		},
	}
	env.Spec.InheritService(&proj.Spec, &svc.Spec)
	if len(excludedConns) > 0 {
		env.Annotations = map[string]string{addons.AnnotationExcludedAddonConns: strings.Join(excludedConns, ",")}
	}
	if !req.ShareAddons {
		if env.Annotations == nil {
			env.Annotations = map[string]string{}
		}
		env.Annotations[addons.AnnotationOwnAddons] = "true"
	}
	if s3ReadOnly {
		if env.Annotations == nil {
			env.Annotations = map[string]string{}
		}
		env.Annotations[addons.AnnotationSharedS3ReadOnly] = "true"
	}
	if env.Spec.Files, err = s.envFiles(ctx, ns, project, service, svc.Spec.Files, env); err != nil {
		return nil, err
	}
	if envPendingImage != nil {
		kube.SetPendingImage(env, envPendingImage, "", time.Now())
	} else if envImage != nil && svc.Spec.RegistryImage() {
		kube.StampPromotedAt(env, time.Now())
	}
	// Copying the addons took a while; somebody may have taken the host since.
	out, err := s.createEnvWithHost(ctx, ns, project, env, check, s.Kube.CreateKusoEnvironment)
	if apierrors.IsAlreadyExists(err) {
		return nil, fmt.Errorf("%w: environment %s already exists", ErrConflict, envCRName)
	}
	if err != nil {
		return nil, fmt.Errorf("create env: %w", err)
	}
	created = true
	s.levelNewEnv(ctx, ns, project, service, out, readSpec, readConns)
	rev.record(ctx, project, "environment", envRevisionName(project, service, req.Name),
		fmt.Sprintf("env %s: create (branch %s)", req.Name, req.Branch),
		revisionSnapshot{Op: revOpEnvCreate, Informational: true, Service: shortServiceName(project, service), Env: req.Name, Branch: req.Branch})
	return out, nil
}

// createEnvWithHost creates env while no other environment can take its host.
func (s *Service) createEnvWithHost(
	ctx context.Context, ns, project string, env *kube.KusoEnvironment,
	check func(ctx context.Context, project, skipEnv string, hosts ...string) error,
	create func(ctx context.Context, ns string, env *kube.KusoEnvironment) (*kube.KusoEnvironment, error),
) (*kube.KusoEnvironment, error) {
	if env.Spec.Host == "" {
		return create(ctx, ns, env)
	}
	ctx, unlock, err := s.lockHosts(ctx, ns, env.Name, env.Spec.Host)
	if err != nil {
		return nil, err
	}
	defer unlock()
	if err := check(ctx, project, "", env.Spec.Host); err != nil {
		return nil, err
	}
	return create(ctx, ns, env)
}

// statefulAddonKinds returns the distinct addon kinds an env can have its own
// copy of (addons.EnvCloneKinds) that the project has, ignoring env-scoped addons (clones). Used
// to default --addons to "every stateful kind the project has" when a per-env env
// is created without an explicit kind list.
func (s *Service) statefulAddonKinds(ctx context.Context, project string) []string {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil
	}
	list, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for i := range list {
		a := &list[i]
		if a.Labels[labelEnv] != "" { // skip clones
			continue
		}
		k := a.Spec.Kind
		if slices.Contains(addons.EnvCloneKinds, k) && !seen[k] {
			seen[k] = true
			out = append(out, k)
		}
	}
	return out
}

// postgresConnForEnv resolves the postgres conn-secret to seed FROM for the named
// source env. For "production" (or empty) that's the project's source postgres
// addon; for a named env it's that env's own clone (<short>-<env>). Returns
// (conn-secret-name, true) when found.
func (s *Service) postgresConnForEnv(ctx context.Context, project, envName string) (string, bool) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return "", false
	}
	list, err := s.Kube.ListKusoAddonsByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return "", false
	}
	wantClone := envName != "" && envName != "production"
	for i := range list {
		a := &list[i]
		if a.Spec.Kind != "postgres" {
			continue
		}
		scoped := a.Labels[labelEnv]
		if wantClone {
			if scoped == envName {
				return addons.ConnSecretName(a.Name), true
			}
		} else if scoped == "" { // project source addon
			return addons.ConnSecretName(a.Name), true
		}
	}
	return "", false
}

// repointFromServiceConsumers rewrites spec.fromService on every worker in
// the project that reused oldName's image.
func (s *Service) repointFromServiceConsumers(ctx context.Context, ns, project, oldName, newName string) error {
	svcs, err := s.Kube.ListKusoServicesByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return fmt.Errorf("rename completed but listing fromService consumers failed: %w", err)
	}
	var errs []error
	for i := range svcs {
		if svcs[i].Spec.FromService != oldName {
			continue
		}
		if _, err := s.Kube.UpdateKusoServiceWithRetry(ctx, ns, svcs[i].Name, func(svc *kube.KusoService) error {
			if svc.Spec.FromService == oldName {
				svc.Spec.FromService = newName
			}
			return nil
		}); err != nil {
			errs = append(errs, fmt.Errorf("rename completed but repointing worker %s at %s failed: %w", svcs[i].Name, newName, err))
		}
	}
	return errors.Join(errs...)
}

// envShortName is the inverse of "<project>-<service>-<short>" → just
// the short part. Falls back to the full env CR name if the prefix
// doesn't match (defensive — shouldn't happen under our naming).
func envShortName(envCRName, project, service string) string {
	prefix := project + "-" + service + "-"
	if strings.HasPrefix(envCRName, prefix) {
		return envCRName[len(prefix):]
	}
	return envCRName
}

// copyLabelsWithService duplicates a label map and overwrites the
// project + service labels. Keeps any custom labels the user added.
func copyLabelsWithService(in map[string]string, project, service string) map[string]string {
	out := make(map[string]string, len(in)+2)
	for k, v := range in {
		out[k] = v
	}
	out[labelProject] = project
	out[labelService] = service
	return out
}

// DeleteService cascades to the service's environments, reclaiming each
// env's per-env Secret, clone PVCs, volume PVCs and TLS secrets (via
// DeleteEnvironment), then removes the service-level managed Secret and
// the service CR. Previously it deleted env CRs directly and left the
// secrets + PVCs behind — and because names are deterministic and the
// namespace is shared, recreating a service at the same name silently
// inherited the dead one's secrets/volumes (HIGH-6b/HIGH-6c).
func (s *Service) DeleteService(ctx context.Context, project, service string) error {
	mu := s.lockService(project, service)
	defer mu.Unlock()
	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return err
	}
	if svc.Annotations[annRenamedFrom] != "" && beingRenamed(svc) {
		return fmt.Errorf("%w: %s is being renamed to %s right now", ErrConflict, svc.Annotations[annRenamedFrom], service)
	}
	copies, err := s.envGroupCopies(ctx, project, svc)
	if err != nil {
		return err
	}
	// An env group's copy runs with the service's secrets and data; left
	// behind it kept serving after the service was gone.
	var errs []error
	for i := range copies {
		short := strings.TrimPrefix(copies[i].Name, project+"-")
		if err := s.DeleteService(ctx, project, short); err != nil && !apierrors.IsNotFound(err) && !errors.Is(err, ErrNotFound) {
			errs = append(errs, fmt.Errorf("delete copy %s: %w", short, err))
		}
	}
	err = s.deleteServiceWith(ctx, project, service, serviceDelete{})
	if len(errs) == 0 {
		return err
	}
	return errors.Join(append(errs, err)...)
}

// EnvGroupCopies lists, from the apiserver, the services env groups made
// as copies of service.
func (s *Service) EnvGroupCopies(ctx context.Context, project, service string) ([]kube.KusoService, error) {
	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return nil, err
	}
	return s.envGroupCopies(ctx, project, svc)
}

func (s *Service) envGroupCopies(ctx context.Context, project string, source *kube.KusoService) ([]kube.KusoService, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	all, err := s.Kube.ListKusoServicesLive(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list env group copies: %w", err)
	}
	var out []kube.KusoService
	for i := range all {
		if kube.IsEnvGroupCopyOf(&all[i], source) {
			out = append(out, all[i])
		}
	}
	return out, nil
}

// serviceDelete tunes deleteServiceWith for a rename, which keeps the build
// and run history and deletes the managed Secrets itself.
type serviceDelete struct {
	keepHistory, keepSecrets bool
}

func (s *Service) deleteServiceWith(ctx context.Context, project, service string, opts serviceDelete) error {
	dropHistory := !opts.keepHistory
	svcCR, err := s.GetService(ctx, project, service)
	if err != nil {
		return err
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	// Live LIST, not the informer cache: an env created seconds ago (a
	// fresh preview) or a cold cache would be skipped here, and ownerRef
	// GC would then remove its CR without reclaiming PVCs, clone addons or
	// TLS Secrets. Same contract as DeleteEnvGroup.
	envList, err := s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(ns).
		List(ctx, metav1.ListOptions{LabelSelector: kube.LabelSelector(map[string]string{
			labelProject: project,
			labelService: service,
		})})
	if err != nil {
		return fmt.Errorf("list envs: %w", err)
	}
	envs := envList.Items
	// Route each env through DeleteEnvironment so per-env secrets, clone
	// PVCs, volume PVCs and cert-manager TLS secrets are reclaimed — not
	// just the env CR. Best-effort per env: keep tearing down the rest
	// even if one env's cleanup hiccups, but surface the first error.
	var firstErr error
	for i := range envs {
		// DeleteEnvironment resolves the env CR by its full name (the CR
		// name equals <project>-<service>-<env>), so pass envs[i].Name, not
		// the short form. Force: deleting the whole service must also remove
		// its production env (the standalone production-delete guard doesn't
		// apply here).
		if derr := s.deleteEnvironmentForce(ctx, project, envs[i].GetName()); derr != nil && !apierrors.IsNotFound(derr) && firstErr == nil {
			firstErr = fmt.Errorf("delete env %s: %w", envs[i].GetName(), derr)
		}
	}
	// Reclaim the service-level managed Secret (<project>-<service>-secrets).
	// DeleteEnvironment only handles the per-ENV secret; the service-scoped
	// one has no env to hang off, so clean it here. Best-effort: an orphan
	// secret is preferable to blocking the service delete.
	if s.SecretsCleanupForService != nil && !opts.keepSecrets {
		if serr := s.SecretsCleanupForService(ctx, project, service); serr != nil && firstErr == nil {
			firstErr = fmt.Errorf("service secret cleanup: %w", serr)
		}
	}
	// GitLab clone token: like the managed secrets it would otherwise be
	// inherited by a service recreated at the same name. A rename keeps it
	// out of scope: the new service's repo still points at the old name.
	// The deploy hook's URL must not start builds of a different service
	// that later takes this name; a rename has moved it.
	if dropHistory {
		if derr := s.deleteDeployHookSecret(ctx, ns, project, service); derr != nil && firstErr == nil {
			firstErr = derr
		}
	}
	// Env-group clones inherit the source's TokenSecret and a renamed
	// service keeps its old-name token, so a token is only reclaimed once
	// no other service references it.
	if dropHistory && s.Kube.Clientset != nil {
		fqnSelf := serviceCRName(project, service)
		tokens := []string{repoTokenSecretName(project, service)}
		// A renamed service still references the token under its old name.
		if r := svcCR.Spec.Repo; r != nil && r.TokenSecret != "" && r.TokenSecret != tokens[0] &&
			strings.HasPrefix(r.TokenSecret, project+"-") && strings.HasSuffix(r.TokenSecret, "-repo-token") {
			tokens = append(tokens, r.TokenSecret)
		}
		for _, tok := range tokens {
			inUse, uerr := s.repoTokenReferencedElsewhere(ctx, ns, project, tok, fqnSelf)
			if uerr != nil {
				if firstErr == nil {
					firstErr = uerr
				}
				continue
			}
			if inUse {
				continue
			}
			if derr := s.Kube.DeleteOwnedSecret(ctx, ns, project, tok); derr != nil && firstErr == nil {
				firstErr = fmt.Errorf("delete repo token: %w", derr)
			}
		}
	}
	// Build + run history: without this a service recreated at the same
	// name shows the dead one's deployments, and a queued KusoBuild could
	// still push an image for it.
	fqn := serviceCRName(project, service)
	if dropHistory {
		for _, gvr := range []schema.GroupVersionResource{kube.GVRBuilds, kube.GVRRuns} {
			if derr := s.deleteServiceCRs(ctx, gvr, ns, project, fqn); derr != nil && firstErr == nil {
				firstErr = derr
			}
		}
	}
	if dropHistory && s.BuildHistoryCleanupForService != nil {
		if herr := s.BuildHistoryCleanupForService(ctx, project, service); herr != nil && firstErr == nil {
			firstErr = fmt.Errorf("build history cleanup: %w", herr)
		}
	}
	if err := s.Kube.DeleteKusoService(ctx, ns, fqn); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete service: %w", err)
	}
	return firstErr
}

// deleteServiceCRs deletes every CR of gvr in ns whose spec.service names
// the service. Builds and runs store the FQN; the short form is matched
// too for CRs written before that was consistent. Lists live, like
// deleteProjectCRs.
func (s *Service) deleteServiceCRs(ctx context.Context, gvr schema.GroupVersionResource, ns, project, fqn string) error {
	items, err := s.Kube.LiveProjectCRs(ctx, gvr, ns, project)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	short := strings.TrimPrefix(fqn, project+"-")
	for i := range items {
		item := &items[i]
		specProject, _, _ := unstructured.NestedString(item.Object, "spec", "project")
		specService, _, _ := unstructured.NestedString(item.Object, "spec", "service")
		if specProject != project || (specService != fqn && specService != short) {
			continue
		}
		if derr := s.Kube.Dynamic.Resource(gvr).Namespace(ns).
			Delete(ctx, item.GetName(), metav1.DeleteOptions{}); derr != nil && !apierrors.IsNotFound(derr) {
			return fmt.Errorf("delete %s %s: %w", gvr.Resource, item.GetName(), derr)
		}
	}
	return nil
}

// GetEnv returns the plain env vars on a service. Secret-backed entries
// (valueFrom.secretKeyRef) come back with values redacted to their keys
// only.
func (s *Service) GetEnv(ctx context.Context, project, service string) ([]EnvVar, error) {
	return s.getEnv(ctx, project, service, false)
}

// GetEnvRevealed is GetEnv with every value RESOLVED to its real plaintext:
// managed-secret values are read from <service>-secrets, and secretKeyRef
// (addon/shared) values are resolved from the referenced Secret. This is the
// admin-only reveal path ("view" in the web editor / `kuso env list
// --reveal`). CALLERS MUST gate this on secrets:read — it returns secret
// material. Never call it on a path a non-admin can reach.
func (s *Service) GetEnvRevealed(ctx context.Context, project, service string) ([]EnvVar, error) {
	return s.getEnv(ctx, project, service, true)
}

func (s *Service) getEnv(ctx context.Context, project, service string, reveal bool) ([]EnvVar, error) {
	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return nil, err
	}
	// Addon conn keys (DATABASE_URL, POSTGRES_*, S3 creds, …) reach the pod
	// through an envFrom mount with no spec.envVars entry, so they were
	// absent from this list entirely — users looked for DATABASE_URL and
	// found nothing. Surface them as addon-secret rows; an edit becomes a
	// normal service var that overrides the mount.
	addonSecrets := s.EnrichServiceWithAddonSecretKeys(ctx, project, service, svc)
	// Surface keys from the kuso-managed <service>-secrets envFrom mount as
	// managed-secret entries (name-only). This is the endpoint the web env
	// editor + `kuso env list` consume, so enrichment MUST happen here too —
	// not only on the full-CR read paths. Best-effort (no-op on read error).
	s.EnrichServiceWithManagedSecretKeys(ctx, project, service, svc)

	var ns string
	var managed map[string]string
	var kinds map[string]string
	addonData := map[string]map[string]string{}
	if ns, err = s.namespaceFor(ctx, project); err == nil {
		// Read the managed secret once for the managed-secret rows: its
		// record says which are plain, and those show their value.
		if slices.ContainsFunc(svc.Spec.EnvVars, func(e kube.KusoEnvVar) bool { return e.Source == managedSecretSource }) {
			sec := s.readSecret(ctx, ns, project, kube.ServiceSecretName(project, service))
			managed, kinds = secretStrings(sec), envValueKinds(sec)
		}
		if reveal {
			for secretName := range addonSecrets {
				addonData[secretName] = s.readSecretData(ctx, ns, project, secretName)
			}
		}
	}
	// addon short name -> its conn Secret, so a row can find its own data.
	addonSecretByShort := map[string]string{}
	for secretName, short := range addonSecrets {
		addonSecretByShort[short] = secretName
	}

	out := make([]EnvVar, 0, len(svc.Spec.EnvVars))
	for _, e := range svc.Spec.EnvVars {
		ev := EnvVar{Name: e.Name, Value: e.Value, ValueFrom: e.ValueFrom, Source: e.Source, Addon: e.Addon}
		if e.Source == managedSecretSource {
			if v, ok := managed[e.Name]; ok {
				ev.Plain = plainState(kinds, e.Name, v)
			}
		}
		switch {
		case !reveal && ev.Plain != nil && *ev.Plain:
			ev.Value = managed[e.Name]
		case !reveal:
			if ev.ValueFrom != nil {
				ev.Value = "" // redact opaque values
			}
		case e.Source == managedSecretSource:
			// Managed-secret row: value lives in <service>-secrets.
			if v, ok := managed[e.Name]; ok {
				ev.Value = v
			}
		case e.Source == addonSecretSource:
			// Addon row: value lives in that addon's helm-owned conn Secret.
			if data := addonData[addonSecretByShort[e.Addon]]; data != nil {
				ev.Value = data[e.Name]
			}
		case ev.ValueFrom != nil:
			// secretKeyRef (addon/shared wiring): resolve the referenced
			// Secret + key to its real value.
			if skr := secretKeyRefOf(e); skr != nil && skr.name != "" && skr.key != "" {
				if data := s.readSecretData(ctx, ns, project, skr.name); data != nil {
					ev.Value = data[skr.key]
				}
			}
			// Keep ValueFrom so the caller still knows it's a ref, but the
			// resolved value is now populated.
		}
		out = append(out, ev)
	}
	return out, nil
}

// readSecretData reads a Secret's data as string values, or nil on any
// error (missing secret, no client). Best-effort — reveal degrades to a
// blank value rather than failing the whole list. A name kuso derived for
// project ("<project>-…") that holds another project's Secret is a name
// collision in the home namespace, and reads as missing.
func (s *Service) readSecretData(ctx context.Context, ns, project, name string) map[string]string {
	return secretStrings(s.readSecret(ctx, ns, project, name))
}

// readSecret is readSecretData's Secret: nil on the same conditions.
func (s *Service) readSecret(ctx context.Context, ns, project, name string) *corev1.Secret {
	if s.Kube == nil || s.Kube.Clientset == nil || ns == "" || name == "" {
		return nil
	}
	sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return nil
	}
	if strings.HasPrefix(name, project+"-") {
		if _, err := s.Kube.GetOwnedSecret(ctx, ns, project, name); err != nil {
			return nil
		}
	}
	return sec
}

func secretStrings(sec *corev1.Secret) map[string]string {
	if sec == nil {
		return nil
	}
	out := make(map[string]string, len(sec.Data))
	for k, v := range sec.Data {
		out[k] = string(v)
	}
	return out
}

// GetDetectedEnv returns the env-var names that the most recent build's
// env-detect init container surfaced from the source repo, plus the
// timestamp of that scan. Empty names + zero time when no build has
// emitted a detection (older builds, never-built service, build that
// failed before env-detect ran).
//
// Reads from build CR annotations (`kuso.sislelabs.com/detected-env`,
// `…/detected-env-at`) — the build poller persists them there after
// archiveLogs runs. We pick the build with the most recent
// detectedEnvAt timestamp, not most recent overall, so a stale build
// without the annotation doesn't shadow an older one that did scan.
func (s *Service) GetDetectedEnv(ctx context.Context, project, service string) ([]string, string, error) {
	if _, err := s.GetService(ctx, project, service); err != nil {
		return nil, "", err
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, "", err
	}
	// Builds carry both labels project+service. Service label uses
	// the FQ form (project-service) on the CR, matching how the
	// build poller writes them.
	fqService := kube.ServiceFQN(project, service)
	raw, err := s.Kube.ListKusoBuildsByLabels(ctx, ns, map[string]string{
		kube.LabelProject: project,
		kube.LabelService: builds.ServiceLabelValue(fqService),
	})
	if err != nil {
		return nil, "", fmt.Errorf("list builds for detected env: %w", err)
	}
	var bestNames []string
	var bestAt string
	for i := range raw {
		anns := raw[i].Annotations
		if anns == nil {
			continue
		}
		envJSON := anns["kuso.sislelabs.com/detected-env"]
		if envJSON == "" {
			continue
		}
		at := anns["kuso.sislelabs.com/detected-env-at"]
		if bestAt == "" || at > bestAt {
			var names []string
			if err := json.Unmarshal([]byte(envJSON), &names); err == nil {
				bestNames = names
				bestAt = at
			}
		}
	}
	if bestNames == nil {
		bestNames = []string{}
	}
	return bestNames, bestAt, nil
}

// SetEnv replaces the env list on a service. Concurrent writes carry the
// usual replaceNamespaced lost-update risk; env-list edits
// are admin actions issued one at a time, so there is no merge patch here.
//
// Variable references of the form `${{ <addon>.<KEY> }}` (whole-string
// only) are rewritten into valueFrom.secretKeyRef entries pointing at
// the addon's <addon>-conn secret. Composite references are rejected
// with ErrCompositeVarRef so the caller can return 400.
// SetEnvOpts mirrors RewriteOpts at the SetEnv layer so handlers can
// opt into pending-addon tolerance without flipping the strictness
// for every caller.
type SetEnvOpts struct {
	AllowPending bool
	// CheckRefs refuses a new ${{ }} ref to an unknown addon or key, also
	// with AllowPending. Off for writers whose addons may not exist yet
	// (kuso.yml apply checks its refs in the plan).
	CheckRefs bool
}

// SetEnv preserves the strict-validation default behaviour. New
// callers that want to permit refs to addons mid-provisioning
// should call SetEnvWithOpts({AllowPending: true}).
func (s *Service) SetEnv(ctx context.Context, project, service string, envVars []EnvVar) error {
	return s.SetEnvWithOpts(ctx, project, service, envVars, SetEnvOpts{})
}

// SetEnvPending is SetEnv with AllowPending — for declarative `kuso apply`,
// where an env can reference an addon being provisioned in the SAME apply
// (its conn Secret doesn't exist yet). A strict SetEnv would keep the
// `${{ addon.KEY }}` ref as a broken literal (the pod then gets the literal
// string as its value and crashes); pending mode emits a speculative
// secretKeyRef that resolves once the conn Secret lands.
func (s *Service) SetEnvPending(ctx context.Context, project, service string, envVars []EnvVar) error {
	return s.SetEnvWithOpts(ctx, project, service, envVars, SetEnvOpts{AllowPending: true})
}

// SetEnvWithOpts is the variant that threads strictness through to
// the var-ref rewriter.
//
// Hold the per-service mutex for the full read-modify-write window —
// without it, a concurrent PatchService and SetEnv on the same
// service both read the pre-edit spec, one stomps the other, and
// propagateChangedToEnvs then writes a stale spec onto the env CRs.
// The kube optimistic-concurrency check catches the service-spec
// race (returns 409) but propagation already fired with the bad
// data. Every other delta op (AddDomain, SetEnvVar, PatchService)
// holds this lock; this path was the outlier (B2 in followup).
func (s *Service) SetEnvWithOpts(ctx context.Context, project, service string, envVars []EnvVar, opts SetEnvOpts) error {
	ctx, rev := s.beginRevision(ctx)
	mu := s.lockService(project, service)
	defer mu.Unlock()

	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	rewritten, err := s.validateAndRewriteEnvVars(ctx, ns, project, service, envVars, opts)
	if err != nil {
		return err
	}
	// RMW under optimistic concurrency (WithRetry) — the in-process
	// service lock doesn't span replicas, so fetch-mutate-update so a
	// concurrent spec edit on another pod isn't clobbered. Ownership-
	// checked so a pre-qualified service name can't write onto a sibling
	// project's CR (see updateOwnedServiceWithRetry).
	ctx, done := s.captureServiceVars(ctx, ns, project, service)
	defer done()
	var before []kube.KusoEnvVar
	updated, err := s.updateOwnedServiceWithRetry(ctx, ns, project, service, func(svc *kube.KusoService) error {
		before = svc.Spec.EnvVars
		svc.Spec.EnvVars = convertEnvVars(rewritten)
		markPropagation(svc, changedFields{EnvVars: true})
		return nil
	})
	if err != nil {
		return fmt.Errorf("update service env: %w", err)
	}
	recordServiceEnvVars(ctx, rev, project, service, envVarsSummary(before, updated.Spec.EnvVars), updated)
	// The chart reads the env CR, not the service CR.
	return s.propagateChangedToEnvs(ctx, ns, project, service, updated, changedFields{EnvVars: true})
}

func cleanEnvVars(envVars []EnvVar) ([]EnvVar, error) {
	// Validate + normalize before any kube round-trip. Trims names
	// (a leading non-breaking space slipped in once and was
	// effectively unfixable from the editor), enforces POSIX env
	// names, and rejects duplicates. The frontend now does this
	// too but the server is the boundary that has to be safe.
	clean := make([]EnvVar, 0, len(envVars))
	seen := make(map[string]struct{}, len(envVars))
	for _, ev := range envVars {
		name := strings.TrimSpace(ev.Name)
		// Some browsers send U+00A0 (NBSP) instead of regular space.
		// strings.TrimSpace catches NBSP since Go 1.x — but we also
		// strip embedded NBSPs anywhere in the name for good
		// measure: an env var name with a NBSP in the middle is
		// always a copy-paste artifact, never intentional.
		name = strings.ReplaceAll(name, " ", "")
		if name == "" {
			continue
		}
		if !envNameValid(name) {
			return nil, fmt.Errorf("%w: env var name %q must match [A-Za-z_][A-Za-z0-9_]*", ErrInvalid, name)
		}
		if reason := envNameReserved(name); reason != "" {
			return nil, fmt.Errorf("%w: %q is reserved — %s", ErrInvalid, name, reason)
		}
		if _, dup := seen[name]; dup {
			return nil, fmt.Errorf("%w: duplicate env var name %q", ErrInvalid, name)
		}
		seen[name] = struct{}{}
		// Drop literal-empty rows: no value AND no valueFrom = a
		// ghost entry. The CR will silently pass through but the
		// pod will see nothing. Refusing to persist them prevents
		// the round-trip ghost rows we shipped with v0.6.x.
		if ev.ValueFrom == nil && ev.Value == "" {
			continue
		}
		clean = append(clean, EnvVar{Name: name, Value: ev.Value, ValueFrom: ev.ValueFrom})
	}
	return clean, nil
}

// CheckEnvVars reports a variable name every env write refuses.
func CheckEnvVars(envVars []EnvVar) error {
	_, err := cleanEnvVars(envVars)
	return err
}

// storedValueFrom reports whether the service already holds ev as it is.
func (s *Service) storedValueFrom(ctx context.Context, ns, project, service string, ev EnvVar) bool {
	svc, err := s.Kube.GetOwnedService(ctx, ns, project, kube.ServiceFQN(project, service))
	if err != nil {
		return false
	}
	return slices.ContainsFunc(svc.Spec.EnvVars, func(cur kube.KusoEnvVar) bool {
		return cur.Name == ev.Name && reflect.DeepEqual(cur.ValueFrom, ev.ValueFrom)
	})
}

// validateAndRewriteEnvVars is the single admission pipeline for a
// service's env-var list, shared by the create path (AddService) and
// the update path (SetEnvWithOpts) so create-time input can't bypass
// the rewrite + ownership validation the update path enforces.
//
// It normalizes + validates names, rewrites ${{ … }} var refs, rejects
// unsupported valueFrom source kinds (only secretKeyRef is supported),
// and runs validateSecretRefName over every emitted secretKeyRef — the
// cross-project ownership guard: in the shared-namespace install every
// project's `-conn`/`-shared` Secrets live side by side, so a raw
// valueFrom.secretKeyRef naming another project's Secret would read
// that project's credentials at pod runtime.
func (s *Service) validateAndRewriteEnvVars(ctx context.Context, ns, project, service string, envVars []EnvVar, opts SetEnvOpts) ([]EnvVar, error) {
	envVars, err := cleanEnvVars(envVars)
	if err != nil {
		return nil, err
	}

	// Build a resolver that knows the project's services so
	// ${{otherSvc.HOST|PORT|URL|INTERNAL_URL}} expands to a literal
	// in-cluster DNS string. Closure over ns + the project's
	// service list — fetched once per call so a 50-var update
	// doesn't fan out 50 list calls.
	svcResolver, callerGroup, err := s.buildServiceResolver(ctx, project, ns, service)
	if err != nil {
		return nil, fmt.Errorf("resolve services: %w", err)
	}
	// Addon resolver — same pattern. Without this, a typo'd
	// ${{ pg.URL }} when there's no `pg` addon silently emits a
	// secretKeyRef pointing at "pg-conn", and the pod crashloops on
	// missing-secret mount.
	addonResolver := s.buildAddonResolver(ctx, project)
	rewritten, err := RewriteEnvVarsWithOpts(envVars, svcResolver, addonResolver, RewriteOpts{
		AllowPending: opts.AllowPending,
		Project:      project,
	})
	if err != nil {
		return nil, err
	}
	if opts.CheckRefs {
		if err := s.checkRefs(ctx, ns, project, service, envVars, rewritten); err != nil {
			return nil, err
		}
	}
	// Cross-project ownership guard on every emitted secretKeyRef. This is
	// the critical check for the AllowPending path (declarative `kuso
	// apply`): a `${{ beta-pg.PASSWORD }}` ref that doesn't resolve to a
	// local addon is rewritten to a SPECULATIVE `beta-pg-conn` secretKeyRef
	// (varrefs.go SecretName = name+"-conn", no project prefix) — which is
	// exactly another project's real conn secret. Without this an editor
	// could apply a kuso.yaml that reads project beta's DB password at pod
	// runtime, bypassing the guard already on the interactive SetEnvVar
	// paths. Validate the resolved output regardless of AllowPending so the
	// resolved path is belt-and-braces too.
	// Resolve the project's owned addon-conn secret set ONCE up-front, then
	// validate every emitted secretKeyRef against it. Previously each ref
	// triggered its own AddonConnSecrets → full kube LIST (an N+1 on a
	// many-var save); buildAddonResolver above already fetched that list, so
	// this second resolve is one LIST regardless of ref count.
	ownedAddonConn, err := s.ownedAddonConnSet(ctx, project)
	if err != nil {
		return nil, err
	}
	for _, ev := range rewritten {
		if ev.ValueFrom == nil {
			continue
		}
		if _, isSecretKeyRef := ev.ValueFrom["secretKeyRef"]; !isSecretKeyRef {
			// The CRD keeps only secretKeyRef, so the apiserver would drop
			// this source and the pod would never see the variable. What is
			// already stored passes, or one old entry would refuse every
			// later full-list save.
			if len(ev.ValueFrom) == 0 || s.storedValueFrom(ctx, ns, project, service, ev) {
				continue
			}
			return nil, fmt.Errorf("%w: env var %q: valueFrom %s is not supported; use a literal value, a ${{ addon.KEY }} reference or a secretKeyRef",
				ErrInvalid, ev.Name, strings.Join(slices.Sorted(maps.Keys(ev.ValueFrom)), ", "))
		}
		// It IS a secretKeyRef: the only cross-project-secret vector, so its
		// name must resolve to a secret this project owns. An empty name is a
		// malformed ref we won't persist.
		refName, refKey := secretRefNameOf(ev.ValueFrom)
		if refName == "" {
			return nil, fmt.Errorf("%w: env var %q: secretKeyRef with an empty name is not supported", ErrInvalid, ev.Name)
		}
		if err := rejectHiddenSharedKeyRef(refName, refKey); err != nil {
			return nil, err
		}
		if verr := s.validateSecretRefNameIn(project, service, refName, ownedAddonConn); verr != nil {
			if !opts.AllowPending {
				return nil, verr
			}
			if perr := s.pendingConnOwned(ctx, ns, project, refName); perr != nil {
				return nil, fmt.Errorf("env var %q: %w", ev.Name, perr)
			}
		}
	}
	var conns []string
	for _, ev := range rewritten {
		if name, _ := secretRefNameOf(ev.ValueFrom); name != "" {
			conns = append(conns, name)
		}
	}
	if err := s.checkCallerGroupRefs(ctx, ns, project, service, callerGroup, conns); err != nil {
		return nil, err
	}
	return rewritten, nil
}

// checkCallerGroupRefs runs checkGroupAddonRefs for an env-group clone
// service's secretKeyRef conns, against what its group env mounts. A
// production service's refs pass here; propagation withholds them from
// its isolated envs instead.
func (s *Service) checkCallerGroupRefs(ctx context.Context, ns, project, service, callerGroup string, conns []string) error {
	if callerGroup == "production" || len(conns) == 0 {
		return nil
	}
	var mounted []string
	owns := false
	callerFQN := serviceCRName(project, service)
	envs, lerr := s.Kube.ListKusoEnvironmentsByLabels(ctx, ns, map[string]string{labelProject: project, labelEnv: callerGroup})
	if lerr != nil {
		return fmt.Errorf("list %s envs: %w", callerGroup, lerr)
	}
	for i := range envs {
		if envs[i].Spec.Service == callerFQN {
			mounted = append(mounted, envs[i].Spec.EnvFromSecrets...)
			owns = owns || addons.OwnsAddons(envs[i].Annotations)
		}
	}
	return s.checkGroupAddonRefs(ctx, ns, project, callerGroup, owns, mounted, conns)
}

// pendingConnOwned decides a speculative <project>-<addon>-conn ref the
// owned set doesn't list yet (addon informer lag right after `kuso apply`
// created it, or an addon the caller is about to add). A live GET of the
// addon CR settles ownership: present must carry this project's label.
// The label check matters because names are only prefix-unique: project
// "a" addon "b-db" and project "a-b" addon "db" both yield "a-b-db-conn".
// It returns nil when the ref may be stored, else an ErrInvalid saying why.
func (s *Service) pendingConnOwned(ctx context.Context, ns, project, name string) error {
	notOwned := fmt.Errorf("%w: secretRef.name %q is not a secret owned by project %q", ErrInvalid, name, project)
	if !strings.HasPrefix(name, project+"-") || !strings.HasSuffix(name, "-conn") {
		return notOwned
	}
	addonCR := strings.TrimSuffix(name, "-conn")
	a, err := s.Kube.GetKusoAddon(ctx, ns, addonCR)
	if apierrors.IsNotFound(err) {
		// Nothing to read yet; refuse if a same-named Secret exists, since
		// that one belongs to something other than an addon of ours.
		if s.Kube.Clientset != nil {
			if _, serr := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, name, metav1.GetOptions{}); serr == nil || !apierrors.IsNotFound(serr) {
				return notOwned
			}
		}
		// With no addon CR yet there's no label to settle ownership. A
		// dashed addon name is one another project, existing or created
		// later, can also produce: project "a" saving a-b-db-conn would
		// bind project "a-b"'s credentials the day a-b adds a "db" addon
		// (SEC-2, SEC-3). Only a dash-free addon name is unambiguous.
		if short := strings.TrimSuffix(strings.TrimPrefix(name, project+"-"), "-conn"); strings.Contains(short, "-") {
			return fmt.Errorf("%w: addon %q doesn't exist yet and its name could also belong to another project's addon; create the addon first, then reference it", ErrInvalid, short)
		}
		return nil
	}
	if err != nil {
		return notOwned
	}
	if a.Labels[labelProject] != project {
		return notOwned
	}
	return nil
}

// buildAddonResolver returns a closure that maps an addon ref name
// (short or fqn form) to the corresponding -conn Secret name. Built
// from AddonConnSecrets if wired, otherwise a no-op resolver that
// returns ok=false for everything (which forces RewriteEnvVar to
// reject unknown refs — desired strictness).
func (s *Service) buildAddonResolver(ctx context.Context, project string) AddonRefResolver {
	// Prefer the resolution-only list: it includes env-scoped clones, so
	// `${{ db-staging.DATABASE_URL }}` resolves. Mounting still uses the
	// narrower AddonConnSecrets — see the field comments.
	lookup := s.ReferenceableConnSecrets
	if lookup == nil {
		lookup = s.AddonConnSecrets
	}
	if lookup == nil {
		return func(string) (string, bool) { return "", false }
	}
	secrets, err := lookup(ctx, project)
	if err != nil || len(secrets) == 0 {
		return func(string) (string, bool) { return "", false }
	}
	// Map both the FQN ("<project>-<addon>-conn") and the short
	// form ("<addon>-conn") to the canonical secret name. Refs
	// commonly use the short form.
	prefix := project + "-"
	byName := make(map[string]string, len(secrets)*2)
	for _, sec := range secrets {
		byName[sec] = sec
		// Strip "-conn" suffix to get the addon CR name.
		if !strings.HasSuffix(sec, "-conn") {
			continue
		}
		addonCR := sec[:len(sec)-len("-conn")]
		byName[addonCR] = sec
		if strings.HasPrefix(addonCR, prefix) {
			short := addonCR[len(prefix):]
			byName[short] = sec
		}
	}
	return func(name string) (string, bool) {
		if v, ok := byName[name]; ok {
			return v, true
		}
		return "", false
	}
}

// buildServiceResolver lists the project's services + their envs up-front and returns a closure that maps short / FQ names to a
// ServiceRef. Used by SetEnv so service refs expand to literal values.
//
// PUBLIC_HOST resolution order, first non-empty wins:
//  1. KusoService.spec.domains[0].host — user's own domain (deliberate
//     choice trumps the auto-domain).
//  2. KusoEnvironment.spec.host on the service's own env (production, or
//     the group env for an env-group clone) — auto-domain stamped at
//     AddService time.
//  3. Empty — service has no ingress (worker, or no env yet). The
//     rewriter emits an empty PUBLIC_URL in that case (see
//     ExpandServiceKey) which is the right signal vs. falling back
//     to in-cluster DNS that a browser can't reach.
//
// Env groups: caller is the service doing the referencing. When it is an
// env-group clone (label env=G, G != production), a ref to a production
// service resolves to that service's G clone (its own env + host), and to an
// ErrConflict-carrying ref when the group has no copy of it — silently
// resolving to production would point staging traffic at production. The
// returned group is the caller's ("production" for non-clones).
func (s *Service) buildServiceResolver(ctx context.Context, project, ns, caller string) (ServiceRefResolver, string, error) {
	services, err := s.listServicesForProject(ctx, project)
	if err != nil {
		return nil, "", err
	}
	callerFQN := serviceCRName(project, caller)
	callerGroup := "production"
	for i := range services {
		if services[i].Name == callerFQN {
			callerGroup = serviceGroup(&services[i])
		}
	}
	// Each service's own env carries the auto-domain Host + TLSEnabled flag:
	// the production env for a production service, the <G> env for a G clone.
	// Select by the env-GROUP label, not spec.kind: spec.kind carries chart
	// semantics (production=always-on) and is "production" on env-group
	// clones too. Best-effort: env list errors fall through to "no public
	// host" rather than failing SetEnv outright.
	type svcGroup struct{ svc, group string }
	envByServiceGroup := make(map[svcGroup]*kube.KusoEnvironment, len(services))
	if envs, err := s.Kube.ListProjectEnvironments(ctx, ns, project); err == nil {
		for i := range envs {
			envByServiceGroup[svcGroup{envs[i].Spec.Service, envs[i].Labels[kube.LabelEnv]}] = &envs[i]
		}
	}

	refFor := func(svc *kube.KusoService) ServiceRef {
		port := svc.Spec.Port
		if port == 0 {
			port = 8080
		}
		// Custom domain takes precedence over the auto-domain.
		var publicHost string
		var publicTLS bool
		if d, ok := kube.PublicDomain(svc.Spec.Domains); ok {
			publicHost = d.Host
			publicTLS = DomainServesTLS(d)
		} else if env := envByServiceGroup[svcGroup{svc.Name, serviceGroup(svc)}]; env != nil && env.Spec.Host != "" {
			publicHost = env.Spec.Host
			publicTLS = env.Spec.SchemeFor(env.Spec.Host) == "https"
		}
		return ServiceRef{FQN: svc.Name, Port: port, NS: ns, PublicHost: publicHost, PublicTLS: publicTLS}
	}

	// The caller group's clones, keyed by the production service they copy.
	cloneBySource := map[string]*kube.KusoService{}
	if callerGroup != "production" {
		for i := range services {
			if serviceGroup(&services[i]) != callerGroup {
				continue
			}
			src := services[i].Annotations["kuso.sislelabs.com/env-group-source-service"]
			if src == "" {
				src = strings.TrimSuffix(services[i].Name, "-"+callerGroup)
			}
			cloneBySource[src] = &services[i]
		}
	}

	byName := make(map[string]ServiceRef, len(services)*2)
	prefix := project + "-"
	for i := range services {
		fqn := services[i].Name
		short := fqn
		if len(fqn) > len(prefix) && fqn[:len(prefix)] == prefix {
			short = fqn[len(prefix):]
		}
		var ref ServiceRef
		switch {
		case callerGroup == "production" || serviceGroup(&services[i]) != "production":
			// A ref naming a clone directly is a deliberate choice; keep it.
			ref = refFor(&services[i])
		case cloneBySource[fqn] != nil:
			ref = refFor(cloneBySource[fqn])
		default:
			ref = ServiceRef{Err: fmt.Errorf("%w: service %s has no %s copy; %s would call production", ErrConflict, short, callerGroup, callerGroup)}
		}
		byName[short] = ref
		byName[fqn] = ref
	}
	return func(name string) (ServiceRef, bool) {
		if r, ok := byName[name]; ok {
			return r, true
		}
		return ServiceRef{}, false
	}, callerGroup, nil
}

// serviceGroup is the env group a KusoService belongs to, from its env label:
// a group name for env-group clones, "production" otherwise. Never derived
// from names or spec.kind.
func serviceGroup(svc *kube.KusoService) string {
	if g := svc.Labels[labelEnv]; g != "" {
		return g
	}
	return "production"
}

// effectiveScaleMin computes the env's replicaCount from the service's
// scale + sleep.wakeOn config. When wakeOn.ExcludePaths is non-empty,
// scale-to-zero is silently disabled: the deployment stays at min 1
// even if the user set scale.Min=0. This is the v1 of per-path
// wakeOn — we can't route per-path inside a single deployment without
// extra ingress plumbing, so the semantic is "if any path matters,
// the whole deployment stays warm."
//
// Gadgets use-case: keep /api/v1/payments/notify always-warm without
// disabling sleep on every backoffice / preview env.
func effectiveScaleMin(svc *kube.KusoService) int {
	if svc == nil || svc.Spec.Scale == nil {
		return 1
	}
	min := svc.Spec.Scale.MinValue()
	if min == 0 {
		// User asked for scale-to-zero. Honour unless wakeOn says
		// otherwise.
		if hasWakeOnExcludePaths(svc) {
			return 1
		}
		return 0
	}
	return min
}

// validateSleepScale refuses production sleep (scale to zero when idle)
// next to a floor of two or more always-on replicas: the two settings
// contradict each other and the UI could not say which one wins.
func validateSleepScale(sleep *kube.KusoServiceSleep, scale *kube.KusoScaleSpec) error {
	if sleep == nil || !sleep.Enabled || scale == nil {
		return nil
	}
	if min := scale.MinValue(); min >= 2 {
		return fmt.Errorf("%w: sleep can't be on while scale.min is %d (that many replicas must always run); set min to 1 or turn sleep off", ErrInvalid, min)
	}
	return nil
}

// intPtr is the obvious helper for int → *int. Used so JSON marshal
// emits zero values (omitempty drops bare 0).
func intPtr(v int) *int { return &v }

// hasWakeOnExcludePaths reports whether the service has any
// wakeOn.ExcludePaths configured — the signal for "this deployment
// MUST stay reachable, do not scale to zero."
func hasWakeOnExcludePaths(svc *kube.KusoService) bool {
	if svc == nil || svc.Spec.Sleep == nil || svc.Spec.Sleep.WakeOn == nil {
		return false
	}
	for _, p := range svc.Spec.Sleep.WakeOn.ExcludePaths {
		if strings.TrimSpace(p) != "" {
			return true
		}
	}
	return false
}

// autoscalingFromScale derives the env-CR autoscaling block from the
// service-level KusoScaleSpec. The chart's HPA template renders an
// HPA only when .Values.autoscaling.enabled — we set Enabled=true
// only when the user has asked for room (scale.Max > scale.Min).
// Otherwise we leave it nil and the chart falls back to a static
// replicaCount=scale.Min Deployment, which is what an indie box
// running one app expects.
//
// The hardcoded chart default (maxReplicas: 5) used to be invisible
// to users — they couldn't ask kuso to scale beyond 5 without
// editing helm values. By honoring scale.Max here, an admin can set
// scale: {min: 1, max: 20, targetCPU: 70} on a KusoService and get
// an HPA that actually scales to 20.
func autoscalingFromScale(scale *kube.KusoScaleSpec) *kube.KusoAutoscaling {
	if scale == nil {
		return nil
	}
	minVal := scale.MinValue()
	if scale.Max <= minVal {
		// No headroom requested. Leave HPA off; the chart renders a
		// static-replica Deployment.
		return nil
	}
	target := scale.TargetCPU
	if target <= 0 {
		target = 70
	}
	if minVal <= 0 {
		minVal = 1
	}
	return &kube.KusoAutoscaling{
		Enabled:                        true,
		MinReplicas:                    minVal,
		MaxReplicas:                    scale.Max,
		TargetCPUUtilizationPercentage: target,
		ScaleUpStabilizationSeconds:    scale.ScaleUpStabilizationSeconds,
		ScaleUpPods:                    scale.ScaleUpPods,
		ScaleUpPercent:                 scale.ScaleUpPercent,
		ScaleDownStabilizationSeconds:  scale.ScaleDownStabilizationSeconds,
	}
}

// windowOverride maps a patched stabilization window onto the CR field:
// -1 clears the override, anything else (0 included) is the value.
func windowOverride(v int) *int {
	if v < 0 {
		return nil
	}
	return &v
}

// ResolvePlacement returns the effective placement for an env, given
// the project-level default and any service-level override. Service
// override wins when present (even if empty, which is the explicit
// "this service schedules anywhere" signal).
func ResolvePlacement(project, service *kube.KusoPlacement) *kube.KusoPlacement {
	if service != nil {
		return service
	}
	return project
}

// validatePlacement returns an error wrapping ErrInvalid when no
// cluster node matches the requested placement. Nil placement and
// empty placement always pass (schedule anywhere). The check is
// label-AND: every requested label must match the node's labels;
// nodes (hostnames) match any of the listed values.
func (s *Service) validatePlacement(ctx context.Context, p *kube.KusoPlacement) error {
	if p == nil || (len(p.Labels) == 0 && len(p.Nodes) == 0) {
		return nil
	}
	if s.Kube == nil || s.Kube.Clientset == nil {
		// Server-only test path with a stubbed kube — skip rather
		// than synthesize a "no nodes match" error from a nil client.
		return nil
	}
	// Prefer the shared informer's local view. Placement validation
	// runs on every service Create/Update; on a 50-node cluster the
	// raw LIST was ~500ms per call. Falls back to the live LIST
	// during the cold-boot sync window.
	if cached, ok := s.Kube.Cache.ListNodes(); ok {
		for _, n := range cached {
			if placement.MatchesSchedulable(p, n) {
				return nil
			}
		}
		return fmt.Errorf("%w: no Ready, uncordoned node matches placement (labels=%v nodes=%v) — add or uncordon a matching node, or relax the selector",
			ErrInvalid, p.Labels, p.Nodes)
	}
	nodes, err := s.Kube.Clientset.CoreV1().Nodes().List(ctx, metav1.ListOptions{})
	if err != nil {
		return fmt.Errorf("validate placement: list nodes: %w", err)
	}
	for i := range nodes.Items {
		n := &nodes.Items[i]
		if placement.MatchesSchedulable(p, n) {
			return nil
		}
	}
	// Surface the requested selector verbatim so the user can fix it
	// without round-tripping through logs.
	return fmt.Errorf("%w: no Ready, uncordoned node matches placement (labels=%v nodes=%v) — add or uncordon a matching node, or relax the selector",
		ErrInvalid, p.Labels, p.Nodes)
}

// ValidatePlacement is the exported entrypoint for callers outside
// this package (addons, future per-env overrides). Same semantics as
// the unexported method.
func (s *Service) ValidatePlacement(ctx context.Context, p *kube.KusoPlacement) error {
	return s.validatePlacement(ctx, p)
}

// PatchServiceRequest is the body for PATCH /api/projects/:p/services/:s.
// Every field is optional — nil means "leave alone". We use pointers
// for primitive fields too so the client can distinguish unset from
// zero (port=0 doesn't make sense, but min=0 / sleep.afterMinutes=0
// might).
type PatchServiceRequest struct {
	// DisplayName edits the visual label only — fast (one CR patch),
	// no kube-resource churn. Empty string clears it back to the
	// slug. Use the Rename flow for a destructive slug change.
	DisplayName *string          `json:"displayName,omitempty"`
	Port        *int32           `json:"port,omitempty"`
	Runtime     *string          `json:"runtime,omitempty"`
	Domains     *[]ServiceDomain `json:"domains,omitempty"`
	// Internal toggles the public-Ingress gate. true skips the
	// Ingress entirely (service still has its in-cluster Service so
	// sibling pods can reach it via ${{ svc.URL }}). Pointer-typed
	// so a request that omits the key leaves it alone.
	Internal *bool `json:"internal,omitempty"`
	// PrivateEgress toggles public-internet egress. true = pods are
	// namespace-internal only; false/unset = pods can reach the
	// internet. Pointer so "unset" (leave alone) is distinguishable.
	PrivateEgress *bool `json:"privateEgress,omitempty"`
	// PlatformAPIEgress grants (true) or revokes (false) egress to the
	// kuso API pods for apps that orchestrate kuso. Pointer so "unset"
	// (leave alone) is distinguishable.
	PlatformAPIEgress *bool `json:"platformApiEgress,omitempty"`
	// Stopped hard-stops (true) or starts (false) the service. Distinct
	// from Sleep: a stopped service is pinned to 0 replicas and is NOT
	// woken by traffic. Pointer so "unset" (leave alone) is distinct.
	Stopped   *bool                  `json:"stopped,omitempty"`
	Scale     *PatchScaleRequest     `json:"scale,omitempty"`
	Sleep     *PatchSleepRequest     `json:"sleep,omitempty"`
	Placement *PatchPlacementRequest `json:"placement,omitempty"`
	// Volumes replaces the entire volume list. Pass empty slice to
	// drop all volumes; nil to leave them as-is. We don't support
	// per-volume add/remove patches because PVC names are stable —
	// a "remove volume X" via partial diff would be ambiguous when
	// the user also renamed Y to X.
	Volumes *[]VolumePatch `json:"volumes,omitempty"`
	// Resources sets pod CPU/memory requests+limits (k8s
	// ResourceRequirements shape). Pointer so "field absent" (leave
	// alone) is distinct from an empty map (clear → chart default).
	Resources *map[string]any `json:"resources,omitempty"`
	// Repo lets a user re-point the service at a different repository
	// (or change the path/branch). InstallationID is required when the
	// new repo is private and behind a different GitHub App
	// installation than the original.
	Repo *PatchRepoRequest `json:"repo,omitempty"`
	// PrivateSubmodules replaces the repos ("owner/name", same host and owner as the
	// service's) whose private submodules its builds may fetch. nil leaves
	// them, [] allows none.
	PrivateSubmodules *[]string `json:"privateSubmodules,omitempty"`
	// Previews carries the per-service preview opt-out. Set
	// {"disabled": true} to skip PR previews for this service even
	// when the project toggle is on. Send {"disabled": false} or
	// previews:null to clear the override.
	Previews *PatchPreviewsRequest `json:"previews,omitempty"`
	// DependencyUpdates overrides the project's dependency-bump settings
	// for this service; Clear goes back to inheriting.
	DependencyUpdates *DependencyUpdatesPatch `json:"dependencyUpdates,omitempty"`
	// Static replaces the static-runtime build config wholesale. nil
	// leaves it alone; a non-nil pointer (even to a zero-valued spec)
	// resets it. Used by the config-as-code apply to keep runtime=static
	// services in lockstep with their kuso.yaml.
	Static *ServiceStaticSpec `json:"static,omitempty"`
	// Buildpacks replaces the buildpacks-runtime config wholesale. nil
	// leaves it alone; a non-nil pointer resets it.
	Buildpacks *ServiceBuildpacksSpec `json:"buildpacks,omitempty"`
	// Image sets the registry pointer for runtime=image services. nil
	// leaves it alone; a non-nil pointer (with a Repository) stamps it.
	// Used by the config-as-code apply to keep runtime=image services
	// in lockstep with their kuso.yaml.
	Image *ServiceImageSpec `json:"image,omitempty"`
	// Dockerfile overrides the Dockerfile filename for runtime=dockerfile
	// (relative to repo.path). Pointer so omitting leaves it; "" clears
	// back to the default "Dockerfile".
	Dockerfile *string `json:"dockerfile,omitempty"`
	// WatchPaths replaces the push-build watch globs. Pointer so omitting
	// leaves them; an empty list clears back to the repo.path default.
	WatchPaths *[]string `json:"watchPaths,omitempty"`
	// Command replaces the run command. Pointer to a slice so "unset"
	// (nil, leave alone) is distinguishable from "empty" (clear it).
	Command *[]string `json:"command,omitempty"`
	// Release configures the pre-deploy release hook (migrations etc).
	// Pointer so omitting the key leaves it as-is; sending {"clear": true}
	// removes the hook entirely; otherwise the command + timeout replace
	// whatever was there.
	Release *PatchReleaseRequest `json:"release,omitempty"`
	// SnapshotBeforeDeploy toggles the pre-deploy postgres snapshot.
	// Pointer so omitting leaves it as-is; a non-nil pointer sets it.
	SnapshotBeforeDeploy *bool `json:"snapshotBeforeDeploy,omitempty"`
	// WaitForCI toggles the wait-for-GitHub-CI build gate. Service-level
	// only (builds read it off the service CR), so no env propagation.
	WaitForCI *bool `json:"waitForCI,omitempty"`
	// StrictBuildSecrets: see kube.KusoServiceSpec. Service-level only.
	StrictBuildSecrets *bool `json:"strictBuildSecrets,omitempty"`
	// AutoDeployPaused pauses push-triggered builds. Pointer so omitting
	// leaves it as-is.
	AutoDeployPaused *bool `json:"autoDeployPaused,omitempty"`
	// RequestLimits edits the service's ingress limits (see
	// PatchRequestLimits for the 0 / -1 conventions).
	RequestLimits *PatchRequestLimits `json:"requestLimits,omitempty"`
	// Uptime patches the uptime-check opt-out and path. Service-level
	// only (the uptime loop reads the service CR), so no env propagation.
	Uptime *UpdateUptimeSpec `json:"uptime,omitempty"`
	// Verify patches the deploy check (window, guard, checks).
	// Service-level only, like Uptime.
	Verify *UpdateVerifySpec `json:"verify,omitempty"`
	// BuildArgs / PublicEnv replace the build-time env config wholesale.
	// Pointer so omitting leaves it alone; a non-nil pointer (even to an
	// empty map/slice) resets it — declarative reset, matching Static.
	BuildArgs *map[string]string `json:"buildArgs,omitempty"`
	PublicEnv *[]string          `json:"publicEnv,omitempty"`
	// SecurityContext is the opt-in escape hatch for images that need
	// specific Linux capabilities or privilege escalation. Simpler
	// semantics than Resources: nil = leave alone; non-nil = set it
	// verbatim. No "empty clears" case — to clear, a future caller
	// would need an explicit sentinel; config-as-code re-apply sets it
	// from the template every time, which covers the common case.
	SecurityContext *kube.KusoSecurityContext `json:"securityContext,omitempty"`
	// Files replaces the mounted files wholesale; nil leaves them. Content
	// equal to the mask keeps what is stored for that path.
	Files *[]kube.KusoFile `json:"files,omitempty"`
	// Healthcheck replaces the HTTP health check wholesale. nil leaves it
	// alone; an empty Path removes it (back to the default TCP probes).
	// Zero timing fields fall back to the CRD defaults.
	Healthcheck *kube.KusoHealthcheck `json:"healthcheck,omitempty"`
	// StopGraceSeconds is how long a pod may finish its work after SIGTERM
	// (at most 600). nil leaves it, 0 goes back to the default (30).
	StopGraceSeconds *int `json:"stopGraceSeconds,omitempty"`
	// TCPLiveness turns the default TCP liveness probe on or off. nil
	// leaves it. Services created before it existed have it off; this is
	// their opt-in (it rolls the service's pods once).
	TCPLiveness *bool `json:"tcpLiveness,omitempty"`
}

// PatchReleaseRequest is the wire shape for editing the release hook.
// Clear=true drops the release block (deploys skip the hook). Otherwise
// Command replaces the argv and TimeoutSeconds the cap.
type PatchReleaseRequest struct {
	Command        []string `json:"command,omitempty"`
	TimeoutSeconds int      `json:"timeoutSeconds,omitempty"`
	Clear          bool     `json:"clear,omitempty"`
	// Rehearse turns the production rehearsal on or off; nil keeps it.
	// Sent without a command it changes only this switch.
	Rehearse *bool `json:"rehearse,omitempty"`
}

type PatchPreviewsRequest struct {
	Disabled bool `json:"disabled"`
	Clear    bool `json:"clear,omitempty"`
	// Seed replaces the seed command; nil leaves it. kuso.yml and undo
	// only (see revisionPatch).
	Seed *string `json:"-"`
}

func applyPreviews(cur *kube.KusoServicePreviews, p *PatchPreviewsRequest) *kube.KusoServicePreviews {
	if p.Clear {
		return nil
	}
	out := &kube.KusoServicePreviews{}
	if cur != nil {
		*out = *cur
	}
	out.Disabled = p.Disabled
	if p.Seed != nil {
		out.Seed = strings.TrimSpace(*p.Seed)
	}
	return out
}

// PatchRepoRequest is the wire shape for changing a service's source
// repo. Empty URL clears it (rare; usually you'd just delete the
// service). InstallationID is read from the GitHub App + stamped on
// spec.github so the build can mint clone tokens against it.
type PatchRepoRequest struct {
	URL            string `json:"url,omitempty"`
	Branch         string `json:"branch,omitempty"`
	Path           string `json:"path,omitempty"`
	InstallationID int64  `json:"installationId,omitempty"`
	// Provider: "github"|"gitlab", inferred from URL when empty.
	Provider string `json:"provider,omitempty"`
	// Token is a GitLab clone credential supplied on write. Stored in a
	// per-service Secret; never persisted on the CR or returned. Empty
	// leaves any existing stored token untouched.
	Token string `json:"token,omitempty"`
}

// VolumePatch is the wire shape of a volume update. Mirrors
// kube.KusoVolume but in the projects package's vocabulary so the
// HTTP layer doesn't need to import kube.
type VolumePatch struct {
	Name         string `json:"name"`
	MountPath    string `json:"mountPath"`
	SizeGi       int    `json:"sizeGi,omitempty"`
	StorageClass string `json:"storageClass,omitempty"`
	AccessMode   string `json:"accessMode,omitempty"`
	// Backup nil keeps the volume's saved setting; enabled=false turns it off.
	Backup *VolumeBackupPatch `json:"backup,omitempty"`
}

// PatchPlacementRequest mirrors KusoPlacement on the wire. When the
// caller sends `placement: null` we clear the override (service falls
// back to project default); when both labels and nodes are nil we
// store an explicit empty placement (schedule anywhere, even if
// project has a default).
type PatchPlacementRequest struct {
	Labels map[string]string `json:"labels,omitempty"`
	Nodes  []string          `json:"nodes,omitempty"`
	// Clear=true is the explicit "drop the override, use project
	// default" signal. Otherwise sending placement at all replaces
	// the service's placement with the new value.
	Clear bool `json:"clear,omitempty"`
}

type PatchScaleRequest struct {
	Min       *int `json:"min,omitempty"`
	Max       *int `json:"max,omitempty"`
	TargetCPU *int `json:"targetCPU,omitempty"`
	// HPA speed overrides. For the two windows -1 clears the override
	// (back to the chart default) since 0 is a real value; for pods and
	// percent 0 clears it.
	ScaleUpStabilizationSeconds   *int `json:"scaleUpStabilizationSeconds,omitempty"`
	ScaleUpPods                   *int `json:"scaleUpPods,omitempty"`
	ScaleUpPercent                *int `json:"scaleUpPercent,omitempty"`
	ScaleDownStabilizationSeconds *int `json:"scaleDownStabilizationSeconds,omitempty"`
}

type PatchSleepRequest struct {
	Enabled      *bool `json:"enabled,omitempty"`
	AfterMinutes *int  `json:"afterMinutes,omitempty"`
	// WakeOn carries the must-stay-warm signal for services that
	// receive third-party callbacks (Stripe, ePay, GitHub, Slack).
	// When ExcludePaths is non-empty the deployment stays at min 1
	// regardless of scale.Min. An empty list or clear drops it.
	WakeOn *PatchWakeOnRequest `json:"wakeOn,omitempty"`
	// NonProduction: "" / "on" = non-production envs sleep when idle
	// (the default); "off" = they never sleep. nil = leave alone.
	NonProduction *string `json:"nonProduction,omitempty"`
	ServeStale    *bool   `json:"serveStale,omitempty"`
}

func wakeOn(excludePaths []string) *kube.KusoServiceWake {
	cleaned := make([]string, 0, len(excludePaths))
	for _, p := range excludePaths {
		if p = strings.TrimSpace(p); p != "" {
			cleaned = append(cleaned, p)
		}
	}
	if len(cleaned) == 0 {
		return nil
	}
	return &kube.KusoServiceWake{ExcludePaths: cleaned}
}

// validateSleepNonProduction accepts the KusoServiceSleep.NonProduction
// values: "" (default), "on", "off".
func validateSleepNonProduction(v string) error {
	switch v {
	case "", "on", kube.SleepNonProductionOff:
		return nil
	default:
		return fmt.Errorf("%w: sleep.nonProduction must be on or off (got %q)", ErrInvalid, v)
	}
}

// PatchWakeOnRequest mirrors kube.KusoServiceWake on the wire.
// Clear=true drops the override (deployment can scale to zero again).
type PatchWakeOnRequest struct {
	ExcludePaths []string `json:"excludePaths,omitempty"`
	Clear        bool     `json:"clear,omitempty"`
}

// PatchService applies the partial update from PatchServiceRequest to
// the KusoService spec. Unset fields stay as they are.
//
// Acquires the per-service mutex so a multi-tab user submitting the
// settings form (whole-list replace) can't race a delta call like
// AddDomain — without the lock, Tab A's AddDomain("x.com") landed,
// Tab B submitted the form mid-edit with domains=[], and A's domain
// vanished silently. The kube optimistic-concurrency 409 caught some
// of these but not the read-then-write window the form spans.
// RevertService decodes a stored revision payload and replays it via
// PatchService. Kept thin so the revision flow can hand us the raw
// snapshot.patch bytes without coupling it to any internal type.
func (s *Service) RevertService(ctx context.Context, project, service string, raw json.RawMessage) error {
	if len(raw) == 0 {
		return fmt.Errorf("%w: empty snapshot", ErrInvalid)
	}
	req, err := decodeRevisionPatch(raw)
	if err != nil {
		return fmt.Errorf("%w: decode snapshot: %v", ErrInvalid, err)
	}
	_, err = s.PatchService(ctx, project, service, req)
	return err
}

func (s *Service) PatchService(ctx context.Context, project, service string, req PatchServiceRequest) (*kube.KusoService, error) {
	return s.patchService(ctx, project, service, req, false)
}

// newEnvHosts are the hosts one environment is about to start serving.
type newEnvHosts struct {
	env       string
	generated []string
	domains   []ServiceDomain
}

func (n newEnvHosts) all() []string {
	out := slices.Clone(n.generated)
	for _, d := range n.domains {
		out = append(out, d.Host)
	}
	return out
}

// hostsOfNewRuntime lists what the service's environments start to serve when
// req makes a web service of it: propagateServiceChange then gives every
// environment without a host its generated one, and production the service's
// domains. A worker's domains are served by nothing until then, so someone
// else may hold them by now. A patch that names the runtime the service
// already has counts: it finishes a propagation that stopped half way.
func (s *Service) hostsOfNewRuntime(ctx context.Context, project, service string, cur *kube.KusoService, req PatchServiceRequest) ([]newEnvHosts, error) {
	if req.Runtime == nil || *req.Runtime == "worker" {
		return nil, nil
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	proj, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}
	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, ns, map[string]string{labelProject: project, labelService: service})
	if err != nil {
		return nil, fmt.Errorf("list envs: %w", err)
	}
	var domains []ServiceDomain
	if req.Domains != nil {
		domains = *req.Domains
	} else {
		for _, d := range cur.Spec.Domains {
			domains = append(domains, ServiceDomain(d))
		}
	}
	var out []newEnvHosts
	for i := range envs {
		if n, any := firstHostsOf(&envs[i], project, service, proj.Spec.BaseDomain, domains); any {
			out = append(out, n)
		}
	}
	return out, nil
}

// firstHostsOf is what a hostless env of a web service is given: its
// generated host and, for production, the service's domains.
func firstHostsOf(env *kube.KusoEnvironment, project, service, baseDomain string, domains []ServiceDomain) (newEnvHosts, bool) {
	host := webHostForEnv(env, project, service, baseDomain)
	if env.Spec.Host != "" || host == "" {
		return newEnvHosts{}, false
	}
	n := newEnvHosts{env: env.Name, generated: []string{host}}
	if scope := env.Labels[labelEnv]; scope == "" || scope == "production" {
		n.domains = domains
	}
	return n, true
}

// claimFirstHosts checks, under the host lock, the hosts the propagation is
// about to give env. Every path that writes them comes through here: the
// patch, which has checked already and holds the lock, and a later patch or
// the repair loop finishing what one left. Those take the lock under the
// service lock; when it is busy the env fails and is tried again.
//
// held is the context of the lock, for the write; checked are the hosts, in
// lower case, that the write may hand out.
func (s *Service) claimFirstHosts(ctx context.Context, ns, project, service string, svc *kube.KusoService, env *kube.KusoEnvironment, baseDomain string) (held context.Context, checked map[string]bool, unlock func(), err error) {
	var domains []ServiceDomain
	for _, d := range svc.Spec.Domains {
		domains = append(domains, ServiceDomain(d))
	}
	n, any := firstHostsOf(env, project, service, baseDomain, domains)
	if !any {
		return ctx, nil, func() {}, nil
	}
	held, unlock, err = s.lockHosts(ctx, ns, env.Name, n.all()...)
	if err != nil {
		return ctx, nil, nil, err
	}
	if err := s.checkNewHostsFree(held, project, service, n.env, n.generated, n.domains); err != nil {
		unlock()
		return ctx, nil, nil, err
	}
	checked = map[string]bool{}
	for _, h := range n.all() {
		checked[strings.ToLower(strings.TrimSpace(h))] = true
	}
	return held, checked, unlock, nil
}

// errHostsMoved: the service changed between the host check and the write.
// The change stays owed and the next try checks the hosts it finds then.
var errHostsMoved = fmt.Errorf("%w: the service's runtime or domains changed while its hosts were checked; try again", ErrConflict)

// CheckPatch reports what PatchService would refuse req for, without writing
// anything. Domains another service holds are not refused: the same apply may
// be moving them.
func (s *Service) CheckPatch(ctx context.Context, project, service string, req PatchServiceRequest) error {
	_, err := s.patchService(ctx, project, service, req, true)
	return err
}

func (s *Service) patchService(ctx context.Context, project, service string, req PatchServiceRequest, checkOnly bool) (*kube.KusoService, error) {
	service = kube.ServiceShort(project, service)
	watchPaths, err := validatePatchRequest(&req)
	if err != nil {
		return nil, err
	}
	// Resolved outside the retry loop: one Secret read, not one per 409.
	pullSecretRef := ""
	if req.Image != nil && req.Image.PullSecret != nil && strings.TrimSpace(*req.Image.PullSecret) != "" {
		var err error
		if pullSecretRef, err = s.resolvePullSecret(ctx, project, *req.Image.PullSecret); err != nil {
			return nil, err
		}
	}

	var becomesWeb []newEnvHosts
	if (req.Domains != nil || req.Runtime != nil) && !checkOnly {
		cur, err := s.GetService(ctx, project, service)
		if err != nil {
			return nil, err
		}
		var hosts []string
		if req.Domains != nil {
			hosts = append(changedDomains(cur.Spec.Domains, convertDomains(*req.Domains)), owedDomains(cur)...)
		}
		if becomesWeb, err = s.hostsOfNewRuntime(ctx, project, service, cur, req); err != nil {
			return nil, err
		}
		for _, n := range becomesWeb {
			hosts = append(hosts, n.all()...)
		}
		var unlock func()
		if ctx, unlock, err = s.lockServiceHosts(ctx, project, service, hosts...); err != nil {
			return nil, err
		}
		defer unlock()
	}
	defer s.lockServiceHeld(ctx, project, service)()

	// Ensure the service exists up front so a missing CR returns the
	// same not-found error as before (the WithRetry closure below would
	// otherwise surface it as a wrapped get error).
	current, err := s.GetService(ctx, project, service)
	if err != nil {
		return nil, err
	}
	if kube.InBin(current.Annotations) {
		return nil, fmt.Errorf("%w: service %s is in the recycle bin; restore it first (kuso trash restore %s service/%s)", ErrConflict, service, project, service)
	}
	if req.Domains != nil && !checkOnly {
		if err := s.checkDomainsFree(ctx, project, service, current.Spec.Domains, *req.Domains); err != nil {
			return nil, err
		}
	}
	for _, n := range becomesWeb {
		if err := s.checkNewHostsFree(ctx, project, service, n.env, n.generated, n.domains); err != nil {
			return nil, err
		}
	}
	if req, err = req.WithKeptCommands(&current.Spec); err != nil {
		return nil, err
	}
	if req.BuildArgs != nil {
		args, err := unmaskBuildArgs(*req.BuildArgs, current.Spec.BuildArgs)
		if err != nil {
			return nil, err
		}
		req.BuildArgs = &args
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	if req.Volumes != nil {
		vols := append([]VolumePatch(nil), (*req.Volumes)...)
		if err := s.checkVolumeSizes(ctx, ns, project, current, vols); err != nil {
			return nil, err
		}
		req.Volumes = &vols
	}

	// Project default branch, resolved once for the effective-branch
	// bookkeeping in the req.Repo block below (a service with no explicit
	// repo branch tracks the project default). Best-effort: on a project
	// fetch error we fall back to "main", matching AddService's default.
	projDefaultBranch := "main"
	if proj, perr := s.Kube.GetKusoProject(ctx, s.Namespace, project); perr == nil &&
		proj.Spec.DefaultRepo != nil && proj.Spec.DefaultRepo.DefaultBranch != "" {
		projDefaultBranch = proj.Spec.DefaultRepo.DefaultBranch
	}

	// RMW under optimistic concurrency: the in-process lockService above
	// serializes writers within ONE replica but not across pods. Running
	// the whole mutation inside UpdateKusoServiceWithRetry means every
	// field edit re-applies against the freshly-fetched CR on a 409, so a
	// concurrent spec edit on another replica (or a mid-flight operator
	// status patch) can't silently clobber this save. The changed-field
	// flags are captured into `changed` for the post-update propagation.
	var changed changedFields
	var oldEffBranch, newEffBranch string
	var before PatchServiceRequest
	var undoable bool
	// A supplied repo clone token is stored ONCE here, before the retry
	// loop — storing it inside the closure would re-write the Secret on
	// every 409 retry. newRepoTokenSecret carries the resulting Secret name
	// into the closure; empty when no token was supplied.
	newRepoTokenSecret := ""
	repoLogin := kube.RepoLogin{}
	if req.Repo != nil {
		repo := *req.Repo
		if repo.URL, repoLogin, err = takeRepoLogin(repo.URL, repo.Token); err != nil {
			return nil, err
		}
		repo.Token = repoLogin.Token
		req.Repo = &repo
	}
	if req.Repo != nil && req.Repo.URL != "" && repoLogin.Token != "" && !checkOnly {
		secName, serr := s.storeRepoToken(ctx, project, service, repoLogin)
		if serr != nil {
			return nil, serr
		}
		newRepoTokenSecret = secName
	}
	var limitsFrom *kube.KusoProject
	if req.Resources != nil {
		if limitsFrom, err = s.Kube.GetKusoProject(ctx, s.Namespace, project); err != nil {
			return nil, fmt.Errorf("get project: %w", err)
		}
	}
	var replayed []byte
	mutate := func(svc *kube.KusoService) error {
		before, undoable = inversePatch(req, svc.Spec)
		resourcesBefore := svc.Spec.Resources
		var scaleBefore *kube.KusoScaleSpec
		if svc.Spec.Scale != nil {
			scaleBefore = new(*svc.Spec.Scale)
		}
		if revertOf(ctx) != "" {
			replayed, _ = json.Marshal(svc.Spec)
		}
		if req.DisplayName != nil {
			dn := strings.TrimSpace(*req.DisplayName)
			if dn != "" && !displayNameRE.MatchString(dn) {
				return fmt.Errorf("%w: display name must be 1-60 letters/digits/spaces/hyphens", ErrInvalid)
			}
			svc.Spec.DisplayName = dn
		}
		portChanged := false
		if req.Port != nil {
			svc.Spec.Port = *req.Port
			portChanged = true
		}
		runtimeChanged := false
		if req.Runtime != nil {
			svc.Spec.Runtime = *req.Runtime
			runtimeChanged = true
			// fromService only means something to a worker; left set, the
			// build poller keeps promoting the sibling's image onto it.
			if svc.Spec.Runtime != "worker" {
				svc.Spec.FromService = ""
			}
		}
		domainsChanged := false
		if req.Domains != nil {
			domains := convertDomains(*req.Domains)
			oweDomains(svc, changedDomains(svc.Spec.Domains, domains)...)
			svc.Spec.Domains = domains
			domainsChanged = true
		}
		internalChanged := false
		if req.Internal != nil {
			svc.Spec.Internal = *req.Internal
			internalChanged = true
		}
		privateEgressChanged := false
		if req.PrivateEgress != nil {
			svc.Spec.PrivateEgress = *req.PrivateEgress
			privateEgressChanged = true
		}
		platformAPIEgressChanged := false
		publicEnvChanged := false
		if req.PlatformAPIEgress != nil {
			svc.Spec.PlatformAPIEgress = *req.PlatformAPIEgress
			platformAPIEgressChanged = true
		}
		stoppedChanged := false
		if req.Stopped != nil {
			svc.Spec.Stopped = *req.Stopped
			stoppedChanged = true
		}
		// Services that already pair a single-writer volume with autoscaling
		// (the old default) keep working; only a patch that creates the
		// conflict is refused, so unrelated scale edits don't start failing.
		volumeScaleWasOK := ValidateVolumeScale(svc.Spec.Volumes, svc.Spec.Scale) == nil
		sleepScaleWasOK := validateSleepScale(svc.Spec.Sleep, svc.Spec.Scale) == nil
		scaleChanged := false
		if req.Scale != nil {
			if err := patchScale(svc, req); err != nil {
				return err
			}
			scaleChanged = true
		}
		sleepChanged := false
		if req.Sleep != nil {
			sleepChanged = true
			if svc.Spec.Sleep == nil {
				svc.Spec.Sleep = &kube.KusoServiceSleep{}
			}
			if req.Sleep.Enabled != nil {
				svc.Spec.Sleep.Enabled = *req.Sleep.Enabled
			}
			if req.Sleep.AfterMinutes != nil {
				svc.Spec.Sleep.AfterMinutes = *req.Sleep.AfterMinutes
			}
			if req.Sleep.NonProduction != nil {
				svc.Spec.Sleep.NonProduction = *req.Sleep.NonProduction
			}
			if req.Sleep.ServeStale != nil {
				svc.Spec.Sleep.ServeStale = *req.Sleep.ServeStale
			}
			if w := req.Sleep.WakeOn; w != nil {
				// Written back: the recorded patch drops an empty list.
				w.Clear = w.Clear || w.ExcludePaths != nil && len(w.ExcludePaths) == 0
				if w.Clear {
					svc.Spec.Sleep.WakeOn = nil
					scaleChanged = true
				} else if len(w.ExcludePaths) > 0 {
					svc.Spec.Sleep.WakeOn = wakeOn(w.ExcludePaths)
					// Changing wakeOn affects effective replicaCount —
					// treat as a scale change so propagation re-stamps
					// env.spec.replicaCount.
					scaleChanged = true
				}
			}
		}
		if (req.Scale != nil || req.Sleep != nil) && sleepScaleWasOK {
			if err := validateSleepScale(svc.Spec.Sleep, svc.Spec.Scale); err != nil {
				return err
			}
		}
		volumesChanged := false
		if req.Repo != nil {
			// Effective-branch bookkeeping for the post-update env
			// restamp (recomputed on every retry attempt): a service
			// with no explicit repo branch tracks the project default.
			oldEffBranch = projDefaultBranch
			if svc.Spec.Repo != nil && svc.Spec.Repo.DefaultBranch != "" {
				oldEffBranch = svc.Spec.Repo.DefaultBranch
			}
			if err := patchRepo(svc, req, newRepoTokenSecret); err != nil {
				return err
			}
			newEffBranch = projDefaultBranch
			if svc.Spec.Repo != nil && svc.Spec.Repo.DefaultBranch != "" {
				newEffBranch = svc.Spec.Repo.DefaultBranch
			}
		}
		if req.PrivateSubmodules != nil {
			if svc.Spec.Repo == nil || svc.Spec.Repo.URL == "" {
				if len(*req.PrivateSubmodules) > 0 {
					return fmt.Errorf("%w: private submodules need a service that builds from a git repository", ErrInvalid)
				}
			} else {
				list, err := kube.SubmoduleRepos(svc.Spec.Repo.URL, *req.PrivateSubmodules)
				if err != nil {
					return fmt.Errorf("%w: %s", ErrInvalid, err.Error())
				}
				svc.Spec.Repo.PrivateSubmodules = list
				stored := append([]string{}, list...) // the revision records these
				req.PrivateSubmodules = &stored
			}
		}
		if req.Volumes != nil {
			if err := patchVolumes(svc, *req.Volumes); err != nil {
				return err
			}
			volumesChanged = true
		}
		if (req.Volumes != nil || req.Scale != nil) && volumeScaleWasOK {
			if err := ValidateVolumeScale(svc.Spec.Volumes, svc.Spec.Scale); err != nil {
				return err
			}
		}
		requestLimitsChanged := false
		if req.RequestLimits != nil {
			next := applyRequestLimits(svc.Spec.RequestLimits, req.RequestLimits)
			requestLimitsChanged = !reflect.DeepEqual(next, svc.Spec.RequestLimits)
			svc.Spec.RequestLimits = next
		}
		resourcesChanged := false
		if req.Resources != nil {
			// Replace verbatim. An empty/nil map clears resources (chart
			// falls back to its default). The map is the k8s
			// ResourceRequirements shape, checked below.
			if len(*req.Resources) == 0 {
				svc.Spec.Resources = nil
			} else {
				svc.Spec.Resources = *req.Resources
			}
			resourcesChanged = true
		}
		// Only when this request touches scale or resources: a service
		// set up before the rule existed keeps accepting unrelated edits.
		if req.Scale != nil || req.Resources != nil {
			if err := validateNewResources(resourcesBefore, svc.Spec.Resources, scaleBefore, svc.Spec.Scale); err != nil {
				return err
			}
			if err := s.checkDefaultLimits(limitsFrom, resourcesBefore, svc.Spec.Resources); err != nil {
				return err
			}
			if err := validateScaleCeiling(svc.Spec.Scale, svc.Spec.Resources); err != nil {
				return err
			}
		}
		securityContextChanged := false
		if req.SecurityContext != nil {
			svc.Spec.SecurityContext = req.SecurityContext
			// An empty context is the explicit reset (kuso apply with
			// the block omitted): store nil, the chart default.
			if req.SecurityContext.IsDefault() {
				svc.Spec.SecurityContext = nil
			}
			securityContextChanged = true
		}
		filesChanged := false
		if req.Files != nil {
			if err := checkExpectedFiles(ctx, svc.Spec.Files); err != nil {
				return err
			}
			files, err := unmaskFiles(*req.Files, svc.Spec.Files)
			if err != nil {
				return err
			}
			if files, err = NormalizeFiles(files); err != nil {
				return err
			}
			filesChanged = !slices.Equal(files, svc.Spec.Files)
			svc.Spec.Files = files
		}
		if req.Files != nil || req.Volumes != nil {
			if err := checkFilesAndVolumes(svc.Spec.Files, svc.Spec.Volumes); err != nil {
				return err
			}
		}
		healthcheckChanged := false
		if req.Healthcheck != nil {
			hc, err := editedHealthcheck(svc.Spec.Healthcheck, *req.Healthcheck)
			if err != nil {
				return err
			}
			svc.Spec.Healthcheck = hc
			healthcheckChanged = true
		}
		if req.StopGraceSeconds != nil && *req.StopGraceSeconds != svc.Spec.StopGraceSeconds {
			if err := validateStopGrace(*req.StopGraceSeconds); err != nil {
				return err
			}
			svc.Spec.StopGraceSeconds = *req.StopGraceSeconds
			healthcheckChanged = true // mirrored to every env like the probes
		}
		if req.TCPLiveness != nil && *req.TCPLiveness != svc.Spec.TCPLiveness {
			svc.Spec.TCPLiveness = *req.TCPLiveness
			healthcheckChanged = true // same probe block, same propagation
		}
		imageChanged := false
		placementChanged := false
		if req.Placement != nil {
			if req.Placement.Clear {
				svc.Spec.Placement = nil
			} else {
				svc.Spec.Placement = &kube.KusoPlacement{
					Labels: req.Placement.Labels,
					Nodes:  req.Placement.Nodes,
				}
				// Block the save when the requested placement matches no
				// nodes — otherwise pods would land in Pending forever and
				// the user would have to debug it through events. The hard
				// requirement was the explicit ask: better to refuse than
				// silently misbehave.
				if err := s.validatePlacement(ctx, svc.Spec.Placement); err != nil {
					return err
				}
			}
			placementChanged = true
		}
		if req.Previews != nil {
			svc.Spec.Previews = applyPreviews(svc.Spec.Previews, req.Previews)
		}
		if req.DependencyUpdates != nil {
			svc.Spec.DependencyUpdates = applyDependencyUpdates(svc.Spec.DependencyUpdates, req.DependencyUpdates)
		}
		if req.Static != nil {
			// Validate before stamping — the build controller interpolates
			// these fields into shell contexts (the static heredoc). Mirror
			// the AddService create path.
			if err := validateStaticSpec(req.Static); err != nil {
				return err
			}
			svc.Spec.Static = toStaticSpec(req.Static)
		}
		if req.Buildpacks != nil {
			if err := validateBuildpacksSpec(req.Buildpacks); err != nil {
				return err
			}
			svc.Spec.Buildpacks = toBuildpacksSpec(req.Buildpacks)
		}
		if req.Image != nil {
			before := svc.Spec.Image
			if err := patchImage(svc, project, req, pullSecretRef); err != nil {
				return err
			}
			// Saving the same tag again restarts nothing.
			if sameTag(before, svc.Spec.Image) {
				svc.Spec.Image.SetArchs(before.RunsOn())
			} else if err := s.setImageArchs(ctx, project, svc.Spec.Image, nil); err != nil {
				return err
			}
			imageChanged = true
		}
		// A new environment would start on the image of a service that
		// builds its own.
		if runtimeChanged && svc.Spec.Runtime != "image" && svc.Spec.Runtime != "worker" {
			svc.Spec.Image = nil
		}
		if req.Dockerfile != nil {
			if err := validateDockerfile(*req.Dockerfile); err != nil {
				return err
			}
			svc.Spec.Dockerfile = *req.Dockerfile
		}
		if req.WatchPaths != nil {
			svc.Spec.WatchPaths = watchPaths
		}
		commandChanged := false
		if req.Command != nil {
			svc.Spec.Command = *req.Command
			commandChanged = true
		}
		releaseChanged := false
		if req.Release != nil {
			if err := patchRelease(svc, req); err != nil {
				return err
			}
			releaseChanged = true
		}
		snapshotChanged := false
		if req.SnapshotBeforeDeploy != nil && svc.Spec.SnapshotBeforeDeploy != *req.SnapshotBeforeDeploy {
			svc.Spec.SnapshotBeforeDeploy = *req.SnapshotBeforeDeploy
			snapshotChanged = true
		}
		if req.StrictBuildSecrets != nil {
			svc.Spec.StrictBuildSecrets = *req.StrictBuildSecrets
		}
		if req.WaitForCI != nil {
			svc.Spec.WaitForCI = *req.WaitForCI
		}
		if req.AutoDeployPaused != nil {
			svc.Spec.AutoDeployPaused = *req.AutoDeployPaused
		}
		if req.Uptime != nil {
			up := kube.KusoServiceUptime{}
			if svc.Spec.Uptime != nil {
				up = *svc.Spec.Uptime
			}
			if req.Uptime.Disabled != nil {
				up.Disabled = *req.Uptime.Disabled
			}
			if req.Uptime.Path != nil {
				path, err := normalizeUptimePath(*req.Uptime.Path)
				if err != nil {
					return err
				}
				up.Path = path
			}
			if up == (kube.KusoServiceUptime{}) {
				svc.Spec.Uptime = nil
			} else {
				svc.Spec.Uptime = &up
			}
		}
		if req.Verify != nil {
			v, err := applyVerify(svc.Spec.Verify, req.Verify)
			if err != nil {
				return err
			}
			svc.Spec.Verify = v
		}
		// Build-time env config. Wholesale replace on a non-nil pointer
		// (declarative reset); leave alone when omitted.
		//
		// BuildArgs really is build-only: builds.Create reads it off the
		// service spec and nothing on the env CR consumes it.
		if req.BuildArgs != nil {
			svc.Spec.BuildArgs = *req.BuildArgs
		}
		// PublicEnv is NOT build-only, despite living next to BuildArgs.
		// The build bakes __KUSO_RUNTIME_<KEY>__ sentinels from the
		// service spec, but the chart substitutes them at pod start from
		// the ENV CR — so it needs a changedFields entry or a
		// publicEnv-only PATCH never reaches a pod and the browser gets
		// the raw sentinel strings.
		if req.PublicEnv != nil {
			svc.Spec.PublicEnv = *req.PublicEnv
			publicEnvChanged = true
		}
		// Capture which fields changed for the post-update propagation.
		// Recomputed on every retry attempt — deterministic from req.
		changed = changedFields{
			Image:             imageChanged,
			Placement:         placementChanged,
			Volumes:           volumesChanged,
			Port:              portChanged,
			Scale:             scaleChanged,
			Domains:           domainsChanged,
			Internal:          internalChanged,
			Runtime:           runtimeChanged,
			PrivateEgress:     privateEgressChanged,
			PlatformAPIEgress: platformAPIEgressChanged,
			PublicEnv:         publicEnvChanged,
			Stopped:           stoppedChanged,
			Sleep:             sleepChanged,
			Release:           releaseChanged,
			Snapshot:          snapshotChanged,
			Command:           commandChanged,
			Resources:         resourcesChanged,
			SecurityContext:   securityContextChanged,
			RequestLimits:     requestLimitsChanged,
			Healthcheck:       healthcheckChanged,
			Files:             filesChanged,
		}
		// Envs still tracking the old effective branch follow the repo
		// edit; envs on other branches (PR previews, custom env-groups)
		// stay pinned.
		if req.Repo != nil && oldEffBranch != newEffBranch {
			changed.BranchFrom, changed.BranchTo = oldEffBranch, newEffBranch
		}
		markPropagation(svc, changed)
		return nil
	}
	if checkOnly {
		raw, err := json.Marshal(current)
		if err != nil {
			return nil, err
		}
		var next kube.KusoService
		if err := json.Unmarshal(raw, &next); err != nil {
			return nil, err
		}
		return &next, mutate(&next)
	}
	updated, err := s.updateOwnedServiceWithRetry(ctx, ns, project, service, mutate)
	if err != nil {
		return nil, fmt.Errorf("update service: %w", err)
	}

	// Single chokepoint for service → env propagation. Lists envs
	// once and writes each env once with every changed field. The
	// chart still reads the env CR exclusively (it doesn't merge
	// service+env), so this stays load-bearing until a future
	// helm-chart change can fold the merge in.
	//
	// A propagation failure does NOT roll back the service spec: the
	// service is the durable record and its marker keeps the repair loop
	// on it. The caller is told at the end.
	propagateErr := s.propagateChangedToEnvs(ctx, ns, project, service, updated, changed)
	if propagateErr != nil {
		slog.ErrorContext(ctx, "propagate: service spec saved but env propagation incomplete",
			"project", project, "service", service, "err", propagateErr)
	}
	// spec.domains is only a template; routing reads the env CR. Mirror
	// the diff onto production the same way AddDomain/RemoveDomain do, or
	// a PATCH (and `kuso apply`) reports success while no Ingress changes.
	var domainErr error
	if changed.Domains {
		domainErr = s.settleDomains(ctx, ns, project, service, updated, owedDomains(updated))
	}
	// Recorded even when propagation above failed — the spec change is real.
	if now, _ := json.Marshal(updated.Spec); s.RecordRevision != nil && !bytes.Equal(now, replayed) {
		s.recordPatch(ctx, project, service, req, before, undoable)
	}
	if domainErr != nil {
		return updated, errors.Join(fmt.Errorf("mirror domains to production env: %w", domainErr), propagateErr)
	}
	return updated, propagateErr
}

func patchScale(svc *kube.KusoService, req PatchServiceRequest) error {
	if svc.Spec.Scale == nil {
		svc.Spec.Scale = &kube.KusoScaleSpec{}
	}
	if req.Scale.Min != nil {
		svc.Spec.Scale.SetMin(*req.Scale.Min)
	}
	if req.Scale.Max != nil {
		svc.Spec.Scale.Max = *req.Scale.Max
	}
	if sc := svc.Spec.Scale; (req.Scale.Min != nil || req.Scale.Max != nil) && sc.Max > 0 && sc.MinValue() > sc.Max {
		return fmt.Errorf("%w: scale.min (%d) must not exceed scale.max (%d); change both together", ErrInvalid, sc.MinValue(), sc.Max)
	}
	if req.Scale.TargetCPU != nil {
		svc.Spec.Scale.TargetCPU = *req.Scale.TargetCPU
	}
	if v := req.Scale.ScaleUpStabilizationSeconds; v != nil {
		svc.Spec.Scale.ScaleUpStabilizationSeconds = windowOverride(*v)
	}
	if v := req.Scale.ScaleDownStabilizationSeconds; v != nil {
		svc.Spec.Scale.ScaleDownStabilizationSeconds = windowOverride(*v)
	}
	if req.Scale.ScaleUpPods != nil {
		svc.Spec.Scale.ScaleUpPods = *req.Scale.ScaleUpPods
	}
	if req.Scale.ScaleUpPercent != nil {
		svc.Spec.Scale.ScaleUpPercent = *req.Scale.ScaleUpPercent
	}
	return nil
}

// patchRepo points svc at req.Repo. newRepoTokenSecret is the Secret a token
// supplied with it was stored in, "" for none.
func patchRepo(svc *kube.KusoService, req PatchServiceRequest, newRepoTokenSecret string) error {
	// Replace (not merge) — the user's intent when editing the
	// repo URL is "this is the new source," not "merge with the
	// old path." Empty URL clears the repo.
	if req.Repo.URL == "" {
		svc.Spec.Repo = nil
		delete(svc.Annotations, kube.AnnotationGithubRepo)
	} else {
		if err := validateRepoPath(req.Repo.Path); err != nil {
			return err
		}
		// Round-trip credential preservation: API reads redact
		// deploy-token userinfo from repo URLs, so a patch that
		// echoes the redacted URL back (same repo, no creds)
		// keeps the stored credentials instead of clobbering
		// them. A genuinely different URL replaces them.
		effURL := req.Repo.URL
		if svc.Spec.Repo != nil {
			stored := svc.Spec.Repo.URL
			if req.Repo.Token == "" && kube.RepoURLEchoesRedacted(stored, effURL) {
				// Redacted echo (current OR legacy redaction
				// form) — keep the stored URL, userinfo intact.
				effURL = stored
			}
		}
		ref := &kube.KusoRepoRef{
			URL:           effURL,
			DefaultBranch: req.Repo.Branch,
			Path:          req.Repo.Path,
			Provider:      req.Repo.Provider,
		}
		// Preserve an existing TokenSecret across a repo edit that
		// doesn't supply a new token (e.g. changing the branch) — but
		// only on the same host: git offers the credential to whoever
		// answers 401, so a token must not follow the repo elsewhere.
		if svc.Spec.Repo != nil && sameRepoHost(svc.Spec.Repo.URL, effURL) && !dropsTLS(svc.Spec.Repo.URL, effURL) {
			ref.TokenSecret = svc.Spec.Repo.TokenSecret
		}
		if svc.Spec.Repo != nil {
			ref.PrivateSubmodules = kube.SubmodulesOf(effURL, svc.Spec.Repo.PrivateSubmodules)
		}
		// A newly-supplied token was stored before the retry loop;
		// point the ref at that Secret.
		if newRepoTokenSecret != "" {
			ref.TokenSecret = newRepoTokenSecret
		}
		otherInstallation := req.Repo.InstallationID > 0 && (svc.Spec.Github == nil || svc.Spec.Github.InstallationID != req.Repo.InstallationID)
		if !editsSameRepo(svc.Spec.Repo, ref, req.Repo.Token != "" || otherInstallation) {
			delete(svc.Annotations, kube.AnnotationGithubRepo)
		}
		svc.Spec.Repo = ref
	}
	// installationId is recorded so the build path can mint a
	// fresh installation token without re-asking the user. Per-
	// service installation, separate from the project's default.
	if req.Repo.InstallationID > 0 {
		svc.Spec.Github = &kube.KusoServiceGithubSpec{InstallationID: req.Repo.InstallationID}
	}
	return nil
}

// editsSameRepo reports whether next is the GitHub repo old was, with
// another branch, path, spelling or credential (accessChanged): the id
// recorded for it still counts.
// Saving the repo as it is, on the other hand, is how a user accepts
// another repository that took over the name.
func editsSameRepo(old, next *kube.KusoRepoRef, accessChanged bool) bool {
	if old == nil || next == nil || kube.GithubFullName(old.URL) != kube.GithubFullName(next.URL) {
		return false
	}
	return accessChanged || old.URL != next.URL || old.DefaultBranch != next.DefaultBranch || cmp.Or(old.Path, ".") != cmp.Or(next.Path, ".")
}

// takeRepoLogin splits the credentials out of a repo URL. They are put back
// into one to clone, so nothing in them may end the userinfo early and name
// another host.
func takeRepoLogin(repoURL, token string) (string, kube.RepoLogin, error) {
	clean, login := kube.RepoLogin{Token: token}.OutOf(repoURL)
	fromURL := login.User
	if login.Token != token {
		fromURL += login.Token
	}
	if strings.ContainsAny(fromURL, "/?#\\@ \t\r\n\"'`$") {
		return "", kube.RepoLogin{}, fmt.Errorf("%w: the user name or token in the repo URL holds characters a URL can't carry; give the URL without them and the token separately", ErrInvalid)
	}
	return clean, login, nil
}

// dropsTLS: a stored token was given for https and must not start to travel
// in the clear because the URL was edited.
func dropsTLS(from, to string) bool {
	plain := func(u string) bool { return strings.HasPrefix(strings.ToLower(strings.TrimSpace(u)), "http://") }
	return plain(to) && !plain(from)
}

func patchVolumes(svc *kube.KusoService, volumes []VolumePatch) error {
	prevVol := make(map[string]kube.KusoVolume, len(svc.Spec.Volumes))
	for _, v := range svc.Spec.Volumes {
		prevVol[v.Name] = v
	}
	next := make([]kube.KusoVolume, 0, len(volumes))
	for _, v := range volumes {
		if v.Name == "" || v.MountPath == "" {
			return fmt.Errorf("%w: volume name + mountPath required", ErrInvalid)
		}
		// storageClass/accessMode are immutable on a bound PVC. A
		// client that echoes the list back without them must not
		// reset an existing volume to the defaults: that wedges
		// the helm upgrade.
		if old, ok := prevVol[v.Name]; ok {
			if v.StorageClass == "" {
				v.StorageClass = old.StorageClass
			}
			if v.AccessMode == "" {
				v.AccessMode = old.AccessMode
			}
		}
		bk := v.Backup.Normalized()
		if bk == nil {
			bk = prevVol[v.Name].Backup
		}
		if err := checkVolumeBackupAllowed(svc, v, bk); err != nil {
			return err
		}
		mode, err := normalizeAccessMode(v.AccessMode)
		if err != nil {
			return err
		}
		next = append(next, kube.KusoVolume{
			Name:         v.Name,
			MountPath:    v.MountPath,
			SizeGi:       v.SizeGi,
			StorageClass: v.StorageClass,
			AccessMode:   mode,
			Backup:       bk,
		})
	}
	svc.Spec.Volumes = next
	return nil
}

// patchImage applies req.Image. pullSecretRef is its resolved pull secret.
func patchImage(svc *kube.KusoService, project string, req PatchServiceRequest, pullSecretRef string) error {
	if err := validateServiceImageSpec(req.Image); err != nil {
		return err
	}
	// A service saved before this check keeps its repository; only
	// pointing it somewhere new is refused.
	if (svc.Spec.Image == nil || svc.Spec.Image.Repository != strings.TrimSpace(req.Image.Repository)) &&
		registryauth.ForeignRepo(project, req.Image.Repository) {
		return fmt.Errorf("%w: %s", ErrInvalid, registryauth.ForeignRepoReason("image.repository", project))
	}
	if strings.TrimSpace(req.Image.Repository) == "" {
		if pullSecretRef != "" {
			return fmt.Errorf("%w: image.pullSecret requires image.repository", ErrInvalid)
		}
		svc.Spec.Image = nil
	} else {
		tag := strings.TrimSpace(req.Image.Tag)
		if tag == "" {
			tag = "latest"
		}
		pullSecret := ""
		if svc.Spec.Image != nil {
			pullSecret = svc.Spec.Image.PullSecret
		}
		if req.Image.PullSecret != nil {
			pullSecret = pullSecretRef
		}
		svc.Spec.Image = &kube.KusoImage{
			Repository: strings.TrimSpace(req.Image.Repository),
			Tag:        tag,
			PullSecret: pullSecret,
		}
	}
	return nil
}

func patchRelease(svc *kube.KusoService, req PatchServiceRequest) error {
	if req.Release.Clear {
		svc.Spec.Release = nil
	} else if len(req.Release.Command) == 0 && req.Release.Rehearse != nil {
		// Only the rehearsal switch: the hook itself stays.
		if svc.Spec.Release == nil || len(svc.Spec.Release.Command) == 0 {
			return fmt.Errorf("%w: rehearse needs a release hook; set its command first", ErrInvalid)
		}
		rel := *svc.Spec.Release
		rel.Rehearse = *req.Release.Rehearse
		svc.Spec.Release = &rel
	} else if len(req.Release.Command) == 0 {
		// Empty command treated as "clear" — there's no
		// such thing as a release hook with no argv.
		svc.Spec.Release = nil
	} else {
		timeout, err := releaseTimeoutSeconds(req.Release.TimeoutSeconds, svc.Spec.Release)
		if err != nil {
			return err
		}
		rehearse := svc.Spec.Release != nil && svc.Spec.Release.Rehearse
		if req.Release.Rehearse != nil {
			rehearse = *req.Release.Rehearse
		}
		svc.Spec.Release = &kube.KusoReleaseSpec{
			Command:        req.Release.Command,
			TimeoutSeconds: timeout,
			Rehearse:       rehearse,
		}
	}
	return nil
}

// recordPatch records a revision row so the History tab can render it. Best-
// effort: a DB miss here doesn't fail the user-facing save (the
// kube write already succeeded). We store the original PATCH body
// shape so revert can replay it via the same code path.
func (s *Service) recordPatch(ctx context.Context, project, service string, req, before PatchServiceRequest, undoable bool) {
	// Wrap the request as {"patch": <req>} so RevertService can
	// peel it back the same way regardless of which mutator
	// produced the snapshot.
	//
	// The GitLab clone token must NOT ride along: PatchRepoRequest
	// documents it as "stored in a per-service Secret; never
	// persisted" — recording the raw req put the working
	// credential in the Revision row, readable by any project
	// viewer via the History endpoints. Replay doesn't need it
	// either: an empty Token leaves the stored Secret untouched.
	if req.Repo != nil && req.Repo.Token != "" {
		repoNoToken := *req.Repo
		repoNoToken.Token = ""
		req.Repo = &repoNoToken
	}
	// Same reasoning for buildArgs. They're the conventional home
	// for build-time credentials (NPM_TOKEN, private registry auth,
	// SENTRY_AUTH_TOKEN), and the Revision row is readable by any
	// project VIEWER via the History endpoints — a role that must
	// not see secret values. Keys are preserved so a revert still
	// shows which args existed; only the values are masked.
	//
	// Replay note: unlike Repo.Token (where empty means "leave the
	// stored Secret alone"), reverting to a snapshot with masked
	// buildArgs would write the sentinel as a real value. The
	// History UI surfaces these as masked and the revert path
	// treats them as non-restorable — a redacted revision is for
	// auditing what changed, not for round-tripping a credential.
	if req.BuildArgs != nil && len(*req.BuildArgs) > 0 {
		masked := make(map[string]string, len(*req.BuildArgs))
		for k := range *req.BuildArgs {
			masked[k] = revisionMaskSentinel
		}
		req.BuildArgs = &masked
	}
	if req.Files != nil {
		files := slices.Clone(*req.Files)
		MaskFiles(files)
		req.Files = &files
	}
	rec := map[string]any{"patch": newRevisionPatch(req)}
	if undoable {
		rec["before"] = newRevisionPatch(before)
	}
	if id := revertOf(ctx); id != "" {
		rec["revertOf"] = id
	}
	if snap, err := json.Marshal(rec); err == nil {
		s.RecordRevision(ctx, project, "service", service, "patch", snap)
	}
}

// mirrorDomainDiffToProduction applies the service-level domain diff to
// the production env's hosts. A missing production env is tolerated
// (service mid-create), matching AddDomain.
func (s *Service) mirrorDomainDiffToProduction(ctx context.Context, project, service string, before, after []kube.KusoDomain) error {
	prev := make(map[string]kube.KusoDomain, len(before))
	for _, d := range before {
		prev[strings.ToLower(d.Host)] = d
	}
	next := make(map[string]bool, len(after))
	tolerable := func(err error) bool {
		return err == nil || errors.Is(err, ErrNotFound) || apierrors.IsNotFound(err)
	}
	var errs []error
	for _, d := range after {
		h := strings.ToLower(d.Host)
		next[h] = true
		old, ok := prev[h]
		if ok && old.TLSSecret == d.TLSSecret && old.KusoDomainRules.Equal(d.KusoDomainRules) {
			continue
		}
		tlsSecret := ""
		if strings.HasPrefix(h, "*.") {
			tlsSecret = d.TLSSecret
		}
		put := EnvDomain{Host: h, TLSSecret: tlsSecret}
		if !strings.HasPrefix(h, "*.") {
			put.Rules = &d.KusoDomainRules
		}
		if _, err := s.PutEnvDomain(ctx, project, service, "production", put); !tolerable(err) {
			errs = append(errs, err)
		}
	}
	for h := range prev {
		if next[h] {
			continue
		}
		if _, err := s.RemoveEnvDomain(ctx, project, service, "production", h); !tolerable(err) {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

// EnvMaskSentinel is the single source of truth for the placeholder
// that replaces secret values on every read path a caller without
// secrets:read sees (env vars, notification credentials, revision
// snapshots, config-as-code export). Every WRITE path must treat this
// exact string as "not a real value" — either refusing it or resolving
// it back to the stored value — so a read-modify-write client can never
// clobber a credential with the mask. Exported (and referenced from
// handlers + spec) precisely so a cosmetic edit here cannot silently
// diverge from the write-path guards: there is only one constant.
const EnvMaskSentinel = "••••••••"

// revisionMaskSentinel replaces secret values in recorded Revision
// snapshots. Alias of EnvMaskSentinel so the History UI renders one
// consistent mask regardless of which layer did the redacting.
const revisionMaskSentinel = EnvMaskSentinel

// changedFields, propagateChangedToEnvs, and propagateBaseDomain live
// in propagate.go now — the service → env mirroring chokepoint is the
// single highest-leverage call surface in this package and reads
// better when it's not buried in this 1700-line file.

// domainHosts pulls the host strings out of a KusoDomain slice,
// dropping any empty entries. Used at env-creation time + by
// propagateChangedToEnvs (Domains branch). Returns nil for an empty
// input so the JSON serialiser drops the field entirely.
func domainHosts(domains []kube.KusoDomain) []string {
	if len(domains) == 0 {
		return nil
	}
	out := make([]string, 0, len(domains))
	for _, d := range domains {
		h := strings.TrimSpace(d.Host)
		// Wildcard hosts live in env.Spec.WildcardDomains (own Ingress,
		// pre-provisioned cert) — never in additionalHosts/tlsHosts,
		// where they'd trigger per-host cert-manager issuance.
		if h != "" && !strings.HasPrefix(h, "*.") {
			out = append(out, h)
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// wildcardDomainsOf extracts the wildcard entries of a service's
// domains list in the env-CR shape. Companion of domainHosts.
func wildcardDomainsOf(domains []kube.KusoDomain) []kube.KusoWildcardDomain {
	var out []kube.KusoWildcardDomain
	for _, d := range domains {
		h := strings.TrimSpace(d.Host)
		if strings.HasPrefix(h, "*.") && d.TLSSecret != "" {
			out = append(out, kube.KusoWildcardDomain{Host: h, TLSSecret: d.TLSSecret})
		}
	}
	return out
}

// (Per-field propagators deleted in B6. All service→env propagation
// flows through propagateChangedToEnvs above, which lists envs once
// and applies every changed field in one Update per env. Comments
// elsewhere in this file + drift.go still reference the old names
// for historical context; those are stable references, not callers.)

func convertDomains(in []ServiceDomain) []kube.KusoDomain {
	if len(in) == 0 {
		return nil
	}
	out := make([]kube.KusoDomain, len(in))
	for i, d := range in {
		out[i] = kube.KusoDomain(d)
		out[i].TLS = DomainServesTLS(out[i])
	}
	return out
}

func convertEnvVars(in []EnvVar) []kube.KusoEnvVar {
	if len(in) == 0 {
		return nil
	}
	out := make([]kube.KusoEnvVar, len(in))
	for i, e := range in {
		out[i] = kube.KusoEnvVar{Name: e.Name, Value: e.Value, ValueFrom: e.ValueFrom}
	}
	return out
}

// customEnvHost is the default host of a named (custom) env.
func customEnvHost(service, project, env, baseDomain string) string {
	if baseDomain == "" {
		// Instance-default domain (KUSO_DOMAIN): the user doesn't
		// own a custom suffix, so we group by project to avoid name
		// collisions across the cluster. Format:
		//   service==project:  <env>-<project>.<instance-domain>
		//   else:              <service>-<env>.<project>.<instance-domain>
		base := config.DefaultBaseDomain()
		if service == project {
			return fmt.Sprintf("%s-%s.%s", env, project, base)
		}
		return fmt.Sprintf("%s-%s.%s.%s", service, env, project, base)
	}
	// User-supplied baseDomain (the project's BaseDomain field
	// — e.g. "gadgets.example"). User owns the eTLD+1, so we just
	// stamp the env-scoped subdomain on top. No project name
	// in the host; if they wanted that they would have set
	// baseDomain = "kuso.gadgets.example".
	//   service==project: <env>.<baseDomain>  e.g. staging.gadgets.example
	//   else:             <service>-<env>.<baseDomain>
	//                     e.g. frontend-staging.gadgets.example
	if service == project {
		return fmt.Sprintf("%s.%s", env, baseDomain)
	}
	return fmt.Sprintf("%s-%s.%s", service, env, baseDomain)
}

// webHostForEnv is the host env would have been born with had its service
// not been a worker. Preview hosts belong to the PR dispatcher: "".
func webHostForEnv(env *kube.KusoEnvironment, project, service, baseDomain string) string {
	scope := env.Labels[labelEnv]
	switch {
	case env.Spec.Kind == "preview":
		return ""
	case scope == "" || scope == "production":
		return defaultHost(service, project, baseDomain)
	case env.Annotations[kube.AnnHostScheme] == "group" || kube.IsLegacyCopyEnv(env):
		// Env-group clone (or an env migrated off one): the host is the
		// group's, built from the source service's short name.
		return buildEnvHost(baseDomain, project, strings.TrimSuffix(service, "-"+scope), scope)
	default:
		return customEnvHost(service, project, scope, baseDomain)
	}
}

// defaultHost computes the auto-generated hostname for a service's
// production env.
//
//	baseDomain unset → cluster default; we prepend project as a
//	                   grouping subdomain (and service in front when
//	                   it differs from the project, otherwise we'd
//	                   get the kuso-hello-go.kuso-hello-go dupe).
//	baseDomain set   → user owns the domain; we just put the
//	                   service name in front, OR drop straight to
//	                   baseDomain when service == project (a single
//	                   apex-style mapping).
func defaultHost(service, project, baseDomain string) string {
	if baseDomain == "" {
		// No per-project base domain → fall back to the instance
		// default (KUSO_DOMAIN). project is the user-meaningful slug.
		base := config.DefaultBaseDomain()
		if service == project {
			return fmt.Sprintf("%s.%s", project, base)
		}
		return fmt.Sprintf("%s.%s.%s", service, project, base)
	}
	if service == project {
		return baseDomain
	}
	return fmt.Sprintf("%s.%s", service, baseDomain)
}

// DomainServesTLS reports whether a custom domain is actually served over
// HTTPS: wildcards via their pre-provisioned secret, everything else when
// computeTLSHosts certifies it. Domains written before the stored tls bit
// followed this say true for every host.
func DomainServesTLS(d kube.KusoDomain) bool {
	if d.TLSSecret != "" {
		return true
	}
	return isPublicFQDN(strings.ToLower(strings.TrimSpace(d.Host)))
}

// computeTLSHosts returns the subset of [primary, extras...] that's
// eligible for a Let's Encrypt cert. Used to populate
// KusoEnvironment.spec.tlsHosts so the chart's Ingress template only
// references TLS secrets for hosts we know LE can issue. Empty primary
// is dropped; duplicates are de-duped (preserving order).
func computeTLSHosts(primary string, extras []string) []string {
	all := make([]string, 0, 1+len(extras))
	if h := strings.TrimSpace(primary); h != "" {
		all = append(all, h)
	}
	all = append(all, extras...)
	out := make([]string, 0, len(all))
	seen := map[string]struct{}{}
	for _, h := range all {
		h = strings.ToLower(strings.TrimSpace(h))
		if h == "" {
			continue
		}
		if _, dup := seen[h]; dup {
			continue
		}
		if !isPublicFQDN(h) {
			continue
		}
		seen[h] = struct{}{}
		out = append(out, h)
	}
	return out
}

// isPublicFQDN reports whether host is plausibly a public-internet
// fully-qualified domain name eligible for a Let's Encrypt cert.
//
// Backed by golang.org/x/net/publicsuffix — the IANA root zone +
// Mozilla's effective-TLD list. publicsuffix.PublicSuffix returns
// the registered suffix and whether it's an ICANN-managed real TLD.
// We accept only ICANN-managed suffixes; private suffixes (e.g.
// "blogspot.com" — registered through publicsuffix.org but not real
// TLDs) are still fine because those have a real TLD up the chain.
//
// Catches the v0.9.5 footgun where a user types their project name
// as the baseDomain (e.g. "demo") and kuso happily generates
// "<service>.demo" hostnames that LE then rejects with "DNS problem".
func isPublicFQDN(host string) bool {
	host = strings.TrimSpace(strings.ToLower(host))
	if host == "" {
		return false
	}
	if !strings.Contains(host, ".") {
		return false
	}
	suffix, icann := publicsuffix.PublicSuffix(host)
	if !icann {
		return false
	}
	// Host must be more specific than the suffix itself — i.e. you
	// can't get a cert for "com" or "co.uk" alone.
	if host == suffix {
		return false
	}
	return true
}

// sameRepoHost reports whether two repo URLs point at the same git host.
// Unparseable or scp-style (git@host:path) URLs only match when identical.
func sameRepoHost(a, b string) bool {
	ua, errA := url.Parse(strings.TrimSpace(a))
	ub, errB := url.Parse(strings.TrimSpace(b))
	if errA != nil || errB != nil || ua.Host == "" || ub.Host == "" {
		return a == b
	}
	return strings.EqualFold(ua.Host, ub.Host)
}

// repoTokenSecretName is the per-service Secret that holds a repo clone
// token (GitLab token, GitHub PAT): <project>-<service>-repo-token.
func repoTokenSecretName(project, service string) string {
	return project + "-" + service + "-repo-token"
}

// repoTokenReferencedElsewhere reports whether any KusoService in ns other
// than exceptFQN points spec.repo.tokenSecret at name. The project's are read
// live: a stale cache here would delete a token production still clones with.
func (s *Service) repoTokenReferencedElsewhere(ctx context.Context, ns, project, name, exceptFQN string) (bool, error) {
	uses := false
	see := func(u *unstructured.Unstructured) {
		if u.GetName() == exceptFQN {
			return
		}
		if tok, _, _ := unstructured.NestedString(u.Object, "spec", "repo", "tokenSecret"); tok == name {
			uses = true
		}
	}
	items, err := s.Kube.LiveProjectCRs(ctx, kube.GVRServices, ns, project)
	if err != nil {
		return false, fmt.Errorf("list services for repo token %s: %w", name, err)
	}
	for i := range items {
		see(&items[i])
	}
	// Other projects are refused this project's Secrets; one that has it
	// anyway had it for long.
	if err := s.Kube.EachCR(ctx, kube.GVRServices, ns, see); err != nil {
		return false, fmt.Errorf("list services for repo token %s: %w", name, err)
	}
	return uses, nil
}

func (s *Service) deleteRepoTokenSecret(ctx context.Context, ns, project, service string) error {
	if s.Kube.Clientset == nil {
		return nil
	}
	if err := s.Kube.DeleteOwnedSecret(ctx, ns, project, repoTokenSecretName(project, service)); err != nil {
		return fmt.Errorf("delete repo token: %w", err)
	}
	return nil
}

func (s *Service) deleteDeployHookSecret(ctx context.Context, ns, project, service string) error {
	if s.Kube.Clientset == nil {
		return nil
	}
	if err := s.Kube.DeleteOwnedSecret(ctx, ns, project, builds.DeployHookSecretName(project, service)); err != nil {
		return fmt.Errorf("delete deploy hook: %w", err)
	}
	return nil
}

// storeRepoToken upserts the per-service repo-token Secret with the given
// clone login and returns the Secret name. The token is stored ONLY here — never on the CR, never returned on
// read.
func (s *Service) storeRepoToken(ctx context.Context, project, service string, login kube.RepoLogin) (string, error) {
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return "", err
	}
	name := repoTokenSecretName(project, service)
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      name,
			Namespace: ns,
			Labels: map[string]string{
				"app.kubernetes.io/managed-by":  "kuso-server",
				"kuso.sislelabs.com/project":    project,
				"kuso.sislelabs.com/service":    service,
				"kuso.sislelabs.com/repo-token": "true",
			},
		},
		Type: corev1.SecretTypeOpaque,
		// Write Data (bytes) rather than StringData: the real API server
		// converts StringData→Data, but the fake clientset used in tests
		// does not, so Data keeps prod + tests consistent.
		Data: login.SecretData(),
	}
	_, err = s.Kube.CreateProjectSecret(ctx, ns, sec)
	if apierrors.IsAlreadyExists(err) {
		cur, gerr := s.Kube.GetOwnedSecret(ctx, ns, project, name)
		if errors.Is(gerr, kube.ErrNotOwned) {
			return "", fmt.Errorf("%w: secret %s belongs to another project", ErrConflict, name)
		}
		if gerr != nil {
			return "", fmt.Errorf("read repo token secret %s/%s: %w", ns, name, gerr)
		}
		sec.ResourceVersion = cur.ResourceVersion
		_, uerr := s.Kube.Clientset.CoreV1().Secrets(ns).Update(ctx, sec, metav1.UpdateOptions{})
		if uerr != nil {
			return "", fmt.Errorf("update repo token secret %s/%s: %w", ns, name, uerr)
		}
		return name, nil
	}
	if err != nil {
		return "", fmt.Errorf("create repo token secret %s/%s: %w", ns, name, err)
	}
	return name, nil
}

// normalizeUptimePath validates a service's uptime-check path. "" clears
// it. The check always targets the env's own in-cluster host, so the
// path must be a plain absolute path.
// normalizeHealthcheck validates a health-check edit. An empty path means
// "no HTTP check" and returns nil so the chart falls back to TCP probes.
// Bounds keep a typo from rendering a probe that kills every pod (a 0s
// timeout) or never fires (a period of hours).
func normalizeHealthcheck(hc kube.KusoHealthcheck) (*kube.KusoHealthcheck, error) {
	hc.Path = strings.TrimSpace(hc.Path)
	if hc.Path == "" {
		return nil, nil
	}
	if len(hc.Path) > 512 {
		return nil, fmt.Errorf("%w: healthcheck.path is longer than 512 characters", ErrInvalid)
	}
	if !strings.HasPrefix(hc.Path, "/") || strings.HasPrefix(hc.Path, "//") || strings.ContainsAny(hc.Path, " \t\r\n\\") {
		return nil, fmt.Errorf("%w: healthcheck.path must be an absolute path like /health", ErrInvalid)
	}
	if hc.Port < 0 || hc.Port > 65535 {
		return nil, fmt.Errorf("%w: healthcheck.port must be between 1 and 65535", ErrInvalid)
	}
	bounds := []struct {
		name string
		v    int32
		max  int32
	}{
		{"initialDelaySeconds", hc.InitialDelaySeconds, 3600},
		{"periodSeconds", hc.PeriodSeconds, 300},
		{"timeoutSeconds", hc.TimeoutSeconds, 60},
		{"failureThreshold", hc.FailureThreshold, 30},
		{"livenessFailureThreshold", hc.LivenessFailureThreshold, 120},
	}
	for _, b := range bounds {
		if b.v < 0 || b.v > b.max {
			return nil, fmt.Errorf("%w: healthcheck.%s must be between 1 and %d", ErrInvalid, b.name, b.max)
		}
	}
	if hc.LivenessPath = strings.TrimSpace(hc.LivenessPath); hc.LivenessPath != "" {
		if _, err := normalizeHealthcheck(kube.KusoHealthcheck{Path: hc.LivenessPath}); err != nil {
			return nil, fmt.Errorf("livenessPath: %w", err)
		}
	}
	if hc.PeriodSeconds > 0 && hc.TimeoutSeconds > hc.PeriodSeconds {
		return nil, fmt.Errorf("%w: healthcheck.timeoutSeconds can't be longer than periodSeconds", ErrInvalid)
	}
	return &hc, nil
}

// livenessPatience is how long a service's first HTTP health check lets the
// path fail before pods are restarted: long enough for a database the path
// asks to come back.
const livenessPatience = 120

// editedHealthcheck is what an edit of the health check saves. cur is the one
// saved now. A service that gets its first one waits livenessPatience before
// restarts; a later edit that doesn't name the threshold keeps the saved one.
func editedHealthcheck(cur *kube.KusoHealthcheck, want kube.KusoHealthcheck) (*kube.KusoHealthcheck, error) {
	hc, err := normalizeHealthcheck(want)
	if err != nil || hc == nil || hc.LivenessFailureThreshold > 0 {
		return hc, err
	}
	if cur != nil && cur.Path != "" {
		hc.LivenessFailureThreshold = cur.LivenessFailureThreshold
	} else if hc.FailureThreshold == 0 {
		period := cmp.Or(hc.PeriodSeconds, 10)
		hc.LivenessFailureThreshold = max(3, (livenessPatience+period-1)/period)
	}
	return hc, nil
}

// maxStopGrace also bounds how long a node drain waits (pkgupdates).
const maxStopGrace = 600

func validateStopGrace(s int) error {
	if s < 0 || s > maxStopGrace {
		return fmt.Errorf("%w: stopGraceSeconds must be between 0 and %d", ErrInvalid, maxStopGrace)
	}
	return nil
}

func normalizeUptimePath(p string) (string, error) {
	p = strings.TrimSpace(p)
	if p == "" {
		return "", nil
	}
	if len(p) > 512 {
		return "", fmt.Errorf("%w: uptime.path is longer than 512 characters", ErrInvalid)
	}
	if !strings.HasPrefix(p, "/") || strings.HasPrefix(p, "//") || strings.ContainsAny(p, " \t\r\n\\") {
		return "", fmt.Errorf("%w: uptime.path must be an absolute path like /health", ErrInvalid)
	}
	return p, nil
}

// validatePatchRequest checks a patch without reading anything, and
// normalizes its domains in place. It returns the normalized watch paths.
func validatePatchRequest(req *PatchServiceRequest) ([]string, error) {
	if err := validateDependencyUpdates(req.DependencyUpdates); err != nil {
		return nil, err
	}
	if err := kube.ValidateSecurityContext(req.SecurityContext); err != nil {
		return nil, fmt.Errorf("%w: %s", ErrInvalid, err.Error())
	}
	if req.Sleep != nil && req.Sleep.NonProduction != nil {
		if err := validateSleepNonProduction(*req.Sleep.NonProduction); err != nil {
			return nil, err
		}
	}
	if err := validateRequestLimits(req.RequestLimits); err != nil {
		return nil, err
	}
	// BuildArgs keys must be POSIX identifiers (they become KUSO_BA_<KEY>
	// container vars + `--opt build-arg:KEY=` / `ENV KEY VALUE` at render).
	// Reject a bad key at the API boundary rather than silently dropping it
	// at render (buildArgsContainerVars re-validates as defense-in-depth).
	if req.BuildArgs != nil {
		if err := validateBuildArgs(*req.BuildArgs); err != nil {
			return nil, err
		}
	}
	var watchPaths []string
	if req.WatchPaths != nil {
		var err error
		if watchPaths, err = normalizeWatchPaths(*req.WatchPaths); err != nil {
			return nil, err
		}
	}
	if req.Port != nil {
		if err := validatePort(*req.Port, false); err != nil {
			return nil, err
		}
	}
	if req.Runtime != nil {
		if err := validateRuntime(*req.Runtime); err != nil {
			return nil, err
		}
	}
	if err := validateScalePatch(req.Scale); err != nil {
		return nil, err
	}
	if req.Volumes != nil {
		if err := validateVolumes(*req.Volumes); err != nil {
			return nil, err
		}
	}
	if req.Files != nil {
		if _, err := NormalizeFiles(*req.Files); err != nil {
			return nil, err
		}
	}
	if req.Domains != nil {
		doms, err := normalizeServiceDomains(*req.Domains)
		if err != nil {
			return nil, err
		}
		req.Domains = &doms
	}
	return watchPaths, nil
}

// ValidatePatch runs PatchService's checks of req against the service as
// it is now, without writing anything: what a change request runs before it
// is stored, so it isn't refused only at approval. It covers the request's
// own checks and the scale min/max pairing with the current spec; checks
// that need the full write (domains, volumes, image pull secret) still run
// at approval.
func (s *Service) ValidatePatch(ctx context.Context, project, service string, req PatchServiceRequest) error {
	if _, err := validatePatchRequest(&req); err != nil {
		return err
	}
	if req.Scale == nil || (req.Scale.Min == nil && req.Scale.Max == nil) {
		return nil
	}
	cur, err := s.GetService(ctx, project, service)
	if err != nil {
		return err
	}
	sc := kube.KusoScaleSpec{}
	if cur.Spec.Scale != nil {
		sc = *cur.Spec.Scale
	}
	if req.Scale.Min != nil {
		sc.SetMin(*req.Scale.Min)
	}
	if req.Scale.Max != nil {
		sc.Max = *req.Scale.Max
	}
	if sc.Max > 0 && sc.MinValue() > sc.Max {
		return fmt.Errorf("%w: scale.min (%d) must not exceed scale.max (%d); change both together", ErrInvalid, sc.MinValue(), sc.Max)
	}
	return nil
}

// releaseTimeoutSeconds is the timeout to store for a release hook. One saved
// above the limit before there was one may stay.
func releaseTimeoutSeconds(want int, cur *kube.KusoReleaseSpec) (int, error) {
	if want <= 0 {
		return 900, nil
	}
	if want > kube.MaxReleaseTimeoutSeconds && (cur == nil || cur.TimeoutSeconds != want) {
		return 0, fmt.Errorf("%w: release.timeoutSeconds is %d; a release hook may run for at most %d seconds (2 hours)", ErrInvalid, want, kube.MaxReleaseTimeoutSeconds)
	}
	return want, nil
}
