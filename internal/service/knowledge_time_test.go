package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Knowledge-time completeness (specs/013-knowledge-time-completeness, ADR-0004).

const wms8 = `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`

func at(d time.Duration) func() time.Time { return func() time.Time { return fixed.Add(d) } }

func rfc(d time.Duration) string { return fixed.Add(d).Format(time.RFC3339) }

// reconcileKnown runs a reconciliation with an explicit knowledge time.
func (w *world) reconcileKnown(t *testing.T, cutoff, knownAt string) map[string]string {
	t.Helper()
	job := m(w.svc.StartReconciliation(w.alice, w.project, service.ReconcileRequest{RuleSetID: w.rules, Cutoff: cutoff, KnownAt: knownAt}, ""))
	if job.State != domain.JobSucceeded {
		t.Fatalf("reconcile job: %s %s", job.State, job.Error)
	}
	var res struct {
		ID         string         `json:"reconciliation_id"`
		ByCategory map[string]int `json:"by_category"`
	}
	if err := json.Unmarshal(job.Result, &res); err != nil {
		t.Fatal(err)
	}
	fs, _ := must2(w.svc.ListFindings(w.alice, w.project, service.FindingFilter{ReconciliationID: res.ID, IncludeSuperseded: true, Limit: 1000}))
	out := map[string]string{}
	for _, f := range fs {
		out[f.LogicalID] = f.Category
	}
	w.lastCounts = res.ByCategory
	return out
}

// A snapshot is complete only as of its read. The
// warehouse export was read at 11:00; the ERP row changed at 11:30 and was read at 12:00. At a
// 13:00 cutoff the warehouse state after 11:00 is unknown, so the mismatch stays pending (never
// CONFIRMED); a later read of the (unchanged) export makes it definitive.
func TestStaleSnapshotNeverConfirms(t *testing.T) {
	w := setup(t, s1ERP, wms8)
	w.ingest(t, w.wms) // 11:00
	put(t, w.dir, "erp_order_lines.csv", "order_no,line,qty,status,updated_at\n10482,1,10,APPROVED,2026-12-19T11:30:00Z\n10483,1,5,APPROVED,2026-12-19T10:00:00Z\n")
	w.svc.Now = at(time.Hour) // 12:00
	w.ingest(t, w.erp)
	w.svc.Now = at(2 * time.Hour) // 13:00
	got := w.reconcile(t, rfc(2*time.Hour))
	if got["order_line:10482|1"] == "CONFIRMED_MISMATCH" || w.lastCounts["CONFIRMED_MISMATCH"] != 0 {
		t.Fatalf("a mismatch against a snapshot older than the change was confirmed: %v %v", got, w.lastCounts)
	}
	if got["order_line:10482|1"] != "PENDING_WINDOW" {
		t.Fatalf("10482 = %q, want PENDING_WINDOW (comparable cutoff = warehouse read at 11:00)", got["order_line:10482|1"])
	}
	// The warehouse export is read again at 13:30: complete as of 13:30, which covers 13:00.
	w.svc.Now = at(150 * time.Minute)
	w.ingest(t, w.wms)
	if got = w.reconcile(t, rfc(2*time.Hour)); got["order_line:10482|1"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("after a read covering the cutoff: %v %v", got, w.lastCounts)
	}
}

