package kube

import (
	"encoding/base64"
	"regexp"
	"strings"
	"testing"
)

func haDoc(out, kind, name string) string {
	for _, doc := range strings.Split(out, "\n---\n") {
		if strings.Contains(doc, "\nkind: "+kind+"\n") && strings.Contains(doc, "\n  name: "+name+"\n") {
			return doc
		}
	}
	return ""
}

// CNPG's pooler listens on 5432; the conn Secret said 6432.
func TestHAPostgresChart_PoolerKeysNameItsPort(t *testing.T) {
	conn := haDoc(helmTemplateAddon(t, "postgres", "ha=true", "pooler.enabled=true"), "Secret", "test-addon-conn")
	for key, want := range map[string]string{"POOLER_PORT": "5432", "POOLER_URL": "@test-addon-pooler:5432/"} {
		m := regexp.MustCompile(key + `: "?([A-Za-z0-9+/=]+)`).FindStringSubmatch(conn)
		if m == nil {
			t.Fatalf("no %s in\n%s", key, conn)
		}
		if v, _ := base64.StdEncoding.DecodeString(m[1]); !strings.Contains(string(v), want) {
			t.Errorf("%s = %q, want %q", key, v, want)
		}
	}
}

// Projects get their own database and role on the shared server; an addon's
// user gets no such right.
func TestHAPostgresChart_OnlyTheSharedServersUserIsAdmin(t *testing.T) {
	shared := haDoc(helmTemplateAddon(t, "postgres", "ha=true", "project=kuso-instance"), "Cluster", "test-addon")
	for _, want := range []string{"managed:", "superuser: true", "createdb: true", "createrole: true"} {
		if !strings.Contains(shared, want) {
			t.Errorf("shared server: no %q", want)
		}
	}
	if own := haDoc(helmTemplateAddon(t, "postgres", "ha=true"), "Cluster", "test-addon"); own == "" || strings.Contains(own, "managed:") {
		t.Errorf("an addon's own cluster:\n%s", own)
	}
}

// The pooler of an external Postgres is a pod in the project, behind its
// default deny: without the subscribers policy no app reached it.
func TestExternalPoolerChart_SubscribersMayConnect(t *testing.T) {
	ext := []string{"external.secretName=src"}
	with := helmTemplateAddon(t, "postgres", append(ext, "pooler.enabled=true", "pooler.externalBackend=true", "pooler.host=ext.example.com", "pooler.port=5432")...)
	if haDoc(with, "NetworkPolicy", "test-addon-subscribers") == "" {
		t.Error("no subscribers policy for the pooler")
	}
	if haDoc(helmTemplateAddon(t, "postgres", ext...), "NetworkPolicy", "test-addon-subscribers") != "" {
		t.Error("a policy for an addon without pods")
	}
}

// One pooler pod made its node a single point of failure in front of a
// database that fails over, and the pool size was stored but never used.
func TestHAPostgresChart_PoolerSurvivesANode(t *testing.T) {
	for _, c := range []struct {
		sets []string
		want []string
	}{
		{nil, []string{"\n  instances: 2\n"}},
		{[]string{"pooler.poolSize=5"}, []string{"\n  instances: 2\n", `default_pool_size: "3"`}},
		{[]string{"pooler.poolSize=5", "singleNode=true"}, []string{"\n  instances: 1\n", `default_pool_size: "5"`}},
		{[]string{"stopped=true"}, []string{"\n  instances: 0\n"}},
	} {
		doc := haDoc(helmTemplateAddon(t, "postgres", append([]string{"ha=true", "pooler.enabled=true"}, c.sets...)...), "Pooler", "test-addon-pooler")
		for _, want := range c.want {
			if !strings.Contains(doc, want) {
				t.Errorf("%v: no %q in\n%s", c.sets, want, doc)
			}
		}
	}
}
