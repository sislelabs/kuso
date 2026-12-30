package projects

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

// Kube names are immutable, so a rename is a move: copy, verify, switch,
// delete. Writers on other replicas and in other packages take none of our
// locks, so every step rests on resourceVersions:
//
//  1. Creating the new service CR, marked annRenamedFrom, is the claim: a
//     second rename to the same name stops there, having touched nothing.
//  2. The Secrets and envs are copied and the old side is read again until
//     two reads agree. Until then a failure removes what this call made.
//  3. The old service CR is marked kube.AnnotationRenamedTo, only if it is
//     still the one that was copied. From here its settings can't change,
//     and a rename that is cut off is finished by asking for it again.
//  4. Each old env and Secret is deleted only while it is still what was
//     copied. One that moved is copied again first.
//
// Between 3 and 4 the rest of the project is pointed at the new addresses
// (rename_refs.go), and the copies env groups made of the service at its new
// name (rename_copies.go). The copies keep their own names.
//
// Not carried over: preview envs, builds in flight, crons and volumes (both
// refused), and links held outside kuso.

const (
	annRenamedFrom = "kuso.sislelabs.com/renamed-from"
	annRenameClaim = "kuso.sislelabs.com/rename-claimed-at"
	// annRenameClaimBy is addonop.Process of the claim's holder.
	annRenameClaimBy = "kuso.sislelabs.com/rename-claimed-by"
	renameBudget     = 2 * time.Minute
	renameClaimTTL   = renameBudget + time.Minute
	renameMaxRounds  = 6
)

var errRenameMoved = errors.New("changed while it was being renamed")

// renameState is the old side as one read saw it.
type renameState struct {
	svc  *kube.KusoService
	envs []kube.KusoEnvironment
	// Managed and password Secrets by name.
	secrets map[string]*corev1.Secret
}

// same reports whether nothing a copy carries differs between two reads.
// Status and resourceVersion don't count.
func (a *renameState) same(b *renameState) bool {
	if !sameCR(&a.svc.ObjectMeta, &b.svc.ObjectMeta, a.svc.Spec, b.svc.Spec) ||
		len(a.envs) != len(b.envs) || len(a.secrets) != len(b.secrets) {
		return false
	}
	for i := range a.envs {
		if a.envs[i].Name != b.envs[i].Name || !sameCR(&a.envs[i].ObjectMeta, &b.envs[i].ObjectMeta, a.envs[i].Spec, b.envs[i].Spec) {
			return false
		}
	}
	for name, sec := range a.secrets {
		if b.secrets[name] == nil || b.secrets[name].UID != sec.UID || b.secrets[name].ResourceVersion != sec.ResourceVersion {
			return false
		}
	}
	return true
}

func sameCR(a, b *metav1.ObjectMeta, aSpec, bSpec any) bool {
	return a.UID == b.UID && maps.Equal(a.Labels, b.Labels) && maps.Equal(a.Annotations, b.Annotations) && reflect.DeepEqual(aSpec, bSpec)
}

type rename struct {
	s                         *Service
	ns, project, oldN, newN   string
	baseDomain                string
	target                    *kube.KusoService
	otherSecrets              map[string]string // variable Secrets of other services
	madeSecrets, madeEnvs     []metav1.ObjectMeta
	madeTarget, pastTheSwitch bool
	// switchTried: the old service may be marked, even if the call failed.
	switchTried bool
	hosts       renameHosts
	// lockedHosts are the generated hosts the rename holds lockHosts for.
	lockedHosts map[string]bool
	refs        RenameRefs
}

// RenameResult is the renamed service, and what followed it to its new
// address.
type RenameResult struct {
	*kube.KusoService
	References RenameRefs `json:"references"`
}

