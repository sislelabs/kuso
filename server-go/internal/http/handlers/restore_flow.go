package handlers

import "kuso/server/internal/kube"

// mayRestoreInto reports whether a caller who may not read the project's
// data may restore a dump into dest. Its own dump into its own database
// gives nobody new access. Another addon's does when dest is an
// environment's own (its editors open tunnels to it, addonTunnels) or on a
// shared server, and an external addon is wherever its credentials say.
func mayRestoreInto(dest *kube.KusoAddon, ownDump bool) bool {
	if isExternalAddon(dest) {
		return false
	}
	label := dest.Labels[kube.LabelEnv]
	return ownDump || !isInstanceAddon(dest) && (label == "" || label == "production")
}
