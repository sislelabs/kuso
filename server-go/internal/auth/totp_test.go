package auth

import (
	"strings"
	"testing"
	"time"
)

// RFC 6238 appendix B, SHA-1, last six digits.
func TestTOTP_RFC6238Vectors(t *testing.T) {
	t.Parallel()
	secret := totpEncoding.EncodeToString([]byte("12345678901234567890"))
	for unix, want := range map[int64]string{
		59: "287082", 1111111109: "081804", 1111111111: "050471",
		1234567890: "005924", 2000000000: "279037", 20000000000: "353130",
	} {
		if _, ok := VerifyTOTP(secret, want, time.Unix(unix, 0), 0); !ok {
			t.Errorf("t=%d: %s refused", unix, want)
		}
	}
}

func TestVerifyTOTP_SkewReplayAndGarbage(t *testing.T) {
	t.Parallel()
	secret := totpEncoding.EncodeToString([]byte("12345678901234567890"))
	now := time.Unix(1234567890, 0)
	step, ok := VerifyTOTP(secret, " 005 924 ", now, 0)
	if !ok || step != 1234567890/30 {
		t.Fatalf("step=%d ok=%t", step, ok)
	}
	if _, ok := VerifyTOTP(secret, "005924", now.Add(20*time.Second), step); ok {
		t.Error("a used code was accepted again")
	}
	if _, ok := VerifyTOTP(secret, "005924", now.Add(30*time.Second), 0); !ok {
		t.Error("the previous step was refused")
	}
	if _, ok := VerifyTOTP(secret, "005924", now.Add(61*time.Second), 0); ok {
		t.Error("a code two steps old was accepted")
	}
	for _, bad := range []string{"", "5924", "0059244", "abcdef"} {
		if _, ok := VerifyTOTP(secret, bad, now, 0); ok {
			t.Errorf("%q accepted", bad)
		}
	}
	if _, ok := VerifyTOTP("", "005924", now, 0); ok {
		t.Error("empty secret accepted")
	}
}

func TestRecoveryCodesAndURI(t *testing.T) {
	t.Parallel()
	codes, err := NewRecoveryCodes()
	if err != nil || len(codes) != RecoveryCodeCount {
		t.Fatalf("%v %v", codes, err)
	}
	if HashRecoveryCode(codes[0]) == HashRecoveryCode(codes[1]) || strings.Contains(HashRecoveryCode(codes[0]), codes[0]) {
		t.Error("hash is not distinguishing codes")
	}
	if HashRecoveryCode(strings.ToUpper(strings.ReplaceAll(codes[0], "-", " "))) != HashRecoveryCode(codes[0]) {
		t.Error("case or separators change the hash")
	}
	if got := TOTPURI("kuso.example.com", "ivo@x", "ABC"); got != "otpauth://totp/kuso.example.com:ivo@x?issuer=kuso.example.com&secret=ABC" {
		t.Errorf("uri = %s", got)
	}
}