// RenameService moves a service and its non-preview envs to another name.
func (s *Service) RenameService(ctx context.Context, project, oldName, newName string) (*RenameResult, error) {
	if oldName == newName {
		return nil, fmt.Errorf("%w: new name must differ from old", ErrInvalid)
	}
	if err := CheckServiceName(newName); err != nil {
		return nil, err
	}
	// A caller that goes away must not leave it half done.
	ctx, cancel := context.WithTimeout(kube.WithServerValues(context.WithoutCancel(ctx)), renameBudget)
	defer cancel()
	ctx, rev := s.beginRevision(ctx)
	ns, err := s.namespaceFor(ctx, project)
	if err != nil {
		return nil, err
	}
	proj, err := s.Kube.GetKusoProject(ctx, s.Namespace, project)
	if err != nil {
		return nil, fmt.Errorf("get project: %w", err)
	}
	r := &rename{s: s, ns: ns, project: project, oldN: oldName, newN: newName, baseDomain: proj.Spec.BaseDomain, otherSecrets: map[string]string{}}
	// Host locks are taken before service locks.
	ctx, unlockHosts, err := r.lockMovedHosts(ctx)
	if err != nil {
		return nil, err
	}
	defer unlockHosts()
	names := []string{oldName, newName}
	slices.Sort(names)
	for _, n := range names {
		defer s.lockService(project, n).Unlock()
	}
	svcs, err := s.Kube.ListKusoServicesByLabels(ctx, ns, map[string]string{labelProject: project})
	if err != nil {
		return nil, fmt.Errorf("list services: %w", err)
	}
	for i := range svcs {
		if short := shortServiceName(project, svcs[i].Name); short != oldName && short != newName {
			r.otherSecrets[kube.ServiceSecretName(project, short)] = short
		}
	}
	st, err := r.read(ctx)
	if err != nil {
		return nil, err
	}
	for i := range st.envs {
		if st.envs[i].Spec.Kind == "preview" {
			continue
		}
		var done func()
		if ctx, done, err = s.lockEnv(ctx, ns, st.envs[i].Name, "rename"); err != nil {
			return nil, err
		}
		defer done()
	}
	// The locks may have been waited for.
	if st, err = r.read(ctx); err != nil {
		return nil, err
	}
	if to := st.svc.Annotations[kube.AnnotationRenamedTo]; to != "" && to != newName {
		return nil, fmt.Errorf("%w: service %s/%s is being renamed to %s; finish that first by asking for it again", ErrConflict, project, oldName, to)
	}
	if err := r.checkSafe(ctx, st); err != nil {
		return nil, err
	}
	if r.hosts, err = r.movedHosts(ctx); err != nil {
		return nil, err
	}
	if err := r.claim(ctx, st); err != nil {
		return nil, err
	}
	svc, err := r.run(ctx, st)
	if err != nil && !r.pastTheSwitch {
		if !r.undo(ctx) {
			return nil, fmt.Errorf("%w; part of the copy under %s is left: it is removed within a few minutes, or ask for the rename again to finish it", err, newName)
		}
		return nil, err
	}
	recordRename(ctx, rev, project, oldName, newName)
	created := &RenameResult{KusoService: svc, References: r.refs}
	if err != nil {
		return created, fmt.Errorf("the service now runs as %s, but removing %s did not finish; rename it again to finish: %w", newName, oldName, err)
	}
	return created, nil
}

// read is a live read of everything the rename moves.
func (r *rename) read(ctx context.Context) (*renameState, error) {
	s := r.s
	svc, err := s.GetService(ctx, r.project, r.oldN)
	if err != nil {
		return nil, err
	}
	envs, err := s.Kube.ListKusoEnvironmentsLive(ctx, r.ns, map[string]string{labelProject: r.project, labelService: r.oldN})
	if err != nil {
		return nil, fmt.Errorf("list envs: %w", err)
	}
	slices.SortFunc(envs, func(a, b kube.KusoEnvironment) int { return strings.Compare(a.Name, b.Name) })
	st := &renameState{svc: svc, envs: envs, secrets: map[string]*corev1.Secret{}}
	if s.Kube.Clientset == nil {
		return st, nil
	}
	for _, name := range r.secretCandidates(envs) {
		sec, err := s.Kube.Clientset.CoreV1().Secrets(r.ns).Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read secret %s: %w", name, err)
		}
		if owner := sec.Labels[labelProject]; owner != "" && owner != r.project {
			continue // another project's, at a name that concatenates the same
		}
		st.secrets[name] = sec
	}
	for i := range envs {
		if envs[i].Spec.Kind == "preview" || envs[i].Spec.BasicAuthSecret != kube.IngressAuthSecretName(envs[i].Name) {
			continue
		}
		sec, err := s.ownIngressAuthSecret(ctx, r.ns, r.project, envs[i].Name)
		if err != nil {
			return nil, err
		}
		if sec != nil {
			st.secrets[sec.Name] = sec
		}
	}
	return st, nil
}

// secretCandidates names the managed Secrets (<p>-<old>-secrets,
// <p>-<old>-<env>-secrets) that may exist.
func (r *rename) secretCandidates(envs []kube.KusoEnvironment) []string {
	out := []string{kube.ServiceSecretName(r.project, r.oldN)}
	for i := range envs {
		if envs[i].Spec.Kind == "preview" {
			continue
		}
		out = append(out, kube.EnvSecretName(r.project, r.oldN, envShortName(envs[i].Name, r.project, r.oldN)))
		if scope := envs[i].Labels[labelEnv]; scope != "" {
			out = append(out, kube.EnvSecretName(r.project, r.oldN, scope))
		}
		for _, n := range envs[i].Spec.EnvFromSecrets {
			if isManagedServiceSecretName(n, r.project, r.oldN) {
				out = append(out, n)
			}
		}
	}
	slices.Sort(out)
	out = slices.Compact(out)
	prefix := r.project + "-" + r.oldN + "-"
	return slices.DeleteFunc(out, func(n string) bool { return !strings.HasPrefix(n, prefix) || r.otherSecrets[n] != "" })
}

