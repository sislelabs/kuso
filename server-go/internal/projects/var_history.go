package projects

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"

	"kuso/server/internal/kube"
)

// Variable revisions store no values in Postgres, so a revert needs the
// earlier ones from somewhere: each change writes the values it replaced
// into <project>-<service>-var-history, a Secret in the service's own
// namespace that no pod mounts. Values never leave the cluster's Secrets.
const (
	varHistoryMaxEntries = 40
	varHistoryMaxAge     = 14 * 24 * time.Hour
	varHistoryMaxBytes   = 512 << 10
)

// varState is where one variable's value lived: on the CR, in the managed
// Secret, both (an inline entry shadows the Secret), or neither (unset).
type varState struct {
	Spec   *kube.KusoEnvVar `json:"spec,omitempty"`
	Secret *string          `json:"secret,omitempty"`
}

func (v varState) sum() string {
	b, _ := json.Marshal(v)
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type varChange struct {
	Before varState `json:"before"`
	// After is the digest of the state the change left, so an undo can
	// tell that something unrecorded wrote the variable since.
	After string `json:"after"`
}

type varHistoryEntry struct {
	At      time.Time            `json:"at"`
	Changes map[string]varChange `json:"changes"`
}

func varOp(op string) bool {
	return op == revOpEnvVars || op == revOpEnvSecret || op == revOpEnvOverrides
}

type varCaptureKey struct{}

func varCaptureID(ctx context.Context) string {
	c, _ := ctx.Value(varCaptureKey{}).(*varCapture)
	if c == nil {
		return ""
	}
	return c.id
}

type varReader func(context.Context) (map[string]varState, error)

func (s *Service) serviceVarReader(ns, project, service string) varReader {
	return func(ctx context.Context) (map[string]varState, error) {
		svc, err := s.Kube.GetKusoService(ctx, ns, serviceCRName(project, service))
		if err != nil {
			return nil, err
		}
		out := varStates(svc.Spec.EnvVars)
		sec, err := s.Kube.Clientset.CoreV1().Secrets(ns).Get(ctx, kube.ServiceSecretName(project, shortServiceName(project, service)), metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return out, nil
		}
		if err != nil {
			return nil, err
		}
		for k, v := range sec.Data {
			st, val := out[k], string(v)
			st.Secret = &val
			out[k] = st
		}
		return out, nil
	}
}

func (s *Service) envVarReader(ns, project, service, envName string) varReader {
	return func(ctx context.Context) (map[string]varState, error) {
		env, err := s.Kube.GetKusoEnvironment(ctx, ns, envCRNameFor(project, service, envName))
		if err != nil {
			return nil, err
		}
		return varStates(envOverridesOf(env)), nil
	}
}

func varStates(vars []kube.KusoEnvVar) map[string]varState {
	out := make(map[string]varState, len(vars))
	for _, e := range vars {
		out[e.Name] = varState{Spec: &kube.KusoEnvVar{Name: e.Name, Value: e.Value, ValueFrom: e.ValueFrom}}
	}
	return out
}

func (s *Service) captureServiceVars(ctx context.Context, ns, project, service string, names ...string) (context.Context, func()) {
	return s.captureVars(ctx, ns, project, service, s.serviceVarReader(ns, project, service), names...)
}

func (s *Service) captureEnvVars(ctx context.Context, ns, project, service, envName string, names ...string) (context.Context, func()) {
	return s.captureVars(ctx, ns, project, service, s.envVarReader(ns, project, service, envName), names...)
}

// varCapture is the change a context belongs to. A grouped one collects the
// entries of several mutators, each captured under the service lock that
// mutator holds: one read before and after the whole group would also pick
// up what others changed in between.
type varCapture struct {
	id      string
	grouped bool
	changes map[string]varChange
}

// groupVarCaptures makes the variable changes run under the returned context
// one history entry, stored by the returned func.
func (s *Service) groupVarCaptures(ctx context.Context, ns, project, service string) (context.Context, func()) {
	if varCaptureID(ctx) != "" || s.RecordRevision == nil || s.Kube == nil || s.Kube.Clientset == nil {
		return ctx, func() {}
	}
	c := &varCapture{id: uuid.NewString(), grouped: true, changes: map[string]varChange{}}
	return context.WithValue(ctx, varCaptureKey{}, c), func() { s.keepVarHistory(ctx, ns, project, service, c.id, c.changes) }
}

// captureVars reads the variables before a change and returns the func
// that stores what the change replaced. Only the outermost mutator
// captures. names limits the entry to the variables the change is about; a
// change elsewhere meanwhile is not its to undo. Call it under the service
// lock. Best-effort: a change whose history can't be kept is simply recorded
// as one that can't be undone.
func (s *Service) captureVars(ctx context.Context, ns, project, service string, read varReader, names ...string) (context.Context, func()) {
	noop := func() {}
	outer, _ := ctx.Value(varCaptureKey{}).(*varCapture)
	if (outer != nil && !outer.grouped) || s.RecordRevision == nil || s.Kube == nil || s.Kube.Clientset == nil {
		return ctx, noop
	}
	before, err := read(ctx)
	if err != nil {
		return ctx, noop
	}
	c := &varCapture{id: uuid.NewString()}
	if outer != nil {
		c.id = outer.id
	}
	return context.WithValue(ctx, varCaptureKey{}, c), func() {
		// The change itself is already written; a caller that went away
		// must not leave it without its history.
		wctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
		defer cancel()
		after, err := read(wctx)
		if err != nil {
			slog.WarnContext(wctx, "variable change can't be undone: history not stored",
				"project", project, "service", service, "err", err)
			return
		}
		diff := diffVarStates(before, after)
		if len(names) > 0 {
			maps.DeleteFunc(diff, func(n string, _ varChange) bool { return !slices.Contains(names, n) })
		}
		if outer == nil {
			s.keepVarHistory(ctx, ns, project, service, c.id, diff)
			return
		}
		for n, ch := range diff {
			if first, ok := outer.changes[n]; ok {
				ch.Before = first.Before
			}
			outer.changes[n] = ch
		}
	}
}

func (s *Service) keepVarHistory(ctx context.Context, ns, project, service, id string, changes map[string]varChange) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	if err := s.storeVarHistory(ctx, ns, project, service, id, changes); err != nil {
		slog.WarnContext(ctx, "variable change can't be undone: history not stored",
			"project", project, "service", service, "err", err)
	}
}

