package spec

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	kubefake "k8s.io/client-go/kubernetes/fake"

	"kuso/server/internal/addons"
	"kuso/server/internal/crons"
	"kuso/server/internal/kube"
	"kuso/server/internal/platformharden"
	"kuso/server/internal/projects"
	"kuso/server/internal/secrets"
)

// One shape per thing a kuso.yml can say about a service or an addon, plus
// the shapes whose defaults depend on another field.
var idempotenceShapes = map[string]string{
	"bare":                   "services:\n  - name: web\n    runtime: dockerfile\n",
	"no runtime":             "services:\n  - name: web\n",
	"port":                   "services:\n  - {name: web, runtime: dockerfile, port: 3000}\n",
	"volume":                 "services:\n  - {name: web, runtime: dockerfile, volumes: [{name: data, mountPath: /data, sizeGi: 1}]}\n",
	"volume, no size":        "services:\n  - {name: web, runtime: dockerfile, volumes: [{name: data, mountPath: /data}]}\n",
	"volume, part scale":     "services:\n  - {name: web, runtime: dockerfile, scale: {min: 1}, volumes: [{name: data, mountPath: /data, sizeGi: 1}]}\n",
	"volume with backup":     "services:\n  - {name: web, runtime: dockerfile, volumes: [{name: data, mountPath: /data, sizeGi: 1, backup: {enabled: true, schedule: '0 3 * * *', retentionDays: 7}}]}\n",
	"volume, backup bare":    "services:\n  - {name: web, runtime: dockerfile, volumes: [{name: data, mountPath: /data, sizeGi: 1, backup: {enabled: true}}]}\n",
	"scale":                  "services:\n  - {name: web, runtime: dockerfile, scale: {min: 2, max: 4, targetCPU: 60}}\n",
	"scale min only":         "services:\n  - {name: web, runtime: dockerfile, scale: {min: 2}}\n",
	"scale max only":         "services:\n  - {name: web, runtime: dockerfile, scale: {max: 3}}\n",
	"scale high min":         "services:\n  - {name: web, runtime: dockerfile, scale: {min: 7}}\n",
	"scale speed":            "services:\n  - {name: web, runtime: dockerfile, size: small, scale: {min: 1, max: 3, scaleUpStabilizationSeconds: 0, scaleUpPods: 2, scaleUpPercent: 50, scaleDownStabilizationSeconds: 60}}\n",
	"sleep":                  "services:\n  - {name: web, runtime: dockerfile, sleep: {enabled: true}}\n",
	"sleep full":             "services:\n  - {name: web, runtime: dockerfile, sleep: {enabled: true, afterMinutes: 5, nonProduction: 'off'}}\n",
	"sleep on":               "services:\n  - {name: web, runtime: dockerfile, sleep: {enabled: true, nonProduction: 'on'}}\n",
	"domains":                "services:\n  - {name: web, runtime: dockerfile, domains: [{host: shop.example.com}, {host: WWW.Example.com, redirectTo: Shop.Example.com}]}\n",
	"domain path":            "services:\n  - {name: web, runtime: dockerfile, domains: [{host: shop.example.com, path: /api/, stripPath: true, headers: {X-A: b}}]}\n",
	"domain without tls":     "services:\n  - {name: web, runtime: dockerfile, domains: [{host: shop.agent-a.test, tls: false}]}\n",
	"wildcard":               "services:\n  - {name: web, runtime: dockerfile, domains: [{host: '*.example.com', tls: true, tlsSecret: wild}]}\n",
	"image":                  "services:\n  - {name: web, runtime: image, image: {repository: ghcr.io/a/b}}\n",
	"image full":             "services:\n  - {name: web, runtime: image, image: {repository: ghcr.io/a/b, tag: v2}, command: [serve, '--x']}\n",
	"static":                 "services:\n  - {name: web, runtime: static, static: {buildCmd: npm run build, outputDir: dist}}\n",
	"static bare":            "services:\n  - {name: web, runtime: static}\n",
	"repo":                   "services:\n  - {name: web, runtime: dockerfile, repo: 'https://github.com/o/r', branch: dev, path: apps/web}\n",
	"repo, no branch":        "services:\n  - {name: web, runtime: dockerfile, repo: 'https://github.com/o/r'}\n",
	"repo with fragment":     "services:\n  - {name: web, runtime: dockerfile, repo: 'https://github.com/o/r#apps/web'}\n",
	"branch only":            "services:\n  - {name: web, runtime: dockerfile, branch: dev}\n",
	"path only":              "services:\n  - {name: web, runtime: dockerfile, path: apps/web}\n",
	"env":                    "services:\n  - {name: web, runtime: dockerfile, env: {A: one, EMPTY: '', REF: '${{ db.DATABASE_URL }}', SVC: '${{ web.URL }}', SELF: '${{ web.HOST }}'}}\naddons:\n  - {name: db, kind: postgres}\n",
	"generated env":          "services:\n  - {name: web, runtime: dockerfile, env: {SECRET: {generate: hex32}}}\n",
	"release":                "services:\n  - {name: web, runtime: dockerfile, release: {command: [npm, run, migrate]}}\n",
	"release timeout":        "services:\n  - {name: web, runtime: dockerfile, release: {command: [m], timeoutSeconds: 60}}\n",
	"build env":              "services:\n  - {name: web, runtime: dockerfile, buildArgs: {NODE_ENV: production}, publicEnv: [NEXT_PUBLIC_A]}\n",
	"security":               "services:\n  - {name: web, runtime: dockerfile, securityContext: {capabilities: {add: [CAP_SETUID, setgid]}, allowPrivilegeEscalation: true}}\n",
	"userns":                 "services:\n  - {name: web, runtime: dockerfile, securityContext: {hostUsers: false}}\n",
	"network":                "services:\n  - {name: web, runtime: dockerfile, internal: true, privateEgress: true, platformApiEgress: true, waitForCI: true, watchPaths: ['apps/**']}\n",
	"limits":                 "services:\n  - {name: web, runtime: dockerfile, uptime: {path: /healthz}, requestLimits: {maxConcurrent: -1, ratePerSecond: 50, burst: 100}}\n",
	"limits, partial":        "services:\n  - {name: web, runtime: dockerfile, uptime: {disabled: true}, requestLimits: {ratePerSecond: 50}}\n",
	"placement":              "services:\n  - {name: web, runtime: dockerfile, placement: {labels: {region: eu}}}\n",
	"empty placement":        "services:\n  - {name: web, runtime: dockerfile, placement: {}}\n",
	"size":                   "services:\n  - {name: web, runtime: dockerfile, size: small}\n",
	"files":                  "services:\n  - name: web\n    runtime: dockerfile\n    files:\n      - {path: /etc/app/b.conf, secretKey: TLS_KEY, mode: '0440'}\n      - path: /etc/app/a.conf\n        content: |\n          a: 1\n          <b>: ${{ not.a.ref }}\n",
	"no files":               "services:\n  - {name: web, runtime: dockerfile, files: []}\n",
	"healthcheck":            "services:\n  - {name: web, runtime: dockerfile, healthcheck: {path: /healthz, periodSeconds: 20}}\n",
	"healthcheck off":        "services:\n  - {name: web, runtime: dockerfile, healthcheck: {path: ''}}\n",
	"snapshot":               "services:\n  - {name: web, runtime: dockerfile, snapshotBeforeDeploy: true, release: {command: [m]}}\n",
	"snapshot off":           "services:\n  - {name: web, runtime: dockerfile, snapshotBeforeDeploy: false}\n",
	"no addons":              "services:\n  - {name: web, runtime: dockerfile, addons: []}\naddons:\n  - {name: db, kind: postgres}\n",
	"some addons":            "services:\n  - {name: web, runtime: dockerfile, addons: [cache, db]}\naddons:\n  - {name: db, kind: postgres}\n  - {name: cache, kind: redis}\n  - {name: files, kind: s3}\n",
	"worker":                 "services:\n  - {name: web, runtime: dockerfile}\n  - {name: jobs, runtime: worker, fromService: web, command: [work]}\n",
	"service crons":          "services:\n  - {name: web, runtime: dockerfile, crons: [{name: nightly, schedule: '0 3 * * *', command: [sh, -c, x]}, {name: paused, schedule: '@hourly', command: [y], suspend: true, pinImage: true, concurrencyPolicy: Replace, activeDeadlineSeconds: 60}]}\n",
	"environment":            "services:\n  - {name: web, runtime: dockerfile}\n  - {name: api, runtime: image, image: {repository: ghcr.io/a/b, tag: v1}}\naddons:\n  - {name: db, kind: postgres}\n  - {name: cache, kind: redis}\nenvironments:\n  staging:\n    addons: {cache: shared}\n    sharedKeys: none\n    services:\n      web: {branch: develop, env: {LOG_LEVEL: debug, URL: '${{ db.DATABASE_URL }}'}}\n",
	"two environments":       "services:\n  - {name: web, runtime: dockerfile}\nenvironments:\n  qa: {}\n  staging: {services: {web: {branch: develop}}}\n",
	"postgres":               "addons:\n  - {name: db, kind: postgres}\n",
	"postgres full":          "addons:\n  - {name: db, kind: postgres, version: '16', size: small, storageSize: 5Gi, database: app, variant: pgvector, pooler: {enabled: true}, backup: {schedule: '0 3 * * *', retentionDays: 7}}\n",
	"postgres tls":           "addons:\n  - {name: db, kind: postgres, tls: require}\n",
	"postgres ha":            "addons:\n  - {name: db, kind: postgres, ha: true}\n",
	"postgres no backup":     "addons:\n  - {name: db, kind: postgres, backup: {schedule: ''}}\n",
	"pooler off":             "addons:\n  - {name: db, kind: postgres, pooler: {enabled: false}}\n",
	"redis":                  "addons:\n  - {name: db, kind: redis}\n",
	"s3":                     "addons:\n  - {name: db, kind: s3}\n",
	"mongodb":                "addons:\n  - {name: db, kind: mongodb}\n",
	"clickhouse":             "addons:\n  - {name: db, kind: clickhouse}\n",
	"redpanda":               "addons:\n  - {name: db, kind: redpanda}\n",
	"mailpit":                "addons:\n  - {name: db, kind: mailpit}\n",
	"resources, shared keys": "services:\n  - {name: web, runtime: dockerfile, dockerfile: Dockerfile.prod, displayName: Web shop, strictBuildSecrets: true, sharedEnvKeys: [B, A], resources: {requests: {cpu: 1}, limits: {memory: 1Gi}}, sleep: {enabled: true, serveStale: true}}\n",
	"no shared keys":         "services:\n  - {name: web, runtime: dockerfile, sharedEnvKeys: [], resources: {}}\n",
	"cron settings":          "services:\n  - {name: web, runtime: dockerfile, crons: [{name: n, schedule: '@hourly', command: [y], startingDeadlineSeconds: 60}]}\ncrons:\n  - {name: c, kind: http, schedule: '0 2 * * *', url: 'https://x', displayName: Ping, concurrencyPolicy: Allow, activeDeadlineSeconds: 90, startingDeadlineSeconds: 30}\n",
	"http cron":              "crons:\n  - {name: c, kind: http, schedule: '0 2 * * *', url: ' https://x '}\n",
	"command cron":           "crons:\n  - {name: c, kind: command, schedule: '0 2 * * *', image: 'ghcr.io/a/b', command: [x]}\n",
	"cron webhook":           "crons:\n  - {name: c, kind: http, schedule: '0 2 * * *', url: 'https://x', onFailure: {webhookURL: 'https://hooks.example.com/T1', secretRef: {name: shop-shared, key: SIGN}}}\n",
	"cron without webhook":   "crons:\n  - {name: c, kind: http, schedule: '0 2 * * *', url: 'https://x', onFailure: {}}\n",
	"project settings":       "description: The shop\nbaseDomain: shop.example.com\nuptime: {disabled: true}\nrequestLimits: {ratePerSecond: 20}\npreviews: {skipDrafts: true, branchEnvs: {pattern: ' agent/* '}, reclaimAfterDays: 3}\ndependencyUpdates: {enabled: false, automerge: minor}\nalwaysOn: true\nincidentMonitoring: true\nplacement: {labels: {region: eu}}\nquota: {cpu: '8', memory: 16Gi, enabled: true}\n",
	"project settings off":   "uptime: {}\nrequestLimits: {}\npreviews: {}\ndependencyUpdates: {}\nalwaysOn: false\nincidentMonitoring: false\nplacement: {}\nquota: {}\n",
	"service previews":       "services:\n  - {name: web, runtime: dockerfile, previews: {disabled: true, seed: npm run seed}, dependencyUpdates: {automerge: 'off'}, sleep: {enabled: true, wakeOn: {excludePaths: [/hook]}}}\n",
	"service previews off":   "services:\n  - {name: web, runtime: dockerfile, previews: {}, dependencyUpdates: {}, sleep: {wakeOn: {excludePaths: []}}}\n",
	"public addon":           "addons:\n  - {name: db, kind: postgres, publicTCP: {enabled: true, sourceRanges: [203.0.113.9/24], maxConnections: 5}}\n",
	"public addon off":       "addons:\n  - {name: db, kind: postgres, publicTCP: {enabled: false}}\n",
	"addon knobs":            "addons:\n  - {name: db, kind: postgres, ha: true, singleNode: true, webUI: true, placement: {labels: {region: eu}}, resources: {requests: {cpu: 250m}, limits: {memory: 1Gi}}, backup: {schedule: '', exempt: true}, pooler: {enabled: true, poolSize: 10}}\n",
	"addon knobs off":        "addons:\n  - {name: db, kind: postgres, singleNode: false, webUI: false, placement: {}, resources: {}, backup: {schedule: '', exempt: false}, pooler: {enabled: true, externalBackend: false}}\n",
	"suspended pinned cron":  "crons:\n  - {name: c, kind: command, schedule: '0 2 * * *', image: 'ghcr.io/a/b:v1', command: [x], suspend: true, pinImage: true}\n",
}

