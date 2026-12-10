package secret

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
)

const tokenPrefix = "kajo_"

// NewToken returns a new 256-bit random API token. The prefix lets secret
// scanners recognise leaked tokens.
func NewToken() Value {
	b := make([]byte, 32)
	_, _ = rand.Read(b) // crypto/rand.Read never returns an error
	return New(tokenPrefix + hex.EncodeToString(b))
}

// HashToken returns the hex SHA-256 of a token, which is what the daemon
// stores. Tokens are 256-bit random, so a fast hash is enough.
func HashToken(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}
