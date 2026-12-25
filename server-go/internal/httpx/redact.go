package httpx

import (
	"errors"
	"html"
	"io"
	"net/url"
	"slices"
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

const (
	replySnippet = 256
	// minSecret: shorter parts of a URL are words like "v1" or "input".
	minSecret = 8
)

// ReplySnippet is the start of a receiver's error reply, without the parts
// of target it may quote ("Cannot POST /v1/input/<token>").
func ReplySnippet(r io.Reader, target string) string {
	// Hidden before it is cut, or half a token would stay at the end.
	b, _ := io.ReadAll(io.LimitReader(r, 4096+int64(len(target))))
	text := HideURL(strings.TrimSpace(string(b)), target)
	if len(text) > replySnippet {
		text = strings.ToValidUTF8(text[:replySnippet], "")
	}
	return text
}

// HideURL takes target's path and query, whole and in parts, out of text.
func HideURL(text, target string) string {
	u, err := url.Parse(target)
	if err != nil {
		return text
	}
	hide := []string{u.RequestURI(), u.EscapedPath(), u.Path, u.RawQuery}
	parts := append(strings.Split(u.EscapedPath(), "/"), strings.Split(u.Path, "/")...)
	for _, vs := range u.Query() {
		parts = append(parts, vs...)
	}
	for _, p := range parts {
		if len(p) >= minSecret {
			hide = append(hide, p)
		}
	}
	slices.SortFunc(hide, func(a, b string) int { return len(b) - len(a) })
	for _, h := range hide {
		if len(h) > 1 {
			text = strings.ReplaceAll(text, h, "…")
			text = strings.ReplaceAll(text, html.EscapeString(h), "…")
			text = strings.ReplaceAll(text, strings.ReplaceAll(h, "/", `\/`), "…")
		}
	}
	return text
}
