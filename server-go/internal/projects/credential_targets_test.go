package projects

import "testing"

func TestCredentialSentTo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, cred string
		want       bool
	}{
		{"ELASTICSEARCH_URL", "ELASTIC_PASSWORD", true},
		{"ELASTICSEARCH_NODE", "ELASTIC_PASSWORD", true},
		{"OPENAI_PROXY", "OPENAI_API_KEY", true},
		{"AWS_ENDPOINT_URL_S3", "AWS_SECRET_ACCESS_KEY", true},
		{"SMTP_PRIMARY_HOST", "SMTP_PASSWORD", true},
		{"OPENAI_PROXY", "STRIPE_SECRET_KEY", false},
		{"ELASTICSEARCH_INDEX", "ELASTIC_PASSWORD", false},
		{"APP_NAME", "APP_SECRET", false},
		{"PUBLIC_SITE_URL", "STRIPE_SECRET_KEY", false},
		{"ELASTICSEARCH_URL", "ELASTICSEARCH_URL", false},
	} {
		if got := CredentialSentTo(tc.name, tc.cred); got != tc.want {
			t.Errorf("CredentialSentTo(%s, %s) = %v, want %v", tc.name, tc.cred, got, tc.want)
		}
	}
}
