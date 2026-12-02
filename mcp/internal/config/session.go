package config

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"strings"
)

// SessionFromEnv is the agent session of this run: $KUSO_SESSION (kuso mcp
// --agent sets "<client>:<id>"), else a fresh "mcp:<id>", so every run of
// kuso-mcp is one session the server can list and undo.
func SessionFromEnv() string {
	if s := strings.TrimSpace(os.Getenv("KUSO_SESSION")); s != "" {
		return s
	}
	b := make([]byte, 6)
	if _, err := rand.Read(b); err != nil {
		return ""
	}
	return "mcp:" + hex.EncodeToString(b)
}
