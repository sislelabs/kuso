package projects

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"kuso/server/internal/kube"
)

// rolloutBatch collects the env-CR writes that the env-var and patch
// paths would otherwise issue one by one. Every write to an env CR is a
// separate helm-operator reconcile and, for podspec fields, a separate
// Deployment rollout (the operator does not coalesce), so staging three
// variables and a port change used to roll the pods two or three times.
// Inside a batch, propagateChangedToEnvs and bumpSecretsRevForService
// only record what changed; flush then writes each env CR once.
type rolloutBatch struct {
	mu         sync.Mutex
	changed    changedFields
	secretsRev bool
	rolls      []kube.SecretRoll
}

type rolloutBatchKey struct{}

func withRolloutBatch(ctx context.Context) (context.Context, *rolloutBatch) {
	b := &rolloutBatch{}
	return context.WithValue(ctx, rolloutBatchKey{}, b), b
}

// withoutRolloutBatch masks an enclosing batch so the flush itself writes.
func withoutRolloutBatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, rolloutBatchKey{}, (*rolloutBatch)(nil))
}

func rolloutBatchFrom(ctx context.Context) *rolloutBatch {
	b, _ := ctx.Value(rolloutBatchKey{}).(*rolloutBatch)
	return b
}

func (b *rolloutBatch) record(c changedFields) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.changed = b.changed.union(c)
}

func (b *rolloutBatch) markSecretsRev() {
	b.mu.Lock()
	b.secretsRev = true
	b.mu.Unlock()
}

// owe keeps the mark of a managed Secret write until the flush restarted
// the pods.
func (b *rolloutBatch) owe(r kube.SecretRoll) {
	b.mu.Lock()
	b.rolls = append(b.rolls, r)
	b.mu.Unlock()
}

// ServiceChangeEnvSet is one staged variable write. The server picks the
// storage exactly as the per-key PUT with auto:true does.
type ServiceChangeEnvSet struct {
	Name  string `json:"name"`
	Value string `json:"value"`
}

// ServiceChangesRequest is a set of staged edits for one service, applied
// together so the running envs roll at most once.
type ServiceChangesRequest struct {
	EnvSet   []ServiceChangeEnvSet `json:"envSet,omitempty"`
	EnvUnset []string              `json:"envUnset,omitempty"`
	Patch    *PatchServiceRequest  `json:"patch,omitempty"`
	// EnvSeen is what the caller saw of the variables it changes: each as
	// GET .../env returned it, null for one that wasn't there. A variable
	// that has changed since refuses the whole request, so a review can't
	// overwrite a value nobody looked at. Names left out aren't checked.
	EnvSeen map[string]*EnvVar `json:"envSeen,omitempty"`
	// EnvNow is the caller's own read of the variables, for EnvSeen to be
	// compared with: it tells them nothing about a value they may not see.
	EnvNow func(context.Context) ([]EnvVar, error) `json:"-"`
	// Force sets values that replace a shared secret the service subscribes
	// to (see apiv1.SetEnvVarRequest.Force).
	Force bool `json:"force,omitempty"`
	// Message is the user's note for the audit log; not stored on the CR.
	Message string `json:"message,omitempty"`
}

// EnvChangedError refuses a request whose EnvSeen no longer holds.
type EnvChangedError struct{ Names []string }

func (e *EnvChangedError) Error() string {
	return strings.Join(e.Names, ", ") + " changed since you reviewed it, so nothing was applied. Check the current value and deploy again."
}

// checkEnvSeen returns an EnvChangedError naming the variables of
// req.EnvSeen that req.EnvNow shows differently.
func (req ServiceChangesRequest) checkEnvSeen(ctx context.Context) error {
	if len(req.EnvSeen) == 0 || req.EnvNow == nil {
		return nil
	}
	vars, err := req.EnvNow(ctx)
	if err != nil {
		return err
	}
	now := make(map[string]*EnvVar, len(vars))
	for i := range vars {
		now[vars[i].Name] = &vars[i]
	}
	var changed []string
	for name, seen := range req.EnvSeen {
		if !sameEnvVar(seen, now[name]) {
			changed = append(changed, name)
		}
	}
	if len(changed) == 0 {
		return nil
	}
	slices.Sort(changed)
	return &EnvChangedError{Names: changed}
}

func sameEnvVar(a, b *EnvVar) bool {
	if a == nil || b == nil {
		return a == b
	}
	from := func(v *EnvVar) string {
		if len(v.ValueFrom) == 0 {
			return ""
		}
		out, _ := json.Marshal(v.ValueFrom)
		return string(out)
	}
	return a.Value == b.Value && a.Source == b.Source && a.Addon == b.Addon && from(a) == from(b)
}