func diffVarStates(before, after map[string]varState) map[string]varChange {
	out := map[string]varChange{}
	for name, b := range before {
		if a := after[name]; !reflect.DeepEqual(b, a) {
			out[name] = varChange{Before: b, After: a.sum()}
		}
	}
	for name, a := range after {
		if _, had := before[name]; !had {
			out[name] = varChange{After: a.sum()}
		}
	}
	return out
}

func (s *Service) storeVarHistory(ctx context.Context, ns, project, service, id string, changes map[string]varChange) error {
	if len(changes) == 0 {
		return nil
	}
	raw, err := json.Marshal(varHistoryEntry{At: time.Now().UTC(), Changes: changes})
	if err != nil {
		return err
	}
	name := kube.VarHistorySecretName(project, shortServiceName(project, service))
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	return retry.OnError(retry.DefaultBackoff, func(err error) bool {
		return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
	}, func() error {
		sec, err := s.Kube.GetOwnedSecret(ctx, ns, project, name)
		if apierrors.IsNotFound(err) {
			_, err = secrets.Create(ctx, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{
					kube.ManagedByLabel: "kuso-server",
					kube.LabelProject:   project,
					kube.LabelService:   shortServiceName(project, service),
				}},
				Type: corev1.SecretTypeOpaque,
				Data: map[string][]byte{id: raw},
			}, metav1.CreateOptions{})
			return err
		}
		if err != nil {
			return err
		}
		if sec.Data == nil {
			sec.Data = map[string][]byte{}
		}
		sec.Data[id] = raw
		trimVarHistory(sec.Data, time.Now())
		_, err = secrets.Update(ctx, sec, metav1.UpdateOptions{})
		return err
	})
}

