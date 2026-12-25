// Package crons owns the KusoCron CRD lifecycle. A cron is always
// attached to a service — it reuses the parent service's image tag
// + envFromSecrets so the recurring job runs in the same world as
// the live container (same DATABASE_URL, same REDIS_URL, etc.).
//
// CR name is "<project>-<service>-<short>" so cron crs sort next to
// their parent service in `kubectl get -n kuso`.
package crons

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/validation"

	"kuso/server/internal/cronsched"
	"kuso/server/internal/kube"
	"kuso/server/internal/redact"
	"kuso/server/internal/registryauth"
	"kuso/server/internal/registrycreds"
)

type Service struct {
	Kube       *kube.Client
	Namespace  string
	NSResolver *kube.ProjectNamespaceResolver
	// AddonConnSecrets returns the project's addon connection-secret
	// names (`<project>-<addon>-conn`). Wired from
	// addons.Service.ConnSecretsForProject in main.go, exactly like the
	// projects.Service field of the same name. Used by
	// validateOnFailureSecretRef to confirm an onFailure signing-key
	// secretRef points at a secret THIS project owns — otherwise an
	// editor on a throwaway project could name another project's
	// `<victim>-pg-conn` and exfiltrate its DB password via the HMAC
	// signature on a caller-controlled webhook (HIGH-1). May be nil in
	// tests; the deterministic project-shared / instance-shared names
	// still validate without it, and a foreign `-conn` name is rejected.
	AddonConnSecrets func(ctx context.Context, project string) ([]string, error)
	// RecordRevision, when set, is called after every successful cron
	// mutation. Same sink as projects/addons; nil disables history.
	RecordRevision func(ctx context.Context, project, kind, name, summary string, snapshot []byte)
}

func New(k *kube.Client, namespace string) *Service {
	if namespace == "" {
		namespace = "kuso"
	}
	return &Service{Kube: k, Namespace: namespace}
}

func (s *Service) nsFor(ctx context.Context, project string) string {
	if s.NSResolver == nil || project == "" {
		return s.Namespace
	}
	return s.NSResolver.NamespaceFor(ctx, project)
}

var (
	ErrNotFound = errors.New("crons: not found")
	ErrConflict = errors.New("crons: conflict")
	ErrInvalid  = errors.New("crons: invalid")
)

// imageRefRe mirrors projects.ociImageRE.
var imageRefRe = regexp.MustCompile(`^[a-zA-Z0-9._/:@-]+$`)

// ImageRef is the image a client may set on a command cron. Not
// kube.KusoImage: its digest pin belongs to build promotion.
type ImageRef struct {
	Repository string `json:"repository,omitempty"`
	Tag        string `json:"tag,omitempty"`
	PullPolicy string `json:"pullPolicy,omitempty"`
	// PullSecret references one of the project's registry credentials, by
	// registry host or Secret name.
	PullSecret string `json:"pullSecret,omitempty"`
}

// resolveImage validates a client's image and turns it into the stored
// one. Projects share a namespace by default, so the pull secret must be
// the project's own credential, not any Secret the kubelet can read there.
func (s *Service) resolveImage(ctx context.Context, project string, img *ImageRef) (*kube.KusoImage, error) {
	if err := validateImage(img); err != nil || img == nil {
		return nil, err
	}
	out := &kube.KusoImage{Repository: img.Repository, Tag: img.Tag, PullPolicy: img.PullPolicy}
	if strings.TrimSpace(img.PullSecret) == "" {
		return out, nil
	}
	name, err := registrycreds.New(s.Kube, s.nsFor(ctx, project)).Resolve(ctx, project, img.PullSecret)
	switch {
	case errors.Is(err, registrycreds.ErrNotFound), errors.Is(err, registrycreds.ErrInvalid):
		return nil, fmt.Errorf("%w: image.pullSecret: %s", ErrInvalid, err.Error())
	case err != nil:
		return nil, err
	}
	out.PullSecret = name
	return out, nil
}

// validateProbeURL keeps an http cron's URL a URL: the job hands it to curl,
// which would read "-K/etc/x" as an option and "file:///x" as a path.
func validateProbeURL(raw string) error {
	if strings.Contains(raw, "${{") {
		return fmt.Errorf("%w: url can't hold a ${{ }} reference, it is not resolved here; call a service of the project at its in-cluster address, http://<project>-<service>-production/<path>", ErrInvalid)
	}
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return fmt.Errorf("%w: url must be an http:// or https:// address", ErrInvalid)
	}
	return nil
}

func validateImage(img *ImageRef) error {
	if img == nil {
		return nil
	}
	for field, v := range map[string]string{"image.repository": img.Repository, "image.tag": img.Tag} {
		if v != "" && (len(v) > 255 || !imageRefRe.MatchString(v)) {
			return fmt.Errorf("%w: %s must be an OCI reference (letters, digits, ./_-:@; max 255 chars)", ErrInvalid, field)
		}
	}
	switch img.PullPolicy {
	case "", "Always", "IfNotPresent", "Never":
	default:
		return fmt.Errorf("%w: image.pullPolicy must be Always|IfNotPresent|Never", ErrInvalid)
	}
	return nil
}

// CRName builds "<project>-<service>-<short>" from the user-supplied
// pieces. Idempotent: a name already prefixed with "<project>-" is
// returned unchanged, mirroring CRName in the addons package.
func CRName(project, service, short string) string {
	prefix := project + "-"
	if strings.HasPrefix(short, prefix) {
		return short
	}
	// service may already be the FQN (project-service); strip the
	// project prefix before re-applying so we don't double-prefix.
	svcShort := kube.ServiceShort(project, service)
	return fmt.Sprintf("%s-%s-%s", project, svcShort, short)
}

// cronOwnedByProject reports whether a fetched cron CR actually belongs
// to project. CRName tolerates a pre-qualified name, so with overlapping
// project names ("foo" vs "foo-bar") a foo-authorized caller passing a
// name like "foo-bar-svc-nightly" resolves to foo-bar's CR — the string
// layer cannot disambiguate; only the fetched CR's spec.project (or, for
// older CRs, its project label) can. Mirrors addonOwnedByProject.
func cronOwnedByProject(c *kube.KusoCron, project string) bool {
	if c == nil {
		return false
	}
	if c.Spec.Project != "" {
		return c.Spec.Project == project
	}
	return c.Labels["kuso.sislelabs.com/project"] == project
}

// getOwned fetches the cron CR named fqn and verifies it belongs to
// project. A CR that exists under the resolved name but is owned by
// another project returns ErrNotFound — same as a missing CR, so
// existence isn't leaked. Every get/mutate/delete path that resolves a
// user-supplied cron name MUST gate on this before acting.
func (s *Service) getOwned(ctx context.Context, ns, project, fqn string) (*kube.KusoCron, error) {
	c, err := s.Kube.GetKusoCron(ctx, ns, fqn)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: cron %s", ErrNotFound, fqn)
		}
		return nil, fmt.Errorf("get cron: %w", err)
	}
	if !cronOwnedByProject(c, project) {
		return nil, fmt.Errorf("%w: cron %s", ErrNotFound, fqn)
	}
	return c, nil
}