// A historical re-run with known_at uses only what was known then: events observed later
// (here a correction with an event time before the cutoff) and completeness learned later
// are not used, so the original result is reproduced; the default (now) uses everything.
func TestKnownAtReproducesWhatWasKnown(t *testing.T) {
	w := setup(t, s1ERP, wms8)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	before := w.reconcile(t, "2026-12-19T10:30:00Z")
	if before["order_line:10482|1"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("baseline: %v", before)
	}
	// 12:00: a corrected export (reserved 10, event time 10:20, before the cutoff) arrives.
	put(t, w.dir, "wms_reservations.jsonl", `{"event_id":"W-3","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:20:00Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`)
	w.svc.Now = at(time.Hour)
	w.ingest(t, w.wms)
	w.svc.Now = at(90 * time.Minute)
	if got := w.reconcile(t, "2026-12-19T10:30:00Z"); got["order_line:10482|1"] == "CONFIRMED_MISMATCH" {
		t.Fatalf("with everything known the correction applies: %v", got)
	}
	got := w.reconcileKnown(t, "2026-12-19T10:30:00Z", rfc(30*time.Minute))
	if got["order_line:10482|1"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("known_at 11:30 must reproduce the original result, got %v %v", got, w.lastCounts)
	}
	for _, rec := range m(w.svc.ListReconciliations(w.alice, w.project)) {
		if rec.KnownAt == "" {
			t.Fatalf("the knowledge time is not pinned on the reconciliation: %+v", rec)
		}
	}
	// Before anything was read nothing is known: never a definitive result.
	got = w.reconcileKnown(t, "2026-12-19T10:30:00Z", rfc(-time.Hour))
	if w.lastCounts["CONFIRMED_MISMATCH"] != 0 || got["order_line:10482|1"] == "MATCHED" {
		t.Fatalf("known_at before any read: %v %v", got, w.lastCounts)
	}
	if _, err := w.svc.StartReconciliation(w.alice, w.project, service.ReconcileRequest{RuleSetID: w.rules, KnownAt: rfc(24 * time.Hour)}, ""); code(err) != service.CodeInvalidInput {
		t.Fatalf("known_at in the future: %v", err)
	}
}

// Gaps are evaluated as known at the knowledge time: a gap detected after it does not apply,
// a gap detected before it does.
func TestGapHistoryAsOfKnowledgeTime(t *testing.T) {
	w := setup(t, s1ERP, wms8)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	g := domain.Gap{ID: "gap_late", SourceID: w.wms.ID, Source: "warehouse", Partition: "p0", From: "3", To: "5", Kind: service.GapOffsetDiscontinuity,
		Reason: "offset discontinuity", DetectedAt: fixed.Add(30 * time.Minute)}
	if err := w.svc.Store.Create(context.Background(), storage.KGap, w.project, g.ID, g); err != nil {
		t.Fatal(err)
	}
	w.svc.Now = at(time.Hour)
	if got := w.reconcileKnown(t, "2026-12-19T10:30:00Z", rfc(15*time.Minute)); got["order_line:10482|1"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("a gap detected after known_at applied: %v", got)
	}
	if got := w.reconcile(t, "2026-12-19T10:30:00Z"); got["order_line:10482|1"] != "SOURCE_GAP" {
		t.Fatalf("a known gap must make the result SOURCE_GAP: %v", got)
	}
}

