// Package credentials derives the per-run placeholders a sandbox holds and lets the gateway map them
// back to a run. A run has one secret; the sandbox only ever sees forms derived from it, and the
// database stores only its sha256.
package credentials

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"strings"
)

const placeholderPrefix = "terrarium-"

// ProxyUser is the Basic-auth user name for the CONNECT proxy; the password is the secret.
const ProxyUser = "terrarium"

// NewSecret returns a random 256-bit secret, hex encoded.
func NewSecret() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return hex.EncodeToString(b)
}

func Hash(secret string) []byte {
	h := sha256.Sum256([]byte(secret))
	return h[:]
}

// Placeholder is what the sandbox's harness has instead of a model API key. The prefix keeps it
// from being mistaken for a real one.
func Placeholder(secret string) string { return placeholderPrefix + secret }

// SecretFromBearer extracts the run secret from a placeholder sent as a bearer token.
func SecretFromBearer(authorization string) (string, bool) {
	s, ok := strings.CutPrefix(authorization, "Bearer "+placeholderPrefix)
	return s, ok && validSecret(s)
}

// ProxyURL is the HTTPS_PROXY value for the sandbox.
func ProxyURL(proxyHostPort, secret string) string {
	return "http://" + ProxyUser + ":" + secret + "@" + proxyHostPort
}

func validSecret(s string) bool {
	if len(s) != 64 {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}

// GatewaySecret is the secret a run's sandbox authenticates to the gateway with. Deriving it from
// the server key lets a worker rebuild it after a crash while the database stores only the hash.
func GatewaySecret(key []byte, runID string) string { return derive(key, "gateway-secret:"+runID) }

// SandboxToken authenticates the worker to the sandboxd of a run's sandbox. Derived for the same
// reason; it is not stored at all.
func SandboxToken(key []byte, runID string) string { return derive(key, "sandbox-token:"+runID) }

// UserToken is a user's API token, derived from the server key so it can be shown again at any
// login while the database stores only its hash.
func UserToken(key []byte, name string) string {
	return "trm_" + derive(key, "user-token:"+name)
}

func derive(key []byte, purpose string) string {
	m := hmac.New(sha256.New, key)
	m.Write([]byte(purpose))
	return hex.EncodeToString(m.Sum(nil))
}
