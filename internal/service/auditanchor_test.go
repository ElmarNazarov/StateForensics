package service_test

import (
	"bufio"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// testKeyPair returns a synthetic Ed25519 seed and its public key (base64).
func testKeyPair(t *testing.T) (seed, pub string) {
	t.Helper()
	pk, sk, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return base64.StdEncoding.EncodeToString(sk.Seed()), base64.StdEncoding.EncodeToString(pk)
}

// svcWithKey builds a service on st that signs with seed (and trusts the extra public keys).
func svcWithKey(t *testing.T, st storage.Store, dataDir, seed string, trusted ...string) *service.Service {
	t.Helper()
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
	svc := service.New(st, cas.FS{Root: filepath.Join(dataDir, "cas")}, engine.New(), service.Config{DataDir: dataDir, SigningKey: seed, TrustedAuditKeys: trusted})
	svc.Now = func() time.Time { return fixed }
	return svc
}

func auditSome(t *testing.T, svc *service.Service, n int) {
	t.Helper()
	for i := 0; i < n; i++ {
		appendAudit(t, svc, storage.GlobalProject, "test.anchor", svc.Now())
	}
}

// rewriteChain edits the event at index i of the chain and recomputes every hash from there:
// what anyone with write access to the audit table or file can do without a key.
func rewriteChain(chain []domain.AuditEvent, i int) []domain.AuditEvent {
	out := append([]domain.AuditEvent(nil), chain...)
	out[i].Actor, out[i].Action = "mallory", "forged.history"
	out[i].Detail = json.RawMessage(`{"note":"synthetic forged entry"}`)
	for j := i; j < len(out); j++ {
		prev := out[j].PrevHash
		if j > 0 {
			prev = out[j-1].Hash
		}
		out[j].PrevHash = prev
		out[j].Redacted = false
		out[j].DetailDigest = storage.AuditDetailDigest(out[j].Detail)
		out[j].Hash = storage.AuditHash(prev, out[j])
	}
	return out
}

// checkAnchoredRewriteDetected: the chain head is signed into an anchor; then the stored chain
// is rewritten and re-hashed by tamper (outside the service). The rewritten chain is still a
// valid hash chain, so only the signed anchor can tell; verification reports tampered.
func checkAnchoredRewriteDetected(t *testing.T, svc *service.Service, tamper func([]domain.AuditEvent) *service.Service) {
	t.Helper()
	ctx := context.Background()
	auditSome(t, svc, 5)
	rep, err := svc.VerifyAudit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != service.AuditUnanchored || rep.OK {
		t.Fatalf("a chain without a signed anchor must say so, not pass: %+v", rep)
	}
	a, err := svc.AnchorAudit(ctx, "on_demand")
	if err != nil || a.Seq == 0 || a.Signature == "" || a.KeyID == "" || a.PublicKey == "" {
		t.Fatalf("anchor: %+v %v", a, err)
	}
	if again, _ := svc.AnchorAudit(ctx, "on_demand"); again.Seq != a.Seq || again.Signature != a.Signature {
		t.Fatalf("an unchanged head must not be anchored twice: %+v then %+v", a, again)
	}
	rep, _ = svc.VerifyAudit(ctx)
	if rep.Status != service.AuditVerified || !rep.OK || rep.AnchoredSeq != a.Seq || rep.UnanchoredEvents != 0 || rep.Anchors < 1 {
		t.Fatalf("anchored chain: %+v", rep)
	}
	auditSome(t, svc, 2)
	rep, _ = svc.VerifyAudit(ctx)
	if rep.Status != service.AuditVerified || rep.UnanchoredEvents != 2 {
		t.Fatalf("events after the anchor must be counted as unanchored: %+v", rep)
	}
	all, err := svc.Store.ListAudit(ctx, "*", 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	forged := rewriteChain(all, 1)
	if err := storage.VerifyAuditChain(forged); err != nil {
		t.Fatalf("the rewritten chain must be a valid hash chain (that is the attack): %v", err)
	}
	svc2 := tamper(forged)
	rep, err = svc2.VerifyAudit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != service.AuditTampered || rep.OK || !strings.Contains(rep.Reason, "anchor") {
		t.Fatalf("history rewritten under a signed anchor must be reported as tampered: %+v", rep)
	}
	if err := svc2.VerifyAuditTrail(ctx); err == nil {
		t.Fatal("VerifyAuditTrail must fail on rewritten history")
	}
}

// TestAuditRewriteDetectedBySignedAnchor (file store): the audit file is rewritten while the
// service is down; the restarted service detects it from the signed anchor.
func TestAuditRewriteDetectedBySignedAnchor(t *testing.T) {
	dir := t.TempDir()
	seed, _ := testKeyPair(t)
	meta := filepath.Join(dir, "meta")
	st, err := storage.NewFileStore(meta)
	if err != nil {
		t.Fatal(err)
	}
	svc := svcWithKey(t, st, dir, seed)
	checkAnchoredRewriteDetected(t, svc, func(forged []domain.AuditEvent) *service.Service {
		_ = st.Close()
		f, err := os.Create(filepath.Join(meta, "audit.jsonl"))
		if err != nil {
			t.Fatal(err)
		}
		w := bufio.NewWriter(f)
		for _, e := range forged {
			b, _ := json.Marshal(e)
			w.Write(append(b, '\n'))
		}
		if err := w.Flush(); err != nil {
			t.Fatal(err)
		}
		_ = f.Close()
		st2, err := storage.NewFileStore(meta)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st2.Close() })
		return svcWithKey(t, st2, dir, seed)
	})
}

