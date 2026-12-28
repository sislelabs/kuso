package kube

import (
	"fmt"

	"k8s.io/apimachinery/pkg/util/validation"
)

// CheckSecretKey is why Kubernetes would refuse key as a key of a Secret, nil
// when it wouldn't.
func CheckSecretKey(key string) error {
	if len(validation.IsConfigMapKey(key)) == 0 {
		return nil
	}
	return fmt.Errorf("%q can't be a secret's name: use letters, digits, '-', '_' and '.', at most %d", key, validation.DNS1123SubdomainMaxLength)
}