func (r *rename) newEnvName(e *kube.KusoEnvironment) string {
	return fmt.Sprintf("%s-%s-%s", r.project, r.newN, envShortName(e.Name, r.project, r.oldN))
}

// checkSafe refuses what a rename can't carry. Run on every read: it must
// also hold for what appeared meanwhile.
func (r *rename) checkSafe(ctx context.Context, st *renameState) error {
	if err := r.s.checkRenameSafe(ctx, r.ns, r.project, r.oldN, r.newN, st.svc, st.envs); err != nil {
		return err
	}
	for i := range st.envs {
		e := &st.envs[i]
		_, to, moves := r.movedHost(e)
		if !moves {
			continue
		}
		if !r.lockedHosts[to] {
			return fmt.Errorf("%w: environment %s changed as the rename began; try again", ErrConflict, envShortName(e.Name, r.project, r.oldN))
		}
		if err := r.s.checkNewHostsFree(ctx, r.project, r.newN, r.newEnvName(e), []string{to}, nil); err != nil {
			return err
		}
	}
	return nil
}

// movedHost is the host kuso generated for env under the old name, and the
// one it gets under the new. A host someone chose stays: moves is false.
func (r *rename) movedHost(env *kube.KusoEnvironment) (from, to string, moves bool) {
	from = webHostForEnv(env, r.project, r.oldN, r.baseDomain)
	if from == "" || env.Spec.Host != from {
		return "", "", false
	}
	return from, webHostForEnv(env, r.project, r.newN, r.baseDomain), true
}

func (r *rename) lockMovedHosts(ctx context.Context) (context.Context, func(), error) {
	envs, err := r.s.Kube.ListKusoEnvironmentsLive(ctx, r.ns, map[string]string{labelProject: r.project, labelService: r.oldN})
	if err != nil {
		return ctx, nil, fmt.Errorf("list envs: %w", err)
	}
	var unlocks []func()
	unlock := func() {
		for _, u := range slices.Backward(unlocks) {
			u()
		}
	}
	r.lockedHosts = map[string]bool{}
	for i := range envs {
		_, to, moves := r.movedHost(&envs[i])
		if !moves {
			continue
		}
		var done func()
		if ctx, done, err = r.s.lockHosts(ctx, r.ns, r.newEnvName(&envs[i]), to); err != nil {
			unlock()
			return ctx, nil, err
		}
		unlocks, r.lockedHosts[to] = append(unlocks, done), true
	}
	return ctx, unlock, nil
}

// claim creates the new service CR, or takes over the one an unfinished
// rename of the same service left.
func (r *rename) claim(ctx context.Context, st *renameState) error {
	s, fqn := r.s, serviceCRName(r.project, r.newN)
	taken := fmt.Errorf("%w: service %s/%s already exists", ErrConflict, r.project, r.newN)
	now := time.Now().UTC().Format(time.RFC3339)
	cur, err := s.Kube.GetKusoService(ctx, r.ns, fqn)
	if err == nil {
		if cur.Annotations[annRenamedFrom] != r.oldN || cur.Spec.Project != r.project || cur.DeletionTimestamp != nil {
			return taken
		}
		if s.renameClaimHeld(ctx, cur) {
			return fmt.Errorf("%w: %s is being renamed to %s right now", ErrConflict, r.oldN, r.newN)
		}
		seen := cur.ResourceVersion
		r.target, err = s.Kube.UpdateKusoServiceWithRetry(ctx, r.ns, fqn, func(c *kube.KusoService) error {
			if c.ResourceVersion != seen {
				return fmt.Errorf("%w: %s is being renamed to %s right now", ErrConflict, r.oldN, r.newN)
			}
			c.Annotations[annRenameClaim], c.Annotations[annRenameClaimBy] = now, addonop.Process()
			return nil
		})
		if err != nil {
			return err
		}
		r.madeTarget = true
		return nil
	}
	if !apierrors.IsNotFound(err) {
		return fmt.Errorf("check service %s: %w", fqn, err)
	}
	var newEnvs []string
	for i := range st.envs {
		if st.envs[i].Spec.Kind != "preview" {
			newEnvs = append(newEnvs, r.newEnvName(&st.envs[i]))
		}
	}
	if err := s.checkReleaseNameFree(ctx, r.ns, append([]string{fqn}, newEnvs...)...); err != nil {
		return err
	}
	if err := r.checkTargetSecretsFree(ctx, st); err != nil {
		return err
	}
	svc := r.newService(st)
	svc.Annotations[annRenameClaim], svc.Annotations[annRenameClaimBy] = now, addonop.Process()
	r.target, err = s.Kube.CreateKusoService(ctx, r.ns, svc)
	if apierrors.IsAlreadyExists(err) {
		return taken
	}
	if err != nil {
		return fmt.Errorf("create renamed service: %w", err)
	}
	r.madeTarget = true
	return nil
}

