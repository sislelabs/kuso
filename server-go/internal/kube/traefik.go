package kube

import (
	"strings"
	"unicode"
)

// TraefikServices lists the values Traefik's "service" metric label takes for
// an env's traffic: "<namespace>-<k8s service>-<port>@kubernetes", the port by
// name when the Ingress names it. The kusoenvironment chart routes every host
// to the env's own Service, or to the "-activator" mirror when the env can
// sleep. Match these whole: a prefix also takes in a sibling env whose name
// starts with this one's (staging and staging-eu).
func TraefikServices(namespace, env string) []string {
	return []string{
		traefikService(namespace, env, "http"),
		traefikService(namespace, env, "80"),
		traefikService(namespace, ActivatorMirror(env), "80"),
	}
}

// ActivatorMirror names the env's ExternalName Service for kuso-activator
// (kusoenvironment.activatorService in the chart).
func ActivatorMirror(env string) string {
	if len(env) > 53 {
		env = env[:53]
	}
	return strings.TrimSuffix(env, "-") + "-activator"
}

// traefikService mirrors Traefik's provider.Normalize, which joins runs of
// letters and digits with a single "-".
func traefikService(namespace, service, port string) string {
	parts := strings.FieldsFunc(namespace+"-"+service+"-"+port, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsNumber(r)
	})
	return strings.Join(parts, "-") + "@kubernetes"
}
