package reconcilehealth

import (
	"fmt"
	"sort"
	"strings"

	corev1 "k8s.io/api/core/v1"

	"kuso/server/internal/kube"
)

// KindVariablesSecretMissing: an env mounts a managed variables Secret kuso
// knows held variables, and it is gone. Pods mount it optionally, so every
// pod started now runs without those variables. internal/secretguard puts
// it back; this says so while it hasn't.
const KindVariablesSecretMissing Kind = "variables_secret_missing"

// detectLostVariableSecrets reads the data-stripped Secrets of one
// namespace: the config-history Secrets name what each managed Secret is
// known to hold (kube.AnnLiveSecretKeys).
func detectLostVariableSecrets(envs []kube.KusoEnvironment, secrets []*corev1.Secret) []Issue {
	present := make(map[string]bool, len(secrets))
	byName := make(map[string]*corev1.Secret, len(secrets))
	for _, s := range secrets {
		present[s.Name] = true
		byName[s.Name] = s
	}
	var out []Issue
	seen := map[string]bool{}
	for i := range envs {
		e := &envs[i]
		project, short := e.Labels[kube.LabelProject], e.Labels[kube.LabelService]
		if project == "" || short == "" {
			continue
		}
		known := kube.LiveSecretKeys(byName[kube.ConfigHistorySecretName(project, short)])
		for _, name := range e.Spec.EnvFromSecrets {
			keys := known[name]
			if len(keys) == 0 || present[name] || seen[e.Namespace+"/"+name] {
				continue
			}
			seen[e.Namespace+"/"+name] = true
			sort.Strings(keys)
			out = append(out, Issue{
				Resource:  name,
				Namespace: e.Namespace,
				Project:   project,
				Type:      "environment",
				Kind:      KindVariablesSecretMissing,
				Severity:  SeverityCritical,
				Summary: fmt.Sprintf("Variables Secret %s of %s/%s is gone: pods that start now run without %s.",
					name, project, short, strings.Join(keys, ", ")),
				Detail: "The Secret was deleted outside kuso. kuso keeps a copy and puts it back within minutes; " +
					"if this stays, the copy could not be written back (see the kuso-server log).",
				Fix:        "Wait for kuso to restore it, or set the variables again. Restart any pod that started without them.",
				RunbookCmd: fmt.Sprintf("kuso env list %s %s", project, short),
			})
		}
	}
	return out
}
