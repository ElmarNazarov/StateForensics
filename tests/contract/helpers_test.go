package contract_test

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/stateforensics/stateforensics/internal/storage"
)

func backup(t *testing.T, s storage.Store) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := s.Backup(context.Background(), &b); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// stripTaken drops the backup timestamp so two dumps of the same state compare equal.
func stripTaken(b []byte) string {
	var m map[string]json.RawMessage
	if err := json.Unmarshal(b, &m); err != nil {
		return string(b)
	}
	delete(m, "taken")
	out, _ := json.Marshal(m)
	return string(out)
}
