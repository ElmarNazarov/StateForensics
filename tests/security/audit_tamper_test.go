package security_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/tests/internal/harness"
)

func readLines(t *testing.T, path string) [][]byte {
	t.Helper()
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out [][]byte
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		if len(bytes.TrimSpace(sc.Bytes())) > 0 {
			out = append(out, append([]byte(nil), sc.Bytes()...))
		}
	}
	return out
}

// verifyAt opens a copy of the metadata directory with the audit lines given and verifies
// the trail with the deployment's own key material.
func verifyAt(t *testing.T, w *harness.World, meta string, lines [][]byte) error {
	t.Helper()
	dir := t.TempDir()
	entries, err := os.ReadDir(meta)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() || e.Name() == "audit.jsonl" || e.Name() == "LOCK" || e.Name() == ".lock" {
			continue
		}
		b, err := os.ReadFile(filepath.Join(meta, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, e.Name()), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "audit.jsonl"), append(bytes.Join(lines, []byte("\n")), '\n'), 0o600); err != nil {
		t.Fatal(err)
	}
	st, err := storage.NewFileStore(dir)
	if err != nil {
		return err // refusing to open a tampered trail is a detection too
	}
	defer st.Close()
	svc := service.New(st, cas.FS{Root: filepath.Join(w.Dir, "cas")}, engine.New(), service.Config{DataDir: w.Dir, ImportRoot: w.Dir})
	return svc.VerifyAuditTrail(context.Background())
}

// §11 / SF-FR-38: the audit trail is tamper-evident at rest. After scenario S1 the stored
// trail verifies; editing one event's action, actor or detail, deleting an event in the
// middle or at the end of the chain's interior, swapping two events or duplicating one makes
// verification fail (or the store refuse to open), each checked on a copy of the real
// on-disk store.
func TestAuditChainTamperIsDetected(t *testing.T) {
	w := harness.New(t)
	alice, bob, carol := w.Client(t, "alice"), w.Client(t, "bob"), w.Client(t, "carol")
	w.RunS1(t, alice, bob, carol, "bob", "carol")
	if err := w.Svc.VerifyAuditTrail(context.Background()); err != nil {
		t.Fatalf("untampered trail: %v", err)
	}
	if err := w.Store.Close(); err != nil {
		t.Fatal(err)
	}
	meta := filepath.Join(w.Dir, "meta")
	lines := readLines(t, filepath.Join(meta, "audit.jsonl"))
	if len(lines) < 10 {
		t.Fatalf("too few audit events to tamper with: %d", len(lines))
	}
	if err := verifyAt(t, w, meta, lines); err != nil {
		t.Fatalf("untouched copy must verify: %v", err)
	}
	edit := func(i int, field string, v any) [][]byte {
		var m map[string]any
		if err := json.Unmarshal(lines[i], &m); err != nil {
			t.Fatal(err)
		}
		m[field] = v
		b, _ := json.Marshal(m)
		out := append([][]byte{}, lines...)
		out[i] = b
		return out
	}
	mid := len(lines) / 2
	without := func(i int) [][]byte { return append(append([][]byte{}, lines[:i]...), lines[i+1:]...) }
	swapped := append([][]byte{}, lines...)
	swapped[mid], swapped[mid+1] = swapped[mid+1], swapped[mid]
	dup := append(append(append([][]byte{}, lines[:mid+1]...), lines[mid]), lines[mid+1:]...)
	cases := map[string][][]byte{
		"edit action":      edit(mid, "action", "source.approve"),
		"edit actor":       edit(mid, "actor", "mallory"),
		"edit detail":      edit(mid, "detail", map[string]any{"forged": true}),
		"edit project":     edit(mid, "project_id", "prj_other"),
		"delete first":     without(0),
		"delete middle":    without(mid),
		"delete next-last": without(len(lines) - 2),
		"reorder":          swapped,
		"duplicate":        dup,
	}
	for name, tampered := range cases {
		if err := verifyAt(t, w, meta, tampered); err == nil {
			t.Errorf("%s: tampered trail verified", name)
		}
	}
}