// keepCommand resolves a command read back redacted to the stored one.
func keepCommand(in, stored []string) ([]string, error) {
	out, err := redact.KeepArgv(in, stored)
	if err != nil {
		return nil, fmt.Errorf("%w: command %v", ErrInvalid, err)
	}
	return out, nil
}

func sameImage(a, b *kube.KusoImage) bool {
	return a != nil && b != nil && a.Repository == b.Repository && cmp.Or(a.Tag, "latest") == cmp.Or(b.Tag, "latest")
}

// keepURL is keepCommand for the address of an http cron.
func keepURL(in, stored string) (string, error) {
	out, err := redact.KeepURL(in, stored)
	if err != nil {
		return "", fmt.Errorf("%w: url %v", ErrInvalid, err)
	}
	return out, nil
}

// CreateCronRequest is the body of POST /api/projects/:p/services/:s/crons.
type CreateCronRequest struct {
	Name     string   `json:"name"`
	Schedule string   `json:"schedule"`
	Command  []string `json:"command"`
	Suspend  bool     `json:"suspend,omitempty"`
	// PinImage freezes the image at create time instead of following
	// the parent service's builds. Default false = follow.
	PinImage bool `json:"pinImage,omitempty"`
	// Concurrency, default Forbid. One of Allow/Forbid/Replace.
	ConcurrencyPolicy string `json:"concurrencyPolicy,omitempty"`
	// 0 = defaulted at create time (defaultActiveDeadline); an Update
	// to 0 removes the deadline.
	ActiveDeadlineSeconds int `json:"activeDeadlineSeconds,omitempty"`
	// StartingDeadlineSeconds bounds the missed-schedule lookback so a
	// fallen-behind CronJob self-heals instead of wedging. 0 = defaulted
	// to 300 at create time.
	StartingDeadlineSeconds int `json:"startingDeadlineSeconds,omitempty"`
}

// CreateProjectCronRequest is the body of POST /api/projects/:p/crons —
// the project-scoped variant. Kind disambiguates between the three
// flavours; fields are validated per-kind.
type CreateProjectCronRequest struct {
	Name        string `json:"name"`
	DisplayName string `json:"displayName,omitempty"`
	// Kind ∈ {http, command}. Service-kind crons go through the
	// existing per-service Add flow; the canvas right-click "Add
	// cron" only ever produces the standalone variants.
	Kind     string `json:"kind"`
	Schedule string `json:"schedule"`
	// URL: required when Kind=http.
	URL string `json:"url,omitempty"`
	// Image + Command: required when Kind=command.
	Image   *ImageRef `json:"image,omitempty"`
	Command []string  `json:"command,omitempty"`
	// Optional knobs — same defaults as CreateCronRequest.
	Suspend                 bool   `json:"suspend,omitempty"`
	PinImage                bool   `json:"pinImage,omitempty"`
	ConcurrencyPolicy       string `json:"concurrencyPolicy,omitempty"`
	ActiveDeadlineSeconds   int    `json:"activeDeadlineSeconds,omitempty"`
	StartingDeadlineSeconds int    `json:"startingDeadlineSeconds,omitempty"`
	// OnFailure: optional failure webhook set at create time. Its
	// SecretRef is ownership-validated before the CR is written — same
	// guard the update path applies (HIGH-1). nil = no webhook.
	OnFailure *kube.KusoCronOnFailure `json:"onFailure,omitempty"`
}

// UpdateCronRequest is the partial-update body. Pointer fields
// distinguish "leave alone" from "set to zero".
type UpdateCronRequest struct {
	DisplayName             *string  `json:"displayName,omitempty"`
	Schedule                *string  `json:"schedule,omitempty"`
	Command                 []string `json:"command,omitempty"`
	Suspend                 *bool    `json:"suspend,omitempty"`
	PinImage                *bool    `json:"pinImage,omitempty"`
	ConcurrencyPolicy       *string  `json:"concurrencyPolicy,omitempty"`
	ActiveDeadlineSeconds   *int     `json:"activeDeadlineSeconds,omitempty"`
	StartingDeadlineSeconds *int     `json:"startingDeadlineSeconds,omitempty"`
}

// UpdateProjectCronRequest covers the kind=http and kind=command
// edit paths the canvas overlay surfaces. Service-attached crons
// stay on the per-service Update endpoint (which knows how to
// re-resolve image + envFromSecrets from the parent service env).
type UpdateProjectCronRequest struct {
	DisplayName             *string   `json:"displayName,omitempty"`
	Schedule                *string   `json:"schedule,omitempty"`
	Suspend                 *bool     `json:"suspend,omitempty"`
	PinImage                *bool     `json:"pinImage,omitempty"`
	URL                     *string   `json:"url,omitempty"`
	Image                   *ImageRef `json:"image,omitempty"`
	Command                 []string  `json:"command,omitempty"`
	ConcurrencyPolicy       *string   `json:"concurrencyPolicy,omitempty"`
	ActiveDeadlineSeconds   *int      `json:"activeDeadlineSeconds,omitempty"`
	StartingDeadlineSeconds *int      `json:"startingDeadlineSeconds,omitempty"`
	// OnFailure: nil = leave alone. Send a non-nil struct with
	// Clear=true to drop the webhook entirely.
	OnFailure *OnFailureUpdate `json:"onFailure,omitempty"`
	// ReadSecrets: the caller reads the stored command unredacted, so it may
	// run it in another image. Set by the handler.
	ReadSecrets bool `json:"-"`
}

// OnFailureUpdate is the wire shape for editing a cron's failure
// webhook. WebhookURL replaces the URL; SecretRef replaces the
// signing key reference. Clear=true takes precedence — drops the
// webhook entirely so the cron silently fails into the deployments
// tab again.
type OnFailureUpdate struct {
	WebhookURL string                 `json:"webhookURL,omitempty"`
	SecretRef  *kube.KusoSecretKeyRef `json:"secretRef,omitempty"`
	Clear      bool                   `json:"clear,omitempty"`
}

// 5-field cron expression: m h dom mon dow. Plus the * / , - ranges
// + step syntax.
//
// `?` is INTENTIONALLY excluded. The Quartz cron dialect uses `?` in
// the dom/dow slots to mean "no specific value"; kube CronJob is
// standard-cron and rejects `?` with a confusing apiserver error
// hours after submission. The pass-4 review flagged this as a
// "validator lies" bug — we accepted Quartz-form strings here only
// to have helm-operator fail in production. Symptom: cron CR
// appears to save successfully, never fires, no UI feedback.
//
// Standard 5-field grammar plus the macros in cronMacros; the
// 6-field-with-seconds form is rejected (kube CronJob takes the
// standard form, anything else is a surprise hop).
var cronExpr = regexp.MustCompile(`^[\d\*\/\,\-]+\s+[\d\*\/\,\-]+\s+[\d\*\/\,\-]+\s+[\dA-Za-z\*\/\,\-]+\s+[\dA-Za-z\*\/\,\-]+$`)