func trimVarHistory(data map[string][]byte, now time.Time) {
	type row struct {
		id string
		at time.Time
	}
	rows := make([]row, 0, len(data))
	for id, raw := range data {
		var e varHistoryEntry
		if json.Unmarshal(raw, &e) != nil {
			delete(data, id)
			continue
		}
		rows = append(rows, row{id, e.At})
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].at.After(rows[j].at) })
	size := 0
	for i, r := range rows {
		size += len(data[r.id])
		if i > 0 && (i >= varHistoryMaxEntries || size > varHistoryMaxBytes || now.Sub(r.at) > varHistoryMaxAge) {
			delete(data, r.id)
		}
	}
}

func (s *Service) loadVarHistory(ctx context.Context, ns, project, service string) (map[string]varHistoryEntry, error) {
	sec, err := s.Kube.GetOwnedSecret(ctx, ns, project, kube.VarHistorySecretName(project, shortServiceName(project, service)))
	if apierrors.IsNotFound(err) || errors.Is(err, kube.ErrNotOwned) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read variable history: %w", err)
	}
	out := make(map[string]varHistoryEntry, len(sec.Data))
	for id, raw := range sec.Data {
		var e varHistoryEntry
		if json.Unmarshal(raw, &e) == nil {
			out[id] = e
		}
	}
	return out, nil
}

// VarRevision identifies one variable revision inside its history.
type VarRevision struct {
	ID       string
	Summary  string
	Snapshot json.RawMessage
}

// RevisionUndoRef reports whether a snapshot is a variable change and, if
// so, the service it belongs to ("" for a service-kind revision), the
// environment and the history entry it can be undone from.
func RevisionUndoRef(snapshot []byte) (service, env, undo string, ok bool) {
	var snap revisionSnapshot
	if json.Unmarshal(snapshot, &snap) != nil || !varOp(snap.Op) {
		return "", "", "", false
	}
	return snap.Service, snap.Env, snap.Undo, true
}

// UndoableVarHistory returns the history entry ids still held for a
// service, so a list can say which variable revisions can be undone.
func (s *Service) UndoableVarHistory(ctx context.Context, project, service string) (map[string]bool, error) {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return nil, nil
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	hist, err := s.loadVarHistory(ctx, ns, project, service)
	if err != nil {
		return nil, err
	}
	out := make(map[string]bool, len(hist))
	for id := range hist {
		out[id] = true
	}
	return out, nil
}

// VarUndo is a planned restore of variables to their state before a run of
// revisions.
type VarUndo struct {
	project, service, env, ns string
	want                      map[string]varState
	expect                    map[string]string
	publicEnv                 []string
}

// Names lists the variables the undo would write.
func (u *VarUndo) Names() []string {
	names := make([]string, 0, len(u.want))
	for n := range u.want {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// PlanVarUndo works out the state before the oldest of revs (newest first,
// every variable change up to now). It refuses when any of them didn't
// keep the values it replaced: a partial restore is what this exists to
// prevent.
func (s *Service) PlanVarUndo(ctx context.Context, project, service, env string, revs []VarRevision) (*VarUndo, error) {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return nil, fmt.Errorf("%w: no cluster", ErrNotRevertable)
	}
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	hist, err := s.loadVarHistory(ctx, ns, project, service)
	if err != nil {
		return nil, err
	}
	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return nil, err
	}
	u := &VarUndo{project: project, service: service, env: env, ns: ns, want: map[string]varState{}, expect: map[string]string{}, publicEnv: svc.Spec.PublicEnv}
	done := map[string]bool{}
	for _, r := range revs {
		_, _, id, _ := RevisionUndoRef(r.Snapshot)
		if id != "" && done[id] {
			continue
		}
		entry, ok := hist[id]
		if id == "" || !ok {
			return nil, fmt.Errorf("%w: the values from before %q are no longer stored; set the variable by hand", ErrNotRevertable, r.Summary)
		}
		done[id] = true
		for name, c := range entry.Changes {
			if _, seen := u.expect[name]; !seen {
				u.expect[name] = c.After
			}
			u.want[name] = c.Before
		}
	}
	return u, nil
}

