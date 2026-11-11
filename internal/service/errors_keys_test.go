package service

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/stateforensics/stateforensics/internal/cas"
)

// Evidence purged by retention is a known condition, not an infrastructure failure.
func TestMissingCASObjectIsNotInternal(t *testing.T) {
	e := AsError(fmt.Errorf("plan inputs: %w", cas.ErrNotFound))
	if e.Code == CodeInternal || e.Status >= 500 {
		t.Fatalf("missing CAS object mapped to %s/%d", e.Code, e.Status)
	}
}

// A transient failure during signing-key initialisation (e.g. the first request was
// cancelled) must not be cached for the lifetime of the process.
func TestSigningKeyInitRetriesAfterTransientError(t *testing.T) {
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	s := newBareSvc(t)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, _, err := s.keys(cancelled); err == nil {
		t.Log("first key init succeeded despite a cancelled context")
	}
	if _, pk, err := s.keys(context.Background()); err != nil || pk == "" {
		t.Fatalf("key init after a transient error: pk=%q err=%v", pk, err)
	}
}
