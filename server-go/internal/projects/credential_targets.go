package projects

import (
	"net/url"
	"slices"
	"strings"
)

// credentialTargets say where a password or API key stored apart from them
// is sent: an addon's host, and the base URLs SDKs read on their own.
// Pointing one elsewhere collects the credential there, whatever the service
// keeps it in.
var credentialTargets = map[string]bool{
	"POSTGRES_HOST": true, "PGHOST": true, "POOLER_HOST": true, "MYSQL_HOST": true, "MONGO_HOST": true,
	"REDIS_HOST": true, "REDIS_SENTINEL_HOST": true, "VALKEY_HOST": true, "RABBITMQ_HOST": true,
	"CLICKHOUSE_HOST": true, "NATS_HOST": true, "MEILI_HOST": true, "MEILI_URL": true,
	"OPENAI_BASE_URL": true, "OPENAI_API_BASE": true, "OPENAI_API_HOST": true,
	"ANTHROPIC_BASE_URL": true, "ANTHROPIC_API_URL": true, "AZURE_OPENAI_ENDPOINT": true,
	"OPENROUTER_BASE_URL": true, "GROQ_BASE_URL": true, "MISTRAL_BASE_URL": true, "COHERE_BASE_URL": true,
	"GEMINI_BASE_URL": true, "GOOGLE_GEMINI_BASE_URL": true, "HF_ENDPOINT": true, "STRIPE_API_BASE": true,
	"AWS_ENDPOINT_URL": true, "AWS_CONTAINER_CREDENTIALS_FULL_URI": true,
}

type targetKind int

const (
	targetHost targetKind = iota
	// targetURL is sent only what usually goes over the wire: WEBHOOK_SECRET
	// next to WEBHOOK_URL signs, API_TOKEN next to API_URL is presented.
	targetURL
	// targetIdentity is sent a client secret.
	targetIdentity
)

// targetSuffixes end a name that says where something is.
var targetSuffixes = []struct {
	suffix string
	kind   targetKind
}{
	{"_BASE_URL", targetURL}, {"_BASE_URI", targetURL}, {"_BASEURL", targetURL}, {"_API_BASE", targetURL},
	{"_API_URL", targetURL}, {"_API_HOST", targetHost}, {"_ENDPOINT_URL", targetURL}, {"_ENDPOINT", targetURL},
	{"_TOKEN_URL", targetIdentity}, {"_ISSUER_URL", targetIdentity}, {"_ISSUER", targetIdentity},
	{"_AUTHORITY", targetIdentity}, {"_DOMAIN", targetIdentity},
	{"_HOSTNAME", targetHost}, {"_HOSTS", targetHost}, {"_HOST", targetHost}, {"_SERVERS", targetHost},
	{"_SERVER", targetHost}, {"_ADDRESS", targetHost}, {"_ADDR", targetHost}, {"_BROKERS", targetHost},
	{"_URL", targetURL}, {"_URI", targetURL}, {"_DSN", targetURL},
	{"_ENDPOINTS", targetURL}, {"_NODES", targetHost}, {"_NODE", targetHost}, {"_PROXY", targetHost},
}

// targetFamilies are prefixes applications mix: a DB_HOST is used with a
// POSTGRES_PASSWORD, a MAIL_HOST with an SMTP_PASS.
var targetFamilies = [][]string{
	{"DB", "DATABASE", "PG", "POSTGRES", "POSTGRESQL", "MYSQL", "MARIADB", "DIRECT", "POOLER"},
	{"SMTP", "MAIL", "EMAIL", "MAILER"},
	{"REDIS", "VALKEY", "CACHE", "QUEUE"},
	{"MONGO", "MONGODB"},
	{"RABBITMQ", "AMQP"},
	{"S3", "AWS", "MINIO"},
	{"MEILI", "MEILISEARCH"},
	{"ELASTIC", "ELASTICSEARCH", "OPENSEARCH"},
}

