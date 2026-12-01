package handlers

import "kuso/server/internal/kube"

// mayRestoreInto reports whether a caller who may not read the project's
// data may restore a dump into dest: only its own dump, into its own
// database. Another addon's can be read where it lands (addonTunnels), and
// one whose addon the caller can write runs its triggers and index
// expressions as dest's owner. An external addon is wherever its
// credentials say.
func mayRestoreInto(dest *kube.KusoAddon, ownDump bool) bool {
	return ownDump && !isExternalAddon(dest)
}
