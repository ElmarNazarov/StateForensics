package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// auditAnchorContract: signed head anchors are stored apart from the chain, must name an
// event of the chain with its hash, survive pruning of the events they do not cover, travel
// in backups, and a restore checks them against the restored chain (SF-NFR-15, §11).
func auditAnchorContract(t *testing.T, s Store) {
	ctx := context.Background()
	var evs []domain.AuditEvent
	for i := 0; i < 4; i++ {
		e, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "anc", Actor: "u", Action: fmt.Sprintf("anchor%d", i)})
		if err != nil {
			t.Fatal(err)
		}
		evs = append(evs, e)
	}
	seq, hash, err := s.AuditHead(ctx)
	if err != nil || seq != evs[3].Seq || hash != evs[3].Hash {
		t.Fatalf("audit head: %d %q %v, want %d %q", seq, hash, err, evs[3].Seq, evs[3].Hash)
	}
	if err := s.AppendAuditAnchor(ctx, AuditAnchor{Seq: evs[1].Seq, Hash: "not-the-hash", KeyID: "k"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("an anchor whose hash is not the event's: want conflict, got %v", err)
	}
	if err := s.AppendAuditAnchor(ctx, AuditAnchor{Seq: evs[3].Seq + 100, Hash: evs[3].Hash, KeyID: "k"}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("an anchor past the head: want not found, got %v", err)
	}
	a1 := AuditAnchor{Seq: evs[1].Seq, Hash: evs[1].Hash, Time: time.Now().UTC(), Reason: "test", KeyID: "k", PublicKey: "pk", Signature: "sig1"}
	a2 := AuditAnchor{Seq: evs[3].Seq, Hash: evs[3].Hash, Time: time.Now().UTC(), Reason: "test", KeyID: "k", PublicKey: "pk", Signature: "sig2"}
	for _, a := range []AuditAnchor{a1, a2} {
		if err := s.AppendAuditAnchor(ctx, a); err != nil {
			t.Fatal(err)
		}
	}
	got, err := s.ListAuditAnchors(ctx)
	if err != nil || len(got) < 2 || got[len(got)-1].Signature != "sig2" || got[len(got)-2].Signature != "sig1" {
		t.Fatalf("anchors (oldest first): %+v %v", got, err)
	}
	cp, _ := s.AuditCheckpoint(ctx)
	chain := allAudit(t, s)
	if err := CheckAuditAnchors(cp, chain, got); err != nil {
		t.Fatalf("anchors over the intact chain: %v", err)
	}
	// Backups carry the anchors; a restore checks them with the verifier on the context.
	var buf bytes.Buffer
	if err := s.Backup(ctx, &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"audit_anchors"`) {
		t.Fatal("backup must carry the audit anchors")
	}
	vctx := WithCheckpointVerifier(ctx, func(AuditCheckpoint) error { return nil })
	if err := s.Restore(vctx, bytes.NewReader(buf.Bytes())); !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("restore with anchors but no anchor verifier: want ErrInvalidBackup, got %v", err)
	}
	deny := WithAnchorVerifier(vctx, func(AuditAnchor) error { return errors.New("untrusted key") })
	if err := s.Restore(deny, bytes.NewReader(buf.Bytes())); !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("restore with a rejected anchor: want ErrInvalidBackup, got %v", err)
	}
	allow := WithAnchorVerifier(vctx, func(AuditAnchor) error { return nil })
	// A backup whose chain was rewritten under an anchor is refused even with valid signatures.
	var doc map[string]json.RawMessage
	_ = json.Unmarshal(buf.Bytes(), &doc)
	var trail []domain.AuditEvent
	_ = json.Unmarshal(doc["audit"], &trail)
	trail = rewriteFrom(trail, len(trail)-3, "forged")
	doc["audit"], _ = json.Marshal(trail)
	forged, _ := json.Marshal(doc)
	if err := s.Restore(allow, bytes.NewReader(forged)); !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("restore of a chain rewritten under a signed anchor: want ErrInvalidBackup, got %v", err)
	}
	if err := s.Restore(allow, bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("restore with verified anchors: %v", err)
	}
	if after, _ := s.ListAuditAnchors(ctx); len(after) != len(got) || after[len(after)-1].Signature != "sig2" {
		t.Fatalf("restore lost the anchors: %+v", after)
	}
	// Pruning drops the anchors behind the new checkpoint and keeps the others.
	cur, _ := s.AuditCheckpoint(ctx)
	pcp := AuditCheckpoint{Seq: evs[2].Seq, Hash: evs[2].Hash, Pruned: cur.Pruned + 1, Time: time.Now().UTC()}
	if _, err := s.PruneAudit(ctx, pcp); err != nil {
		t.Fatal(err)
	}
	left, _ := s.ListAuditAnchors(ctx)
	for _, a := range left {
		if a.Seq < pcp.Seq {
			t.Fatalf("anchor at seq %d survived a prune through seq %d", a.Seq, pcp.Seq)
		}
	}
	if len(left) == 0 || left[len(left)-1].Signature != "sig2" {
		t.Fatalf("prune dropped the anchor ahead of the checkpoint: %+v", left)
	}
}

// rewriteFrom edits the event at index i and recomputes every hash from there on: what
// someone with write access to the audit table or file can do without any key.
func rewriteFrom(chain []domain.AuditEvent, i int, note string) []domain.AuditEvent {
	out := append([]domain.AuditEvent(nil), chain...)
	out[i].Action = note
	out[i].Detail = json.RawMessage(`{"note":"` + note + `"}`)
	for j := i; j < len(out); j++ {
		prev := ""
		if j > 0 {
			prev = out[j-1].Hash
		} else {
			prev = out[j].PrevHash
		}
		out[j] = sealAudit(prev, out[j])
	}
	return out
}

// TestCheckAuditAnchorsDetectsRewrittenHistory: a chain edited and fully re-hashed still
// verifies as a hash chain, but no longer matches a signed anchor over it; a chain cut at
// the tail below an anchor is reported too.
func TestCheckAuditAnchorsDetectsRewrittenHistory(t *testing.T) {
	var chain []domain.AuditEvent
	prev := ""
	for i := 1; i <= 6; i++ {
		e := sealAudit(prev, domain.AuditEvent{Seq: int64(i), ProjectID: "p", Actor: "u", Action: fmt.Sprintf("a%d", i), Detail: json.RawMessage(`{"n":1}`)})
		chain = append(chain, e)
		prev = e.Hash
	}
	anchors := []AuditAnchor{{Seq: 4, Hash: chain[3].Hash}}
	if err := CheckAuditAnchors(AuditCheckpoint{}, chain, anchors); err != nil {
		t.Fatalf("intact chain: %v", err)
	}
	forged := rewriteFrom(chain, 1, "forged")
	if err := VerifyAuditChain(forged); err != nil {
		t.Fatalf("a re-hashed chain is a valid hash chain (the attack): %v", err)
	}
	err := CheckAuditAnchors(AuditCheckpoint{}, forged, anchors)
	if err == nil || !strings.Contains(err.Error(), "seq 4") {
		t.Fatalf("rewritten history under the anchor at seq 4 must be reported, got %v", err)
	}
	// Rewriting only events after the anchor is not detectable by it (they are unanchored).
	if err := CheckAuditAnchors(AuditCheckpoint{}, rewriteFrom(chain, 4, "late"), anchors); err != nil {
		t.Fatalf("events after the latest anchor are outside its cover: %v", err)
	}
	if err := CheckAuditAnchors(AuditCheckpoint{}, chain[:3], anchors); err == nil || !strings.Contains(err.Error(), "removed") {
		t.Fatalf("a chain cut below a signed anchor must be reported, got %v", err)
	}
	// An anchor behind the checkpoint is covered by the (signed) checkpoint instead.
	cp := AuditCheckpoint{Seq: 4, Hash: chain[3].Hash}
	if err := CheckAuditAnchors(cp, chain[4:], append(anchors, AuditAnchor{Seq: 2, Hash: "pruned"})); err != nil {
		t.Fatalf("anchors at or behind the checkpoint: %v", err)
	}
	if err := CheckAuditAnchors(AuditCheckpoint{Seq: 4, Hash: "other"}, chain[4:], anchors); err == nil {
		t.Fatal("an anchor at the checkpoint seq must match the checkpoint hash")
	}
}

// The persisted file store keeps its anchors across a restart.
func TestFileStoreAnchorsPersist(t *testing.T) {
	dir := t.TempDir()
	s, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	e, _ := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: "a"})
	if err := s.AppendAuditAnchor(ctx, AuditAnchor{Seq: e.Seq, Hash: e.Hash, KeyID: "k", Signature: "s"}); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	if got, _ := s2.ListAuditAnchors(ctx); len(got) != 1 || got[0].Hash != e.Hash {
		t.Fatalf("anchors after restart: %+v", got)
	}
}
