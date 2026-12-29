package nodejoin

import (
	"context"
	"errors"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"

	"kuso/server/internal/db"
)

// KeyStore keeps the private halves of the SSH key library in one Secret per
// key, so that reading the control-plane database isn't root on every node.
// The daily state archive carries them.
//
// This release still writes and reads "SSHKey"."privateKey" too: v0.61.2
// knows only that column, and a rollback must find its keys there. The next
// release stops writing it and blanks what CopyToSecrets has copied.
type KeyStore struct {
	DB        KeyRows
	Client    kubernetes.Interface
	Namespace string
}

// KeyRows is the SSHKey table (*db.DB).
type KeyRows interface {
	CreateSSHKey(ctx context.Context, k db.SSHKey) error
	GetSSHKey(ctx context.Context, id string) (*db.SSHKey, error)
	ListSSHKeys(ctx context.Context) ([]db.SSHKey, error)
	DeleteSSHKey(ctx context.Context, id string) error
}

const keySecretField = "privateKey"

func keySecretName(id string) string { return "kuso-ssh-key-" + id }

func (s KeyStore) Create(ctx context.Context, k db.SSHKey) error {
	if err := s.save(ctx, k); err != nil {
		return err
	}
	if err := s.DB.CreateSSHKey(ctx, k); err != nil {
		return errors.Join(err, s.deleteSecret(ctx, k.ID))
	}
	return nil
}

// Get returns the key with its private half.
func (s KeyStore) Get(ctx context.Context, id string) (*db.SSHKey, error) {
	k, err := s.DB.GetSSHKey(ctx, id)
	if err != nil {
		return nil, err
	}
	sec, err := s.Client.CoreV1().Secrets(s.Namespace).Get(ctx, keySecretName(id), metav1.GetOptions{})
	switch {
	case err == nil && len(sec.Data[keySecretField]) > 0:
		k.PrivateKey = string(sec.Data[keySecretField])
	case err != nil && !apierrors.IsNotFound(err):
		return nil, fmt.Errorf("read ssh key %s: %w", id, err)
	}
	if k.PrivateKey == "" {
		return nil, fmt.Errorf("the private half of ssh key %q is gone: the Secret %s/%s is missing; add the key again", k.Name, s.Namespace, keySecretName(id))
	}
	return k, nil
}

// Delete removes the Secret first: a row without it can be deleted again,
// a Secret without a row is a credential nobody sees.
func (s KeyStore) Delete(ctx context.Context, id string) error {
	if _, err := s.DB.GetSSHKey(ctx, id); err != nil {
		return err
	}
	if err := s.deleteSecret(ctx, id); err != nil {
		return err
	}
	return s.DB.DeleteSSHKey(ctx, id)
}

// CopyToSecrets gives every key that has none its Secret. Replicas may run
// it at once.
func (s KeyStore) CopyToSecrets(ctx context.Context) error {
	keys, err := s.DB.ListSSHKeys(ctx)
	if err != nil {
		return err
	}
	var errs []error
	for _, k := range keys {
		full, err := s.DB.GetSSHKey(ctx, k.ID)
		if errors.Is(err, db.ErrNotFound) || err == nil && full.PrivateKey == "" {
			continue
		}
		if err == nil {
			err = s.save(ctx, *full)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (s KeyStore) save(ctx context.Context, k db.SSHKey) error {
	_, err := s.Client.CoreV1().Secrets(s.Namespace).Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{
			Name:      keySecretName(k.ID),
			Namespace: s.Namespace,
			Labels: map[string]string{
				"kuso.sislelabs.com/role":   "node-ssh-key",
				"app.kubernetes.io/part-of": "kuso",
			},
		},
		Type: corev1.SecretTypeOpaque,
		Data: map[string][]byte{keySecretField: []byte(k.PrivateKey)},
	}, metav1.CreateOptions{})
	if err != nil && !apierrors.IsAlreadyExists(err) {
		return fmt.Errorf("store ssh key %s: %w", k.ID, err)
	}
	return nil
}

func (s KeyStore) deleteSecret(ctx context.Context, id string) error {
	err := s.Client.CoreV1().Secrets(s.Namespace).Delete(ctx, keySecretName(id), metav1.DeleteOptions{})
	if err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete the Secret of ssh key %s: %w", id, err)
	}
	return nil
}
