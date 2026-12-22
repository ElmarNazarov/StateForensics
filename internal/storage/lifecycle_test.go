package storage

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// lifecycleSuite: data-lifecycle contract (specs/019-data-lifecycle) shared by every Store.
func lifecycleSuite(t *testing.T, s Store) {
	t.Run("AuditPruneAndRedact", func(t *testing.T) { auditRetentionContract(t, s) })
	t.Run("AuditAnchors", func(t *testing.T) { auditAnchorContract(t, s) })
	t.Run("DeleteProjectCascade", func(t *testing.T) { deleteCascadeContract(t, s) })
	t.Run("Outbox", func(t *testing.T) { outboxContract(t, s) })
	t.Run("CrosswalkIdentity", func(t *testing.T) { crosswalkContract(t, s) })
}

func TestFileStoreLifecycle(t *testing.T) {
	s, _ := NewFileStore("")
	lifecycleSuite(t, s)
}

// The persisted file store keeps the checkpoint, the pruned chain and the outbox positions
// across a restart.
func TestFileStoreLifecyclePersists(t *testing.T) {
	dir := t.TempDir()
	s, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	var last domain.AuditEvent
	for i := 0; i < 5; i++ {
		last, _ = s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "p", Actor: "u", Action: "a", Detail: json.RawMessage(`{"i":` + fmt.Sprint(i) + `}`)})
	}
	all, _ := s.ListAudit(ctx, "*", 0, 0)
	if _, err := s.PruneAudit(ctx, AuditCheckpoint{Seq: all[2].Seq, Hash: all[2].Hash, Pruned: 3, Time: time.Now().UTC()}); err != nil {
		t.Fatal(err)
	}
	if err := s.Create(ctx, KJob, GlobalProject, "j1", map[string]any{"id": "j1", "project_id": "p", "state": "QUEUED"}); err != nil {
		t.Fatal(err)
	}
	if err := s.AckOutbox(ctx, "c", 1); err != nil {
		t.Fatal(err)
	}
	_ = s.Close()
	s2, err := NewFileStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer s2.Close()
	cp, _ := s2.AuditCheckpoint(ctx)
	rest, _ := s2.ListAudit(ctx, "*", 0, 0)
	if cp.Seq != all[2].Seq || len(rest) != 2 || rest[1].Hash != last.Hash {
		t.Fatalf("after restart: checkpoint %+v, %d events", cp, len(rest))
	}
	if err := VerifyAuditChainFrom(cp, rest); err != nil {
		t.Fatalf("pruned chain must verify from its checkpoint after restart: %v", err)
	}
	if evs, _ := s2.ReadOutbox(ctx, "c", 10); len(evs) != 0 {
		t.Fatalf("acknowledged outbox events redelivered after restart: %+v", evs)
	}
}