// VarUndoChange is one variable an undo would touch. No value is in it.
type VarUndoChange struct {
	Name string `json:"name"`
	// Action is "add" (it comes back), "change" or "remove".
	Action string `json:"action"`
}

// VarUndoChanges is what applying u would do to each variable, by name.
func (s *Service) VarUndoChanges(ctx context.Context, u *VarUndo) ([]VarUndoChange, error) {
	read := s.serviceVarReader(u.ns, u.project, u.service)
	if u.env != "" {
		read = s.envVarReader(u.ns, u.project, u.service, u.env)
	}
	cur, err := read(ctx)
	if err != nil {
		return nil, err
	}
	unset := func(v varState) bool { return v.Spec == nil && v.Secret == nil }
	out := []VarUndoChange{}
	for _, name := range u.Names() {
		have, want := cur[name], u.want[name]
		switch {
		case reflect.DeepEqual(have, want):
		case unset(want):
			out = append(out, VarUndoChange{Name: name, Action: "remove"})
		case unset(have):
			out = append(out, VarUndoChange{Name: name, Action: "add"})
		default:
			out = append(out, VarUndoChange{Name: name, Action: "change"})
		}
	}
	return out, nil
}

// ApplyVarUndo writes the planned state in one rollout and records it as a
// revision of its own.
func (s *Service) ApplyVarUndo(ctx context.Context, u *VarUndo) error {
	ctx = kube.WithStoredValues(ctx)
	mu := s.lockService(u.project, u.service)
	defer mu.Unlock()
	read := s.serviceVarReader(u.ns, u.project, u.service)
	if u.env != "" {
		read = s.envVarReader(u.ns, u.project, u.service, u.env)
	}
	cur, err := read(ctx)
	if err != nil {
		return err
	}
	var moved, names []string
	for _, name := range u.Names() {
		if cur[name].sum() != u.expect[name] {
			if reflect.DeepEqual(cur[name], u.want[name]) {
				continue
			}
			moved = append(moved, name)
			continue
		}
		if !reflect.DeepEqual(cur[name], u.want[name]) {
			names = append(names, name)
		}
	}
	if len(moved) > 0 {
		return fmt.Errorf("%w: %s changed outside this history since; undo it by hand", ErrConflict, strings.Join(moved, ", "))
	}
	if len(names) == 0 {
		return fmt.Errorf("%w: the variables already are as they were", ErrNotRevertable)
	}
	if err := s.checkUndoRefs(ctx, u, names); err != nil {
		return err
	}
	ctx, done := s.captureVars(ctx, u.ns, u.project, u.service, read)
	defer done()
	if u.env != "" {
		return s.applyEnvVarUndo(ctx, u, names, cur)
	}
	return s.applyServiceVarUndo(ctx, u, names, cur)
}

// checkUndoRefs re-validates the Secret refs an undo puts back: the addon
// one pointed at may be gone or no longer this project's.
func (s *Service) checkUndoRefs(ctx context.Context, u *VarUndo, names []string) error {
	var conns []string
	for _, name := range names {
		spec := u.want[name].Spec
		if spec == nil || spec.ValueFrom == nil {
			continue
		}
		conn, key := secretRefNameOf(spec.ValueFrom)
		if conn == "" {
			return fmt.Errorf("%w: %s has a non-secretKeyRef valueFrom", ErrNotRevertable, name)
		}
		if err := s.validateSecretRefName(ctx, u.project, u.service, conn); err != nil {
			return err
		}
		if err := rejectHiddenSharedKeyRef(conn, key); err != nil {
			return err
		}
		conns = append(conns, conn)
	}
	if len(conns) == 0 || u.env != "" {
		return nil
	}
	svc, err := s.GetService(ctx, u.project, u.service)
	if err != nil {
		return err
	}
	return s.checkCallerGroupRefs(ctx, u.ns, u.project, u.service, serviceGroup(svc), conns)
}

