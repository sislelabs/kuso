package backup

import (
	"bytes"
	"context"
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	typedcorev1 "k8s.io/client-go/kubernetes/typed/core/v1"
)

// ArchiveKey copies a backup-key Secret into the home namespace (home is
// that namespace's Secrets client) as ArchivedKeySecretName, before the
// namespace holding it is deleted. It keeps the kuso labels (role, project,
// addon, env) and the export stamp, not the helm ones: no release owns the
// copy. A copy already there with the same key is fine; one with a
// different key is an error.
func ArchiveKey(ctx context.Context, home typedcorev1.SecretInterface, homeNS string, sec *corev1.Secret) error {
	key := sec.Data[KeySecretKey]
	if len(key) == 0 {
		return nil
	}
	labels := map[string]string{}
	for k, v := range sec.Labels {
		if strings.HasPrefix(k, "kuso.sislelabs.com/") {
			labels[k] = v
		}
	}
	annotations := map[string]string{KeyArchivedFromAnnotation: sec.Namespace + "/" + sec.Name}
	if at := sec.Annotations[KeyExportedAtAnnotation]; at != "" {
		annotations[KeyExportedAtAnnotation] = at
	}
	name := ArchivedKeySecretName(KeyID(string(key)))
	_, err := home.Create(ctx, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: homeNS, Labels: labels, Annotations: annotations},
		Type:       corev1.SecretTypeOpaque,
		Data:       map[string][]byte{KeySecretKey: key},
	}, metav1.CreateOptions{})
	if !apierrors.IsAlreadyExists(err) {
		return err
	}
	cur, err := home.Get(ctx, name, metav1.GetOptions{})
	if err != nil {
		return err
	}
	if !bytes.Equal(cur.Data[KeySecretKey], key) {
		return fmt.Errorf("%s/%s already holds a different key", homeNS, name)
	}
	return nil
}