func auditRetentionContract(t *testing.T, s Store) {
	ctx := context.Background()
	base, _ := s.AuditCheckpoint(ctx)
	before := allAudit(t, s)
	var evs []domain.AuditEvent
	for i := 0; i < 6; i++ {
		e, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "lc", Actor: "u", Action: fmt.Sprintf("act%d", i), Detail: json.RawMessage(fmt.Sprintf(`{"secret":"detail-%d","n":%d}`, i, i))})
		if err != nil {
			t.Fatal(err)
		}
		if e.DetailDigest == "" {
			t.Fatal("new audit events must commit to a detail digest")
		}
		evs = append(evs, e)
	}
	chain := append(append([]domain.AuditEvent{}, before...), evs...)
	if err := VerifyAuditChainFrom(base, chain); err != nil {
		t.Fatalf("chain before prune: %v", err)
	}
	// Prune through the third new event.
	cut := evs[2]
	cp := AuditCheckpoint{Seq: cut.Seq, Hash: cut.Hash, Pruned: base.Pruned + int64(len(before)) + 3, Time: time.Now().UTC(), KeyID: "k", Signature: "sig"}
	if _, err := s.PruneAudit(ctx, AuditCheckpoint{Seq: cut.Seq, Hash: "wrong"}); !errors.Is(err, ErrConflict) {
		t.Fatalf("prune with a hash that is not the event's: want conflict, got %v", err)
	}
	n, err := s.PruneAudit(ctx, cp)
	if err != nil || n != len(before)+3 {
		t.Fatalf("prune: n=%d err=%v", n, err)
	}
	if _, err := s.PruneAudit(ctx, cp); !errors.Is(err, ErrConflict) {
		t.Fatalf("a checkpoint must advance: %v", err)
	}
	got, _ := s.AuditCheckpoint(ctx)
	if got.Seq != cp.Seq || got.Hash != cp.Hash || got.Signature != "sig" {
		t.Fatalf("checkpoint not recorded: %+v", got)
	}
	rest := allAudit(t, s)
	if len(rest) != 3 || rest[0].Seq != evs[3].Seq {
		t.Fatalf("after prune: %+v", rest)
	}
	if err := VerifyAuditChainFrom(got, rest); err != nil {
		t.Fatalf("pruned chain must verify from the checkpoint: %v", err)
	}
	if err := VerifyAuditChain(rest); err == nil {
		t.Fatal("a pruned chain must not pass as a complete chain from the genesis")
	}
	// Redaction keeps the chain verifiable and removes the detail text.
	if n, err := s.RedactAudit(ctx, []int64{evs[4].Seq}); err != nil || n != 1 {
		t.Fatalf("redact: %d %v", n, err)
	}
	rest = allAudit(t, s)
	if len(rest[1].Detail) != 0 || !rest[1].Redacted || rest[1].DetailDigest != evs[4].DetailDigest {
		t.Fatalf("redacted event: %+v", rest[1])
	}
	if err := VerifyAuditChainFrom(got, rest); err != nil {
		t.Fatalf("redacted chain must verify: %v", err)
	}
	tampered := append([]domain.AuditEvent{}, rest...)
	tampered[2].Detail = json.RawMessage(`{"secret":"forged","n":5}`)
	if err := VerifyAuditChainFrom(got, tampered); err == nil {
		t.Fatal("an edited detail must not verify")
	}
	// Appending continues the chain; after pruning everything it continues from the checkpoint.
	last := rest[len(rest)-1]
	cp2 := AuditCheckpoint{Seq: last.Seq, Hash: last.Hash, Pruned: cp.Pruned + 3, Time: time.Now().UTC()}
	if _, err := s.PruneAudit(ctx, cp2); err != nil {
		t.Fatal(err)
	}
	nx, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "lc", Actor: "u", Action: "after"})
	if err != nil || nx.Seq != last.Seq+1 || nx.PrevHash != last.Hash {
		t.Fatalf("append after a full prune must continue from the checkpoint: %+v %v", nx, err)
	}
	// Backups carry the checkpoint; a restore must verify its signature.
	var buf bytes.Buffer
	if err := s.Backup(ctx, &buf); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(buf.String(), `"audit_checkpoint"`) {
		t.Fatal("backup must carry the audit checkpoint")
	}
	if err := s.Restore(ctx, bytes.NewReader(buf.Bytes())); !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("restore of a pruned chain without a checkpoint verifier: want ErrInvalidBackup, got %v", err)
	}
	deny := WithCheckpointVerifier(ctx, func(AuditCheckpoint) error { return errors.New("bad signature") })
	if err := s.Restore(deny, bytes.NewReader(buf.Bytes())); !errors.Is(err, ErrInvalidBackup) {
		t.Fatalf("restore with a rejected checkpoint: want ErrInvalidBackup, got %v", err)
	}
	var seen AuditCheckpoint
	allow := WithCheckpointVerifier(ctx, func(c AuditCheckpoint) error { seen = c; return nil })
	if err := s.Restore(allow, bytes.NewReader(buf.Bytes())); err != nil {
		t.Fatalf("restore with a verified checkpoint: %v", err)
	}
	if seen.Seq != cp2.Seq {
		t.Fatalf("verifier saw %+v", seen)
	}
	if c, _ := s.AuditCheckpoint(ctx); c.Seq != cp2.Seq {
		t.Fatalf("restore lost the checkpoint: %+v", c)
	}
	if nx2, err := s.AppendAudit(ctx, domain.AuditEvent{ProjectID: "lc", Actor: "u", Action: "after-restore"}); err != nil || nx2.PrevHash != nx.Hash {
		t.Fatalf("append after restore: %+v %v", nx2, err)
	}
}