func idempotenceHarness(t *testing.T) (*kube.Client, *Reconciler) {
	t.Helper()
	t.Setenv("KUSO_TCP_PROXY_PORTS", "30000-30009")
	k, ns := fakeKube(t, seedProject("shop"))
	cs := kubefake.NewSimpleClientset(
		&corev1.Node{
			ObjectMeta: metav1.ObjectMeta{Name: "n1", Labels: map[string]string{"kuso.sislelabs.com/region": "eu"}},
			Status:     corev1.NodeStatus{Conditions: []corev1.NodeCondition{{Type: corev1.NodeReady, Status: corev1.ConditionTrue}}},
		},
		&appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{Name: "kuso-operator-controller-manager", Namespace: "kuso-operator-system"},
			Spec: appsv1.DeploymentSpec{Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{
				{Name: "manager", Env: []corev1.EnvVar{{Name: platformharden.IngressLimitsEnv, Value: "true"}}},
			}}}},
		},
	)
	cs.Resources = []*metav1.APIResourceList{{GroupVersion: "traefik.io/v1alpha1", APIResources: []metav1.APIResource{{Kind: "Middleware"}}}}
	k.Clientset = cs
	proj := projects.New(k, ns)
	proj.PodSizeResources = func(context.Context, string) (map[string]any, bool, error) {
		return map[string]any{"limits": map[string]any{"memory": "512Mi"}}, true, nil
	}
	add := addons.New(k, ns)
	proj.AddonConnSecrets, proj.ReferenceableConnSecrets = add.ConnSecretsForProject, add.ReferenceableConnSecrets
	return k, &Reconciler{Projects: proj, Addons: add, Crons: crons.New(k, ns), Secrets: secrets.New(k, ns)}
}

