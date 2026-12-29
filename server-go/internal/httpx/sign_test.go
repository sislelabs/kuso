package httpx

import (
	"testing"
	"time"
)

// Receivers verify these: the expected values come from openssl.
func TestSignatureHeaders(t *testing.T) {
	t.Parallel()
	h := SignatureHeaders("k", []byte(`{"a":1}`), time.Unix(1700000000, 0))
	for name, want := range map[string]string{
		"X-Kuso-Timestamp":    "1700000000",
		"X-Kuso-Signature":    "c3a92ff9e274cdcce27a58c15a78ec6dcbbdbd0038a87e7a11baef2028fd8bff",
		"X-Hub-Signature-256": "sha256=c3a92ff9e274cdcce27a58c15a78ec6dcbbdbd0038a87e7a11baef2028fd8bff",
		"X-Kuso-Signature-V2": "1b6ad1bc9bf48c52ce01939866d5877c6cc4e87ddad27e16673cb8c4964394a3",
	} {
		if got := h.Get(name); got != want {
			t.Errorf("%s = %q, want %q", name, got, want)
		}
	}
}