func deleteCascadeContract(t *testing.T, s Store) {
	ctx := context.Background()
	job := func(id, project string) map[string]any {
		return map[string]any{"id": id, "project_id": project, "kind": "reconcile", "state": "SUCCEEDED", "input": map[string]string{"secret": "input of " + project}}
	}
	for _, j := range [][2]string{{"jc-1", "pc-a"}, {"jc-2", "pc-a"}, {"jc-3", "pc-b"}} {
		if err := s.Create(ctx, KJob, GlobalProject, j[0], job(j[0], j[1])); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.Put(ctx, KProject, "pc-a", "pc-a", map[string]string{"id": "pc-a"}); err != nil {
		t.Fatal(err)
	}
	for _, c := range [][3]string{{"pc-a|reconcile|alice", "k1", "jc-1"}, {"pc-a|ingest|bob", "k2", "jc-2"}, {"pc-b|reconcile|alice", "k1", "jc-3"}, {"pc-a2|reconcile|alice", "k1", "jx"}} {
		if j, err := s.ClaimIdempotency(ctx, c[0], c[1], "h", c[2]); err != nil || j != c[2] {
			t.Fatalf("claim %v: %q %v", c, j, err)
		}
	}
	if err := s.DeleteProject(ctx, "pc-a"); err != nil {
		t.Fatal(err)
	}
	var x map[string]any
	for _, id := range []string{"jc-1", "jc-2"} {
		if err := s.Get(ctx, KJob, GlobalProject, id, &x); !errors.Is(err, ErrNotFound) {
			t.Fatalf("job %s of the deleted project survived: %v", id, err)
		}
	}
	if err := s.Get(ctx, KJob, GlobalProject, "jc-3", &x); err != nil {
		t.Fatalf("job of another project deleted: %v", err)
	}
	if j, _ := s.ClaimIdempotency(ctx, "pc-a|reconcile|alice", "k1", "h", "new"); j != "new" {
		t.Fatalf("idempotency record of the deleted project survived (returned %q)", j)
	}
	for _, c := range [][3]string{{"pc-b|reconcile|alice", "k1", "jc-3"}, {"pc-a2|reconcile|alice", "k1", "jx"}} {
		if j, _ := s.ClaimIdempotency(ctx, c[0], c[1], "h", "other"); j != c[2] {
			t.Fatalf("idempotency record %v of another project removed (got %q)", c, j)
		}
	}
	// Job retention removes the records that point at purged jobs.
	if n, err := s.DeleteIdempotency(ctx, []string{"jc-3"}); err != nil || n != 1 {
		t.Fatalf("delete idempotency: %d %v", n, err)
	}
	if j, _ := s.ClaimIdempotency(ctx, "pc-b|reconcile|alice", "k1", "h", "fresh"); j != "fresh" {
		t.Fatalf("purged job's idempotency key must start a new job, got %q", j)
	}
}

func outboxContract(t *testing.T, s Store) {
	ctx := context.Background()
	type job struct {
		ID        string `json:"id"`
		ProjectID string `json:"project_id"`
		Kind      string `json:"kind"`
		State     string `json:"state"`
		Attempts  int    `json:"attempts"`
		Note      string `json:"note"`
	}
	consumer := fmt.Sprintf("test-%d", time.Now().UnixNano())
	// Skip events of earlier sub-tests: start from the current head.
	for {
		old, _ := s.ReadOutbox(ctx, consumer, 1000)
		if len(old) == 0 {
			break
		}
		_ = s.AckOutbox(ctx, consumer, old[len(old)-1].ID)
	}
	if err := s.Create(ctx, KJob, GlobalProject, "ob-1", job{ID: "ob-1", ProjectID: "po", Kind: "reconcile", State: "QUEUED"}); err != nil {
		t.Fatal(err)
	}
	var j job
	if err := s.Update(ctx, KJob, GlobalProject, "ob-1", &j, func() error { j.State, j.Attempts = "RUNNING", 1; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Update(ctx, KJob, GlobalProject, "ob-1", &j, func() error { j.Note = "heartbeat"; return nil }); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, KSchedule, "po", "s1", map[string]string{"id": "s1"}); err != nil {
		t.Fatal(err)
	}
	evs, err := s.ReadOutbox(ctx, consumer, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 || evs[0].Topic != TopicJobState || evs[0].Key != "ob-1" || evs[1].ID <= evs[0].ID || evs[0].ProjectID != "po" {
		t.Fatalf("outbox must hold one event per job state transition: %+v", evs)
	}
	var p struct {
		State         string `json:"state"`
		PreviousState string `json:"previous_state"`
	}
	_ = json.Unmarshal(evs[1].Payload, &p)
	if p.State != "RUNNING" || p.PreviousState != "QUEUED" {
		t.Fatalf("payload: %s", evs[1].Payload)
	}
	// At-least-once: unacknowledged events are delivered again; a dedup consumer applies once.
	again, _ := s.ReadOutbox(ctx, consumer, 100)
	if len(again) != 2 || again[0].ID != evs[0].ID {
		t.Fatalf("unacknowledged events must be redelivered: %+v", again)
	}
	applied := map[int64]int{}
	apply := func(list []OutboxEvent) {
		for _, ev := range list {
			if _, dup := applied[ev.ID]; !dup {
				applied[ev.ID]++
			}
		}
	}
	apply(evs)
	apply(again)
	if len(applied) != 2 {
		t.Fatalf("dedup by id: %v", applied)
	}
	if err := s.AckOutbox(ctx, consumer, evs[0].ID); err != nil {
		t.Fatal(err)
	}
	if rest, _ := s.ReadOutbox(ctx, consumer, 100); len(rest) != 1 || rest[0].ID != evs[1].ID {
		t.Fatalf("after ack: %+v", rest)
	}
	_ = s.AckOutbox(ctx, consumer, evs[1].ID)
	_ = s.AckOutbox(ctx, consumer, evs[0].ID) // positions never move back
	if rest, _ := s.ReadOutbox(ctx, consumer, 100); len(rest) != 0 {
		t.Fatalf("position moved back: %+v", rest)
	}
	// Pruning keeps events another consumer has not acknowledged.
	other := consumer + "-b"
	_ = s.AckOutbox(ctx, other, evs[0].ID)
	if _, err := s.PruneOutbox(ctx, time.Now().Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	if rest, _ := s.ReadOutbox(ctx, other, 100); len(rest) != 1 || rest[0].ID != evs[1].ID {
		t.Fatalf("prune removed an event a consumer still needs: %+v", rest)
	}
}

func crosswalkContract(t *testing.T, s Store) {
	ctx := context.Background()
	rev := func(id string, entries ...map[string]string) error {
		return s.Create(ctx, KCrosswalk, "px", id, map[string]any{"id": id, "project_id": "px", "revision": 1, "entries": entries})
	}
	e := func(ext, logical, status, from, to string) map[string]string {
		return map[string]string{"source": "erp", "namespace": "orders", "externalId": ext, "logicalId": logical, "status": status, "validFrom": from, "validTo": to}
	}
	if err := rev("xw-bad", e("10482", "order:A", "approved", "", ""), e("10482", "order:B", "approved", "", "")); !errors.Is(err, ErrConflict) {
		t.Fatalf("two approved logical ids for one active key: want conflict, got %v", err)
	}
	if err := rev("xw-overlap", e("1", "order:A", "approved", "2026-01-01", "2026-06-01"), e("1", "order:B", "approved", "2026-05-01T00:00:00Z", "")); !errors.Is(err, ErrConflict) {
		t.Fatalf("overlapping validity: want conflict, got %v", err)
	}
	ok := []map[string]string{
		e("1", "order:A", "approved", "2026-01-01", "2026-06-01"), // split over time: separate versions
		e("1", "order:B", "approved", "2026-06-01T00:00:00Z", ""),
		e("2", "order:C", "approved", "", ""), e("2", "order:D", "candidate", "", ""), // candidates are not constrained
		e("3", "order:E", "approved", "", ""), e("3", "order_line:E|1", "approved", "", ""), // other entity type
		e("4", "order:F", "approved", "not-a-date", ""), e("4", "order:G", "approved", "", ""), // never applied by the engine
	}
	if err := rev("xw-ok", ok...); err != nil {
		t.Fatalf("valid crosswalk revision refused: %v", err)
	}
}

func TestPGStoreLifecycle(t *testing.T) {
	dsn := os.Getenv("SF_TEST_PG_DSN")
	if dsn == "" {
		t.Skip("SF_TEST_PG_DSN not set (run `just go-test-pg`)")
	}
	s, err := NewPGStore(context.Background(), dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_ = s.Restore(context.Background(), bytes.NewBufferString(`{"version":1}`))
	lifecycleSuite(t, s)
}