// A data-loss gap is never closed by a note. Without a later
// full read ResolveGap is a CONFLICT; an accepted-loss attestation needs evidence and a second
// approver, and cutoffs inside its interval never yield a confirmed result.
func TestGapAttestationNeedsEvidenceAndSecondApprover(t *testing.T) {
	w := setup(t, s1ERP, wms8)
	if err := w.svc.AddMember(w.alice, w.project, "carol", domain.RoleAdmin); err != nil {
		t.Fatal(err)
	}
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	g := domain.Gap{ID: "gap_loss", SourceID: w.wms.ID, Source: "warehouse", Partition: "p0", From: "3", To: "5", Kind: service.GapOffsetDiscontinuity,
		Reason: "offset discontinuity", DetectedAt: fixed}
	if err := w.svc.Store.Create(context.Background(), storage.KGap, w.project, g.ID, g); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.ResolveGap(w.alice, w.project, g.ID, "looked fine"); code(err) != service.CodeConflict {
		t.Fatalf("a data-loss gap resolved by a note: %v", err)
	}
	if _, err := w.svc.AttestGap(w.alice, w.project, g.ID, service.GapAttestRequest{LossFrom: "2026-12-19T10:00:00Z"}); code(err) != service.CodeInvalidInput {
		t.Fatalf("attestation without evidence: %v", err)
	}
	m(w.svc.AttestGap(w.alice, w.project, g.ID, service.GapAttestRequest{Evidence: "broker log: offsets 3-4 were test messages of 10:00-10:10",
		LossFrom: "2026-12-19T10:00:00Z", LossTo: "2026-12-19T10:10:00Z"}))
	if got := w.reconcile(t, "2026-12-19T10:30:00Z"); got["order_line:10482|1"] != "SOURCE_GAP" {
		t.Fatalf("a pending attestation must change nothing: %v", got)
	}
	if _, err := w.svc.ApproveGapAttestation(w.alice, w.project, g.ID, "self"); code(err) != service.CodeApprovalRequired {
		t.Fatalf("self-approval of an attestation: %v", err)
	}
	m(w.svc.ApproveGapAttestation(as("carol"), w.project, g.ID, "evidence checked"))
	// Inside the accepted-loss interval: still not decidable. Outside: decidable again.
	if got := w.reconcile(t, "2026-12-19T10:05:00Z"); w.lastCounts["CONFIRMED_MISMATCH"] != 0 || got["order_line:10482|1"] != "SOURCE_GAP" {
		t.Fatalf("cutoff inside the accepted loss: %v %v", got, w.lastCounts)
	}
	if got := w.reconcile(t, "2026-12-19T10:30:00Z"); got["order_line:10482|1"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("cutoff after the accepted loss: %v", got)
	}
	audit := m(w.svc.Audit(w.alice, w.project, 0, 1000))
	var actions []string
	for _, a := range audit {
		actions = append(actions, a.Action)
	}
	if !strings.Contains(strings.Join(actions, ","), "gap.attest.request") || !strings.Contains(strings.Join(actions, ","), "gap.attest.approve") {
		t.Fatalf("attestation not audited: %v", actions)
	}
}

// A gap is closed by a later full read of the source with that read's start as boundary:
// cutoffs from the boundary on are covered again, earlier cutoffs keep the gap.
func TestGapClosedByFullReadWithBoundary(t *testing.T) {
	w := setup(t, s1ERP, wms8)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	g := domain.Gap{ID: "gap_page", SourceID: w.wms.ID, Source: "warehouse", Partition: "set:x", Kind: service.GapUnreadablePage, Reason: "page unreadable", DetectedAt: fixed.Add(10 * time.Minute)}
	if err := w.svc.Store.Create(context.Background(), storage.KGap, w.project, g.ID, g); err != nil {
		t.Fatal(err)
	}
	// A new export (read in full from its start) at 12:00.
	put(t, w.dir, "wms_reservations.jsonl", wms8+`{"event_id":"W-9","external_order_id":"10490","line_no":"1","reserved_qty":"1","ts":"2026-12-19T11:50:00Z"}
`)
	w.svc.Now = at(time.Hour)
	w.ingest(t, w.wms)
	var got domain.Gap
	for _, x := range m(w.svc.ListGaps(w.alice, w.project, w.wms.ID)) {
		if x.ID == g.ID {
			got = x
		}
	}
	if got.ClosedByBatch == "" || got.ClosedBoundary != fixed.Add(time.Hour).UTC().Format(time.RFC3339Nano) || !got.Resolved {
		t.Fatalf("gap not closed by the full read: %+v", got)
	}
	w.svc.Now = at(3 * time.Hour)
	if c := w.reconcile(t, rfc(2*time.Hour)); c["order_line:10482|1"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("cutoff after the closing read: %v", c)
	}
	if c := w.reconcile(t, rfc(30*time.Minute)); c["order_line:10482|1"] != "SOURCE_GAP" {
		t.Fatalf("cutoff before the closing read must keep the gap: %v", c)
	}
}

