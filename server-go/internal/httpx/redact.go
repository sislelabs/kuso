package httpx

import (
	"errors"
	"net/url"
	"strings"
)

// WithoutURL drops the URL a *url.Error wraps around its cause, keeping the
// cause (and its type, for errors.As). A webhook, drain or heartbeat URL
// often is the credential, and these errors are logged and stored.
func WithoutURL(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) {
		return ue.Err
	}
	return err
}

// HideURL takes target's path and query out of text, for a reply that
// quotes the request ("Cannot POST /v1/input/<token>").
func HideURL(text, target string) string {
	u, err := url.Parse(target)
	if err != nil {
		return text
	}
	for _, part := range []string{u.RequestURI(), u.EscapedPath(), u.Path, u.RawQuery} {
		if len(part) > 1 {
			text = strings.ReplaceAll(text, part, "…")
		}
	}
	return text
}
