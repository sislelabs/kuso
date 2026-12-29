package reconcilehealth

import (
	"context"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

// KindTraefikNoExternalName: a project has a namespace of its own, and
// Traefik refuses the ExternalName Service that leads its sleeping and
// stopped services to the activator.
const KindTraefikNoExternalName Kind = "traefik_no_external_name"

const externalNameSetting = "providers.kubernetesingress.allowexternalnameservices"

// traefikNoExternalName reads Traefik's arguments. A Traefik it can't find,
// or one configured from a file, reports nothing.
func (s *Scanner) traefikNoExternalName(ctx context.Context) (Issue, bool) {
	if s.Kube == nil || s.Kube.Clientset == nil {
		return Issue{}, false
	}
	for _, ns := range []string{"traefik", "kube-system"} {
		dep, err := s.Kube.Clientset.AppsV1().Deployments(ns).Get(ctx, "traefik", metav1.GetOptions{})
		if err != nil {
			continue
		}
		if slices.ContainsFunc(dep.Spec.Template.Spec.Containers, mayAllowExternalName) {
			return Issue{}, false
		}
		return Issue{
			Resource:  "traefik",
			Namespace: ns,
			Type:      "platform",
			Kind:      KindTraefikNoExternalName,
			Severity:  SeverityWarning,
			Summary:   "Sleeping and stopped services of projects with their own namespace don't answer.",
			Detail: "Their Ingress points at an ExternalName Service, which Traefik refuses. Visitors get an error, " +
				"and a request can't wake a sleeping service.",
			Action: ActionNone,
			Fix: "Set providers.kubernetesIngress.allowExternalNameServices=true in Traefik's Helm values and upgrade the " +
				"release, keeping its chart version. This restarts Traefik.",
		}, true
	}
	return Issue{}, false
}

func mayAllowExternalName(c corev1.Container) bool {
	for _, a := range slices.Concat(c.Command, c.Args) {
		name, value, hasValue := strings.Cut(strings.ToLower(strings.TrimLeft(a, "-")), "=")
		if name == "configfile" || name == externalNameSetting && (!hasValue || value == "true") {
			return true
		}
	}
	return slices.ContainsFunc(c.Env, func(e corev1.EnvVar) bool {
		return strings.EqualFold(e.Name, "TRAEFIK_"+strings.ReplaceAll(externalNameSetting, ".", "_")) && strings.EqualFold(e.Value, "true")
	})
}
