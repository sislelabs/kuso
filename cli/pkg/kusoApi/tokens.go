// API tokens. Long-lived JWTs the user can issue for CI / scripts so
// they don't have to embed username/password.

package kusoApi

import "github.com/go-resty/resty/v2"

type CreateTokenRequest struct {
	Name      string `json:"name"`
	ExpiresAt string `json:"expiresAt"` // RFC3339
	// Access is read, deploy or full; "" is full.
	Access string `json:"access,omitempty"`
	// Projects limits the token; empty is every project its owner can reach.
	Projects []string `json:"projects,omitempty"`
	// Environments limits the token to environments with those names, or
	// "non-production"; empty is every environment.
	Environments []string `json:"environments,omitempty"`
	// Data lets a read token run read-only SQL and see plain variable
	// values where its owner may.
	Data bool `json:"data,omitempty"`
	// ReadProduction lets a token limited to environments also read
	// production: status, logs, errors, builds, events and metrics.
	ReadProduction bool `json:"readProduction,omitempty"`
}

func (k *KusoClient) ListTokens() (*resty.Response, error) {
	return k.client.Get("/api/tokens/my")
}

func (k *KusoClient) CreateToken(req CreateTokenRequest) (*resty.Response, error) {
	k.client.SetBody(req)
	return k.client.Post("/api/tokens/my")
}

func (k *KusoClient) DeleteToken(id string) (*resty.Response, error) {
	return k.client.Delete("/api/tokens/my/" + esc(id))
}