// TestAuditKeyRotationKeepsOldAnchorsVerifiable: after the deployment key is rotated, anchors
// and retention checkpoints signed with the previous key still verify when that public key is
// listed as trusted (SF_AUDIT_TRUSTED_KEYS); without it they are reported as untrusted, not
// silently accepted.
func TestAuditKeyRotationKeepsOldAnchorsVerifiable(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	st, err := storage.NewFileStore("")
	if err != nil {
		t.Fatal(err)
	}
	seed1, pub1 := testKeyPair(t)
	seed2, _ := testKeyPair(t)
	old := svcWithKey(t, st, dir, seed1)
	old.Cfg.AuditDays = 30
	appendAudit(t, old, storage.GlobalProject, "test.expiring", fixed)
	auditSome(t, old, 3)
	old.Now = func() time.Time { return fixed.Add(40 * 24 * time.Hour) }
	appendAudit(t, old, storage.GlobalProject, "test.fresh", old.Now())
	if n := old.PurgeExpired(as("system"))["audit_pruned"]; n == 0 {
		t.Fatal("setup: the expired head must be pruned behind a checkpoint signed with the old key")
	}
	a1, err := old.AnchorAudit(ctx, "interval")
	if err != nil {
		t.Fatal(err)
	}

	rotated := svcWithKey(t, st, dir, seed2, pub1)
	rep, err := rotated.VerifyAudit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != service.AuditVerified || rep.AnchorKeyID != a1.KeyID || rep.KeyID == a1.KeyID || rep.UntrustedAnchors != 0 {
		t.Fatalf("old anchor must verify under the rotated key with the old key trusted: %+v", rep)
	}
	a2, err := rotated.AnchorAudit(ctx, "on_demand")
	if err != nil || a2.KeyID == a1.KeyID || a2.Seq != a1.Seq {
		t.Fatalf("the new key re-anchors the same head: %+v %v", a2, err)
	}

	forgetful := svcWithKey(t, st, dir, seed2)
	rep, _ = forgetful.VerifyAudit(ctx)
	if rep.UntrustedAnchors != 1 || rep.Status != service.AuditTampered || !strings.Contains(rep.Reason, "checkpoint") {
		t.Fatalf("without the old key, its checkpoint cannot be verified and its anchor is untrusted: %+v", rep)
	}
}