// applyVarSpecs sets or removes the named entries, keeping the rest of the
// list and its order.
func applyVarSpecs(vars []kube.KusoEnvVar, want map[string]varState, names []string) []kube.KusoEnvVar {
	out := slices.Clone(vars)
	for _, name := range names {
		spec := want[name].Spec
		i := slices.IndexFunc(out, func(e kube.KusoEnvVar) bool { return e.Name == name })
		switch {
		case spec == nil && i >= 0:
			out = slices.Delete(out, i, i+1)
		case spec != nil && i >= 0:
			out[i] = *spec
		case spec != nil:
			out = append(out, *spec)
		}
	}
	return out
}

// sameVarSpecs refuses an undo whose variables no longer are what it read.
func sameVarSpecs(vars []kube.KusoEnvVar, cur map[string]varState, names []string) error {
	var moved []string
	for _, name := range names {
		var live *kube.KusoEnvVar
		if i := slices.IndexFunc(vars, func(e kube.KusoEnvVar) bool { return e.Name == name }); i >= 0 {
			live = &vars[i]
		}
		if !reflect.DeepEqual(live, cur[name].Spec) {
			moved = append(moved, name)
		}
	}
	if len(moved) > 0 {
		return fmt.Errorf("%w: %s changed meanwhile; undo it by hand", ErrConflict, strings.Join(moved, ", "))
	}
	return nil
}

func (s *Service) applyServiceVarUndo(ctx context.Context, u *VarUndo, names []string, cur map[string]varState) error {
	ctx, rev := s.beginRevision(ctx)
	changed := changedFields{}
	secretSet := false
	for _, name := range names {
		if !reflect.DeepEqual(cur[name].Spec, u.want[name].Spec) {
			changed.EnvVars = true
		}
		if want := u.want[name].Secret; !reflect.DeepEqual(cur[name].Secret, want) {
			changed.SecretsRev = strconv.FormatInt(time.Now().UnixMilli(), 10)
			secretSet = secretSet || want != nil
		}
	}
	if changed.SecretsRev != "" {
		if err := s.writeManagedSecretKeys(ctx, u, cur, names); err != nil {
			return err
		}
	}
	if secretSet {
		if err := s.attachServiceSecretToEnvs(ctx, u.ns, u.project, u.service); err != nil {
			return fmt.Errorf("attach managed secret to envs: %w", err)
		}
	}
	svc, err := s.GetService(ctx, u.project, u.service)
	if err != nil {
		return err
	}
	if changed.EnvVars {
		svc, err = s.updateOwnedServiceWithRetry(ctx, u.ns, u.project, u.service, func(svc *kube.KusoService) error {
			// Again, against what is being replaced: another replica may have
			// written since.
			if err := sameVarSpecs(svc.Spec.EnvVars, cur, names); err != nil {
				return err
			}
			svc.Spec.EnvVars = applyVarSpecs(svc.Spec.EnvVars, u.want, names)
			markPropagation(svc, changedFields{EnvVars: true})
			return nil
		})
		if err != nil {
			return fmt.Errorf("update service: %w", err)
		}
		for _, name := range names {
			if u.want[name].Spec == nil && cur[name].Spec != nil {
				if err := s.clearEnvCREnvVar(ctx, u.ns, u.project, u.service, name); err != nil {
					return err
				}
			}
		}
	}
	snap := revisionSnapshot{Op: revOpEnvSecret, Informational: true, Keys: names}
	if changed.EnvVars {
		vars := maskEnvVarsForRevision(svc.Spec.EnvVars)
		snap = revisionSnapshot{Op: revOpEnvVars, EnvVars: &vars, Keys: names}
	}
	rev.record(ctx, u.project, "service", shortServiceName(u.project, u.service), varUndoSummary(u, names), snap)
	return s.propagateChangedToEnvs(ctx, u.ns, u.project, u.service, svc, changed)
}

