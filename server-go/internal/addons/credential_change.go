package addons

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"kuso/server/internal/addonop"
	"kuso/server/internal/kube"
)

// A credential change touches two places that can't commit together: the
// datastore and the Secret apps read. The record (<addon>-credential-change)
// is written before either. It is the per-addon lock across replicas, and it
// holds the new credential, so a change cut off half-way can be finished by
// the next attempt or by RunCredentialRecovery.

const (
	credentialChangeSuffix = "-credential-change"
	credentialChangeLabel  = "kuso.sislelabs.com/credential-change"
	annCredentialLease     = "kuso.sislelabs.com/credential-change-lease"

	credentialKindDB       = "db"
	credentialKindS3       = "s3"
	credentialKindInstance = "instance"

	credKeyNew        = "new"
	credKeyOld        = "old"
	credKeyAccessKey  = "accessKey"
	credKeyOldKey     = "oldAccessKey"
	credKeyRotateRoot = "rotateRoot"
	credKeyRoot       = "rootPassword"
	// credKeyPending marks a repair the datastore has not heard of yet; the
	// record stays until it has.
	credKeyPending = "pending"

	// The lease outlives the budget, so a holder's context always ends
	// before anyone else may take the change over.
	dbChangeBudget       = 2 * time.Minute
	s3ChangeBudget       = 6 * time.Minute
	credentialLeaseSlack = time.Minute

	credentialRecoveryEvery = time.Minute
	// An instance addon's record is written before its CR exists; one with
	// no CR after this long belongs to an Add that failed.
	credentialOrphanAfter = time.Hour
)

var errNothingToResume = fmt.Errorf("%w: no unfinished credential change", ErrNotFound)

// connWriteBackoff spaces updateConnSecret's retries (tests shorten it).
var connWriteBackoff = 500 * time.Millisecond

type credentialChange struct {
	s       *Service
	sec     *corev1.Secret
	resumed bool
	// op is the addon's operation lock, held for the whole change.
	op *addonop.Lock
}

func (c *credentialChange) get(key string) string { return string(c.sec.Data[key]) }

// detachedChange returns a context a client disconnect doesn't cancel.
func detachedChange(ctx context.Context, budget time.Duration) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), budget)
}

// beginCredentialChange takes the addon's credential lock. fresh supplies the
// record of a new change; an abandoned earlier change of the same kind is
// resumed with the record it left instead. ErrConflict while one is running.
//
// A new password may not start next to another operation on the addon. One
// that was cut off is finished regardless: until it is, the datastore and the
// conn Secret disagree.
func (s *Service) beginCredentialChange(ctx context.Context, ns, fqn, kind string, owner *kube.KusoAddon, budget time.Duration, fresh func() (map[string][]byte, error)) (*credentialChange, error) {
	guard := addonop.For(s.Kube)
	op, err := guard.Lock(ctx, ns, fqn, addonop.Rotate, budget+credentialLeaseSlack)
	if err != nil {
		return nil, opConflict(err)
	}
	ch, err := s.recordCredentialChange(ctx, ns, fqn, kind, owner, budget, func() (map[string][]byte, error) {
		data, err := fresh()
		// A repair or a resync keeps the password it finds.
		if err == nil && string(data[credKeyNew]) != string(data[credKeyOld]) {
			err = opConflict(guard.Check(ctx, ns, fqn, addonop.Rotate))
		}
		return data, err
	})
	if err != nil {
		op.Release(ctx)
		return nil, err
	}
	ch.op = op
	return ch, nil
}