// checkTargetSecretsFree refuses a name whose managed Secrets would land on
// another owner's. Names are raw concatenations: "a"+"b-c" and "a-b"+"c" meet
// across projects, "api"+"staging" and "api-staging" within one.
func (r *rename) checkTargetSecretsFree(ctx context.Context, st *renameState) error {
	if r.s.Kube.Clientset == nil {
		return nil
	}
	for _, to := range r.renamedSecrets(st) {
		if short := r.otherSecrets[to]; short != "" {
			return fmt.Errorf("%w: %s holds the variables of service %s; pick another name", ErrConflict, to, short)
		}
		cur, err := r.s.Kube.Clientset.CoreV1().Secrets(r.ns).Get(ctx, to, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return fmt.Errorf("check secret %s: %w", to, err)
		}
		if owner := cur.Labels[labelProject]; owner != r.project {
			return fmt.Errorf("%w: secret %s already exists and doesn't belong to project %s; delete it or pick another name", ErrConflict, to, r.project)
		}
	}
	return nil
}

// newSecretName is "" for a Secret that isn't a managed one (a password).
func (r *rename) newSecretName(from string) string {
	prefix := r.project + "-" + r.oldN + "-"
	if !strings.HasPrefix(from, prefix) || !strings.HasSuffix(from, "-secrets") {
		return ""
	}
	return r.project + "-" + r.newN + "-" + strings.TrimPrefix(from, prefix)
}

func (r *rename) run(ctx context.Context, st *renameState) (*kube.KusoService, error) {
	// Already switched by a rename that was cut off: the new side may have
	// been edited since, so only what is missing there is copied.
	settled := st.svc.Annotations[kube.AnnotationRenamedTo] == r.newN
	if settled {
		r.pastTheSwitch = true
		if err := r.fill(ctx, st); err != nil {
			return r.target, err
		}
	}
	for i := 0; i < renameMaxRounds && !settled; i++ {
		if err := r.copy(ctx, st); err != nil {
			return nil, err
		}
		again, err := r.read(ctx)
		if err != nil {
			return nil, err
		}
		settled = st.same(again)
		st = again
		if settled {
			err := r.switchOver(ctx, st)
			if err == nil {
				break
			}
			if !apierrors.IsConflict(err) {
				return nil, err
			}
			settled = false
			if st, err = r.read(ctx); err != nil {
				return nil, err
			}
		}
		if err := r.checkSafe(ctx, st); err != nil {
			return nil, err
		}
	}
	if !settled {
		return nil, fmt.Errorf("%w: service %s/%s keeps changing; nothing was renamed, try again when it is quiet", ErrConflict, r.project, r.oldN)
	}
	r.pastTheSwitch = true
	// While the old service is there, asking for the rename again retries this.
	if err := r.repointCopies(ctx, st.svc); err != nil {
		return r.target, err
	}
	// Workers name their image source by short name; left alone they'd stay
	// pinned to the old service's last image until it's GC'd.
	consumerErr := errors.Join(r.s.repointFromServiceConsumers(ctx, r.ns, r.project, r.oldN, r.newN), r.repointAddresses(ctx), r.moveDeployHook(ctx))
	if err := r.moveBuilds(ctx); err != nil {
		return r.target, errors.Join(err, consumerErr)
	}
	if err := r.removeOld(ctx, st); err != nil {
		return r.target, errors.Join(err, consumerErr)
	}
	renamedAt := time.Now()
	histErr := r.s.moveHistory(ctx, r.project, r.oldN, r.target, renamedAt)
	if histErr != nil {
		slog.WarnContext(ctx, "rename: history not moved yet; RunRenameRepair does it", "service", r.target.Name, "err", histErr)
	}
	done, err := r.s.Kube.UpdateKusoServiceWithRetry(ctx, r.ns, r.target.Name, func(c *kube.KusoService) error {
		delete(c.Annotations, annRenamedFrom)
		if histErr != nil {
			c.Annotations[annHistoryFrom] = historyFrom(r.oldN, renamedAt)
		}
		delete(c.Annotations, annRenameClaim)
		delete(c.Annotations, annRenameClaimBy)
		return nil
	})
	if err == nil {
		r.target = done
	} else {
		slog.WarnContext(ctx, "rename: drop the marker; it only says where the service came from", "service", r.target.Name, "err", err)
	}
	return r.target, consumerErr
}