// Quarantine gaps are scoped per (source, entity type): a gap of an entity type the rule
// does not read from the source leaves it decidable; one of the type it reads does not.
func TestQuarantineGapScopedToEntityType(t *testing.T) {
	w := setup(t, s1ERP, wms8+`{"event_id":"W-3","external_order_id":"10484","line_no":"1","reserved_qty":"1","ts":"2026-12-19T10:00:05Z","undeclared":"x"}
`)
	w.ingest(t, w.erp)
	r := w.ingest(t, w.wms)
	if len(r.Gaps) != 1 || r.Gaps[0].EntityType != "reservation" || r.Gaps[0].Kind != service.GapQuarantine {
		t.Fatalf("quarantine gap must carry the entity type of the record: %+v", r.Gaps)
	}
	if got := w.reconcile(t, "2026-12-19T10:30:00Z"); got["order_line:10482|1"] != "SOURCE_GAP" {
		t.Fatalf("a quarantined reservation blocks rules reading reservations: %v", got)
	}
	// The same quarantine on another entity type of the source does not block the rule.
	var gp domain.Gap
	if err := w.svc.Store.Update(context.Background(), storage.KGap, w.project, r.Gaps[0].ID, &gp, func() error { gp.EntityType = "shipment"; return nil }); err != nil {
		t.Fatal(err)
	}
	if got := w.reconcile(t, "2026-12-19T10:30:00Z"); got["order_line:10482|1"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("a gap of an entity type the rule does not read: %v", got)
	}
}

// A source whose latest read failed for an infrastructure
// reason yields INFRA_ERROR, not SOURCE_GAP; a data failure (missing file) stays unknown.
func TestInfraFailureYieldsInfraError(t *testing.T) {
	w := setup(t, s1ERP, wms8)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	st := domain.CompletenessState{ID: "cs_infra", SourceID: w.wms.ID, Source: "warehouse", RecordedAt: fixed.Add(time.Minute), ReadStart: fixed.Add(time.Minute), Completeness: "infra_error", ErrorCode: "network"}
	if err := w.svc.Store.Create(context.Background(), storage.KCompletenessState, w.project, st.ID, st); err != nil {
		t.Fatal(err)
	}
	w.svc.Now = at(time.Hour)
	if got := w.reconcile(t, "2026-12-19T10:30:00Z"); got["order_line:10482|1"] != "INFRA_ERROR" || w.lastCounts["SOURCE_GAP"] != 0 {
		t.Fatalf("failed read (network) must be INFRA_ERROR: %v %v", got, w.lastCounts)
	}
	// An unreachable HTTP source records the classification and an infra_error history entry.
	srv := httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, _ *http.Request) { rw.WriteHeader(503) }))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	w.svc.Env.AllowHosts = []string{u.Host}
	w.svc.Env.HTTP = srv.Client()
	api := m(w.svc.CreateSource(w.alice, w.project, domain.SourceSpec{SourceID: "api", Adapter: "odata-v4", Location: srv.URL, SchemaVersion: "v1",
		Scope: domain.SourceScope{EntityType: "order", EntitySets: []string{"Orders"}}, Keys: map[string][]string{"order": {"Ref_Key"}}, Fields: map[string]domain.FieldDef{"Ref_Key": {Type: "id"}}}))
	m(w.svc.ApproveSource(w.alice, w.project, api.ID))
	if _, err := w.svc.Ingest(w.alice, w.project, api.ID, 0); err == nil {
		t.Fatal("expected the read to fail")
	}
	if got := w.source(t, api); got.LastErrorCode != "network" || got.Completeness != "unknown" {
		t.Fatalf("unreachable source: code=%q completeness=%q", got.LastErrorCode, got.Completeness)
	}
}

// setupWith is setup with another warehouse source spec and extra import files.
func setupWith(t *testing.T, erp string, wms domain.SourceSpec, files map[string]string) *world {
	t.Helper()
	w := setup(t, erp, "")
	for name, body := range files {
		put(t, w.dir, name, body)
	}
	var src domain.Source
	if err := w.svc.Store.Update(context.Background(), storage.KSource, w.project, w.wms.ID, &src, func() error { src.Spec = wms; return nil }); err != nil {
		t.Fatal(err)
	}
	w.wms = src
	return w
}

// failingStore fails Create for one kind: gap and quarantine writes must fail the read before
// its checkpoints move.
type failingStore struct {
	storage.Store
	kind string
}

