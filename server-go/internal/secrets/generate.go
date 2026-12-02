package secrets

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"fmt"
	"math/big"
)

// Generate formats.
const (
	FormatHex    = "hex"
	FormatBase64 = "base64"
	FormatAlnum  = "alnum"
	FormatUUID   = "uuid"
)

// Generated value lengths, in characters.
const (
	DefaultGenerateLength = 32
	minGenerateLength     = 16
	maxGenerateLength     = 512
)

const alnum = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"

// Generate returns a random value of length characters in format (length
// is ignored for uuid). The value is meant to be stored straight away and
// never shown.
func Generate(format string, length int) (string, error) {
	if format == "" {
		format = FormatHex
	}
	if length == 0 {
		length = DefaultGenerateLength
	}
	if format != FormatUUID && (length < minGenerateLength || length > maxGenerateLength) {
		return "", fmt.Errorf("%w: length must be between %d and %d characters", ErrInvalid, minGenerateLength, maxGenerateLength)
	}
	switch format {
	case FormatHex:
		b, err := randomBytes((length + 1) / 2)
		if err != nil {
			return "", err
		}
		return hex.EncodeToString(b)[:length], nil
	case FormatBase64:
		b, err := randomBytes(length)
		if err != nil {
			return "", err
		}
		return base64.RawURLEncoding.EncodeToString(b)[:length], nil
	case FormatAlnum:
		out := make([]byte, length)
		max := big.NewInt(int64(len(alnum)))
		for i := range out {
			n, err := rand.Int(rand.Reader, max)
			if err != nil {
				return "", fmt.Errorf("read random: %w", err)
			}
			out[i] = alnum[n.Int64()]
		}
		return string(out), nil
	case FormatUUID:
		b, err := randomBytes(16)
		if err != nil {
			return "", err
		}
		b[6] = b[6]&0x0f | 0x40
		b[8] = b[8]&0x3f | 0x80
		h := hex.EncodeToString(b)
		return h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:], nil
	}
	return "", fmt.Errorf("%w: unknown format %q (want hex, base64, alnum or uuid)", ErrInvalid, format)
}

// Fingerprint identifies a value without revealing it: enough to tell two
// values apart, far too little to guess one.
func Fingerprint(value string) string {
	sum := sha256.Sum256([]byte(value))
	return "sha256:" + hex.EncodeToString(sum[:])[:12]
}

// GeneratedKind is the kuso.yml `{generate: …}` kind a hex value of this
// length matches, "" when none does: only those round-trip through export.
func GeneratedKind(format string, length int) string {
	if format != FormatHex && format != "" {
		return ""
	}
	switch length {
	case 32:
		return "hex16"
	case 64:
		return "hex32"
	case 128:
		return "hex64"
	}
	return ""
}

func randomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("read random: %w", err)
	}
	return b, nil
}