var cronMacros = map[string]bool{
	"@yearly": true, "@annually": true, "@monthly": true, "@weekly": true,
	"@daily": true, "@midnight": true, "@hourly": true,
}

// cronNames are the month and day-of-week names robfig/cron accepts in
// fields 4 and 5 (case-insensitive).
var cronNames = map[string]map[string]int{
	"month":       {"jan": 1, "feb": 2, "mar": 3, "apr": 4, "may": 5, "jun": 6, "jul": 7, "aug": 8, "sep": 9, "oct": 10, "nov": 11, "dec": 12},
	"day-of-week": {"sun": 0, "mon": 1, "tue": 2, "wed": 3, "thu": 4, "fri": 5, "sat": 6},
}

// validateSchedule returns ErrInvalid for anything that wouldn't
// pass `kubectl create cronjob --schedule=…`. Cheap — we don't
// emulate the full parser, just reject obviously-broken strings so
// the user sees the error inline instead of hitting it in helm.
func validateSchedule(s string) error {
	s = strings.TrimSpace(s)
	if s == "" {
		return fmt.Errorf("%w: schedule is required", ErrInvalid)
	}
	// kube CronJob parses with robfig/cron's standard parser, which
	// takes these descriptors (but not @every or @reboot).
	if strings.HasPrefix(s, "@") {
		if cronMacros[s] {
			return nil
		}
		return fmt.Errorf("%w: schedule %q is not a supported macro (@yearly, @monthly, @weekly, @daily, @hourly) — or use the 5-field form (e.g. `0 * * * *`)", ErrInvalid, s)
	}
	if !cronExpr.MatchString(s) {
		return fmt.Errorf("%w: schedule %q does not look like a 5-field cron expression (e.g. `*/15 * * * *`)", ErrInvalid, s)
	}
	// Shape passing the regex isn't enough: `0 25 * * *` matches the
	// grammar but hour=25 is out of range. kube CronJob accepts the CR
	// (201) then silently rejects it at reconcile — the "validator lies"
	// class of bug. Range-check each field's numeric values against the
	// standard-cron bounds so the user sees the error inline.
	fields := strings.Fields(s)
	// cronExpr already guarantees exactly five fields; belt-and-braces.
	if len(fields) != 5 {
		return fmt.Errorf("%w: schedule %q must have exactly 5 fields", ErrInvalid, s)
	}
	bounds := [5]struct {
		name     string
		min, max int
	}{
		{"minute", 0, 59},
		{"hour", 0, 23},
		{"day-of-month", 1, 31},
		{"month", 1, 12},
		{"day-of-week", 0, 6},
	}
	for i, f := range fields {
		if err := checkCronField(f, bounds[i].name, bounds[i].min, bounds[i].max); err != nil {
			return err
		}
	}
	return nil
}

// checkCronField range-checks one cron field's numeric literals against
// [min,max]. Handles the *, /step, a-b range, and a,b,c list syntax the
// regex admits — every bare integer that appears (in a range endpoint, a
// list element, or standalone) must fall in bounds. `*` and the step
// value after `/` are not range-checked (a step of 0 is the only invalid
// step and is rejected explicitly).
func checkCronField(field, name string, min, max int) error {
	invalid := func() error {
		return fmt.Errorf("%w: cron %s field %q is out of range (%d-%d)", ErrInvalid, name, field, min, max)
	}
	for _, part := range strings.Split(field, ",") {
		if part == "" {
			return invalid()
		}
		// Split off an optional step: "<value>/<step>".
		value := part
		if slash := strings.Index(part, "/"); slash >= 0 {
			step := part[slash+1:]
			if n, err := strconv.Atoi(step); err != nil || n <= 0 {
				return invalid()
			}
			value = part[:slash]
		}
		if value == "*" {
			// "*" or "*/step" — whole-range base, nothing to bound-check.
			continue
		}
		if value == "" {
			// A bare "/5" has no base; kube's parser rejects it.
			return invalid()
		}
		// Range "a-b" or a single value; names only in month/day-of-week.
		ends := strings.SplitN(value, "-", 2)
		nums := make([]int, 0, 2)
		for _, endpoint := range ends {
			n, ok := cronNames[name][strings.ToLower(endpoint)]
			if !ok {
				var err error
				if n, err = strconv.Atoi(endpoint); err != nil {
					return invalid()
				}
			}
			if n < min || n > max {
				return invalid()
			}
			nums = append(nums, n)
		}
		if len(nums) == 2 && nums[0] > nums[1] {
			return fmt.Errorf("%w: cron %s field %q has a reversed range", ErrInvalid, name, field)
		}
	}
	return nil
}

func (s *Service) List(ctx context.Context, project string) ([]kube.KusoCron, error) {
	out, err := s.Kube.ListProjectCrons(ctx, s.nsFor(ctx, project), project)
	if err != nil {
		return nil, fmt.Errorf("list crons: %w", err)
	}
	// Filter to project; helm-operator labels every CR with
	// kuso.sislelabs.com/project so we use that.
	filtered := out[:0]
	for _, c := range out {
		if c.Spec.Project == project || c.Labels["kuso.sislelabs.com/project"] == project {
			filtered = append(filtered, c)
		}
	}
	return filtered, nil
}

func (s *Service) ListForService(ctx context.Context, project, service string) ([]kube.KusoCron, error) {
	// Compare against the FQN that Spec.Service stores. Accept
	// either the user's short name or the already-prefixed FQN.
	serviceFQN := kube.ServiceFQN(project, service)
	out, err := s.List(ctx, project)
	if err != nil {
		return nil, err
	}
	filtered := out[:0]
	for _, c := range out {
		if c.Spec.Service == serviceFQN {
			filtered = append(filtered, c)
		}
	}
	return filtered, nil
}

func (s *Service) Get(ctx context.Context, project, service, name string) (*kube.KusoCron, error) {
	ns := s.nsFor(ctx, project)
	fqn := CRName(project, service, name)
	return s.getOwned(ctx, ns, project, fqn)
}

// GetProject is Get for a project-scoped cron, whose CR name has no service
// segment.
func (s *Service) GetProject(ctx context.Context, project, name string) (*kube.KusoCron, error) {
	return s.getOwned(ctx, s.nsFor(ctx, project), project, project+"-"+name)
}

func (s *Service) Add(ctx context.Context, project, service string, req CreateCronRequest) (*kube.KusoCron, error) {
	return s.add(ctx, project, service, req, false)
}

