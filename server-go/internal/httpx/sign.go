package httpx

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strconv"
	"time"
)

// SignatureHeaders signs an outgoing webhook body with secret. The first two
// sign the body only, so a captured request replays under any timestamp.
// X-Kuso-Signature-V2 is the HMAC of "<timestamp>.<body>"; the old ones stay
// for receivers already verifying them.
func SignatureHeaders(secret string, body []byte, now time.Time) http.Header {
	sign := func(parts ...[]byte) string {
		mac := hmac.New(sha256.New, []byte(secret))
		for _, p := range parts {
			mac.Write(p)
		}
		return hex.EncodeToString(mac.Sum(nil))
	}
	sig, ts := sign(body), strconv.FormatInt(now.Unix(), 10)
	out := http.Header{}
	out.Set("X-Hub-Signature-256", "sha256="+sig)
	out.Set("X-Kuso-Signature", sig)
	out.Set("X-Kuso-Timestamp", ts)
	out.Set("X-Kuso-Signature-V2", sign([]byte(ts+"."), body))
	return out
}