func (r *rename) newService(st *renameState) *kube.KusoService {
	anns := map[string]string{}
	maps.Copy(anns, st.svc.Annotations)
	delete(anns, kube.AnnotationRenamedTo)
	delete(anns, annRenameClaim)
	delete(anns, annRenameClaimBy)
	anns[annRenamedFrom] = r.oldN
	if since := kube.ServiceSince(st.svc); !since.IsZero() {
		anns[kube.AnnFirstCreated] = since.UTC().Format(time.RFC3339)
	}
	spec := st.svc.Spec
	// A display name nobody chose is the name, and follows it.
	if spec.DisplayName == r.oldN {
		spec.DisplayName = r.newN
	}
	spec.EnvVars, _ = r.hosts.vars(renameSecretRefs(spec.EnvVars, r.renamedSecrets(st)))
	return &kube.KusoService{
		ObjectMeta: metav1.ObjectMeta{
			Name:            serviceCRName(r.project, r.newN),
			Labels:          copyLabelsWithService(st.svc.Labels, r.project, r.newN),
			Annotations:     anns,
			OwnerReferences: st.svc.OwnerReferences,
		},
		Spec: spec,
	}
}

// renamedSecrets maps every managed Secret the old side has or could mount.
func (r *rename) renamedSecrets(st *renameState) map[string]string {
	out := map[string]string{}
	for _, from := range r.secretCandidates(st.envs) {
		if to := r.newSecretName(from); to != "" {
			out[from] = to
		}
	}
	return out
}

func (r *rename) newEnv(st *renameState, old *kube.KusoEnvironment) *kube.KusoEnvironment {
	short, name := envShortName(old.Name, r.project, r.oldN), r.newEnvName(old)
	// The scope label is carried, not derived: an env-group clone is named
	// <p>-<svc>-<group>-production but scoped env=<group>.
	labels := copyLabelsWithService(old.Labels, r.project, r.newN)
	if labels[labelEnv] == "" {
		labels[labelEnv] = short
	}
	anns := map[string]string{}
	maps.Copy(anns, old.Annotations)
	// The new name is another backup prefix.
	delete(anns, kube.AnnotationBackupOwner)
	secrets := r.renamedSecrets(st)
	spec := old.Spec
	spec.Service = r.target.Name
	if from, to, moves := r.movedHost(old); moves {
		spec.Host = to
		spec.TLSHosts = slices.Clone(old.Spec.TLSHosts)
		for i, h := range spec.TLSHosts {
			if strings.EqualFold(h, from) {
				spec.TLSHosts[i] = to
			}
		}
	}
	spec.EnvVars, _ = r.hosts.vars(renameSecretRefs(old.Spec.EnvVars, secrets))
	spec.EnvFromSecrets = renameSecretList(old.Spec.EnvFromSecrets, secrets)
	spec.Files = slices.Clone(old.Spec.Files)
	for i, f := range spec.Files {
		if to := secrets[f.Secret]; to != "" {
			spec.Files[i].Secret = to
		}
	}
	if spec.BasicAuthSecret == kube.IngressAuthSecretName(old.Name) {
		spec.BasicAuthSecret = kube.IngressAuthSecretName(name)
	}
	return &kube.KusoEnvironment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Labels: labels, Annotations: anns,
			OwnerReferences: []metav1.OwnerReference{kube.OwnerRefForService(r.target)}},
		Spec: spec,
	}
}

// copy makes the new side match st.
func (r *rename) copy(ctx context.Context, st *renameState) error {
	s := r.s
	want := r.newService(st)
	got, err := s.Kube.UpdateKusoServiceWithRetry(ctx, r.ns, want.Name, func(c *kube.KusoService) error {
		if c.UID != r.target.UID {
			return fmt.Errorf("%w: service %s was deleted meanwhile", ErrConflict, r.newN)
		}
		claim, by := c.Annotations[annRenameClaim], c.Annotations[annRenameClaimBy]
		c.Labels, c.Annotations, c.Spec = want.Labels, want.Annotations, want.Spec
		c.Annotations[annRenameClaim], c.Annotations[annRenameClaimBy] = claim, by
		return nil
	})
	if err != nil {
		return fmt.Errorf("write renamed service: %w", err)
	}
	r.target = got
	// Secrets before the envs that mount them.
	for from, to := range r.renamedSecrets(st) {
		if st.secrets[from] == nil {
			continue
		}
		if err := r.copySecret(ctx, st.secrets[from], to); err != nil {
			return err
		}
	}
	keep := map[string]bool{}
	for i := range st.envs {
		if st.envs[i].Spec.Kind == "preview" {
			continue
		}
		keep[r.newEnvName(&st.envs[i])] = true
		if err := r.copyEnv(ctx, st, &st.envs[i]); err != nil {
			return fmt.Errorf("clone env %s: %w", envShortName(st.envs[i].Name, r.project, r.oldN), err)
		}
	}
	// An env deleted on the old side since an earlier round.
	for _, m := range r.madeEnvs {
		if !keep[m.Name] {
			if err := s.Kube.DeleteKusoEnvironment(ctx, r.ns, m.Name); err != nil && !apierrors.IsNotFound(err) {
				return err
			}
		}
	}
	return nil
}

