package api

import (
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
)

// SPKIPin returns the pin of a daemon certificate: the lowercase hex SHA-256
// of its public key, so a renewed cert with the same key keeps every
// connection string valid.
func SPKIPin(cert *x509.Certificate) string {
	sum := sha256.Sum256(cert.RawSubjectPublicKeyInfo)
	return hex.EncodeToString(sum[:])
}