func (f *failingStore) Create(ctx context.Context, kind, project, id string, v any) error {
	if kind == f.kind {
		return errors.New("disk full")
	}
	return f.Store.Create(ctx, kind, project, id, v)
}

// A gap that cannot be recorded fails the read and leaves the
// checkpoint where it was, so the next read finds the gap again.
func TestGapWriteFailureStopsReadBeforeCheckpoint(t *testing.T) {
	dir := t.TempDir()
	svc := newSvcAt(t, dir)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "gapfail"}))
	put(t, dir, "events.jsonl", `{"topic":"wms","partition":0,"offset":0,"value":{"event_id":"E0","external_order_id":"1","line_no":"1","reserved_qty":"1"}}
{"topic":"wms","partition":0,"offset":3,"value":{"event_id":"E3","external_order_id":"2","line_no":"1","reserved_qty":"1"}}
`)
	spec := wmsSpec()
	spec.Adapter, spec.Location, spec.Completeness, spec.Time.EventTimeField = "kafka-v1", "events.jsonl", "", ""
	src := m(svc.CreateSource(alice, prj.ID, spec))
	m(svc.ApproveSource(alice, prj.ID, src.ID))
	orig := svc.Store
	svc.Store = &failingStore{Store: orig, kind: storage.KGap}
	if _, err := svc.Ingest(alice, prj.ID, src.ID, 0); err == nil {
		t.Fatal("a gap that could not be recorded must fail the read")
	}
	svc.Store = orig
	for _, cp := range m(svc.ListCheckpoints(alice, prj.ID, src.ID)) {
		if cp.Cursor != "" && cp.Cursor != "0" {
			t.Fatalf("checkpoint moved past an unrecorded gap: %+v", cp)
		}
	}
	r := m(svc.Ingest(alice, prj.ID, src.ID, 0))
	if len(r.Gaps) != 1 || r.Gaps[0].From != "1" || r.Gaps[0].To != "3" {
		t.Fatalf("the next read must find the gap again: %+v", r.Gaps)
	}
}