// fill creates what the new side still lacks.
func (r *rename) fill(ctx context.Context, st *renameState) error {
	for from, to := range r.renamedSecrets(st) {
		if st.secrets[from] == nil {
			continue
		}
		_, err := r.s.Kube.Clientset.CoreV1().Secrets(r.ns).Get(ctx, to, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			err = r.copySecret(ctx, st.secrets[from], to)
		}
		if err != nil {
			return err
		}
	}
	for i := range st.envs {
		e := &st.envs[i]
		if e.Spec.Kind == "preview" {
			continue
		}
		_, err := r.s.Kube.GetKusoEnvironment(ctx, r.ns, r.newEnvName(e))
		if apierrors.IsNotFound(err) {
			err = r.copyEnv(ctx, st, e)
		}
		if err != nil {
			return err
		}
	}
	return nil
}

func (r *rename) copySecret(ctx context.Context, src *corev1.Secret, to string) error {
	secrets := r.s.Kube.Clientset.CoreV1().Secrets(r.ns)
	labels := maps.Clone(src.Labels)
	if labels[labelService] != "" {
		labels[labelService] = r.newN
	}
	made, err := secrets.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: to, Namespace: r.ns, Labels: labels, Annotations: src.Annotations},
		Type:       src.Type, Data: src.Data,
	}, metav1.CreateOptions{})
	if err == nil {
		r.madeSecrets = append(r.madeSecrets, made.ObjectMeta)
		return nil
	}
	if !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("copy secret %s → %s: %w", src.Name, to, err)
	}
	cur, err := secrets.Get(ctx, to, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("copy secret %s → %s: %w", src.Name, to, err)
	}
	if owner := cur.Labels[labelProject]; owner != src.Labels[labelProject] {
		return fmt.Errorf("%w: secret %s already exists and doesn't belong to project %s; delete it or pick another name", ErrConflict, to, r.project)
	}
	if reflect.DeepEqual(cur.Data, src.Data) {
		return nil
	}
	// This rename's earlier round, or a leftover that would otherwise be
	// mounted in place of the real values.
	cur.Data = src.Data
	if _, err := secrets.Update(ctx, cur, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("copy secret %s → %s: %w", src.Name, to, err)
	}
	return nil
}

func (r *rename) copyEnv(ctx context.Context, st *renameState, old *kube.KusoEnvironment) error {
	s, want := r.s, r.newEnv(st, old)
	env, err := s.Kube.CreateKusoEnvironment(ctx, r.ns, want)
	switch {
	case err == nil:
		r.madeEnvs = append(r.madeEnvs, env.ObjectMeta)
	case apierrors.IsAlreadyExists(err):
		env, err = s.Kube.UpdateKusoEnvironmentWithRetry(ctx, r.ns, want.Name, func(e *kube.KusoEnvironment) error {
			if e.Spec.Project != r.project || e.Spec.Service != r.target.Name {
				return fmt.Errorf("%w: environment %s already exists", ErrConflict, e.Name)
			}
			e.Labels, e.Annotations, e.Spec = want.Labels, want.Annotations, want.Spec
			e.OwnerReferences = want.OwnerReferences
			return nil
		})
		if err != nil {
			return err
		}
	default:
		return err
	}
	return r.copyIngressAuth(ctx, st, old, env)
}

func (r *rename) copyIngressAuth(ctx context.Context, st *renameState, old, env *kube.KusoEnvironment) error {
	if r.s.Kube.Clientset == nil || old.Spec.BasicAuthSecret != kube.IngressAuthSecretName(old.Name) {
		return nil
	}
	src := st.secrets[old.Spec.BasicAuthSecret]
	if src == nil {
		// Already blocked before the rename; it stays blocked.
		slog.WarnContext(ctx, "rename: env password secret missing, set the password again", "env", env.Name)
		return nil
	}
	cur, err := r.s.ownIngressAuthSecret(ctx, r.ns, r.project, env.Name)
	if err != nil {
		return err
	}
	if cur != nil && reflect.DeepEqual(cur.Data, src.Data) {
		return nil
	}
	return r.s.writeIngressAuthSecret(ctx, r.ns, r.project, env, src.Data[ingressAuthKey])
}

// switchOver marks the old service as renamed, if it is still the one that
// was copied (a conflict otherwise).
func (r *rename) switchOver(ctx context.Context, st *renameState) error {
	if st.svc.Annotations[kube.AnnotationRenamedTo] == r.newN {
		return nil
	}
	r.switchTried = true
	return r.s.Kube.MarkServiceRenamed(ctx, r.ns, st.svc, r.newN)
}