// CheckAdd reports what Add would refuse req for, without creating anything.
// The service itself may not exist yet.
func (s *Service) CheckAdd(ctx context.Context, project, service string, req CreateCronRequest) error {
	_, err := s.add(ctx, project, service, req, true)
	return err
}

func (s *Service) add(ctx context.Context, project, service string, req CreateCronRequest, checkOnly bool) (*kube.KusoCron, error) {
	if req.Name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalid)
	}
	if err := validateSchedule(req.Schedule); err != nil {
		return nil, err
	}
	if len(req.Command) == 0 {
		return nil, fmt.Errorf("%w: command is required", ErrInvalid)
	}
	if _, err := keepCommand(req.Command, nil); err != nil {
		return nil, err
	}
	policy := req.ConcurrencyPolicy
	if policy == "" {
		policy = "Forbid"
	}
	switch policy {
	case "Allow", "Forbid", "Replace":
	default:
		return nil, fmt.Errorf("%w: concurrencyPolicy must be Allow|Forbid|Replace", ErrInvalid)
	}
	if err := validateCronName(req.Name); err != nil {
		return nil, err
	}
	ns := s.nsFor(ctx, project)
	fqn := CRName(project, service, req.Name)
	if existing, err := s.Kube.GetKusoCron(ctx, ns, fqn); err == nil && existing != nil {
		return nil, fmt.Errorf("%w: cron %s already exists", ErrConflict, fqn)
	} else if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("preflight cron: %w", err)
	}
	if err := s.checkReleaseName(ctx, ns, fqn); err != nil {
		return nil, err
	}
	if checkOnly {
		return nil, nil
	}
	// Resolve image + envFromSecrets from the parent service's
	// production environment so the cron container runs the same
	// code + connects to the same DBs. The handler passes the user-
	// supplied SHORT service name; the env CR name is built from
	// the FQN ("<project>-<short>"), so we normalize here.
	serviceFQN := kube.ServiceFQN(project, service)
	prod, err := s.resolveFromProductionEnv(ctx, ns, project, serviceFQN)
	if err != nil {
		return nil, err
	}
	objMeta := metav1.ObjectMeta{
		Name: fqn,
		Labels: map[string]string{
			"kuso.sislelabs.com/project": project,
			"kuso.sislelabs.com/service": serviceFQN,
			"kuso.sislelabs.com/cron":    req.Name,
		},
	}
	// Owner ref to the parent service so kube GC cascades the cron CR
	// + its rendered CronJob when the service is deleted, even if the
	// application-level cascade in projects.DeleteService is skipped or
	// fails partway through.
	if parent, gerr := s.Kube.GetOwnedService(ctx, ns, project, serviceFQN); gerr == nil && parent != nil {
		objMeta.OwnerReferences = []metav1.OwnerReference{kube.OwnerRefForService(parent)}
	}
	privateEgress, platformAPIEgress := s.serviceEgress(ctx, ns, project, serviceFQN)
	objMeta.Annotations = kube.WithUnsetMounts(nil, prod)
	cr := &kube.KusoCron{
		ObjectMeta: objMeta,
		Spec: kube.KusoCronSpec{
			Project:                 project,
			Service:                 serviceFQN,
			Schedule:                req.Schedule,
			Command:                 req.Command,
			Suspend:                 req.Suspend,
			PinImage:                req.PinImage,
			ConcurrencyPolicy:       policy,
			ActiveDeadlineSeconds:   defaultActiveDeadline(req.ActiveDeadlineSeconds, req.Schedule, time.Now()),
			StartingDeadlineSeconds: defaultStartingDeadline(req.StartingDeadlineSeconds),
			Image:                   prod.Spec.Image,
			EnvFromSecrets:          prod.Spec.EnvFromSecrets,
			Env:                     EnvForCron(prod.Spec.EnvVars),
			Placement:               prod.Spec.Placement,
			PrivateEgress:           privateEgress,
			PlatformAPIEgress:       platformAPIEgress,
			EnvScope:                prod.Spec.EnvScope,
			SecurityContext:         prod.Spec.SecurityContext,
		},
	}
	created, err := s.Kube.CreateKusoCron(ctx, ns, cr)
	if err != nil {
		return nil, fmt.Errorf("create cron: %w", err)
	}
	s.recordRevision(ctx, project, fqn, "cron.create", "cron create ("+req.Schedule+")", nil, created)
	return created, nil
}

// AddProject creates a project-scoped (kind=http or kind=command)
// cron. Unlike Add, no parent service is required — the cron has its
// own image (kind=command) or runs the kuso-backup curl runtime
// (kind=http). The CR name is "<project>-<short>" so it doesn't
// collide with service-attached crons under "<project>-<svc>-<short>".
func (s *Service) AddProject(ctx context.Context, project string, req CreateProjectCronRequest) (*kube.KusoCron, error) {
	return s.addProject(ctx, project, req, false)
}

// CheckAddProject is CheckAdd for a project cron.
func (s *Service) CheckAddProject(ctx context.Context, project string, req CreateProjectCronRequest) error {
	_, err := s.addProject(ctx, project, req, true)
	return err
}

