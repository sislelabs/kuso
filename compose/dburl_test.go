package compose

import (
	"strings"
	"testing"
)

func TestConvert_DatastoreURLsTheAddonCannotReplace(t *testing.T) {
	doc, rep := convertString(t, `
services:
  db: { image: "postgres:16", environment: { POSTGRES_DB: main, POSTGRES_PASSWORD: pw } }
  solo: { image: "mysql:8.0", environment: { MYSQL_ROOT_PASSWORD: pw } }
  redis: { image: "redis:7" }
  mq: { image: "rabbitmq:3" }
  ch: { image: "clickhouse/clickhouse-server:24" }
  app:
    image: acme/app:1
    ports: ["80:80"]
    environment:
      MAIN_URL: postgres://postgres:pw@db:5432/main?sslmode=disable
      BILLING_URL: postgres://postgres:pw@db:5432/billing
      ASYNC_URL: postgresql+asyncpg://postgres:pw@db:5432/main
      LIMITED_URL: postgres://postgres:pw@db:5432/main?connection_limit=5
      SOLO_URL: mysql://root:pw@solo:3306/anything
      CACHE_URL: redis://redis:6379/0
      BROKER_URL: redis://redis:6379/1
      TLS_URL: rediss://redis:6379
      MQ_URL: amqp://guest:guest@mq:5672/
      MQ_ADMIN_URL: http://mq:15672
      CH_URL: clickhouse://ch:9000/default
`)
	env := findService(doc, "app").Env
	flags := notesOf(rep, "app", ActionFlag)
	for k, want := range map[string]string{
		"MAIN_URL": "${{ db.DATABASE_URL }}", "SOLO_URL": "${{ solo.MYSQL_URL }}", "CACHE_URL": "${{ redis.REDIS_URL }}",
		"MQ_URL": "${{ mq.AMQP_URL }}", "CH_URL": "${{ ch.CLICKHOUSE_NATIVE_URL }}",
	} {
		if env[k] != want || strings.Contains(flags, k+" ") {
			t.Errorf("%s = %q, want %q and no flag", k, env[k], want)
		}
	}
	for k, why := range map[string]string{
		"BILLING_URL": "database billing", "ASYNC_URL": "postgresql+asyncpg", "LIMITED_URL": "connection_limit",
		"BROKER_URL": "index 1", "TLS_URL": "rediss", "MQ_ADMIN_URL": "http://",
	} {
		if strings.Contains(env[k], "${{") {
			t.Errorf("%s was rewritten to %s", k, env[k])
		}
		line := ""
		for _, l := range strings.Split(flags, "\n") {
			if strings.Contains(l, "env "+k+" ") {
				line = l
			}
		}
		if !strings.Contains(line, why) {
			t.Errorf("%s flag = %q, want it to mention %q", k, line, why)
		}
	}
}

func TestConvert_CredentialsFollowTheirDatastore(t *testing.T) {
	doc, rep := convertString(t, `
services:
  db: { image: "postgres:16", environment: { POSTGRES_PASSWORD: secret } }
  my: { image: "mysql:8.0", environment: { MYSQL_USER: app, MYSQL_PASSWORD: apppw, MYSQL_ROOT_PASSWORD: rootpw, MYSQL_DATABASE: shop } }
  redis: { image: "redis:7", command: redis-server --requirepass secret }
  app:
    image: acme/app:1
    ports: ["80:80"]
    environment:
      DB_HOST: db
      DB_PORT: "5432"
      DB_USER: postgres
      DB_PASSWORD: secret
      DB_NAME: postgres
      REDIS_HOST: redis
      REDIS_PASSWORD: secret
      REDIS_DB: "3"
      KAFKA_PASSWORD: secret
      SPRING_DATASOURCE_URL: jdbc:postgresql://db:5432/postgres
      SPRING_DATASOURCE_USERNAME: postgres
      SPRING_DATASOURCE_PASSWORD: secret
      LEGACY_HOST: my
      LEGACY_USER: root
      LEGACY_PASSWORD: rootpw
`)
	env := findService(doc, "app").Env
	for k, want := range map[string]string{
		"DB_USER": "${{ db.POSTGRES_USER }}", "DB_PASSWORD": "${{ db.POSTGRES_PASSWORD }}", "DB_NAME": "${{ db.POSTGRES_DB }}", "DB_PORT": "5432",
		"REDIS_PASSWORD": "${{ redis.REDIS_PASSWORD }}", "REDIS_DB": "3", "KAFKA_PASSWORD": "secret",
		"SPRING_DATASOURCE_USERNAME": "${{ db.POSTGRES_USER }}", "SPRING_DATASOURCE_PASSWORD": "${{ db.POSTGRES_PASSWORD }}",
		"LEGACY_USER": "${{ my.MYSQL_USER }}", "LEGACY_PASSWORD": "${{ my.MYSQL_PASSWORD }}",
	} {
		if env[k] != want {
			t.Errorf("%s = %q, want %q", k, env[k], want)
		}
	}
	flags := notesOf(rep, "app", ActionFlag)
	for k, want := range map[string]bool{"LEGACY_USER": true, "LEGACY_PASSWORD": true, "DB_USER": false, "REDIS_PASSWORD": false, "REDIS_DB": false} {
		if got := strings.Contains(flags, "env "+k+" "); got != want {
			t.Errorf("%s flagged = %v, want %v", k, got, want)
		}
	}
}

// Without a host variable beside it, only the image's default user ties the
// value to the database.
func TestConvert_DefaultPostgresUser(t *testing.T) {
	doc, _ := convertString(t, `
services:
  db: { image: "postgres:16", environment: { POSTGRES_PASSWORD: secret } }
  app: { image: acme/app:1, ports: ["80:80"], environment: { DB_USER: postgres, DB_NAME: postgres } }
`)
	env := findService(doc, "app").Env
	if env["DB_USER"] != "${{ db.POSTGRES_USER }}" || env["DB_NAME"] != "${{ db.POSTGRES_DB }}" {
		t.Errorf("env = %v", env)
	}
}
