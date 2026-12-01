package auth

import "net/http"

// Identify returns a stable key for the token a request carries, after
// checking its signature and expiry only. It is for fair sharing, before any
// database read; it grants nothing.
func (i *Issuer) Identify(r *http.Request) (string, bool) {
	tok, _, ok := bearerToken(r)
	if !ok {
		return "", false
	}
	c, err := i.Verify(tok)
	if err != nil {
		return "", false
	}
	if c.ID != "" {
		return c.ID, true
	}
	return c.UserID, true
}
