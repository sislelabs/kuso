package launch

import (
	"context"
	"errors"
	"strings"
	"testing"

	apiv1 "github.com/sislelabs/kuso/api/apiv1"

	"kuso/server/internal/spec"
)

func plan(t *testing.T, req apiv1.LaunchPlanRequest) *apiv1.LaunchPlan {
	t.Helper()
	if req.RepoURL == "" {
		req.RepoURL = "https://github.com/acme/My_Shop.git"
	}
	p, err := Plan(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := spec.Parse([]byte(p.YAML)); err != nil {
		t.Fatalf("plan yaml doesn't parse: %v\n%s", err, p.YAML)
	}
	return p
}

func addons(p *apiv1.LaunchPlan) string {
	var out []string
	for _, a := range p.Addons {
		out = append(out, a.Name+"="+a.Kind)
	}
	return strings.Join(out, " ")
}

func env(p *apiv1.LaunchPlan) map[string]apiv1.LaunchEnvVar {
	out := map[string]apiv1.LaunchEnvVar{}
	for _, e := range p.Env {
		out[e.Key] = e
	}
	return out
}

func TestPlanNextPrismaRedis(t *testing.T) {
	t.Parallel()
	p := plan(t, apiv1.LaunchPlanRequest{
		Names: []string{"package.json", "pnpm-lock.yaml", "prisma/", "prisma/migrations/", "src/"},
		Files: map[string]string{
			"package.json":         `{"dependencies":{"next":"15","@prisma/client":"6","ioredis":"5"},"scripts":{"build":"next build"}}`,
			"prisma/schema.prisma": "datasource db {\n  provider = \"postgresql\"\n  url = env(\"DATABASE_URL\")\n}",
			"pnpm-lock.yaml":       "lockfileVersion: 9",
			".env.example": "DATABASE_URL=postgres://localhost/dev\nREDIS_URL=redis://localhost\nCACHE_REDIS_URL=\n" +
				"NEXTAUTH_SECRET=\nSTRIPE_SECRET_KEY=sk_test_xxx\nNODE_ENV=production\nPUBLIC_API=https://api.example.com\nPORT=3000\n",
			"node_modules/x": "ignored",
		},
		HealthPaths: []string{"/api/health"},
	})
	if p.Project != "my-shop" || p.Service.Runtime != "nixpacks" || p.Service.Port != 3000 || p.Service.Framework != "Next.js" {
		t.Fatalf("service = %+v project=%s", p.Service, p.Project)
	}
	if addons(p) != "db=postgres cache=valkey" {
		t.Fatalf("addons = %s", addons(p))
	}
	if strings.Join(p.Service.Release, " ") != "npx prisma migrate deploy" || p.Service.HealthPath != "/api/health" {
		t.Fatalf("release %v health %q", p.Service.Release, p.Service.HealthPath)
	}
	e := env(p)
	if e["NEXTAUTH_SECRET"].Generate != "hex32" || e["NODE_ENV"].Value != "production" || e["CACHE_REDIS_URL"].Ref != "${{ cache.REDIS_URL }}" {
		t.Fatalf("env = %+v", e)
	}
	for _, k := range []string{"DATABASE_URL", "REDIS_URL", "PORT", "STRIPE_SECRET_KEY", "PUBLIC_API"} {
		if _, set := e[k]; set {
			t.Errorf("%s set: %+v", k, e[k])
		}
	}
	if strings.Join(p.NeedValue, ",") != "PUBLIC_API,STRIPE_SECRET_KEY" {
		t.Errorf("needValue = %v", p.NeedValue)
	}
	if len(p.Warnings) != 1 || !strings.Contains(p.Warnings[0], "next build") {
		t.Errorf("warnings = %v", p.Warnings)
	}
	if !strings.Contains(p.YAML, "NEXTAUTH_SECRET:\n") || !strings.Contains(p.YAML, "generate: hex32") || strings.Contains(p.YAML, "sk_test") {
		t.Errorf("yaml:\n%s", p.YAML)
	}
}

func TestPlanDjango(t *testing.T) {
	t.Parallel()
	p := plan(t, apiv1.LaunchPlanRequest{Project: "Blog",
		Names: []string{"manage.py", "requirements.txt"},
		Files: map[string]string{"requirements.txt": "Django==5.1\npsycopg[binary]>=3\ncelery[redis]\nredis==5\nboto3\n", "manage.py": "#!/usr/bin/env python"}})
	if p.Project != "blog" || p.Service.Framework != "Django" || addons(p) != "db=postgres cache=valkey storage=s3" {
		t.Fatalf("plan = %+v %s", p.Service, addons(p))
	}
	if strings.Join(p.Service.Release, " ") != "python manage.py migrate --noinput" {
		t.Fatalf("release = %v", p.Service.Release)
	}
}

func TestPlanGoDockerfile(t *testing.T) {
	t.Parallel()
	p := plan(t, apiv1.LaunchPlanRequest{
		Names: []string{"Dockerfile", "go.mod", "migrations/"},
		Files: map[string]string{"Dockerfile": "FROM golang\nEXPOSE 9090\n", "go.mod": "module x\n\nrequire (\n\tgithub.com/jackc/pgx/v5 v5.7.0\n\tgithub.com/nats-io/nats.go v1.37.0\n)\n"}})
	if p.Service.Runtime != "dockerfile" || p.Service.Port != 9090 || addons(p) != "db=postgres nats=nats" || len(p.Service.Release) != 0 {
		t.Fatalf("plan = %+v %s", p.Service, addons(p))
	}
}

func TestPlanStaticAndRefusals(t *testing.T) {
	t.Parallel()
	p := plan(t, apiv1.LaunchPlanRequest{Names: []string{"index.html"}, Files: map[string]string{".env.example": "REDIS_URL=redis://x"}})
	if p.Service.Runtime != "static" || len(p.Addons) != 0 {
		t.Fatalf("static: %+v %s", p.Service, addons(p))
	}
	if _, err := Plan(context.Background(), apiv1.LaunchPlanRequest{Project: "x", Names: []string{"go.mod"}}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no repo: %v", err)
	}
	if _, err := Plan(context.Background(), apiv1.LaunchPlanRequest{RepoURL: "https://github.com/a/---"}); !errors.Is(err, ErrInvalid) {
		t.Fatalf("no name: %v", err)
	}
}

func TestPlanMysqlFromPrismaWinsTheDBName(t *testing.T) {
	t.Parallel()
	p := plan(t, apiv1.LaunchPlanRequest{
		Names: []string{"package.json", "schema.prisma"},
		Files: map[string]string{"package.json": `{"dependencies":{"express":"4","pg":"8"}}`, "schema.prisma": `datasource db { provider = "mysql" }`}})
	if addons(p) != "db=mysql" {
		t.Fatalf("the schema provider picks the database: %s", addons(p))
	}
	if strings.Count(addons(p), "db=") != 1 {
		t.Fatalf("addons = %s", addons(p))
	}
}

func TestPlanReadsEnvExampleLikeTheImport(t *testing.T) {
	t.Parallel()
	p := plan(t, apiv1.LaunchPlanRequest{RepoURL: "https://github.com/acme/shop", Names: []string{"package.json", ".env.example"}, Files: map[string]string{
		"package.json": `{"dependencies":{"express":"4"}}`,
		".env.example": "GREETING=\"hi \\\"you\\\"\" # shown on the page\nMODE=fast\t# or slow\nMODE=slow\nCERT=\"-----BEGIN\nabc\n-----END\"\n",
	}})
	e := env(p)
	if e["GREETING"].Value != `hi "you"` || e["MODE"].Value != "fast" {
		t.Errorf("env = %+v", e)
	}
	if strings.Join(p.NeedValue, ",") != "CERT" {
		t.Errorf("needValue = %v, want the key whose value spans lines", p.NeedValue)
	}
}