// SF-T-09: the same partition and offset re-read with
// different content is a ledger conflict: the record is quarantined, a gap of its entity type
// opens, and the rule reading it is SOURCE_GAP, never CONFIRMED. The re-read uses the
// operator checkpoint reset (SF-FR-38), which is idempotent and audited.
func TestCrossBatchLedgerConflictQuarantinesAndBlocksAbsence(t *testing.T) {
	line := func(off int, qty string) string {
		return fmt.Sprintf(`{"topic":"wms","partition":0,"offset":%d,"value":{"event_id":"W-%d","external_order_id":"1048%d","line_no":"1","reserved_qty":%q,"ts":"2026-12-19T10:00:05Z"}}`, off, off, 2+off, qty)
	}
	// The warehouse is a Kafka stream (fixture) with the S1 sourceId.
	spec := wmsSpec()
	spec.Adapter, spec.Location, spec.Completeness = "kafka-v1", "wms.jsonl", ""
	w := setupWith(t, s1ERP, spec, map[string]string{"wms.jsonl": line(0, "8") + "\n" + line(1, "5") + "\n"})
	if err := w.svc.AddMember(w.alice, w.project, "olga", domain.RoleOperator); err != nil {
		t.Fatal(err)
	}
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	if got := w.reconcile(t, "2026-12-19T10:30:00Z"); got["order_line:10482|1"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("baseline: %v %v", got, w.lastCounts)
	}
	// The broker now serves different content at offset 0 (10 instead of 8).
	put(t, w.dir, "wms.jsonl", line(0, "10")+"\n"+line(1, "5")+"\n")
	reset := service.CheckpointResetRequest{Partition: "wms:0", To: "start"}
	if _, err := w.svc.ResetCheckpoint(as("olga"), w.project, w.wms.ID, reset); code(err) != service.CodePolicyDenied {
		t.Fatalf("an operator without source.approve reset a checkpoint: %v", err)
	}
	w.svc.Now = at(time.Hour)
	res := m(w.svc.ResetCheckpoint(w.alice, w.project, w.wms.ID, reset))
	if !res.Changed || res.Gap != nil || res.Checkpoint.Cursor != "" {
		t.Fatalf("reset to start: %+v", res)
	}
	if again := m(w.svc.ResetCheckpoint(w.alice, w.project, w.wms.ID, reset)); again.Changed {
		t.Fatalf("reset is not idempotent: %+v", again)
	}
	r := w.ingest(t, w.wms)
	if r.Batch.Conflicts != 1 {
		t.Fatalf("conflicts = %d, want 1", r.Batch.Conflicts)
	}
	var conflictGap *domain.Gap
	for _, g := range m(w.svc.ListGaps(w.alice, w.project, w.wms.ID)) {
		if g.Kind == service.GapLedgerConflict && !g.Resolved {
			conflictGap = &g
		}
	}
	if conflictGap == nil || conflictGap.EntityType != "reservation" {
		t.Fatalf("no open ledger_conflict gap of the reservation type: %+v", m(w.svc.ListGaps(w.alice, w.project, w.wms.ID)))
	}
	found := false
	for _, q := range m(w.svc.ListQuarantine(w.alice, w.project, w.wms.ID)) {
		found = found || q.Reason == "ledger_conflict"
	}
	if !found {
		t.Fatal("conflicting record not quarantined")
	}
	w.svc.Now = at(2 * time.Hour)
	got := w.reconcile(t, "2026-12-19T10:30:00Z")
	if got["order_line:10482|1"] != "SOURCE_GAP" || w.lastCounts["CONFIRMED_MISMATCH"] != 0 {
		t.Fatalf("a ledger conflict must block a definitive result: %v %v", got, w.lastCounts)
	}
	// Moving forward past unread offsets opens a checkpoint_skip gap; the reset is audited.
	skip := m(w.svc.ResetCheckpoint(w.alice, w.project, w.wms.ID, service.CheckpointResetRequest{Partition: "wms:0", To: "cursor", Cursor: "9"}))
	if skip.Gap == nil || skip.Gap.Kind != service.GapCheckpointSkip || skip.Gap.From != "2" || skip.Gap.To != "9" {
		t.Fatalf("forward skip: %+v", skip)
	}
	resets := 0
	for _, a := range m(w.svc.Audit(w.alice, w.project, 0, 1000)) {
		if a.Action == "source.checkpoint.reset" {
			resets++
		}
	}
	if resets != 2 {
		t.Fatalf("checkpoint resets audited %d times, want 2", resets)
	}
}

// While a CDC snapshot is being emitted, rows
// not yet emitted are unknown: the source is partial until the snapshot's last record.
func TestDebeziumSnapshotInProgressIsPartial(t *testing.T) {
	dir := t.TempDir()
	svc := newSvcAt(t, dir)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "cdc"}))
	spec := domain.SourceSpec{SourceID: "erp-cdc", Adapter: "debezium-postgres-v1", Location: "cdc.jsonl", SchemaVersion: "v1",
		Scope: domain.SourceScope{EntityType: "order"}, Keys: map[string][]string{"order": {"id"}}, Fields: map[string]domain.FieldDef{"id": {Type: "id"}, "status": {Type: "string"}}}
	src := m(svc.CreateSource(alice, prj.ID, spec))
	m(svc.ApproveSource(alice, prj.ID, src.ID))
	rec := func(off int, id, snap string) string {
		return fmt.Sprintf(`{"topic":"erp.orders","partition":0,"offset":%d,"value":{"payload":{"op":"r","after":{"id":%q,"status":"NEW"},"source":{"snapshot":%q,"lsn":%d}}}}`, off, id, snap, 10+off)
	}
	put(t, dir, "cdc.jsonl", rec(0, "O-1", "true")+"\n")
	r := m(svc.Ingest(alice, prj.ID, src.ID, 0))
	if r.Completeness != "snapshot-in-progress" || m(svc.GetSource(alice, prj.ID, src.ID)).Completeness != "snapshot-in-progress" {
		t.Fatalf("snapshot in progress: batch %q", r.Completeness)
	}
	cm := m(svc.CoverageForTest(alice, prj.ID, []string{"erp-cdc"}, "2026-12-19T11:00:00Z"))
	if st := cm["erp-cdc"].(map[string]any)["status"]; st != "partial" {
		t.Fatalf("completeness during the snapshot = %v, want partial", st)
	}
	put(t, dir, "cdc.jsonl", rec(0, "O-1", "true")+"\n"+rec(1, "O-2", "last")+"\n")
	svc.Now = at(time.Minute)
	if r = m(svc.Ingest(alice, prj.ID, src.ID, 0)); r.Completeness != "offset-watermark" {
		t.Fatalf("after the snapshot's last record: %q", r.Completeness)
	}
	cm = m(svc.CoverageForTest(alice, prj.ID, []string{"erp-cdc"}, "2026-12-19T11:00:00Z"))
	if c := cm["erp-cdc"].(map[string]any); c["status"] != "watermark" || c["watermark"] != fixed.Add(time.Minute).UTC().Format(time.RFC3339Nano) {
		t.Fatalf("completeness after the snapshot: %v (watermark = start of the caught-up read)", c)
	}
}