func (s *Service) addProject(ctx context.Context, project string, req CreateProjectCronRequest, checkOnly bool) (*kube.KusoCron, error) {
	if req.Name == "" {
		return nil, fmt.Errorf("%w: name is required", ErrInvalid)
	}
	if err := validateSchedule(req.Schedule); err != nil {
		return nil, err
	}
	if _, err := keepCommand(req.Command, nil); err != nil {
		return nil, err
	}
	if _, err := keepURL(req.URL, ""); err != nil {
		return nil, err
	}
	var image *kube.KusoImage
	switch req.Kind {
	case "http":
		if strings.TrimSpace(req.URL) == "" {
			return nil, fmt.Errorf("%w: kind=http requires url", ErrInvalid)
		}
		if err := validateProbeURL(req.URL); err != nil {
			return nil, err
		}
	case "command":
		if req.Image == nil || strings.TrimSpace(req.Image.Repository) == "" {
			return nil, fmt.Errorf("%w: kind=command requires image.repository", ErrInvalid)
		}
		if len(req.Command) == 0 {
			return nil, fmt.Errorf("%w: kind=command requires command", ErrInvalid)
		}
		var err error
		if image, err = s.resolveImage(ctx, project, req.Image); err != nil {
			return nil, err
		}
		if registryauth.ForeignRepo(project, req.Image.Repository) {
			return nil, fmt.Errorf("%w: %s", ErrInvalid, registryauth.ForeignRepoReason("image.repository", project))
		}
	default:
		return nil, fmt.Errorf("%w: kind must be http or command", ErrInvalid)
	}
	policy := req.ConcurrencyPolicy
	if policy == "" {
		policy = "Forbid"
	}
	switch policy {
	case "Allow", "Forbid", "Replace":
	default:
		return nil, fmt.Errorf("%w: concurrencyPolicy must be Allow|Forbid|Replace", ErrInvalid)
	}
	// Ownership-check the onFailure signing-key secretRef BEFORE the CR
	// is written (HIGH-1). A nil OnFailure/SecretRef carries no risk.
	if req.OnFailure != nil {
		if req.OnFailure.WebhookURL == redact.Mask {
			return nil, errMaskedWebhook
		}
		if err := s.validateOnFailureSecretRef(ctx, project, req.OnFailure.SecretRef); err != nil {
			return nil, err
		}
	}
	if err := validateCronName(req.Name); err != nil {
		return nil, err
	}
	ns := s.nsFor(ctx, project)
	// Project-scoped CR name: <project>-<short>. It shares the helm
	// release namespace with services (<project>-<svc>), addons and
	// service crons (<project>-<svc>-<short>), so checkReleaseName
	// refuses a name another kind already holds.
	fqn := project + "-" + req.Name
	if existing, err := s.Kube.GetKusoCron(ctx, ns, fqn); err == nil && existing != nil {
		return nil, fmt.Errorf("%w: cron %s already exists", ErrConflict, fqn)
	} else if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("preflight cron: %w", err)
	}
	if err := s.checkReleaseName(ctx, ns, fqn); err != nil {
		return nil, err
	}
	cr := &kube.KusoCron{
		ObjectMeta: metav1.ObjectMeta{
			Name: fqn,
			Labels: map[string]string{
				"kuso.sislelabs.com/project":   project,
				"kuso.sislelabs.com/cron":      req.Name,
				"kuso.sislelabs.com/cron-kind": req.Kind,
			},
		},
		Spec: kube.KusoCronSpec{
			Project:                 project,
			Kind:                    req.Kind,
			URL:                     strings.TrimSpace(req.URL),
			Schedule:                req.Schedule,
			Command:                 req.Command,
			Image:                   image,
			DisplayName:             req.DisplayName,
			Suspend:                 req.Suspend,
			PinImage:                req.PinImage,
			ConcurrencyPolicy:       policy,
			ActiveDeadlineSeconds:   defaultActiveDeadline(req.ActiveDeadlineSeconds, req.Schedule, time.Now()),
			StartingDeadlineSeconds: defaultStartingDeadline(req.StartingDeadlineSeconds),
			OnFailure:               req.OnFailure,
		},
	}
	// ISO-8: an unlabelled pod is "legacy" to env isolation and reaches
	// every env and every addon. A project cron (command or http) runs as
	// production: production pods and production addons, not clones or
	// credentialless addons it doesn't subscribe to. Only new crons;
	// existing ones keep their pod labels.
	cr.Spec.EnvScope = "production"
	if checkOnly {
		return cr, nil
	}
	created, err := s.Kube.CreateKusoCron(ctx, ns, cr)
	if err != nil {
		return nil, fmt.Errorf("create project cron: %w", err)
	}
	s.recordRevision(ctx, project, fqn, "cron.create", "cron create ("+req.Kind+", "+req.Schedule+")", nil, created)
	return created, nil
}

func (s *Service) Update(ctx context.Context, project, service, name string, req UpdateCronRequest) (*kube.KusoCron, error) {
	fqn := CRName(project, service, name)
	ns := s.nsFor(ctx, project)
	// Validate the schedule once outside the retry loop — it's pure
	// input validation and doesn't depend on the CR's current state.
	if req.Schedule != nil {
		if err := validateSchedule(*req.Schedule); err != nil {
			return nil, err
		}
	}
	if req.ConcurrencyPolicy != nil {
		switch *req.ConcurrencyPolicy {
		case "Allow", "Forbid", "Replace":
		default:
			return nil, fmt.Errorf("%w: concurrencyPolicy must be Allow|Forbid|Replace", ErrInvalid)
		}
	}
	updated, err := s.Kube.UpdateKusoCronWithRetry(ctx, ns, fqn, func(cr *kube.KusoCron) error {
		// Ownership guard, re-checked on every optimistic-concurrency
		// retry: CRName tolerates a pre-qualified name so a foo-authorized
		// caller can resolve foo-bar's cron. See cronOwnedByProject.
		if !cronOwnedByProject(cr, project) {
			return fmt.Errorf("%w: cron %s", ErrNotFound, fqn)
		}
		if req.DisplayName != nil {
			cr.Spec.DisplayName = strings.TrimSpace(*req.DisplayName)
		}
		if req.Schedule != nil {
			cr.Spec.Schedule = *req.Schedule
		}
		if req.Command != nil {
			cmd, err := keepCommand(req.Command, cr.Spec.Command)
			if err != nil {
				return err
			}
			cr.Spec.Command = cmd
		}
		if req.Suspend != nil {
			cr.Spec.Suspend = *req.Suspend
		}
		if req.PinImage != nil {
			cr.Spec.PinImage = *req.PinImage
		}
		if req.ConcurrencyPolicy != nil {
			cr.Spec.ConcurrencyPolicy = *req.ConcurrencyPolicy
		}
		if req.ActiveDeadlineSeconds != nil {
			cr.Spec.ActiveDeadlineSeconds = *req.ActiveDeadlineSeconds
		}
		if req.StartingDeadlineSeconds != nil {
			cr.Spec.StartingDeadlineSeconds = *req.StartingDeadlineSeconds
		}
		return nil
	})
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: cron %s", ErrNotFound, fqn)
		}
		return nil, fmt.Errorf("update cron: %w", err)
	}
	fields := req.changedFields()
	s.recordRevision(ctx, project, fqn, "cron.update", updateSummary(fields), fields, updated)
	return updated, nil
}

// maxCronJobNameLen is kube's CronJob name limit: the controller appends
// an 11-character suffix to name each Job, and the result must fit 63.
const maxCronJobNameLen = 52

// validateCronName requires a DNS-1123 label. A name like "Nightly Job!"
// reached the apiserver and came back as a bare 500.
func validateCronName(name string) error {
	if errs := validation.IsDNS1123Label(name); len(errs) > 0 {
		return fmt.Errorf("%w: cron name %q must be lowercase letters, digits and '-' (%s)", ErrInvalid, name, strings.Join(errs, "; "))
	}
	return nil
}

