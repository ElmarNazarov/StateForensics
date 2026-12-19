package auth

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
)

// CSRFToken derives the anti-CSRF token of a browser session from its secret. The browser
// sends it in a header with every state-changing request; the server recomputes it from the
// HttpOnly cookie, so nothing extra is stored and the secret cannot be derived from it.
func CSRFToken(sessionSecret string) string {
	m := hmac.New(sha256.New, []byte(sessionSecret))
	m.Write([]byte("sf-csrf-v1"))
	return hex.EncodeToString(m.Sum(nil))
}

// CSRFValid compares a presented CSRF token with the session's in constant time.
func CSRFValid(sessionSecret, presented string) bool {
	return presented != "" && hmac.Equal([]byte(CSRFToken(sessionSecret)), []byte(presented))
}
