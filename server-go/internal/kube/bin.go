package kube

// AnnInBin marks a CR kept in the recycle bin (internal/trash). The value is
// the bin item's id. Lists hide it, and writes to it are refused until it is
// restored or purged.
const AnnInBin = LabelPrefix + "in-bin"

// InBin reports whether annotations mark an object as in the recycle bin.
func InBin(annotations map[string]string) bool { return annotations[AnnInBin] != "" }
