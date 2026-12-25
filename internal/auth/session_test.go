package auth

import (
	"strconv"
	"strings"
	"testing"
)

// SF-FR-39 / SF-NFR-15: a cookie-authenticated write needs the session's exact CSRF token.
// Every one-character change, a truncation, an empty value and another session's token are
// refused, whatever the token's first characters are.
func TestCSRFValidAcceptsOnlyTheSessionToken(t *testing.T) {
	const hexDigits = "0123456789abcdef"
	secrets := []string{"session-secret-a", "session-secret-b"}
	// Include a session whose token starts with "00": the case a fixed "00" prefix mistook for a
	// wrong token.
	for i := 0; ; i++ {
		s := "session-secret-" + strings.Repeat("x", i%7) + string(rune('a'+i%26)) + strconv.Itoa(i)
		if strings.HasPrefix(CSRFToken(s), "00") {
			secrets = append(secrets, s)
			break
		}
	}
	for _, s := range secrets {
		tok := CSRFToken(s)
		if len(tok) != 64 || !CSRFValid(s, tok) {
			t.Fatalf("own token refused: %q", tok)
		}
		for _, bad := range []string{"", tok[:63], tok + "0", strings.ToUpper(tok), CSRFToken(s + "-other")} {
			if bad != tok && CSRFValid(s, bad) {
				t.Fatalf("token %q accepted for session token %q", bad, tok)
			}
		}
		for i := range len(tok) {
			for _, c := range hexDigits {
				if byte(c) == tok[i] {
					continue
				}
				bad := tok[:i] + string(c) + tok[i+1:]
				if CSRFValid(s, bad) {
					t.Fatalf("one-character change at %d accepted: %q", i, bad)
				}
			}
		}
	}
}