// undo removes what this call made, never by name alone, and reports whether
// nothing is left. What it can't remove keeps the target's claim, which
// RunRenameRepair takes up once it has run out.
func (r *rename) undo(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 30*time.Second)
	defer cancel()
	clean := true
	warn := func(what, name string, err error) {
		if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			clean = false
			slog.WarnContext(ctx, "rename: undo left something behind", what, name, "err", err)
		}
	}
	keepTarget := false
	// A switch that may have landed must be taken back first: without the
	// target the old service could not be edited, and only a rename to the
	// same name would free it.
	if r.switchTried {
		_, err := r.s.Kube.ClearServiceRenamed(ctx, r.ns, serviceCRName(r.project, r.oldN), r.newN)
		warn("service", r.oldN, err)
		keepTarget = err != nil && !apierrors.IsNotFound(err)
	}
	for _, m := range r.madeEnvs {
		warn("env", m.Name, r.s.Kube.Dynamic.Resource(kube.GVREnvironments).Namespace(r.ns).
			Delete(ctx, m.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &m.UID}}))
	}
	for _, m := range r.madeSecrets {
		warn("secret", m.Name, r.s.Kube.Clientset.CoreV1().Secrets(r.ns).
			Delete(ctx, m.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &m.UID}}))
	}
	// The target goes last, and only once the rest has: its claim is how
	// RunRenameRepair finds what is left.
	keepTarget = keepTarget || !clean
	if r.madeTarget && !keepTarget {
		warn("service", r.newN, r.s.Kube.Dynamic.Resource(kube.GVRServices).Namespace(r.ns).
			Delete(ctx, r.target.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &r.target.UID}}))
	}
	return clean && !keepTarget
}

// removeOld deletes the old side, re-copying whatever moved since st.
func (r *rename) removeOld(ctx context.Context, st *renameState) error {
	var orphans error
	renamed := r.renamedSecrets(st)
	for pass := 0; ; pass++ {
		for i := range st.envs {
			err := r.removeEnv(ctx, st, &st.envs[i])
			if errors.Is(err, errEnvCleanupOrphans) {
				orphans = errors.Join(orphans, err)
			} else if err != nil {
				return err
			}
		}
		// An env added on another replica as the switch was made.
		left, err := r.s.Kube.ListKusoEnvironmentsLive(ctx, r.ns, map[string]string{labelProject: r.project, labelService: r.oldN})
		if err != nil {
			return fmt.Errorf("list envs: %w", err)
		}
		left = slices.DeleteFunc(left, func(e kube.KusoEnvironment) bool { return e.DeletionTimestamp != nil })
		if len(left) == 0 {
			break
		}
		if pass == renameMaxRounds {
			return fmt.Errorf("%w: environments of %s keep appearing", ErrConflict, r.oldN)
		}
		st.envs = append(st.envs[:0:0], left...)
		maps.Copy(renamed, r.renamedSecrets(st))
		if err := r.fill(ctx, st); err != nil {
			return err
		}
	}
	if err := r.s.deleteServiceWith(ctx, r.project, r.oldN, serviceDelete{keepHistory: true, keepSecrets: true}); err != nil && !errors.Is(err, ErrNotFound) {
		return fmt.Errorf("delete service %s: %w", r.oldN, err)
	}
	// Last, so a value stored while the rest went is still found here.
	for range renameMaxRounds {
		removed := false
		for from, to := range renamed {
			base := st.secrets[from]
			if base == nil {
				base = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: from}}
			}
			did, err := r.removeSecret(ctx, base, to)
			if err != nil {
				return err
			}
			removed = removed || did
		}
		if !removed {
			break
		}
	}
	// What the old name's earlier values were; its revisions stay with it.
	if err := r.removeVarHistory(ctx); err != nil {
		orphans = errors.Join(orphans, err)
	}
	return orphans
}

func (r *rename) removeVarHistory(ctx context.Context) error {
	if r.s.Kube.Clientset == nil {
		return nil
	}
	for _, name := range kube.ServiceHistorySecretNames(r.project, r.oldN) {
		sec, err := r.s.Kube.GetOwnedSecret(ctx, r.ns, r.project, name)
		if apierrors.IsNotFound(err) || errors.Is(err, kube.ErrNotOwned) {
			continue
		}
		if err == nil {
			err = r.s.Kube.Clientset.CoreV1().Secrets(r.ns).Delete(ctx, sec.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &sec.UID}})
		}
		if err != nil && !apierrors.IsNotFound(err) {
			return fmt.Errorf("remove %s: %w", name, err)
		}
	}
	return nil
}