// selfStems are prefixes whose SECRET signs the app's own cookies and tokens.
var selfStems = map[string]bool{
	"COOKIE": true, "SESSION": true, "JWT": true, "APP": true, "SITE": true, "AUTH": true, "NEXTAUTH": true, "BETTER_AUTH": true,
}

// IsCredentialTarget reports whether name is one of credentialTargets.
func IsCredentialTarget(name string) bool {
	return credentialTargets[strings.ToUpper(strings.TrimSpace(name))]
}

// CredentialSentTo reports whether cred names a credential an app would
// present at the address name holds: SMTP_HOST and SMTP_PASS, ACME_API_URL
// and ACME_API_TOKEN.
func CredentialSentTo(name, cred string) bool {
	name, cred = strings.ToUpper(strings.TrimSpace(name)), strings.ToUpper(strings.TrimSpace(cred))
	if name == cred {
		return false
	}
	stem, kind, ok := targetOf(name)
	return ok && slices.ContainsFunc(familyOf(stem), func(s string) bool { return credentialOf(cred, s, kind) })
}

func targetOf(name string) (stem string, kind targetKind, ok bool) {
	if name == "PGHOST" || name == "PGHOSTADDR" {
		return "PG", targetHost, true
	}
	// AWS_ENDPOINT_URL_S3: the AWS SDKs' per-service endpoint.
	if s, _, found := strings.Cut(name, "_ENDPOINT_URL_"); found && s != "" {
		return s, targetURL, true
	}
	for _, t := range targetSuffixes {
		if s, found := strings.CutSuffix(name, t.suffix); found && s != "" {
			if t.kind == targetIdentity && selfStems[s] {
				return "", 0, false
			}
			return s, t.kind, true
		}
	}
	return "", 0, false
}

// familyOf is the prefixes whose credentials go with stem's address. The
// first word alone counts, and so does its family: OPENAI_PROXY goes with
// OPENAI_API_KEY, SMTP_PRIMARY_HOST with SMTP_PASSWORD, ELASTICSEARCH_URL
// with ELASTIC_PASSWORD.
func familyOf(stem string) []string {
	out := []string{stem}
	first, _, _ := strings.Cut(stem, "_")
	if first != stem {
		out = append(out, first)
	}
	for _, f := range targetFamilies {
		if slices.Contains(f, first) {
			out = append(out, f...)
		}
	}
	return out
}

func credentialOf(cred, stem string, kind targetKind) bool {
	rest, ok := strings.CutPrefix(cred, stem+"_")
	if !ok && stem == "PG" {
		rest, ok = strings.CutPrefix(cred, "PG")
	}
	if !ok {
		return false
	}
	if _, _, address := targetOf(cred); address {
		return false
	}
	words := strings.Split(rest, "_")
	if slices.ContainsFunc(words, func(w string) bool { return publicKeyWords[w] }) {
		return false
	}
	has := func(parts ...string) bool {
		return slices.ContainsFunc(words, func(w string) bool {
			return slices.ContainsFunc(parts, func(p string) bool { return strings.Contains(w, p) })
		})
	}
	if has("PASS", "PWD", "TOKEN", "APIKEY", "CREDENTIAL", "BEARER") {
		return true
	}
	if kind != targetURL {
		return has("SECRET") || rest == "KEY" || strings.HasSuffix(rest, "_KEY")
	}
	return slices.ContainsFunc([]string{"API_KEY", "ACCESS_KEY", "SERVICE_KEY", "ROLE_KEY", "ADMIN_KEY", "MASTER_KEY", "SECRET_KEY", "AUTH_KEY"},
		func(s string) bool { return strings.HasSuffix(rest, s) })
}

// CarriesOwnPassword reports a URL that brings the password presented at its
// host, so that none kept elsewhere is. A bare host or an SDK's base URL is
// never one.
func CarriesOwnPassword(name, value string) bool {
	if IsCredentialTarget(name) {
		return false
	}
	u, err := url.Parse(strings.TrimSpace(value))
	if err != nil || u.Host == "" || u.User == nil {
		return false
	}
	pw, _ := u.User.Password()
	return pw != ""
}