func (s *Service) applyEnvVarUndo(ctx context.Context, u *VarUndo, names []string, cur map[string]varState) error {
	ctx, rev := s.beginRevision(ctx)
	crName := envCRNameFor(u.project, u.service, u.env)
	removed := false
	updated, err := s.updateOwnedEnvWithRetry(ctx, u.ns, u.project, crName, func(env *kube.KusoEnvironment) error {
		if err := sameVarSpecs(env.Spec.EnvVars, cur, names); err != nil {
			return err
		}
		env.Spec.EnvVars = applyVarSpecs(env.Spec.EnvVars, u.want, names)
		for _, name := range names {
			env.Spec.EnvOverrides = slices.DeleteFunc(env.Spec.EnvOverrides, func(n string) bool { return n == name })
			if u.want[name].Spec != nil {
				env.Spec.EnvOverrides = append(env.Spec.EnvOverrides, name)
			} else {
				removed = true
			}
		}
		return nil
	})
	if err != nil {
		return err
	}
	rev.record(ctx, u.project, "environment", envRevisionName(u.project, u.service, u.env),
		"env "+envShownName(u.project, updated, u.env)+": "+varUndoSummary(u, names), envOverridesSnapshot(shortServiceName(u.project, u.service), u.env, updated))
	if removed {
		return s.reinheritServiceVars(ctx, u.ns, u.project, u.service, u.env, names)
	}
	return nil
}

func varUndoSummary(u *VarUndo, names []string) string {
	var set, unset []string
	for _, n := range names {
		if u.want[n].Spec == nil && u.want[n].Secret == nil {
			unset = append(unset, n)
		} else {
			set = append(set, n)
		}
	}
	return joinSummary("env set", set, "env unset", unset)
}

// reinheritServiceVars re-stamps the service's own value onto the env that
// just dropped its override of one of names; until then the variable is
// missing from that env altogether.
func (s *Service) reinheritServiceVars(ctx context.Context, ns, project, service, env string, names []string) error {
	svc, err := s.GetService(ctx, project, service)
	if err != nil {
		return err
	}
	inherits := slices.ContainsFunc(svc.Spec.EnvVars, func(e kube.KusoEnvVar) bool { return slices.Contains(names, e.Name) }) ||
		slices.ContainsFunc(svc.Spec.SharedEnvKeys, func(k string) bool { return slices.Contains(names, k) })
	if !inherits {
		return nil
	}
	// Not propagateChangedToEnvs: what the other envs are owed is not this
	// change's to write.
	changed := changedFields{EnvVars: true}
	if _, err := s.writeEnvs(ctx, ns, project, service, svc, changed, changed, nil, envCRNameFor(project, service, env)); err != nil {
		return fmt.Errorf("%w: %w", ErrPropagationPending, err)
	}
	return nil
}