// TestAuditVerifyWithoutKeyIsExplicit: when the deployment key cannot be loaded, verification
// reports key_unavailable (not a silent pass) and anchoring fails with an error.
func TestAuditVerifyWithoutKeyIsExplicit(t *testing.T) {
	ctx := context.Background()
	st, _ := storage.NewFileStore("")
	svc := svcWithKey(t, st, t.TempDir(), "not-a-key")
	auditSome(t, svc, 2)
	rep, err := svc.VerifyAudit(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Status != service.AuditKeyUnavailable || rep.OK || rep.Reason == "" {
		t.Fatalf("missing key: %+v", rep)
	}
	if err := svc.VerifyAuditTrail(ctx); err == nil {
		t.Fatal("VerifyAuditTrail must not pass without the key")
	}
	if _, err := svc.AnchorAudit(ctx, "on_demand"); err == nil {
		t.Fatal("anchoring without the key must fail")
	}
}

// TestBackupAnchorsHeadAndRestoreChecksAnchors: a backup first anchors the head, so the backup
// carries a signed anchor over its whole chain; restoring a backup whose chain was rewritten
// under that anchor is refused; a good restore is anchored again after its ops.restore event.
func TestBackupAnchorsHeadAndRestoreChecksAnchors(t *testing.T) {
	ctx := context.Background()
	svc := newSvc(t)
	auditSome(t, svc, 4)
	var buf strings.Builder
	if err := svc.Backup(admin(), &buf); err != nil {
		t.Fatal(err)
	}
	var doc map[string]json.RawMessage
	if err := json.Unmarshal([]byte(buf.String()), &doc); err != nil {
		t.Fatal(err)
	}
	var anchors []storage.AuditAnchor
	var trail []domain.AuditEvent
	_ = json.Unmarshal(doc["audit_anchors"], &anchors)
	_ = json.Unmarshal(doc["audit"], &trail)
	if len(anchors) == 0 || anchors[len(anchors)-1].Seq != trail[len(trail)-1].Seq || anchors[len(anchors)-1].Reason != "backup" {
		t.Fatalf("backup must carry an anchor over its head: %s", doc["audit_anchors"])
	}
	doc["audit"], _ = json.Marshal(rewriteChain(trail, 0))
	bad, _ := json.Marshal(doc)
	if err := svc.Restore(admin(), strings.NewReader(string(bad))); code(err) != service.CodeInvalidInput {
		t.Fatalf("rewritten chain in a backup: want %s, got %v", service.CodeInvalidInput, err)
	}
	if err := svc.Restore(admin(), strings.NewReader(buf.String())); err != nil {
		t.Fatal(err)
	}
	rep, _ := svc.VerifyAudit(ctx)
	if rep.Status != service.AuditVerified || rep.UnanchoredEvents != 0 {
		t.Fatalf("after restore the ops.restore event is anchored: %+v", rep)
	}
}

// TestAuditRetentionDefaultsToNinetyDays (§17.3): with no SF_AUDIT_DAYS the deployment-wide
// audit retention is 90 days: an event 89 days old is kept, one 91 days old is pruned.
func TestAuditRetentionDefaultsToNinetyDays(t *testing.T) {
	svc := newSvc(t)
	if svc.Cfg.AuditDays != 0 || domain.DefaultRetention().AuditDays != 90 {
		t.Fatalf("defaults: cfg %d, project default %d", svc.Cfg.AuditDays, domain.DefaultRetention().AuditDays)
	}
	day0 := svc.Now()
	appendAudit(t, svc, storage.GlobalProject, "test.old", day0)
	svc.Now = func() time.Time { return day0.Add(89 * 24 * time.Hour) }
	if n := svc.PurgeExpired(as("system"))["audit_pruned"]; n != 0 {
		t.Fatalf("an 89-day-old event must be kept, pruned %d", n)
	}
	svc.Now = func() time.Time { return day0.Add(91 * 24 * time.Hour) }
	if n := svc.PurgeExpired(as("system"))["audit_pruned"]; n == 0 {
		t.Fatal("a 91-day-old event must be pruned under the 90-day default")
	}
	p := m(svc.CreateProject(as("alice"), service.CreateProject{Name: "defaults"}))
	if p.Retention.AuditDays != 90 {
		t.Fatalf("new project audit retention: %d", p.Retention.AuditDays)
	}
}
