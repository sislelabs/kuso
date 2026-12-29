package reconcilehealth

import (
	"fmt"
	"strings"

	"kuso/server/internal/kube"
)

// KindPostgresSuperuser: a Postgres addon from before spec.appRole, whose
// apps connect as the superuser.
const KindPostgresSuperuser Kind = "postgres_superuser"

// ClassifyPostgresSuperuser flags a single-node Postgres addon whose
// DATABASE_URL is the superuser's.
func ClassifyPostgresSuperuser(a *kube.KusoAddon) (Issue, bool) {
	project := a.Spec.Project
	if project == "" {
		project = a.Labels[kube.LabelProject]
	}
	if a.Spec.Kind != "postgres" || a.Spec.AppRole || a.Spec.HA || a.Spec.External != nil || a.Spec.UseInstanceAddon != "" ||
		project == "kuso-instance" || a.Labels[kube.LabelEnv] != "" || kube.InBin(a.Annotations) {
		return Issue{}, false
	}
	return Issue{
		Resource:   a.Name,
		Namespace:  a.Namespace,
		Project:    project,
		Type:       "addon",
		AddonKind:  "postgres",
		Kind:       KindPostgresSuperuser,
		Severity:   SeverityInfo,
		Summary:    "Apps connect to this Postgres as the superuser.",
		Detail:     "It was created before kuso gave apps a plain role. SQL injection or a leaked DATABASE_URL can run programs in the database pod.",
		Action:     ActionNone,
		Fix:        "See what the app would lose with the dry run, then run it without --dry-run. The database restarts once; --undo takes it back.",
		RunbookCmd: fmt.Sprintf("kuso project addon harden-role %s %s --dry-run", project, strings.TrimPrefix(a.Name, project+"-")),
	}, true
}