func planDiff(p *Plan) string {
	if len(p.ServicesToCreate)+len(p.ServicesToUpdate)+len(p.AddonsToCreate)+len(p.CronsToCreate)+len(p.CronsToUpdate)+len(p.WouldDelete)+len(p.Changes)+len(p.Errors) == 0 {
		return ""
	}
	return fmt.Sprintf("%s changes=%+v wouldDelete=%v errors=%v", p.Summary(), p.Changes, p.WouldDelete, p.Errors)
}

// Applying a file twice changes nothing the second time, and neither does
// applying what export says about the result.
func TestApplyIsIdempotentForEveryShape(t *testing.T) {
	for name, body := range idempotenceShapes {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			k, r := idempotenceHarness(t)
			raw := []byte("apiVersion: kuso/v1\nproject: shop\n" + body)
			f, err := Parse(raw)
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			plan, err := r.Plan(ctx, k, "kuso", f)
			if err != nil {
				t.Fatalf("plan: %v", err)
			}
			res, err := r.Apply(ctx, plan, f, ApplyOpts{})
			if err != nil || len(res.Errors) > 0 {
				t.Fatalf("apply: %v %+v", err, res)
			}
			again, err := r.Plan(ctx, k, "kuso", f)
			if err != nil {
				t.Fatalf("second plan: %v", err)
			}
			if d := planDiff(again); d != "" {
				t.Errorf("the same file is not a no-op the second time: %s", d)
			}

			exported, err := Export(ctx, k, "kuso", "shop")
			if err != nil {
				t.Fatalf("export: %v", err)
			}
			out, err := yaml.Marshal(exported)
			if err != nil {
				t.Fatal(err)
			}
			back, err := Parse(out)
			if err != nil {
				t.Fatalf("parse export: %v\n%s", err, out)
			}
			plan, err = r.Plan(ctx, k, "kuso", back)
			if err != nil {
				t.Fatalf("plan export: %v", err)
			}
			if len(f.Services) > 0 && f.Services[0].Env["SVC"].Value != "" && exported.Services[0].Env["SVC"] != f.Services[0].Env["SVC"] {
				t.Errorf("export lost the service ref: %+v", exported.Services[0].Env["SVC"])
			}
			if d := planDiff(plan); d != "" {
				t.Errorf("the export is not a no-op: %s\n%s", d, out)
			}
			res, err = r.Apply(ctx, plan, back, ApplyOpts{})
			if err != nil || len(res.Errors) > 0 {
				t.Fatalf("apply export: %v %+v", err, res)
			}
			plan, err = r.Plan(ctx, k, "kuso", f)
			if err != nil {
				t.Fatal(err)
			}
			if d := planDiff(plan); d != "" {
				t.Errorf("after applying the export the original plans a change: %s", d)
			}
		})
	}
}