// writeManagedSecretKeys puts the Secret's share of an undo back in one write,
// provided the keys still hold what the undo read.
func (s *Service) writeManagedSecretKeys(ctx context.Context, u *VarUndo, cur map[string]varState, names []string) error {
	service := shortServiceName(u.project, u.service)
	name := kube.ServiceSecretName(u.project, service)
	secrets := s.Kube.Clientset.CoreV1().Secrets(u.ns)
	s.Kube.KeepSecretValues(ctx, u.ns, u.project, service)
	return retry.RetryOnConflict(retry.DefaultBackoff, func() error {
		sec, err := secrets.Get(ctx, name, metav1.GetOptions{})
		missing := apierrors.IsNotFound(err)
		if missing {
			sec = &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: u.ns, Labels: map[string]string{
					kube.ManagedByLabel: "kuso-server", kube.LabelProject: u.project, kube.LabelService: service,
				}},
				Type: corev1.SecretTypeOpaque,
			}
		} else if err != nil {
			return fmt.Errorf("read secret %s: %w", name, err)
		}
		if sec.Data == nil {
			sec.Data = map[string][]byte{}
		}
		var moved []string
		changed := false
		for _, n := range names {
			have, ok := sec.Data[n]
			if was := cur[n].Secret; ok != (was != nil) || (ok && string(have) != *was) {
				moved = append(moved, n)
				continue
			}
			want := u.want[n].Secret
			switch {
			case want != nil && (!ok || string(have) != *want):
				sec.Data[n], changed = []byte(*want), true
			case want == nil && ok:
				delete(sec.Data, n)
				changed = true
			}
		}
		switch {
		case len(moved) > 0:
			return fmt.Errorf("%w: %s changed meanwhile; undo it by hand", ErrConflict, strings.Join(moved, ", "))
		case !changed:
			return nil
		case missing:
			_, err = secrets.Create(ctx, sec, metav1.CreateOptions{})
			if apierrors.IsAlreadyExists(err) {
				return apierrors.NewConflict(corev1.Resource("secrets"), name, err)
			}
		case len(sec.Data) == 0:
			err = secrets.Delete(ctx, name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &sec.UID, ResourceVersion: &sec.ResourceVersion}})
			if apierrors.IsNotFound(err) {
				err = nil
			}
		default:
			_, err = secrets.Update(ctx, sec, metav1.UpdateOptions{})
		}
		if err != nil {
			return fmt.Errorf("write secret %s: %w", name, err)
		}
		return nil
	})
}

// RecordSecretWrite runs write, a set or unset of key in the service's
// managed Secret done by the secrets package, as one variable change: the
// value it replaces is kept in the var-history Secret, so undo can put it
// back, and the revision names the key only.
func (s *Service) RecordSecretWrite(ctx context.Context, project, service, key, summary string, write func(context.Context) error) error {
	mu := s.lockService(project, service)
	defer mu.Unlock()
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return err
	}
	ctx, done := s.captureServiceVars(ctx, ns, project, service, key)
	defer done()
	ctx, rev := s.beginRevision(ctx)
	if err := write(ctx); err != nil {
		return err
	}
	rev.record(ctx, project, "service", shortServiceName(project, service), summary,
		revisionSnapshot{Op: revOpEnvSecret, Informational: true, Keys: []string{key}})
	return nil
}

// VarsMissingFromCopy names the variables of a service's managed Secret
// whose newest recorded change left a state that data (kuso's copy of the
// Secret) and the service spec don't reproduce: the copy predates them, so
// restoring it brings back an older value or none. Only the service-wide
// Secret has variable history; any other name returns nothing.
func (s *Service) VarsMissingFromCopy(ctx context.Context, ns, project, service, secretName string, data map[string][]byte) ([]string, error) {
	if secretName != kube.ServiceSecretName(project, service) {
		return nil, nil
	}
	hist, err := s.loadVarHistory(ctx, ns, project, service)
	if err != nil || len(hist) == 0 {
		return nil, err
	}
	svc, err := s.Kube.GetKusoService(ctx, ns, serviceCRName(project, service))
	if err != nil {
		return nil, err
	}
	now := varStates(svc.Spec.EnvVars)
	for k, v := range data {
		st, val := now[k], string(v)
		st.Secret = &val
		now[k] = st
	}
	type newest struct {
		at    time.Time
		after string
	}
	last := map[string]newest{}
	for _, e := range hist {
		for name, c := range e.Changes {
			if n, ok := last[name]; !ok || e.At.After(n.at) {
				last[name] = newest{e.At, c.After}
			}
		}
	}
	var out []string
	for name, n := range last {
		if now[name].sum() != n.after {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out, nil
}
