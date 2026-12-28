package kube

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"

	"github.com/google/uuid"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

const (
	// AnnGeneratedPrefix + a key marks a value kuso.yml's {generate: kind}
	// made.
	AnnGeneratedPrefix = "secrets.kuso.sislelabs.com/generated-"
	// annRollPendingPrefix + a hash of a key marks a value that was set or
	// removed while some pods still run with the old one. A repeated write
	// that finds no mark has nothing to do.
	annRollPendingPrefix = "secrets.kuso.sislelabs.com/roll-pending-"
)

// SecretRoll is the roll a write of one key owes. The zero value owes none.
type SecretRoll struct{ ann, token string }

// Owed reports whether the pods have to be restarted.
func (r SecretRoll) Owed() bool { return r.token != "" }

func rollAnnotation(key string) string {
	sum := sha256.Sum256([]byte(key))
	return annRollPendingPrefix + hex.EncodeToString(sum[:8])
}

func markRoll(sec *corev1.Secret, key string) SecretRoll {
	r := SecretRoll{ann: rollAnnotation(key), token: uuid.NewString()}
	if sec.Annotations == nil {
		sec.Annotations = map[string]string{}
	}
	sec.Annotations[r.ann] = r.token
	delete(sec.Annotations, AnnGeneratedPrefix+key)
	return r
}

// SetSecretKey puts key in sec, to be written by the caller with the
// returned roll recorded on it. Nothing is owed for a value the pods have.
func SetSecretKey(sec *corev1.Secret, key, value string) SecretRoll {
	cur, ok := sec.Data[key]
	if ok && bytes.Equal(cur, []byte(value)) && sec.Annotations[rollAnnotation(key)] == "" {
		delete(sec.Annotations, AnnGeneratedPrefix+key)
		return SecretRoll{}
	}
	if sec.Data == nil {
		sec.Data = map[string][]byte{}
	}
	sec.Data[key] = []byte(value)
	return markRoll(sec, key)
}

// RemoveSecretKey takes key out of sec, to be written by the caller. Nothing
// is owed when the key isn't there and no earlier removal is unfinished.
func RemoveSecretKey(sec *corev1.Secret, key string) SecretRoll {
	if _, ok := sec.Data[key]; !ok && sec.Annotations[rollAnnotation(key)] == "" {
		return SecretRoll{}
	}
	delete(sec.Data, key)
	return markRoll(sec, key)
}

// SettleSecretRolls records that the pods run with what was written. A later
// write of the same key keeps its own mark. A managed Secret of service that
// has no key left is deleted; service "" keeps it.
func (c *Client) SettleSecretRolls(ctx context.Context, ns, project, service, name string, rolls ...SecretRoll) error {
	secrets := c.Clientset.CoreV1().Secrets(ns)
	return RetryOnConflict(DefaultBackoff, func() error {
		sec, err := secrets.Get(ctx, name, metav1.GetOptions{})
		if apierrors.IsNotFound(err) {
			return nil
		}
		if err != nil {
			return err
		}
		mine := false
		for _, r := range rolls {
			if r.Owed() && sec.Annotations[r.ann] == r.token {
				delete(sec.Annotations, r.ann)
				mine = true
			}
		}
		if !mine {
			return nil
		}
		if service != "" && len(sec.Data) == 0 && !anyRollOwed(sec) {
			err := c.DeleteManagedSecret(ctx, ns, project, service, name, metav1.DeleteOptions{
				Preconditions: &metav1.Preconditions{UID: &sec.UID, ResourceVersion: &sec.ResourceVersion},
			})
			if apierrors.IsNotFound(err) {
				return nil
			}
			return err
		}
		_, err = secrets.Update(ctx, sec, metav1.UpdateOptions{})
		return err
	})
}

func anyRollOwed(sec *corev1.Secret) bool {
	for a := range sec.Annotations {
		if strings.HasPrefix(a, annRollPendingPrefix) {
			return true
		}
	}
	return false
}