// ServiceChangeResult reports one item. Kind is "env-set", "env-unset" or
// "patch"; Name is the variable name (empty for the patch).
type ServiceChangeResult struct {
	Kind  string `json:"kind"`
	Name  string `json:"name,omitempty"`
	OK    bool   `json:"ok"`
	Error string `json:"error,omitempty"`
	// NotFound marks an env-unset of a variable that wasn't set. OK stays
	// true (absent is the desired end state); the CLI says so instead of
	// reporting a removal.
	NotFound bool `json:"notFound,omitempty"`
	// Err keeps the typed error for the handler's status mapping.
	Err error `json:"-"`
}

// ServiceChangesResult is the per-item outcome plus whether the single
// rollout write succeeded. Items that failed are left unapplied; the ones
// that succeeded are live and rolled out together.
type ServiceChangesResult struct {
	Results    []ServiceChangeResult `json:"results"`
	RolledOut  bool                  `json:"rolledOut"`
	FlushError string                `json:"flushError,omitempty"`
}

// ApplyServiceChanges applies variable writes, variable removals and a
// spec patch for one service, then writes each owned env CR once. A
// failed item doesn't stop the others: the caller gets per-item results
// and can retry just the failures. Env-CR writes outside propagation
// (attaching the managed Secret on first use, clearing a literal that
// moved into secret storage) still happen inline; both are no-ops in
// the steady state.
func (s *Service) ApplyServiceChanges(ctx context.Context, project, service string, req ServiceChangesRequest) (*ServiceChangesResult, error) {
	if len(req.EnvSet) == 0 && len(req.EnvUnset) == 0 && req.Patch == nil {
		return nil, fmt.Errorf("%w: no changes", ErrInvalid)
	}
	// Everything below reads the name again: refuse one that would then be
	// another service than the caller was checked for.
	fqn := serviceCRName(project, service)
	service = strings.TrimPrefix(fqn, project+"-")
	if other := serviceCRName(project, service); other != fqn {
		return nil, fmt.Errorf("%w: service %s: its short name %s is the service %s", ErrNotFound, fqn, service, other)
	}
	// One lock from the check to the last write: a value saved in between
	// would be replaced unseen. envBaseline covers the other replicas.
	ctx, unlock := s.holdService(ctx, project, service)
	defer unlock()
	// Fail fast on a missing service instead of N identical item errors.
	if _, err := s.GetService(ctx, project, service); err != nil {
		return nil, err
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	var base *envBaseline
	if len(req.EnvSeen) > 0 && req.EnvNow != nil {
		// Taken before the check: a value saved after it is then caught by
		// one or the other.
		if ctx, base, err = s.withEnvBaseline(ctx, ns, project, service, req.EnvSeen); err != nil {
			return nil, err
		}
	}
	if err := req.checkEnvSeen(ctx); err != nil {
		return nil, err
	}
	if len(req.EnvSet)+len(req.EnvUnset) > 0 {
		var done func()
		ctx, done = s.groupVarCaptures(ctx, ns, project, service)
		defer done()
	}
	bctx, batch := withRolloutBatch(ctx)
	out := &ServiceChangesResult{}
	add := func(kind, name string, err error) *ServiceChangeResult {
		r := ServiceChangeResult{Kind: kind, Name: name, OK: err == nil, Err: err}
		if err != nil {
			r.Error = err.Error()
		}
		out.Results = append(out.Results, r)
		return &out.Results[len(out.Results)-1]
	}
	for _, e := range req.EnvSet {
		_, err := s.SetEnvValue(bctx, project, service, e.Name, e.Value)
		if err == nil {
			base.written(e.Name)
		}
		add("env-set", e.Name, err)
	}
	for _, name := range req.EnvUnset {
		_, err := s.UnsetEnvVar(bctx, project, service, name)
		notFound := errors.Is(err, ErrNotFound)
		if notFound {
			err = nil
		}
		if err == nil {
			base.written(name)
		}
		add("env-unset", name, err).NotFound = notFound
	}
	if req.Patch != nil {
		_, err := s.PatchService(bctx, project, service, *req.Patch)
		add("patch", "", err)
	}
	if err := s.flushRolloutBatch(ctx, project, service, batch); err != nil {
		out.FlushError = err.Error()
	} else {
		batch.mu.Lock()
		out.RolledOut = !batch.changed.none() || batch.secretsRev
		batch.mu.Unlock()
	}
	return out, nil
}

// flushRolloutBatch writes every owned env CR once with the union of the
// recorded changes and, when any secret value moved, a fresh secretsRev in
// the same update.
func (s *Service) flushRolloutBatch(ctx context.Context, project, service string, b *rolloutBatch) error {
	b.mu.Lock()
	changed := b.changed
	if b.secretsRev {
		changed.SecretsRev = strconv.FormatInt(time.Now().UnixMilli(), 10)
	}
	b.mu.Unlock()
	if changed.none() {
		return nil
	}
	ctx = withoutRolloutBatch(ctx)
	defer s.lockServiceHeld(ctx, project, service)()
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return err
	}
	if err := s.propagateChangedToEnvs(ctx, ns, project, service, svc, changed); err != nil {
		return err
	}
	if len(b.rolls) > 0 {
		s.settleSecretRolls(ctx, ns, project, service, b.rolls...)
	}
	return nil
}