// A collection page that failed in one read is
// re-read by the next ingest, and that full read closes the gap with its boundary.
func TestHTTPFailedPageReReadClosesGap(t *testing.T) {
	fail := true
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(rw http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("$skiptoken") == "2" {
			if fail {
				rw.WriteHeader(503)
				return
			}
			fmt.Fprint(rw, `{"value":[{"Ref_Key":"3"}]}`)
			return
		}
		fmt.Fprintf(rw, `{"value":[{"Ref_Key":"1"},{"Ref_Key":"2"}],"@odata.nextLink":"%s/Orders?$skiptoken=2"}`, srv.URL)
	}))
	defer srv.Close()
	svc := newSvc(t)
	u, _ := url.Parse(srv.URL)
	svc.Env.AllowHosts, svc.Env.HTTP = []string{u.Host}, srv.Client()
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "odata"}))
	src := m(svc.CreateSource(alice, prj.ID, domain.SourceSpec{SourceID: "onec", Adapter: "odata-v4", Location: srv.URL, SchemaVersion: "v1", Completeness: "declared-complete",
		Scope: domain.SourceScope{EntityType: "order", EntitySets: []string{"Orders"}}, Keys: map[string][]string{"order": {"Ref_Key"}}, Fields: map[string]domain.FieldDef{"Ref_Key": {Type: "id"}}}))
	m(svc.ApproveSource(alice, prj.ID, src.ID))
	r := m(svc.Ingest(alice, prj.ID, src.ID, 0))
	if len(r.Gaps) != 1 || r.Gaps[0].Kind != service.GapUnreadablePage {
		t.Fatalf("first read: %+v quarantine %+v", r.Gaps, m(svc.ListQuarantine(alice, prj.ID, src.ID)))
	}
	fail = false
	svc.Now = at(time.Hour)
	r = m(svc.Ingest(alice, prj.ID, src.ID, 0))
	if len(r.Gaps) != 0 || !r.Batch.FullRead || r.Completeness != "declared-complete" {
		t.Fatalf("second read: gaps=%v full=%v completeness=%q", r.Gaps, r.Batch.FullRead, r.Completeness)
	}
	for _, g := range m(svc.ListGaps(alice, prj.ID, src.ID)) {
		if g.ClosedByBatch != r.Batch.ID {
			t.Fatalf("gap not closed by the re-read: %+v", g)
		}
	}
}

