package handlers

import (
	"testing"

	"kuso/server/internal/kube"
)

func TestNoBackupWarning(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"mailpit"} {
		if noBackupWarning(&kube.KusoAddon{Spec: kube.KusoAddonSpec{Kind: kind}}) == "" {
			t.Errorf("adding %s says nothing about backups", kind)
		}
	}
	for _, kind := range []string{"postgres", "mysql", "mongodb", "redis", "valkey", "s3", "clickhouse", "redpanda", "nats", "rabbitmq", "meilisearch"} {
		if w := noBackupWarning(&kube.KusoAddon{Spec: kube.KusoAddonSpec{Kind: kind}}); w != "" {
			t.Errorf("%s: %s", kind, w)
		}
	}
	if w := noBackupWarning(&kube.KusoAddon{Spec: kube.KusoAddonSpec{Kind: "mailpit", External: &kube.KusoAddonExternal{SecretName: "x"}}}); w != "" {
		t.Errorf("external: %s", w)
	}
}
