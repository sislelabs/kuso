package spec

import (
	"context"
	"testing"
)

// What the real apply refuses, the plan reports, for new and for existing
// resources, and planning writes nothing.
func TestPlanReportsWhatApplyRefuses(t *testing.T) {
	const live = "services:\n  - {name: web, runtime: dockerfile, port: 8080}\naddons:\n  - {name: db, kind: postgres, backup: {schedule: '0 3 * * *'}}\ncrons:\n  - {name: ping, kind: http, schedule: '0 2 * * *', url: 'https://x'}\n"
	for name, c := range map[string]struct{ resource, body string }{
		"port":              {"service:n", "services: [{name: n, runtime: dockerfile, port: 99999}]"},
		"service name":      {"service:Bad_Name", "services: [{name: Bad_Name, runtime: dockerfile}]"},
		"domain":            {"service:n", "services: [{name: n, runtime: dockerfile, domains: [{host: not a host}]}]"},
		"variable":          {"service:n", "services: [{name: n, runtime: dockerfile, env: {1-A B: x}}]"},
		"placement":         {"service:n", "services: [{name: n, runtime: dockerfile, placement: {labels: {region: mars}}}]"},
		"kind":              {"addon:x", "addons: [{name: x, kind: postgress}]"},
		"storage":           {"addon:x", "addons: [{name: x, kind: postgres, storageSize: lots}]"},
		"retention":         {"addon:x", "addons: [{name: x, kind: postgres, backup: {schedule: '0 3 * * *', retentionDays: -1}}]"},
		"cron url":          {"cron:c", "crons: [{name: c, kind: http, schedule: '@daily', url: 'file:///x'}]"},
		"cron name":         {"cron:C_x", "crons: [{name: C_x, kind: http, schedule: '@daily', url: 'https://x'}]"},
		"service cron":      {"cron:n/N_x", "services: [{name: n, runtime: dockerfile, crons: [{name: N_x, schedule: '@daily', command: [x]}]}]"},
		"project":           {"project:shop", "previews: {reclaimAfterDays: -5}"},
		"existing port":     {"service:web", "services: [{name: web, runtime: dockerfile, port: 99999}]"},
		"existing variable": {"service:web", "services: [{name: web, runtime: dockerfile, port: 8080, env: {PORT: '1'}}]"},
		"existing check":    {"service:web", "services: [{name: web, runtime: dockerfile, port: 8080, uptime: {path: nope}}]"},
		"existing backup":   {"addon:db", "addons: [{name: db, kind: postgres, backup: {schedule: nightly}}]"},
		"external secret":   {"addon:x", "addons: [{name: x, kind: postgres, external: {secretName: nope}}]"},
		"public port":       {"addon:x", "addons: [{name: x, kind: mailpit, publicTCP: {enabled: true}}]"},
		"public port open":  {"addon:db", "addons: [{name: db, kind: postgres, publicTCP: {enabled: true, sourceRanges: [nope]}}]"},
		"addon resources":   {"addon:x", "addons: [{name: x, kind: postgres, resources: {limits: {memory: lots}}}]"},
		"addon placement":   {"addon:x", "addons: [{name: x, kind: postgres, placement: {labels: {region: mars}}}]"},
		"quota":             {"project:shop", "quota: {cpu: lots}"},
		"project placement": {"project:shop", "placement: {labels: {region: mars}}"},
		"base domain":       {"project:shop", "baseDomain: localhost"},
		"dependency merge":  {"project:shop", "dependencyUpdates: {automerge: always}"},
		"service merge":     {"service:n", "services: [{name: n, runtime: dockerfile, dependencyUpdates: {automerge: always}}]"},
		"cron webhook key":  {"cron:c", "crons: [{name: c, kind: http, schedule: '@daily', url: 'https://x', onFailure: {webhookURL: 'https://y', secretRef: {name: other-conn, key: K}}}]"},
		"addon and service": {"service:n", "addons: [{name: n, kind: redis}]\nservices: [{name: n, runtime: dockerfile}]"},
		"service and cron":  {"cron:n/c", "services: [{name: n, runtime: dockerfile, crons: [{name: c, schedule: '@daily', command: [x]}]}]\ncrons: [{name: n-c, kind: http, schedule: '@daily', url: 'https://x'}]"},
		"environment name":  {"environment:qa", "services: [{name: web, runtime: dockerfile, port: 8080}, {name: web-qa, runtime: dockerfile}]\nenvironments: {qa: {}}"},
		"existing cron url": {"cron:ping", "crons: [{name: ping, kind: http, schedule: '0 2 * * *', url: 'ftp://x'}]"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			k, r := idempotenceHarness(t)
			apply := func(body string) (*Plan, *ApplyResult) {
				f, err := Parse([]byte("project: shop\n" + body))
				if err != nil {
					t.Fatal(err)
				}
				plan, err := r.Plan(ctx, k, "kuso", f)
				if err != nil {
					t.Fatal(err)
				}
				// Without the plan's verdict: what the writes themselves say.
				bare, err := PlanFor(ctx, k, "kuso", f)
				if err != nil {
					t.Fatal(err)
				}
				settings := len(plan.project)
				if settings > 0 {
					settings = 1 // one entry holds them all, and only Plan reads the project
				}
				if len(bare.Changes)+settings != len(plan.Changes) || len(bare.ServicesToCreate)+len(bare.AddonsToCreate)+len(bare.CronsToCreate) != len(plan.ServicesToCreate)+len(plan.AddonsToCreate)+len(plan.CronsToCreate) {
					t.Fatalf("planning changed the project: %s, then %s", plan.Summary(), bare.Summary())
				}
				res, err := r.Apply(ctx, bare, f, ApplyOpts{})
				if err != nil {
					t.Fatal(err)
				}
				return plan, res
			}
			if plan, res := apply(live); len(plan.Errors)+len(res.Errors) > 0 {
				t.Fatalf("a valid file was refused: plan %+v apply %+v", plan.Errors, res.Errors)
			}
			plan, res := apply(c.body)
			has := func(errs []StepError) bool {
				for _, e := range errs {
					if e.Resource == c.resource {
						return true
					}
				}
				return false
			}
			if !has(res.Errors) {
				t.Fatalf("the apply did not refuse %s: %+v", c.resource, res.Errors)
			}
			if !has(plan.Errors) {
				t.Errorf("the plan did not report %s: %+v", c.resource, plan.Errors)
			}
		})
	}
}
