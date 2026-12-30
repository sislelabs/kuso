package redact

import (
	"strings"
	"testing"
)

func TestLog_MasksCredentials(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		`Error: connect postgres://app:hunter22@db:5432/app failed`,
		`DATABASE_PASSWORD=hunter22`,
		`{"level":"error","password":"hunter22"}`,
		`{ user: 'app', password: 'hunter22' }`,
		`password: hunter22`,
		`password "hunter22"`,
		`ALTER ROLE app WITH PASSWORD 'hunter22';`,
		`db.password 'hunter22' rejected`,
		`password: correcthunter22horse`,
		`db_pwd: 'hunter22'`,
		`{ apiKey: "hunter22", ok: true }`,
		`Cookie: a=1; sid=hunter22; b=2`,
		`set-cookie: sid=hunter22; Path=/`,
		`headers: { cookie: 'a=1; sid=hunter22' }`,
		`x-auth-token:hunter22`,
		`Authorization: Bearer hunter22`,
		`sent header bearer hunter22hunter22`,
		`+ mysql -phunter22 app`,
		`+ login --password hunter22`,
		`Invalid API Key provided: sk_live_hunter22hunter22`,
		`bad credentials for ghp_hunter22hunter22hunter22`,
		"key is\n-----BEGIN RSA PRIVATE KEY-----\nhunter22\n-----END RSA PRIVATE KEY-----",
	} {
		if got := Log(line); strings.Contains(got, "hunter22") || !strings.Contains(got, Mask) {
			t.Errorf("Log(%q) = %q", line, got)
		}
	}
}

// Words and short numbers are credentials too beside a name that says so.
func TestLog_MasksPlainPasswordsAndNumbers(t *testing.T) {
	t.Parallel()
	for line, secret := range map[string]string{
		`password: swordfish`: "swordfish",
		`REDIS_AUTH:12345`:    "12345",
		`token:12345`:         "12345",
	} {
		if got := Log(line); strings.Contains(got, secret) {
			t.Errorf("Log(%q) = %q", line, got)
		}
	}
}

func TestLog_KeepsProseAndStackFrames(t *testing.T) {
	t.Parallel()
	for _, line := range []string{
		`secret "db-conn" not found`,
		`password authentication failed for user "app"`,
		`the password for "app" has expired`,
		`FATAL: password authentication failed for user "app"`,
		`SyntaxError: Unexpected token < in JSON at position 0`,
		`JsonWebTokenError: invalid token at verify`,
		`    at authorize (/app/auth.ts:12:3)`,
		`auth.ts:12:3 authorize failed`,
		`connect ECONNREFUSED auth:3000`,
		`GET http://auth-service:3000/login 502`,
		`password: authentication failed`,
		`auth: down for 3m`,
		`secret: not found`,
		`token: expired`,
		`required secret STRIPE_SECRET_KEY is not set`,
		`GET http://web:3000/a@b 500`,
		"two\n\nlines\n",
	} {
		if got := Log(line); got != line {
			t.Errorf("Log(%q) = %q", line, got)
		}
	}
}