// Retention horizons are kept per entity type: a cutoff before the horizon of an entity type
// is a gap only for rules that read that type of the source. A horizon recorded by an older
// purge (no per-type map) still covers the whole source.
func TestRetentionHorizonScopedToEntityType(t *testing.T) {
	w := setup(t, s1ERP, wms8)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	w.svc.Now = at(10 * 24 * time.Hour)
	put(t, w.dir, "wms_reservations.jsonl", `{"event_id":"W-3","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-29T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`)
	w.ingest(t, w.wms)
	w.svc.Now = at(31 * 24 * time.Hour)
	if n := w.svc.PurgeExpired(as("system"))["events"]; n != 1 {
		t.Fatalf("purge removed %d events, want the superseded W-1", n)
	}
	src := w.source(t, w.wms)
	if src.HistoryPurgedUntilByEntityType["reservation"] != "2026-12-29T10:00:05Z" || len(src.HistoryPurgedUntilByEntityType) != 1 {
		t.Fatalf("per-entity-type horizon: %v", src.HistoryPurgedUntilByEntityType)
	}
	if got := w.reconcile(t, rfc(5*24*time.Hour)); got["order_line:10482|1"] != "SOURCE_GAP" {
		t.Fatalf("a cutoff before the reservation horizon must be a gap for rules reading reservations: %v", got)
	}

	// Scoping, on intact data: at 10:30 the reservation 10482 mismatches (8 vs 10).
	v := setup(t, s1ERP, wms8)
	v.ingest(t, v.erp)
	v.ingest(t, v.wms)
	const cutoff = "2026-12-19T10:30:00Z"
	if got := v.reconcile(t, cutoff); got["order_line:10482|1"] != "CONFIRMED_MISMATCH" {
		t.Fatalf("baseline: %v", got)
	}
	setHorizons := func(legacy string, byType map[string]string) {
		var cur domain.Source
		if err := v.svc.Store.Update(context.Background(), storage.KSource, v.project, v.wms.ID, &cur, func() error {
			cur.HistoryPurgedUntil, cur.HistoryPurgedUntilByEntityType = legacy, byType
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	const later = "2026-12-20T00:00:00Z"
	for _, c := range []struct {
		name   string
		legacy string
		byType map[string]string
		want   string
	}{
		{"horizon of the entity type the rule reads", later, map[string]string{"reservation": later}, "SOURCE_GAP"},
		{"horizon of another entity type of the source", later, map[string]string{"shipment": later}, "CONFIRMED_MISMATCH"},
		{"horizon of events without an entity type", later, map[string]string{"": later}, "SOURCE_GAP"},
		{"source-level horizon of an older purge", later, nil, "SOURCE_GAP"},
		{"horizon before the cutoff", "2026-12-19T00:00:00Z", map[string]string{"reservation": "2026-12-19T00:00:00Z"}, "CONFIRMED_MISMATCH"},
	} {
		setHorizons(c.legacy, c.byType)
		if got := v.reconcile(t, cutoff); got["order_line:10482|1"] != c.want {
			t.Errorf("%s: got %v, want %s", c.name, got, c.want)
		}
	}
}

// Consecutive failed reads are counted on the source (the connector daemon backs off polling
// on them); a successful read resets the count.
func TestFailedReadsCountedAndResetOnSuccess(t *testing.T) {
	w := setup(t, s1ERP, wms8)
	w.ingest(t, w.wms)
	if err := os.Remove(filepath.Join(w.dir, "wms_reservations.jsonl")); err != nil {
		t.Fatal(err)
	}
	for i := 1; i <= 2; i++ {
		w.svc.Now = at(time.Duration(i) * time.Hour)
		if _, err := w.svc.Ingest(w.alice, w.project, w.wms.ID, 0); err == nil {
			t.Fatal("reading a missing file must fail")
		}
		src := w.source(t, w.wms)
		if src.ConsecutiveFailures != i || src.LastFailedAt == nil || !src.LastFailedAt.Equal(fixed.Add(time.Duration(i)*time.Hour)) {
			t.Fatalf("after failure %d: failures=%d last_failed_at=%v", i, src.ConsecutiveFailures, src.LastFailedAt)
		}
	}
	put(t, w.dir, "wms_reservations.jsonl", wms8)
	w.svc.Now = at(3 * time.Hour)
	w.ingest(t, w.wms)
	if src := w.source(t, w.wms); src.ConsecutiveFailures != 0 || src.LastFailedAt != nil {
		t.Fatalf("a successful read must reset the failure count: %d %v", src.ConsecutiveFailures, src.LastFailedAt)
	}
}