// ServiceChangesPreview is what ApplyServiceChanges would do, without doing
// it: each variable's action and, for a patch, the values it replaces.
type ServiceChangesPreview struct {
	DryRun bool                 `json:"dryRun"`
	Env    []ServiceEnvPreview  `json:"env,omitempty"`
	Patch  *ServicePatchPreview `json:"patch,omitempty"`
	// RollsOut: every environment of the service gets new pods.
	RollsOut bool `json:"rollsOut"`
}

// ServiceEnvPreview is one variable: "add", "change", "remove" or "absent"
// (a removal of a variable that isn't set). Values are never echoed.
type ServiceEnvPreview struct {
	Name   string `json:"name"`
	Action string `json:"action"`
}

// ServicePatchPreview is the patch's fields as they are and as they would
// be. Build argument values are masked and commands redacted.
type ServicePatchPreview struct {
	Before PatchServiceRequest `json:"before"`
	After  PatchServiceRequest `json:"after"`
}

// PreviewServiceChanges validates req as ApplyServiceChanges would and
// reports what it would change, writing nothing.
func (s *Service) PreviewServiceChanges(ctx context.Context, project, service string, req ServiceChangesRequest) (*ServiceChangesPreview, error) {
	if len(req.EnvSet) == 0 && len(req.EnvUnset) == 0 && req.Patch == nil {
		return nil, fmt.Errorf("%w: no changes", ErrInvalid)
	}
	cur, err := s.GetService(ctx, project, service)
	if err != nil {
		return nil, err
	}
	if err := req.checkEnvSeen(ctx); err != nil {
		return nil, err
	}
	out := &ServiceChangesPreview{DryRun: true}
	if len(req.EnvSet)+len(req.EnvUnset) > 0 {
		vars, err := s.GetEnv(ctx, project, service)
		if err != nil {
			return nil, err
		}
		have := map[string]bool{}
		for _, v := range vars {
			have[v.Name] = true
		}
		for _, e := range req.EnvSet {
			name := strings.TrimSpace(e.Name)
			if !validEnvVarName(name) {
				return nil, fmt.Errorf("%w: env var name %q must match [A-Za-z_][A-Za-z0-9_]*", ErrInvalid, name)
			}
			if reason := envNameReserved(name); reason != "" {
				return nil, fmt.Errorf("%w: %q is reserved — %s", ErrInvalid, name, reason)
			}
			if _, _, err := ParseVarRef(e.Value); err != nil {
				return nil, fmt.Errorf("env var %q: %w", name, err)
			}
			action := "add"
			if have[name] {
				action = "change"
			}
			out.Env = append(out.Env, ServiceEnvPreview{Name: name, Action: action})
		}
		for _, name := range req.EnvUnset {
			action := "absent"
			if have[name] {
				action = "remove"
			}
			out.Env = append(out.Env, ServiceEnvPreview{Name: name, Action: action})
			out.RollsOut = out.RollsOut || have[name]
		}
		out.RollsOut = out.RollsOut || len(req.EnvSet) > 0
	}
	if req.Patch != nil {
		after, err := req.Patch.WithKeptCommands(&cur.Spec)
		if err != nil {
			return nil, err
		}
		if _, err := validatePatchRequest(&after); err != nil {
			return nil, err
		}
		before, _ := inversePatch(after, cur.Spec)
		before.BuildArgs, after.BuildArgs = maskedBuildArgs(before.BuildArgs), maskedBuildArgs(after.BuildArgs)
		if after.Repo != nil && after.Repo.Token != "" {
			r := *after.Repo
			r.Token = EnvMaskSentinel
			after.Repo = &r
		}
		out.Patch = &ServicePatchPreview{Before: before.redactedCommands(), After: after.redactedCommands()}
		out.RollsOut = true
	}
	return out, nil
}

func maskedBuildArgs(in *map[string]string) *map[string]string {
	if in == nil {
		return nil
	}
	out := make(map[string]string, len(*in))
	for k := range *in {
		out[k] = EnvMaskSentinel
	}
	return &out
}