func (r *rename) removeEnv(ctx context.Context, st *renameState, old *kube.KusoEnvironment) error {
	for range renameMaxRounds {
		if old.Spec.Kind != "preview" {
			if live, err := r.s.Kube.GetKusoEnvironment(ctx, r.ns, r.newEnvName(old)); err != nil {
				return fmt.Errorf("the copy of %s can't be read, so the original stays: %w", old.Name, err)
			} else if live.DeletionTimestamp != nil {
				return fmt.Errorf("%w: the copy of %s is being deleted, so the original stays", ErrConflict, old.Name)
			}
			if auth, err := r.s.ownIngressAuthSecret(ctx, r.ns, r.project, old.Name); err != nil {
				return err
			} else if auth != nil {
				st.secrets[auth.Name] = auth
				if err := r.copyIngressAuth(ctx, st, old, &kube.KusoEnvironment{ObjectMeta: r.envMeta(ctx, old), Spec: kube.KusoEnvironmentSpec{Service: r.target.Name}}); err != nil {
					return err
				}
			}
		}
		rv := old.ResourceVersion
		err := r.s.deleteEnvironmentWith(ctx, r.project, old.Name, envDelete{force: true, keepSecrets: old.Spec.Kind != "preview", resourceVersion: rv})
		if err == nil || apierrors.IsNotFound(err) || errors.Is(err, ErrNotFound) {
			return nil
		}
		if !apierrors.IsConflict(err) {
			return fmt.Errorf("delete env %s: %w", old.Name, err)
		}
		live, gerr := r.s.Kube.GetKusoEnvironment(ctx, r.ns, old.Name)
		if apierrors.IsNotFound(gerr) {
			return nil
		}
		if gerr != nil {
			return gerr
		}
		if old.Spec.Kind != "preview" && !sameCR(&old.ObjectMeta, &live.ObjectMeta, old.Spec, live.Spec) {
			if err := r.copyEnv(ctx, st, live); err != nil {
				return err
			}
		}
		*old = *live
	}
	return fmt.Errorf("%w: environment %s %w", ErrConflict, old.Name, errRenameMoved)
}

func (r *rename) envMeta(ctx context.Context, old *kube.KusoEnvironment) metav1.ObjectMeta {
	if e, err := r.s.Kube.GetKusoEnvironment(ctx, r.ns, r.newEnvName(old)); err == nil {
		return e.ObjectMeta
	}
	return metav1.ObjectMeta{Name: r.newEnvName(old)}
}

// removeSecret deletes copied (the version that was copied to `to`), folding
// what was written to it since into the copy first.
func (r *rename) removeSecret(ctx context.Context, copied *corev1.Secret, to string) (bool, error) {
	if r.s.Kube.Clientset == nil {
		return false, nil
	}
	secrets := r.s.Kube.Clientset.CoreV1().Secrets(r.ns)
	for range renameMaxRounds {
		live, err := secrets.Get(ctx, copied.Name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		if err != nil {
			return false, fmt.Errorf("read secret %s: %w", copied.Name, err)
		}
		if owner := live.Labels[labelProject]; owner != "" && owner != r.project {
			return false, nil
		}
		if live.UID != copied.UID {
			// Made anew since: all of it is a change, and none of it a removal.
			copied = &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: live.Name, UID: live.UID}}
		}
		if err := r.foldSecret(ctx, copied, live, to); apierrors.IsConflict(err) {
			continue
		} else if err != nil {
			return false, err
		}
		err = secrets.Delete(ctx, live.Name, metav1.DeleteOptions{Preconditions: &metav1.Preconditions{UID: &live.UID, ResourceVersion: &live.ResourceVersion}})
		if err == nil || apierrors.IsNotFound(err) {
			return true, nil
		}
		if !apierrors.IsConflict(err) {
			return false, fmt.Errorf("delete secret %s: %w", live.Name, err)
		}
		copied = live
	}
	return false, fmt.Errorf("%w: secret %s %w", ErrConflict, copied.Name, errRenameMoved)
}

// foldSecret applies the difference between base and live to the copy, and
// makes sure the copy exists before its original may go.
func (r *rename) foldSecret(ctx context.Context, base, live *corev1.Secret, to string) error {
	secrets := r.s.Kube.Clientset.CoreV1().Secrets(r.ns)
	cur, err := secrets.Get(ctx, to, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		if len(live.Data) == 0 {
			return nil
		}
		return r.copySecret(ctx, live, to)
	}
	if err != nil {
		return fmt.Errorf("read secret %s: %w", to, err)
	}
	upd := cur.DeepCopy()
	if upd.Data == nil {
		upd.Data = map[string][]byte{}
	}
	for k, v := range live.Data {
		if old, had := base.Data[k]; !had || string(old) != string(v) {
			upd.Data[k] = v
		}
	}
	for k := range base.Data {
		if _, has := live.Data[k]; !has {
			delete(upd.Data, k)
		}
	}
	if reflect.DeepEqual(upd.Data, cur.Data) {
		return nil
	}
	if _, err := secrets.Update(ctx, upd, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("update secret %s: %w", to, err)
	}
	return nil
}