// checkReleaseName refuses a cron CR name helm or kube can't render, or
// one a service or addon already uses as its helm release: the second
// CR would never install while the API reported 201.
func (s *Service) checkReleaseName(ctx context.Context, ns, fqn string) error {
	if err := kube.ValidateReleaseName(fqn); err != nil {
		return fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if len(fqn) > maxCronJobNameLen {
		return fmt.Errorf("%w: cron %q is %d characters; a CronJob name must be at most %d — use a shorter name", ErrInvalid, fqn, len(fqn), maxCronJobNameLen)
	}
	if _, err := s.Kube.GetKusoService(ctx, ns, fqn); err == nil {
		return fmt.Errorf("%w: %s is already used by a service", ErrConflict, fqn)
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("preflight service name: %w", err)
	}
	if _, err := s.Kube.GetKusoAddon(ctx, ns, fqn); err == nil {
		return fmt.Errorf("%w: %s is already used by an addon", ErrConflict, fqn)
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("preflight addon name: %w", err)
	}
	if _, err := s.Kube.GetKusoEnvironment(ctx, ns, fqn); err == nil {
		return fmt.Errorf("%w: %s is already used by an environment", ErrConflict, fqn)
	} else if !apierrors.IsNotFound(err) {
		return fmt.Errorf("preflight environment name: %w", err)
	}
	if held, err := s.Kube.ProjectHoldsRelease(ctx, ns, s.Namespace, fqn); err != nil {
		return fmt.Errorf("preflight project name: %w", err)
	} else if held {
		return fmt.Errorf("%w: %s is already used by a project", ErrConflict, fqn)
	}
	return nil
}

// defaultStartingDeadline returns the requested missed-schedule lookback,
// defaulting to 300s when the caller left it unset (0). A finite deadline
// stops a fallen-behind CronJob (>100 missed schedules) from wedging
// permanently. Callers wanting kube's unbounded default can't express it
// via the create path — that trade is intentional (self-heal by default).
// defaultActiveDeadline bounds a new cron's runs when the request leaves
// the deadline unset. Under the default Forbid policy a run that hangs
// (a stuck socket, a lock wait) otherwise skips every later schedule
// with nothing failing. One schedule interval, so a hung run costs at most
// the next one, kept within 10m-24h so a run on a tight schedule still has
// time to pull its image and start.
func defaultActiveDeadline(v int, schedule string, now time.Time) int {
	if v > 0 {
		return v
	}
	d := 24 * time.Hour
	if s, err := cronsched.Parse(schedule); err == nil {
		if iv := s.Interval(now.UTC()); iv > 0 {
			d = min(max(iv, 10*time.Minute), 24*time.Hour)
		}
	}
	return int(d.Seconds())
}

func defaultStartingDeadline(v int) int {
	if v <= 0 {
		return 300
	}
	return v
}

// resolveFromProductionEnv returns the env a new cron of serviceFQN
// inherits image + envFromSecrets from (kube.HomeEnvOf). Errors when it
// doesn't exist yet — the user has to deploy the service before adding
// crons.
//
// The env must belong to project and serviceFQN: in the shared namespace
// a derived name can be another project's production env, and the cron
// would inherit (and on every sync re-pull) its image and secrets.
func (s *Service) resolveFromProductionEnv(ctx context.Context, ns, project, serviceFQN string) (*kube.KusoEnvironment, error) {
	env, err := s.Kube.HomeEnvOf(ctx, ns, project, serviceFQN)
	return envOrInvalid(env, err, "production env "+serviceFQN+"-production")
}

// resolveCronSource is the env an existing cron follows: the env of its
// service labelled with its envScope (kube.CronSourceEnv), never the
// production env by name.
func (s *Service) resolveCronSource(ctx context.Context, ns, project string, c *kube.KusoCron) (*kube.KusoEnvironment, error) {
	env, err := s.Kube.CronSourceEnv(ctx, ns, project, c)
	return envOrInvalid(env, err, cmp.Or(c.Spec.EnvScope, "production")+" env of "+c.Spec.Service)
}

func envOrInvalid(env *kube.KusoEnvironment, err error, what string) (*kube.KusoEnvironment, error) {
	if err != nil {
		if kube.IsNotFoundOrNotOwned(err) || errors.Is(err, kube.ErrEnvNotFound) {
			return nil, fmt.Errorf("%w: %s not found — deploy the service before adding crons", ErrInvalid, what)
		}
		return nil, fmt.Errorf("lookup env: %w", err)
	}
	return env, nil
}

// EnvForCron converts an env's envVars into the cron's env list. Without
// it a service cron got only envFromSecrets, so ${{ addon.KEY }} aliases
// (valueFrom secretKeyRef) and env-CR literals never reached the cron pod
// and it ran on app defaults. Placeholders for keys that live in the
// managed secret are dropped: envFrom already supplies them. Same shape
// as runs' mergeRunEnv.
func EnvForCron(vars []kube.KusoEnvVar) []kube.KusoRunEnv {
	out := make([]kube.KusoRunEnv, 0, len(vars))
	for _, e := range vars {
		if e.Name == "" {
			continue
		}
		if e.Source == "managed-secret" && e.Value == "" && e.ValueFrom == nil {
			continue
		}
		out = append(out, kube.KusoRunEnv{Name: e.Name, Value: e.Value, ValueFrom: e.ValueFrom})
	}
	return out
}

// serviceEgress returns the owning service's privateEgress /
// platformApiEgress so the cron pod gets the same NetworkPolicy egress
// labels as the service's pods. Falls back to the production env's
// mirror when the service can't be read, and fails closed (private, no
// platform API) when neither can — a private service's cron must never
// gain internet egress because of a transient read error.
func (s *Service) serviceEgress(ctx context.Context, ns, project, serviceFQN string) (privateEgress, platformAPIEgress bool) {
	if svc, err := s.Kube.GetOwnedService(ctx, ns, project, serviceFQN); err == nil && svc != nil {
		return svc.Spec.PrivateEgress, svc.Spec.PlatformAPIEgress
	}
	if env, err := s.Kube.HomeEnvOf(ctx, ns, project, serviceFQN); err == nil && env != nil {
		return env.Spec.PrivateEgress, env.Spec.PlatformAPIEgress
	}
	return true, false
}

// checkSyncable refuses to copy a service's image and secrets onto a cron
// that isn't that service's. The CR name doesn't prove it: a project cron,
// whose image and command editors choose, can resolve to the same name.
func checkSyncable(c *kube.KusoCron, project, service string) error {
	if !c.Spec.InheritsService() {
		return fmt.Errorf("%w: cron %s runs its own image and has no service to sync from", ErrInvalid, c.Name)
	}
	if c.Spec.Service == "" || kube.ServiceFQN(project, c.Spec.Service) != kube.ServiceFQN(project, service) {
		return fmt.Errorf("%w: cron %s of service %s", ErrNotFound, c.Name, service)
	}
	return nil
}

// HealProjectCronSecrets takes away the secrets and env that a sync used to
// copy onto http and command crons. They keep their image, command and
// schedule.
func (s *Service) HealProjectCronSecrets(ctx context.Context, log *slog.Logger) {
	projs, err := s.Kube.ListKusoProjects(ctx, s.Namespace)
	if err != nil {
		log.Warn("cron secrets heal: list projects", "err", err)
		return
	}
	for i := range projs {
		project := projs[i].Name
		list, err := s.List(ctx, project)
		if err != nil {
			log.Warn("cron secrets heal: list crons", "project", project, "err", err)
			continue
		}
		for j := range list {
			c := list[j]
			secrets := c.Spec.EnvFromSecrets
			if !cronOwnedByProject(&c, project) || !c.Spec.DropInheritedEnv() {
				continue
			}
			updated, err := s.Kube.UpdateKusoCronWithRetry(ctx, s.nsFor(ctx, project), c.Name, func(*kube.KusoCron) error { return nil })
			if err != nil {
				log.Warn("cron secrets heal: update cron", "project", project, "cron", c.Name, "err", err)
				continue
			}
			log.Warn("removed service secrets from a project cron: every project editor could read them through it; rotate them unless all editors may know them",
				"project", project, "cron", c.Name, "secrets", secrets)
			s.recordRevision(ctx, project, c.Name, "cron.update", "cron secrets removed: project crons run without service secrets", []string{"envFromSecrets", "env"}, updated)
		}
	}
}

// SyncFromService re-resolves image + envFromSecrets from the
// current production env and patches the cron CR. Called from the UI
// "Sync image" button so a cron picks up new builds.
func (s *Service) SyncFromService(ctx context.Context, project, service, name string) (*kube.KusoCron, error) {
	ns := s.nsFor(ctx, project)
	fqn := CRName(project, service, name)
	// Verify ownership up front so a cross-project caller gets a clean
	// 404 (no existence leak) instead of leaking through the production-
	// env resolution below. The update closure re-checks on retry.
	owned, err := s.getOwned(ctx, ns, project, fqn)
	if err != nil {
		return nil, err
	}
	if err := checkSyncable(owned, project, service); err != nil {
		return nil, err
	}
	serviceFQN := kube.ServiceFQN(project, service)
	// Resolve once outside the retry loop — the cron's env is the
	// source of truth and a 409 retry on the cron CR doesn't change
	// what we'd resolve here.
	prod, err := s.resolveCronSource(ctx, ns, project, owned)
	if err != nil {
		return nil, err
	}
	privateEgress, platformAPIEgress := s.serviceEgress(ctx, ns, project, serviceFQN)
	updated, uerr := s.Kube.UpdateKusoCronWithRetry(ctx, ns, fqn, func(cr *kube.KusoCron) error {
		if !cronOwnedByProject(cr, project) {
			return fmt.Errorf("%w: cron %s", ErrNotFound, fqn)
		}
		if err := checkSyncable(cr, project, service); err != nil {
			return err
		}
		cr.Spec.Image = prod.Spec.Image
		cr.Annotations = kube.WithUnsetMounts(cr.Annotations, prod)
		cr.Spec.EnvFromSecrets = prod.Spec.EnvFromSecrets
		cr.Spec.Env = EnvForCron(prod.Spec.EnvVars)
		cr.Spec.Placement = prod.Spec.Placement
		cr.Spec.EnvScope = prod.Spec.EnvScope
		cr.Spec.SecurityContext = prod.Spec.SecurityContext
		cr.Spec.PrivateEgress = privateEgress
		cr.Spec.PlatformAPIEgress = platformAPIEgress
		return nil
	})
	if uerr != nil {
		if apierrors.IsNotFound(uerr) {
			return nil, fmt.Errorf("%w: cron %s", ErrNotFound, fqn)
		}
		return nil, fmt.Errorf("sync cron: %w", uerr)
	}
	s.recordRevision(ctx, project, fqn, "cron.sync", "cron sync image from service", []string{"image"}, updated)
	return updated, nil
}

func (s *Service) Delete(ctx context.Context, project, service, name string) error {
	ns := s.nsFor(ctx, project)
	fqn := CRName(project, service, name)
	// Verify ownership before deleting — CRName tolerates a pre-qualified
	// name, so without this a foo-authorized caller could delete
	// foo-bar's cron. getOwned returns ErrNotFound (no existence leak)
	// on a cross-project mismatch.
	if _, err := s.getOwned(ctx, ns, project, fqn); err != nil {
		return err
	}
	if err := s.Kube.DeleteKusoCron(ctx, ns, fqn); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("%w: cron %s", ErrNotFound, fqn)
		}
		return fmt.Errorf("delete cron: %w", err)
	}
	s.recordRevision(ctx, project, fqn, "cron.delete", "cron delete", nil, nil)
	return nil
}

