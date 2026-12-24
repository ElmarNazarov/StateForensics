package security_test

import (
	"bytes"
	"context"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/tests/internal/harness"
)

// §11 / SF-NFR-14: API tokens, browser session secrets and their CSRF tokens are stored only
// as hashes. Tokens are issued through the API (a user token and a project-restricted child
// token) and a browser session is opened; afterwards neither the metadata store (as a
// backup dump) nor any file the deployment wrote under its data directory holds a secret in
// clear, while the SHA-256 hash of each is present (so the search looked in the right place).
func TestTokensAndSessionSecretsStoredOnlyAsHashes(t *testing.T) {
	w := harness.New(t)
	alice := w.Client(t, "alice")
	prj := alice.Do("POST", "/v1/projects", map[string]any{"name": "secrets"}, 201)["id"].(string)
	issued := alice.Do("POST", "/v1/tokens", map[string]any{"projects": []string{prj}, "ttl_hours": 1}, 201)
	child, _ := issued["token"].(string)
	if child == "" {
		t.Fatalf("no token in %v", issued)
	}
	(harness.Client{T: t, Base: w.URL, Token: child}).Do("GET", "/v1/projects/"+prj, nil, 200)

	req, _ := http.NewRequest("POST", w.URL+"/v1/sessions", bytes.NewReader([]byte("{}")))
	req.Header.Set("Authorization", "Bearer "+alice.Token)
	req.Header.Set("Content-Type", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	var session string
	for _, c := range resp.Cookies() {
		if c.Name == "sf_session" || c.Name == "__Host-sf_session" {
			session = c.Value
		}
	}
	if resp.StatusCode != 201 || session == "" {
		t.Fatalf("session: %d cookies %v", resp.StatusCode, resp.Cookies())
	}
	csrf := auth.CSRFToken(session)

	var dump bytes.Buffer
	if err := w.Store.Backup(context.Background(), &dump); err != nil {
		t.Fatal(err)
	}
	var files [][]byte
	if err := filepath.WalkDir(w.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		if d.Name() == "LOCK" {
			return nil // holds only the process id; Windows refuses reads while the store holds it
		}
		b, err := os.ReadFile(p)
		files = append(files, b)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	stored := append([][]byte{dump.Bytes()}, files...)
	contains := func(s string) bool {
		for _, b := range stored {
			if bytes.Contains(b, []byte(s)) {
				return true
			}
		}
		return false
	}
	for name, secret := range map[string]string{"user token": alice.Token, "child token": child, "session secret": session, "csrf token": csrf} {
		if contains(secret) {
			t.Errorf("%s stored in clear", name)
		}
	}
	for name, secret := range map[string]string{"user token": alice.Token, "child token": child, "session secret": session} {
		if !contains(auth.HashToken(secret)) {
			t.Errorf("%s: its hash is not in the store, so the clear-text search proves nothing", name)
		}
	}
}
