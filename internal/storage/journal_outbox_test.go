package storage

import (
	"context"
	"encoding/json"
	"testing"
)

// A job write and its outbox event share one journal record: both survive a restart, event
// ids keep increasing across restarts and an acknowledged position is kept.
func TestFileStoreJournalKeepsOutboxWithTheWrite(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	type job struct {
		ID        string `json:"id"`
		ProjectID string `json:"project_id"`
		State     string `json:"state"`
	}
	reopen := func(s *FileStore) *FileStore {
		t.Helper()
		if s != nil {
			_ = s.Close()
		}
		n, err := NewFileStore(dir)
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	states := func(evs []OutboxEvent) (ids []int64, st []string) {
		for _, e := range evs {
			var p struct {
				State string `json:"state"`
			}
			_ = json.Unmarshal(e.Payload, &p)
			ids, st = append(ids, e.ID), append(st, p.State)
		}
		return ids, st
	}
	s := reopen(nil)
	if err := s.Create(ctx, KJob, GlobalProject, "j1", job{"j1", "p", "QUEUED"}); err != nil {
		t.Fatal(err)
	}
	var j job
	if err := s.Update(ctx, KJob, GlobalProject, "j1", &j, func() error { j.State = "RUNNING"; return nil }); err != nil {
		t.Fatal(err)
	}
	s = reopen(s)
	evs, err := s.ReadOutbox(ctx, "c", 10)
	if err != nil {
		t.Fatal(err)
	}
	if ids, st := states(evs); len(ids) != 2 || ids[0] != 1 || ids[1] != 2 || st[0] != "QUEUED" || st[1] != "RUNNING" {
		t.Fatalf("outbox after restart: ids %v states %v", ids, st)
	}
	if err := s.AckOutbox(ctx, "c", 1); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, KJob, GlobalProject, "j2", job{"j2", "p", "QUEUED"}); err != nil {
		t.Fatal(err)
	}
	s = reopen(s)
	defer s.Close()
	evs, _ = s.ReadOutbox(ctx, "c", 10)
	if ids, _ := states(evs); len(ids) != 2 || ids[0] != 2 || ids[1] != 3 {
		t.Fatalf("outbox after ack and restart: ids %v", ids)
	}
}