// instanceSharedSecretName is the instance-wide shared secret every
// project may reference. Same value the projects package validator
// uses; kept here so cronwatch's signBody and this validator agree on
// the exact name.
const instanceSharedSecretName = "kuso-instance-shared"

// validateOnFailureSecretRef enforces that a cron's onFailure webhook
// signing-key secretRef points at a secret THIS project legitimately
// owns. This closes HIGH-1 (cross-project secret exfiltration): in the
// default single-namespace install every project's `<addon>-conn` and
// `<project>-shared` secrets live side by side, and cronwatch.signBody
// resolves ANY secret name in that namespace. Without this guard an
// editor on a throwaway project could set OnFailure.SecretRef.Name =
// "victim-pg-conn" and recover the victim's DB password via offline
// key-recovery against the known-plaintext HMAC signature POSTed to a
// caller-controlled webhook URL.
//
// Allowed for project P:
//   - any of P's addon conn secrets (via AddonConnSecrets)
//   - "<P>-shared"             (project shared secret)
//   - "kuso-instance-shared"   (instance-wide shared secret)
//
// Mirrors projects.validateSecretRefNameIn's acceptance rules (minus
// the per-service secret, since a project-scoped cron has no service
// segment). Fails safe: with AddonConnSecrets unwired (tests) the two
// deterministic shared names still pass while a foreign `-conn` name is
// rejected. Wrapped in ErrConflict so the HTTP handler maps it to 409
// with the message passed through — the same convention addons.fail
// uses so the UI shows a useful reason instead of a bare status code.
func (s *Service) validateOnFailureSecretRef(ctx context.Context, project string, ref *kube.KusoSecretKeyRef) error {
	if ref == nil {
		return nil
	}
	name := strings.TrimSpace(ref.Name)
	if name == "" {
		return fmt.Errorf("%w: onFailure.secretRef.name required", ErrInvalid)
	}
	if name == instanceSharedSecretName || name == project+"-shared" {
		return nil
	}
	if s.AddonConnSecrets != nil {
		owned, err := s.AddonConnSecrets(ctx, project)
		if err != nil {
			return fmt.Errorf("resolve addon secrets: %w", err)
		}
		for _, sec := range owned {
			if sec == name {
				return nil
			}
		}
	}
	return fmt.Errorf("%w: onFailure.secretRef.name %q is not a secret owned by project %q", ErrConflict, name, project)
}

var errMaskedWebhook = fmt.Errorf("%w: onFailure.webhookURL is the mask placeholder and no webhook is stored", ErrInvalid)

// UpdateProject patches a project-scoped (kind=http / kind=command)
// cron. Mirrors the per-service Update flow but reads/writes the CR
// at "<project>-<name>" (no service segment in the name) and lets
// the caller change kind-specific fields like URL or image.
func (s *Service) UpdateProject(ctx context.Context, project, name string, req UpdateProjectCronRequest) (*kube.KusoCron, error) {
	return s.updateProject(ctx, project, name, req, false)
}