func (s *Service) recordCredentialChange(ctx context.Context, ns, fqn, kind string, owner *kube.KusoAddon, budget time.Duration, fresh func() (map[string][]byte, error)) (*credentialChange, error) {
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	name := fqn + credentialChangeSuffix
	busy := fmt.Errorf("%w: another credential change of %s is running; try again when it has finished", ErrConflict, fqn)
	lease := time.Now().Add(budget + credentialLeaseSlack).UTC().Format(time.RFC3339)
	cur, err := secrets.Get(ctx, name, metav1.GetOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return nil, fmt.Errorf("read credential change: %w", err)
	}
	if err == nil {
		if leaseHeld(cur) {
			return nil, busy
		}
		if cur.Labels[credentialChangeLabel] == kind && recordOwnedBy(cur, owner) {
			upd := cur.DeepCopy()
			metav1.SetMetaDataAnnotation(&upd.ObjectMeta, annCredentialLease, lease)
			got, err := secrets.Update(ctx, upd, metav1.UpdateOptions{})
			if apierrors.IsConflict(err) || apierrors.IsNotFound(err) {
				return nil, busy
			}
			if err != nil {
				return nil, fmt.Errorf("take over credential change: %w", err)
			}
			return &credentialChange{s: s, sec: got, resumed: true}, nil
		}
		if err := deleteExactSecret(ctx, s.Kube, cur); err != nil {
			return nil, fmt.Errorf("drop stale credential change: %w", err)
		}
	}
	data, err := fresh()
	if err != nil {
		return nil, err
	}
	sec := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:        name,
			Namespace:   ns,
			Labels:      map[string]string{credentialChangeLabel: kind, "app.kubernetes.io/managed-by": "kuso-server"},
			Annotations: map[string]string{annCredentialLease: lease},
		},
		Type: corev1.SecretTypeOpaque,
		Data: data,
	}
	if owner != nil {
		sec.OwnerReferences = []metav1.OwnerReference{kube.OwnerRefForAddon(owner)}
	}
	got, err := secrets.Create(ctx, sec, metav1.CreateOptions{})
	if apierrors.IsAlreadyExists(err) {
		return nil, busy
	}
	if err != nil {
		return nil, fmt.Errorf("record credential change: %w", err)
	}
	return &credentialChange{s: s, sec: got}, nil
}

// recordOwnedBy is false for a record left by an earlier addon of this name.
func recordOwnedBy(sec *corev1.Secret, owner *kube.KusoAddon) bool {
	return owner == nil || len(sec.OwnerReferences) == 0 || sec.OwnerReferences[0].UID == owner.UID
}

func leaseHeld(sec *corev1.Secret) bool {
	until, err := time.Parse(time.RFC3339, sec.Annotations[annCredentialLease])
	return err == nil && time.Now().Before(until)
}

// deleteExactSecret deletes sec unless it changed since it was read.
func deleteExactSecret(ctx context.Context, k *kube.Client, sec *corev1.Secret) error {
	err := k.Clientset.CoreV1().Secrets(sec.Namespace).Delete(ctx, sec.Name, metav1.DeleteOptions{
		Preconditions: &metav1.Preconditions{UID: &sec.UID, ResourceVersion: &sec.ResourceVersion},
	})
	if apierrors.IsNotFound(err) {
		return nil
	}
	return err
}

// save replaces a record key mid-change.
func (c *credentialChange) save(ctx context.Context, key, value string) error {
	upd := c.sec.DeepCopy()
	if upd.Data == nil {
		upd.Data = map[string][]byte{}
	}
	upd.Data[key] = []byte(value)
	got, err := c.s.Kube.Clientset.CoreV1().Secrets(upd.Namespace).Update(ctx, upd, metav1.UpdateOptions{})
	if err != nil {
		return fmt.Errorf("update credential change: %w", err)
	}
	c.sec = got
	return nil
}

// finish drops the record: both sides agree.
func (c *credentialChange) finish(ctx context.Context) {
	defer c.op.Release(ctx)
	ctx, cancel := detachedChange(ctx, 15*time.Second)
	defer cancel()
	if err := deleteExactSecret(ctx, c.s.Kube, c.sec); err != nil {
		slog.WarnContext(ctx, "addons: drop credential change record; it is replayed when its lease ends", "secret", c.sec.Namespace+"/"+c.sec.Name, "err", err)
	}
}

// release keeps the record and lets the next attempt resume it at once.
func (c *credentialChange) release(ctx context.Context) {
	defer c.op.Release(ctx)
	ctx, cancel := detachedChange(ctx, 15*time.Second)
	defer cancel()
	upd := c.sec.DeepCopy()
	delete(upd.Annotations, annCredentialLease)
	if _, err := c.s.Kube.Clientset.CoreV1().Secrets(upd.Namespace).Update(ctx, upd, metav1.UpdateOptions{}); err != nil && !apierrors.IsNotFound(err) {
		slog.WarnContext(ctx, "addons: release credential change; its lease runs out on its own", "secret", upd.Namespace+"/"+upd.Name, "err", err)
	}
}

