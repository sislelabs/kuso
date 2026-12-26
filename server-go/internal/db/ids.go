package db

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
)

// mustRandomID returns 128 random bits in hex. Without a working CSPRNG
// no id or token is safe to issue, so a read failure panics.
func mustRandomID() string {
	id := make([]byte, 16)
	if _, err := rand.Read(id); err != nil {
		panic(fmt.Errorf("db: read random id: %w", err))
	}
	return hex.EncodeToString(id)
}