// Settings a file can carry since cli-9: they reach a live resource, a second
// apply changes nothing, and a file from before they existed keeps them.
func TestApplyKeepsSettingsAnOlderFileLeavesOut(t *testing.T) {
	const older = `services:
  - {name: web, runtime: dockerfile, sleep: {enabled: true}}
addons:
  - {name: db, kind: postgres, pooler: {enabled: true}, backup: {schedule: '0 3 * * *'}}
crons:
  - {name: c, kind: http, schedule: '0 2 * * *', url: 'https://x'}
`
	const newer = `description: The shop
baseDomain: shop.example.com
dependencyUpdates: {enabled: false}
alwaysOn: true
incidentMonitoring: true
placement: {labels: {region: eu}}
quota: {cpu: '8'}
services:
  - name: web
    runtime: dockerfile
    sleep: {enabled: true, serveStale: true, wakeOn: {excludePaths: [/hook]}}
    previews: {disabled: true, seed: npm run seed}
    dependencyUpdates: {automerge: 'off'}
addons:
  - name: db
    kind: postgres
    pooler: {enabled: true, externalBackend: true, host: db.example.com, port: 6432, poolSize: 10}
    backup: {schedule: '0 3 * * *', exempt: true}
    webUI: true
    publicTCP: {enabled: true, sourceRanges: [203.0.113.0/24]}
crons:
  - {name: c, kind: http, schedule: '0 2 * * *', url: 'https://x', onFailure: {webhookURL: 'https://hooks.example.com/T1'}}
`
	ctx := context.Background()
	k, r := idempotenceHarness(t)
	apply := func(body string) string {
		t.Helper()
		f, err := Parse([]byte("project: shop\n" + body))
		if err != nil {
			t.Fatal(err)
		}
		plan, err := r.Plan(ctx, k, "kuso", f)
		if err != nil {
			t.Fatal(err)
		}
		if res, err := r.Apply(ctx, plan, f, ApplyOpts{}); err != nil || len(res.Errors)+len(plan.Errors) > 0 {
			t.Fatalf("apply: %v %+v", err, res)
		}
		if again, err := r.Plan(ctx, k, "kuso", f); err != nil || planDiff(again) != "" {
			t.Fatalf("not a no-op the second time: %v %s", err, planDiff(again))
		}
		exported, err := Export(ctx, k, "kuso", "shop")
		if err != nil {
			t.Fatal(err)
		}
		out, err := yaml.Marshal(exported)
		if err != nil {
			t.Fatal(err)
		}
		return string(out)
	}
	apply(older)
	set := apply(newer)
	for _, want := range []string{"description: The shop", "baseDomain: shop.example.com", "alwaysOn: true", "incidentMonitoring: true", "region: eu", `cpu: "8"`,
		"serveStale: true", "- /hook", "seed: npm run seed", "automerge: \"off\"", "host: db.example.com", "poolSize: 10", "exempt: true", "webUI: true", "- 203.0.113.0/24", "webhookURL: https://hooks"} {
		if !strings.Contains(set, want) {
			t.Errorf("the live project has no %q:\n%s", want, set)
		}
	}
	if kept := apply(older); kept != set {
		t.Errorf("the older file changed settings it doesn't name:\n%s\nwas:\n%s", kept, set)
	}
	if env, err := k.GetKusoEnvironment(ctx, "kuso", "shop-web-production"); err != nil || env.Spec.Placement == nil || env.Spec.Placement.Labels["region"] != "eu" {
		t.Errorf("the project placement did not reach the environment: %v %+v", err, env)
	}
}