// updateConnSecret applies mutate to the live conn Secret, retrying a write
// that lost a race or failed in transit.
func (s *Service) updateConnSecret(ctx context.Context, ns, name string, mutate func(*corev1.Secret) (bool, error)) error {
	secrets := s.Kube.Clientset.CoreV1().Secrets(ns)
	var err error
	for attempt := range 6 {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return errors.Join(err, ctx.Err())
			case <-time.After(time.Duration(attempt) * connWriteBackoff):
			}
		}
		var sec *corev1.Secret
		if sec, err = secrets.Get(ctx, name, metav1.GetOptions{}); apierrors.IsNotFound(err) {
			return err
		} else if err != nil {
			continue
		}
		changed, merr := mutate(sec)
		if merr != nil || !changed {
			return merr
		}
		if _, err = secrets.Update(ctx, sec, metav1.UpdateOptions{}); err == nil {
			return nil
		}
	}
	return err
}

// QueueInstanceProvision has RunCredentialRecovery create a tenant addon's
// database and role, retrying until the shared server is up.
func QueueInstanceProvision(ctx context.Context, k *kube.Client, a *kube.KusoAddon) error {
	_, err := k.Clientset.CoreV1().Secrets(a.Namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name: a.Name + credentialChangeSuffix, Namespace: a.Namespace,
			Labels:          map[string]string{credentialChangeLabel: credentialKindInstance, "app.kubernetes.io/managed-by": "kuso-server"},
			OwnerReferences: []metav1.OwnerReference{kube.OwnerRefForAddon(a)},
		},
		Type: corev1.SecretTypeOpaque,
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("queue database creation: %w", err)
	}
	return nil
}

// RunCredentialRecovery finishes credential changes their server never got to
// finish. Leader-gated.
func (s *Service) RunCredentialRecovery(ctx context.Context, logger *slog.Logger) {
	t := time.NewTicker(credentialRecoveryEvery)
	defer t.Stop()
	for {
		if err := s.recoverCredentialChanges(ctx, logger); err != nil && ctx.Err() == nil {
			logger.Warn("list unfinished credential changes", "err", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

func (s *Service) recoverCredentialChanges(ctx context.Context, logger *slog.Logger) error {
	list, err := s.Kube.Clientset.CoreV1().Secrets(metav1.NamespaceAll).List(ctx, metav1.ListOptions{LabelSelector: credentialChangeLabel})
	if err != nil {
		return err
	}
	for i := range list.Items {
		sec := &list.Items[i]
		fqn, ok := strings.CutSuffix(sec.Name, credentialChangeSuffix)
		if !ok || leaseHeld(sec) {
			continue
		}
		a, err := s.Kube.GetKusoAddon(ctx, sec.Namespace, fqn)
		if apierrors.IsNotFound(err) {
			if time.Since(sec.CreationTimestamp.Time) > credentialOrphanAfter {
				if err := deleteExactSecret(ctx, s.Kube, sec); err != nil {
					logger.Warn("drop credential change of a deleted addon", "addon", fqn, "namespace", sec.Namespace, "err", err)
				}
			}
			continue
		}
		if err == nil {
			err = s.resumeCredentialChange(ctx, a, sec.Labels[credentialChangeLabel])
		}
		if err != nil {
			logger.Warn("finish interrupted credential change", "addon", fqn, "namespace", sec.Namespace, "err", err)
			continue
		}
		logger.Warn("finished an interrupted credential change", "addon", fqn, "namespace", sec.Namespace)
	}
	return nil
}

func (s *Service) resumeCredentialChange(ctx context.Context, a *kube.KusoAddon, kind string) error {
	project, name := a.Spec.Project, ShortName(a.Spec.Project, a.Name)
	switch kind {
	case credentialKindDB:
		return s.RepairPassword(ctx, project, name)
	case credentialKindS3:
		_, err := s.rotateS3Credentials(ctx, project, name, S3RotateOptions{}, true)
		return err
	case credentialKindInstance:
		return s.ResyncInstanceAddon(ctx, project, name)
	}
	return fmt.Errorf("%w: unknown credential change kind %q", ErrInvalid, kind)
}
