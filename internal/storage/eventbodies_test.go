package storage

import (
	"bytes"
	"context"
	"fmt"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// The shared contract also holds for a store on disk, where event bodies live in the event
// log and not in memory.
func TestFileStoreContractOnDisk(t *testing.T) {
	s, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	storeSuite(t, s)
}

// SF-NFR-01: a store on disk keeps the event bodies (the bulk of a large ledger) in
// events.jsonl only. ListEvents reads them back, before and after a purge rewrites the log,
// across a restart and through backup and restore.
func TestFileStoreKeepsEventBodiesOnDisk(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	s, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close() // Close is idempotent; a failed check must not leave the directory locked
	var evs []domain.LedgerEvent
	for i := 0; i < 50; i++ {
		evs = append(evs, domain.LedgerEvent{Source: []string{"a", "b"}[i%2], Partition: "0", Offset: fmt.Sprint(i), EventID: fmt.Sprintf("e%d", i), ContentDigest: fmt.Sprintf("c%d", i),
			Event: []byte(fmt.Sprintf(`{"n":%d,"pad":"%s"}`, i, bytes.Repeat([]byte("x"), i)))})
	}
	if _, err := s.AppendEvents(ctx, "p", evs[:30]); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AppendEvents(ctx, "p", evs[30:]); err != nil {
		t.Fatal(err)
	}
	for _, e := range s.events["p"] {
		if e.Event != nil {
			t.Fatalf("event %s keeps its body in memory", e.EventID)
		}
	}
	check := func(st *FileStore, want []domain.LedgerEvent) {
		t.Helper()
		got, err := st.ListEvents(ctx, "p", EventFilter{})
		if err != nil {
			t.Fatal(err)
		}
		if len(got) != len(want) {
			t.Fatalf("%d events, want %d", len(got), len(want))
		}
		for i := range got {
			if got[i].EventID != want[i].EventID || !bytes.Equal(got[i].Event, want[i].Event) {
				t.Fatalf("event %d: %s %s, want %s %s", i, got[i].EventID, got[i].Event, want[i].EventID, want[i].Event)
			}
		}
		page, err := st.ListEvents(ctx, "p", EventFilter{Sources: []string{"b"}, AfterSeq: got[3].Seq, Limit: 4})
		if err != nil || len(page) != 4 || page[0].Source != "b" || len(page[0].Event) == 0 {
			t.Fatalf("filtered page: %v %v", page, err)
		}
	}
	check(s, evs)
	// A purge rewrites the log: the remaining bodies are still served.
	all, _ := s.ListEvents(ctx, "p", EventFilter{})
	if n, err := s.PurgeEvents(ctx, "p", "a", []int64{all[0].Seq, all[2].Seq}); err != nil || n != 2 {
		t.Fatalf("purge: %d %v", n, err)
	}
	rest := append([]domain.LedgerEvent{evs[1]}, evs[3:]...)
	check(s, rest)
	var backup bytes.Buffer
	if err := s.Backup(ctx, &backup); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	check(s2, rest)
	for _, e := range s2.events["p"] {
		if e.Event != nil {
			t.Fatalf("event %s keeps its body in memory after a restart", e.EventID)
		}
	}
	_ = s2.Close()
	s3, err := NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer s3.Close()
	if err := s3.Restore(ctx, &backup); err != nil {
		t.Fatal(err)
	}
	check(s3, rest)
}
