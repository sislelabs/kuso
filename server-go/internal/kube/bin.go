package kube

import (
	"errors"
	"fmt"
)

// AnnInBin marks a CR kept in the recycle bin (internal/trash). The value is
// the bin item's id. Lists hide it, and writes to it are refused until it is
// restored or purged.
const AnnInBin = LabelPrefix + "in-bin"

// InBin reports whether annotations mark an object as in the recycle bin.
func InBin(annotations map[string]string) bool { return annotations[AnnInBin] != "" }

// AnnInBinItem carries, next to AnnInBin, what the bin item records about
// the object (internal/trash binMark), so the item can be rebuilt when the
// control-plane database is restored to a time before the delete.
const AnnInBinItem = LabelPrefix + "in-bin-item"

// ErrEnvInBin refuses a write to an environment in the recycle bin: it is
// stopped there, and the change would be lost when the bin purges it.
var ErrEnvInBin = errors.New("the environment is in the recycle bin")

// EnvWritable is ErrEnvInBin for an environment in the bin. Checked where
// the write resolves its environment, so no request shape gets around it.
func EnvWritable(e *KusoEnvironment) error {
	if e != nil && InBin(e.Annotations) {
		return fmt.Errorf("%w: restore %s first (kuso trash list %s)", ErrEnvInBin, e.Name, e.Spec.Project)
	}
	return nil
}
