package kusoCli

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"
)

// noRenewCommands never renew the saved login first: they replace it,
// drop it, or run without the network.
var noRenewCommands = map[string]bool{
	"login": true, "logout": true, "completion": true, "help": true, "version": true, "whoami": true,
	"__complete": true, "__completeNoDesc": true,
}

// renewSavedLogin swaps the saved login session of instance for a fresh
// one once it is past half its life, so someone who keeps using the CLI
// never has to log in again; one left unused still expires. It returns
// the token to use. A failure keeps the current token and says so on
// stderr (stdout may be piped JSON).
func renewSavedLogin(instance, tok string, now time.Time) string {
	iat, exp, strategy, scoped, ok := jwtSession(tok)
	if !ok || strategy == "token" || scoped || !now.Before(exp) || now.Before(iat.Add(exp.Sub(iat)/2)) {
		return tok
	}
	resp, err := api.RawPost("/api/auth/session/renew", nil, "application/json")
	if err != nil {
		fmt.Fprintf(os.Stderr, "kuso: could not renew your login, still using it until %s: %v\n", exp.UTC().Format(time.RFC3339), err)
		return tok
	}
	switch resp.StatusCode() {
	case http.StatusOK:
	case http.StatusNoContent, http.StatusNotFound:
		// Not due by the server's clock, or a server without renewal.
		return tok
	case http.StatusConflict:
		// Another kuso process renewed it first and saved the new one.
		loadCredentials()
		if cur := strings.TrimSpace(credentialsConfig.GetString(instance)); cur != "" && cur != tok {
			return cur
		}
		return tok
	case http.StatusForbidden:
		if strings.Contains(string(resp.Body()), "session_max_age") {
			fmt.Fprintf(os.Stderr, "kuso: your login is too old to renew; it works until %s. Log in again before then: kuso login\n", exp.UTC().Format(time.RFC3339))
			return tok
		}
		fmt.Fprintf(os.Stderr, "kuso: could not renew your login, still using it until %s: HTTP %d\n", exp.UTC().Format(time.RFC3339), resp.StatusCode())
		return tok
	default:
		fmt.Fprintf(os.Stderr, "kuso: could not renew your login, still using it until %s: HTTP %d\n", exp.UTC().Format(time.RFC3339), resp.StatusCode())
		return tok
	}
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if json.Unmarshal(resp.Body(), &out) != nil || out.AccessToken == "" {
		fmt.Fprintln(os.Stderr, "kuso: could not renew your login: the server sent no token")
		return tok
	}
	// Re-read first so a login to another instance since this process
	// started isn't overwritten.
	loadCredentials()
	if err := saveToken(instance, out.AccessToken); err != nil {
		fmt.Fprintf(os.Stderr, "kuso: renewed your login but could not save it (%v); the old one works until %s\n", err, exp.UTC().Format(time.RFC3339))
	}
	return out.AccessToken
}

// jwtSession reads the claims renewal needs from a JWT without checking
// it; the server does that.
func jwtSession(tok string) (iat, exp time.Time, strategy string, scoped, ok bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 3 {
		return iat, exp, "", false, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return iat, exp, "", false, false
	}
	var c struct {
		IAT      float64         `json:"iat"`
		EXP      float64         `json:"exp"`
		Strategy string          `json:"strategy"`
		Scope    json.RawMessage `json:"scope"`
	}
	if json.Unmarshal(raw, &c) != nil || c.IAT == 0 || c.EXP == 0 {
		return iat, exp, "", false, false
	}
	sec := func(f float64) time.Time { return time.UnixMilli(int64(f * 1000)) }
	return sec(c.IAT), sec(c.EXP), c.Strategy, len(c.Scope) > 0 && string(c.Scope) != "null", true
}