// CheckUpdateProject reports what UpdateProject would refuse req for,
// without writing anything.
func (s *Service) CheckUpdateProject(ctx context.Context, project, name string, req UpdateProjectCronRequest) error {
	_, err := s.updateProject(ctx, project, name, req, true)
	return err
}

func (s *Service) updateProject(ctx context.Context, project, name string, req UpdateProjectCronRequest, checkOnly bool) (*kube.KusoCron, error) {
	ns := s.nsFor(ctx, project)
	fqn := project + "-" + name
	// Validate pure-input fields before entering the retry loop.
	if req.Schedule != nil {
		if err := validateSchedule(*req.Schedule); err != nil {
			return nil, err
		}
	}
	if req.ConcurrencyPolicy != nil {
		switch *req.ConcurrencyPolicy {
		case "Allow", "Forbid", "Replace":
		default:
			return nil, fmt.Errorf("%w: concurrencyPolicy must be Allow|Forbid|Replace", ErrInvalid)
		}
	}
	image, err := s.resolveImage(ctx, project, req.Image)
	if err != nil {
		return nil, err
	}
	// Ownership-check the onFailure signing-key secretRef BEFORE it can be
	// written onto the CR (HIGH-1). Only meaningful when we're setting a
	// non-cleared webhook with a secretRef; a Clear or a nil SecretRef
	// carries no cross-project risk. Pure-input, so it runs outside the
	// retry loop.
	if req.OnFailure != nil && !req.OnFailure.Clear && req.OnFailure.WebhookURL != "" {
		if err := s.validateOnFailureSecretRef(ctx, project, req.OnFailure.SecretRef); err != nil {
			return nil, err
		}
	}
	mutate := func(cr *kube.KusoCron) error {
		// Ownership guard — fqn = "<project>-<name>" is derived by raw
		// concatenation and collides under overlapping project names.
		if !cronOwnedByProject(cr, project) {
			return fmt.Errorf("%w: cron %s", ErrNotFound, fqn)
		}
		// Service crons run with the service's secrets mounted and are
		// admin-gated on the per-service route; this route is editor-gated.
		if cr.Spec.InheritsService() {
			return fmt.Errorf("%w: cron %s is a service cron; edit it via the service's cron endpoint", ErrInvalid, fqn)
		}
		if req.Schedule != nil {
			cr.Spec.Schedule = *req.Schedule
		}
		if req.DisplayName != nil {
			cr.Spec.DisplayName = strings.TrimSpace(*req.DisplayName)
		}
		if req.Suspend != nil {
			cr.Spec.Suspend = *req.Suspend
		}
		if req.PinImage != nil {
			cr.Spec.PinImage = *req.PinImage
		}
		if req.URL != nil {
			url, err := keepURL(strings.TrimSpace(*req.URL), cr.Spec.URL)
			if err != nil {
				return err
			}
			if cr.Spec.Kind == "http" && url != cr.Spec.URL {
				if err := validateProbeURL(url); err != nil {
					return err
				}
			}
			cr.Spec.URL = url
		}
		if req.Image != nil {
			if (cr.Spec.Image == nil || cr.Spec.Image.Repository != req.Image.Repository) &&
				registryauth.ForeignRepo(project, req.Image.Repository) {
				return fmt.Errorf("%w: %s", ErrInvalid, registryauth.ForeignRepoReason("image.repository", project))
			}
			// Another image could print credentials the caller only sees
			// redacted (keepCommand).
			if !req.ReadSecrets && !sameImage(cr.Spec.Image, image) && redact.Keeps(req.Command, cr.Spec.Command) {
				return fmt.Errorf("%w: the stored command holds credentials you can't read, so it can't move to another image; send the whole command with the new image, or ask a project admin", ErrInvalid)
			}
			cr.Spec.Image = image
		}
		if req.Command != nil {
			cmd, err := keepCommand(req.Command, cr.Spec.Command)
			if err != nil {
				return err
			}
			cr.Spec.Command = cmd
		}
		if req.ConcurrencyPolicy != nil {
			cr.Spec.ConcurrencyPolicy = *req.ConcurrencyPolicy
		}
		if req.ActiveDeadlineSeconds != nil {
			cr.Spec.ActiveDeadlineSeconds = *req.ActiveDeadlineSeconds
		}
		if req.StartingDeadlineSeconds != nil {
			cr.Spec.StartingDeadlineSeconds = *req.StartingDeadlineSeconds
		}
		if req.OnFailure != nil {
			url := req.OnFailure.WebhookURL
			if url == redact.Mask {
				if cr.Spec.OnFailure == nil || cr.Spec.OnFailure.WebhookURL == "" {
					return errMaskedWebhook
				}
				url = cr.Spec.OnFailure.WebhookURL
			}
			if req.OnFailure.Clear {
				cr.Spec.OnFailure = nil
			} else if url != "" {
				cr.Spec.OnFailure = &kube.KusoCronOnFailure{WebhookURL: url, SecretRef: req.OnFailure.SecretRef}
			}
		}
		return nil
	}
	if checkOnly {
		cur, err := s.getOwned(ctx, ns, project, fqn)
		if err != nil {
			return nil, err
		}
		next := *cur
		return &next, mutate(&next)
	}
	updated, err := s.Kube.UpdateKusoCronWithRetry(ctx, ns, fqn, mutate)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("%w: cron %s", ErrNotFound, fqn)
		}
		return nil, fmt.Errorf("update project cron: %w", err)
	}
	fields := req.changedFields()
	s.recordRevision(ctx, project, fqn, "cron.update", updateSummary(fields), fields, updated)
	return updated, nil
}

// DeleteProject removes a project-scoped cron. CR name is
// "<project>-<short>" (no service segment). Used by the canvas
// "Delete cron" right-click action and by the project Crons tab.
func (s *Service) DeleteProject(ctx context.Context, project, name string) error {
	ns := s.nsFor(ctx, project)
	fqn := project + "-" + name
	// Verify ownership before deleting — fqn is raw concatenation and
	// collides under overlapping project names. 404 on mismatch.
	if _, err := s.getOwned(ctx, ns, project, fqn); err != nil {
		return err
	}
	if err := s.Kube.DeleteKusoCron(ctx, ns, fqn); err != nil {
		if apierrors.IsNotFound(err) {
			return fmt.Errorf("%w: cron %s", ErrNotFound, fqn)
		}
		return fmt.Errorf("delete project cron: %w", err)
	}
	s.recordRevision(ctx, project, fqn, "cron.delete", "cron delete", nil, nil)
	return nil
}

// ValidateSchedule is validateSchedule for callers outside the cron routes
// (kuso.yml parsing) so both entry points accept exactly the same schedules.
func ValidateSchedule(s string) error { return validateSchedule(s) }
