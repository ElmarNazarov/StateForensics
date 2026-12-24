package service_test

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

const s1WMS = `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z"}
`

// runRec runs a reconciliation at cutoff and returns it.
func runRec(t *testing.T, w *world, cutoff string) domain.Reconciliation {
	t.Helper()
	job := m(w.svc.StartReconciliation(w.alice, w.project, service.ReconcileRequest{RuleSetID: w.rules, Cutoff: cutoff}, ""))
	if job.State != domain.JobSucceeded {
		t.Fatalf("reconcile job: %s %s", job.State, job.Error)
	}
	var res struct {
		ID string `json:"reconciliation_id"`
	}
	if err := json.Unmarshal(job.Result, &res); err != nil {
		t.Fatal(err)
	}
	return m(w.svc.GetReconciliation(w.alice, w.project, res.ID))
}

func recFindings(t *testing.T, w *world, recID string) []domain.FindingRecord {
	t.Helper()
	fs, _ := must2(w.svc.ListFindings(w.alice, w.project, service.FindingFilter{ReconciliationID: recID, Limit: 1000}))
	return fs
}

func byLID(fs []domain.FindingRecord, lid string) *domain.FindingRecord {
	for i := range fs {
		if fs[i].LogicalID == lid {
			return &fs[i]
		}
	}
	return nil
}

// report is the reported content of a finding list (what must never change afterwards).
func report(fs []domain.FindingRecord) []string {
	out := []string{}
	for _, f := range fs {
		out = append(out, f.ID+" "+f.Category+" "+f.Signature+" "+string(f.Finding))
	}
	return out
}

// SF-FR-18 / SF-T-17: what a reconciliation reported is immutable. A later run adds a
// revision (or an occurrence of the same revision) and never rewrites the earlier report;
// the superseded revision is retained.
func TestEarlierReconciliationReportIsImmutable(t *testing.T) {
	w := setup(t, s1ERP, s1WMS)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	r1 := runRec(t, w, "2026-12-19T10:01:00Z")
	first := recFindings(t, w, r1.ID)
	pending := byLID(first, "order_line:10482|1")
	if pending == nil || pending.Category != "PENDING_WINDOW" {
		t.Fatalf("run 1: %+v", first)
	}
	r2 := runRec(t, w, "2026-12-19T10:30:00Z")
	second := recFindings(t, w, r2.ID)
	confirmed := byLID(second, "order_line:10482|1")
	if confirmed == nil || confirmed.Category != "CONFIRMED_MISMATCH" || confirmed.Revision != 2 {
		t.Fatalf("run 2: %+v", second)
	}
	// The earlier report is unchanged; its finding is now marked superseded by run 2's.
	again := recFindings(t, w, r1.ID)
	if !reflect.DeepEqual(report(again), report(first)) {
		t.Fatalf("report of %s changed:\nbefore %v\nafter  %v", r1.ID, report(first), report(again))
	}
	if p := byLID(again, "order_line:10482|1"); !p.Superseded || p.SupersededBy != confirmed.ID {
		t.Fatalf("chain state of the earlier finding: %+v", p)
	}
	old := m(w.svc.GetFinding(w.alice, w.project, pending.ID))
	if old.Category != "PENDING_WINDOW" || old.ReconciliationID != r1.ID || string(old.Finding) != string(pending.Finding) {
		t.Fatalf("superseded revision rewritten: %+v", old)
	}
	// A third run in the same state re-reports the same revision: run 2's report stays as it
	// was, and the revision record keeps its first report while noting the latest one.
	r3 := runRec(t, w, "2026-12-19T10:40:00Z")
	third := recFindings(t, w, r3.ID)
	if f := byLID(third, "order_line:10482|1"); f == nil || f.ID != confirmed.ID {
		t.Fatalf("run 3 must re-report %s: %+v", confirmed.ID, third)
	}
	if !reflect.DeepEqual(report(recFindings(t, w, r2.ID)), report(second)) {
		t.Fatal("report of run 2 changed after run 3")
	}
	head := m(w.svc.GetFinding(w.alice, w.project, confirmed.ID))
	if head.ReconciliationID != r2.ID || head.LastReconciliationID != r3.ID || string(head.Finding) != string(confirmed.Finding) {
		t.Fatalf("revision record: first=%s last=%s", head.ReconciliationID, head.LastReconciliationID)
	}
}

// SF-NFR-05 / SF-T-16: re-running the same inputs at the same cutoff gives the same digests
// and the same finding ids (no new revision), whatever history the store holds.
func TestRerunAtSameCutoffIsDeterministic(t *testing.T) {
	w := setup(t, s1ERP, s1WMS)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	a := runRec(t, w, "2026-12-19T10:30:00Z")
	b := runRec(t, w, "2026-12-19T10:30:00Z")
	if a.Digest == "" || a.Digest != b.Digest || a.ResultDigest != b.ResultDigest {
		t.Fatalf("digests differ: %s/%s vs %s/%s", a.Digest, a.ResultDigest, b.Digest, b.ResultDigest)
	}
	fa, fb := recFindings(t, w, a.ID), recFindings(t, w, b.ID)
	if len(fa) == 0 || len(fa) != len(fb) {
		t.Fatalf("findings: %d vs %d", len(fa), len(fb))
	}
	for i := range fa {
		if fa[i].ID != fb[i].ID || fa[i].Signature != fb[i].Signature || fb[i].Superseded {
			t.Fatalf("rerun revised %s -> %s", fa[i].ID, fb[i].ID)
		}
	}
	if a.LedgerSeq == 0 || a.EventsDigest == "" || a.LedgerSeq != b.LedgerSeq || a.EventsDigest != b.EventsDigest {
		t.Fatalf("pinned ledger inputs: %d %s / %d %s", a.LedgerSeq, a.EventsDigest, b.LedgerSeq, b.EventsDigest)
	}
	// A history with an earlier revision gives the same result digest (lineage differs).
	w2 := setup(t, s1ERP, s1WMS)
	w2.ingest(t, w2.erp)
	w2.ingest(t, w2.wms)
	runRec(t, w2, "2026-12-19T10:01:00Z")
	c := runRec(t, w2, "2026-12-19T10:30:00Z")
	if c.ResultDigest != a.ResultDigest || c.Digest != a.Digest {
		t.Fatalf("result digest depends on history: %s vs %s", c.ResultDigest, a.ResultDigest)
	}
	if c.LineageDigest == a.LineageDigest {
		t.Fatal("lineage digest must record the different revision history")
	}
}

// SF-FR-17: a run at an earlier cutoff than a completed live run is historical: its own
// chain scope, so it never supersedes the newer findings; the live chain continues.
func TestHistoricalRunDoesNotReviseNewerFindings(t *testing.T) {
	w := setup(t, s1ERP, s1WMS)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	live := runRec(t, w, "2026-12-19T10:30:00Z")
	head := byLID(recFindings(t, w, live.ID), "order_line:10482|1")
	hist := runRec(t, w, "2026-12-19T10:01:00Z")
	if hist.FindingScope == live.FindingScope || !strings.HasPrefix(hist.FindingScope, live.FindingScope+"@") {
		t.Fatalf("scopes: live %q historical %q", live.FindingScope, hist.FindingScope)
	}
	old := byLID(recFindings(t, w, hist.ID), "order_line:10482|1")
	if old == nil || old.Category != "PENDING_WINDOW" || old.ID == head.ID || old.Revision != 1 {
		t.Fatalf("historical finding: %+v", old)
	}
	if h := m(w.svc.GetFinding(w.alice, w.project, head.ID)); h.Superseded {
		t.Fatalf("historical run superseded the live finding: %+v", h)
	}
	next := runRec(t, w, "2026-12-19T10:40:00Z")
	if f := byLID(recFindings(t, w, next.ID), "order_line:10482|1"); f == nil || f.ID != head.ID {
		t.Fatalf("live chain must continue with %s: %+v", head.ID, f)
	}
	// Re-running the historical cutoff continues the historical chain (no new revision).
	again := runRec(t, w, "2026-12-19T10:01:00Z")
	if f := byLID(recFindings(t, w, again.ID), "order_line:10482|1"); f == nil || f.ID != old.ID {
		t.Fatalf("historical rerun: %+v", f)
	}
}

// SF-FR-18: findings are queryable by status, category, cutoff, source and rule, with a
// cursor that respects the filters.
func TestFindingFilters(t *testing.T) {
	w := setup(t, s1ERP, s1WMS)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	r1 := runRec(t, w, "2026-12-19T10:01:00Z")
	r2 := runRec(t, w, "2026-12-19T10:30:00Z")
	list := func(f service.FindingFilter) []domain.FindingRecord {
		t.Helper()
		f.Limit = 1000
		fs, _ := must2(w.svc.ListFindings(w.alice, w.project, f))
		return fs
	}
	if fs := list(service.FindingFilter{Status: "confirmed"}); len(fs) != 1 || fs[0].Category != "CONFIRMED_MISMATCH" {
		t.Fatalf("status=confirmed: %+v", fs)
	}
	if fs := list(service.FindingFilter{Status: "pending"}); len(fs) != 0 {
		t.Fatalf("status=pending among heads (all revised): %+v", fs)
	}
	if fs := list(service.FindingFilter{Status: "pending", IncludeSuperseded: true}); len(fs) == 0 {
		t.Fatal("status=pending with superseded revisions")
	}
	if fs := list(service.FindingFilter{Cutoff: "2026-12-19T10:01:00Z"}); len(fs) == 0 || fs[0].ReconciliationID != r1.ID {
		t.Fatalf("cutoff 10:01: %+v", fs)
	}
	if fs := list(service.FindingFilter{Cutoff: "2026-12-19T11:30:00+01:00"}); len(fs) == 0 || fs[0].ReconciliationID != r2.ID {
		t.Fatalf("cutoff 10:30Z given with an offset: %+v", fs)
	}
	if _, _, err := w.svc.ListFindings(w.alice, w.project, service.FindingFilter{Cutoff: "yesterday"}); code(err) != service.CodeInvalidInput {
		t.Fatalf("bad cutoff: %v", err)
	}
	// Two entities, each pending inside the allowed lag at 10:01 and decided at 10:30.
	if fs := list(service.FindingFilter{Source: "warehouse", IncludeSuperseded: true}); len(fs) != 4 {
		t.Fatalf("source=warehouse: %+v", fs)
	}
	if fs := list(service.FindingFilter{Source: "crm"}); len(fs) != 0 {
		t.Fatalf("source=crm (not read by any rule): %+v", fs)
	}
	if fs := list(service.FindingFilter{ReconciliationID: r2.ID, Source: "erp", Status: "confirmed"}); len(fs) != 1 {
		t.Fatalf("reconciliation+source+status: %+v", fs)
	}
	if fs := list(service.FindingFilter{RuleID: "warehouse-reserved-eq-erp-qty", Category: "confirmed_mismatch"}); len(fs) != 1 {
		t.Fatalf("rule+category: %+v", fs)
	}
	// Cursor paging with a filter applied after listing.
	all := list(service.FindingFilter{Source: "warehouse", IncludeSuperseded: true})
	var paged []domain.FindingRecord
	cursor := ""
	for i := 0; i < 20; i++ {
		fs, next := must2(w.svc.ListFindings(w.alice, w.project, service.FindingFilter{Source: "warehouse", IncludeSuperseded: true, After: cursor, Limit: 1}))
		paged = append(paged, fs...)
		if next == "" {
			break
		}
		cursor = next
	}
	if len(paged) != len(all) {
		t.Fatalf("paged %d of %d", len(paged), len(all))
	}
}

// SF-FR-23 / SF-FR-11 / SF-NFR-05: a case is evaluated against the frozen inputs of its
// reconciliation. Later ingests and crosswalk revisions do not change it; when the frozen
// ledger can no longer be reproduced the case is INCONCLUSIVE.
func TestCaseIsPinnedToReconciliationInputs(t *testing.T) {
	w := setup(t, s1ERP, s1WMS)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	rec := runRec(t, w, "2026-12-19T10:30:00Z")
	f := byLID(recFindings(t, w, rec.ID), "order_line:10482|1")
	graphDigest := func(inv domain.Investigation) string {
		var g struct {
			Digest string `json:"digest"`
		}
		_ = json.Unmarshal(inv.Graph, &g)
		return g.Digest
	}
	before := m(w.svc.Investigate(w.alice, w.project, f.ID, service.InvestigateRequest{}))
	// A late event (event time before the cutoff) arrives and a crosswalk revision is added.
	put(t, w.dir, "wms_reservations.jsonl", s1WMS+`{"event_id":"W-4","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:20:00Z"}`+"\n")
	w.ingest(t, w.wms)
	m(w.svc.AddCrosswalk(w.bob, w.project, []domain.CrosswalkEntry{{Source: "warehouse", ExternalID: "WH-99999", LogicalID: "order_line:99999|1"}}, false, "pinning test"))
	after := m(w.svc.Investigate(w.alice, w.project, f.ID, service.InvestigateRequest{}))
	if graphDigest(before) == "" || graphDigest(before) != graphDigest(after) {
		t.Fatalf("case changed after a later ingest/crosswalk revision: %s vs %s", graphDigest(before), graphDigest(after))
	}
	// A new run sees the late event (the finding is closed there), the old case does not.
	next := runRec(t, w, "2026-12-19T10:30:00Z")
	if c := byLID(recFindings(t, w, next.ID), "order_line:10482|1"); c == nil || c.Category != "MATCHED" {
		t.Fatalf("new run with the late event: %+v", c)
	}
	if next.CrosswalkRevision != rec.CrosswalkRevision+1 {
		t.Fatalf("crosswalk revisions: %d -> %d", rec.CrosswalkRevision, next.CrosswalkRevision)
	}
	// Purging ledger events of the pinned range makes the old case irreproducible.
	evs, err := w.svc.Store.ListEvents(context.Background(), w.project, storage.EventFilter{Sources: []string{"warehouse"}, Limit: 100})
	if err != nil || len(evs) == 0 {
		t.Fatalf("ledger: %v", err)
	}
	if _, err := w.svc.Store.PurgeEvents(context.Background(), w.project, "warehouse", []int64{evs[0].Seq}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Investigate(w.alice, w.project, f.ID, service.InvestigateRequest{}); code(err) != service.CodeInconclusive {
		t.Fatalf("investigate after its inputs were purged: %v", err)
	}
}

// SF-T-17 / SF-T-22: stream events arriving out of order across two batches. An older event
// delivered later does not override the newer state (projection follows event time across
// partitions) and only adds evidence (an occurrence, same revision); a later correction
// recomputes the finding as a new revision and the superseded record is retained.
func TestOutOfOrderEventsAcrossBatchesReviseAndKeepHistory(t *testing.T) {
	w := setup(t, s1ERP, s1WMS)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	r1 := runRec(t, w, "2026-12-19T10:30:00Z")
	f1 := byLID(recFindings(t, w, r1.ID), "order_line:10482|1")
	if f1 == nil || f1.Category != "CONFIRMED_MISMATCH" {
		t.Fatalf("run 1: %+v", f1)
	}
	// Batch 2: an OLDER event (10:00:02, reserved 10) arrives after the newer one (10:00:05, 8).
	wms2 := s1WMS + `{"event_id":"W-0","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:00:02Z"}` + "\n"
	put(t, w.dir, "wms_reservations.jsonl", wms2)
	w.ingest(t, w.wms)
	r2 := runRec(t, w, "2026-12-19T10:30:00Z")
	f2 := byLID(recFindings(t, w, r2.ID), "order_line:10482|1")
	if f2 == nil || f2.ID != f1.ID || f2.Category != "CONFIRMED_MISMATCH" {
		t.Fatalf("an older late event must not change the state: %+v", f2)
	}
	var body struct {
		Actual      struct{ V string } `json:"actual"`
		Occurrences []json.RawMessage  `json:"occurrences"`
		Evidence    []struct {
			EventID string `json:"event_id"`
		} `json:"evidence"`
	}
	if err := json.Unmarshal(f2.Finding, &body); err != nil {
		t.Fatal(err)
	}
	if body.Actual.V != "8" || len(body.Occurrences) != 2 || len(body.Evidence) < 3 {
		t.Fatalf("run 2 body: actual=%s occurrences=%d evidence=%d", body.Actual.V, len(body.Occurrences), len(body.Evidence))
	}
	// Batch 3: a newer correction (10:00:10, reserved 10) closes the mismatch: new revision.
	put(t, w.dir, "wms_reservations.jsonl", wms2+`{"event_id":"W-5","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:00:10Z"}`+"\n")
	w.ingest(t, w.wms)
	r3 := runRec(t, w, "2026-12-19T10:30:00Z")
	f3 := byLID(recFindings(t, w, r3.ID), "order_line:10482|1")
	if f3 == nil || f3.Category != "MATCHED" || f3.Revision != f1.Revision+1 {
		t.Fatalf("run 3: %+v", f3)
	}
	kept := m(w.svc.GetFinding(w.alice, w.project, f1.ID))
	if kept.Category != "CONFIRMED_MISMATCH" || !kept.Superseded || kept.SupersededBy != f3.ID {
		t.Fatalf("superseded revision not retained: %+v", kept)
	}
	history, _ := must2(w.svc.ListFindings(w.alice, w.project, service.FindingFilter{IncludeSuperseded: true, Limit: 1000}))
	ids := map[string]bool{}
	for _, h := range history {
		if h.LogicalID == "order_line:10482|1" {
			ids[h.ID] = true
		}
	}
	if !ids[f1.ID] || !ids[f3.ID] {
		t.Fatalf("history of 10482|1: %v", ids)
	}
	if got := byLID(recFindings(t, w, r1.ID), "order_line:10482|1"); got.Category != "CONFIRMED_MISMATCH" {
		t.Fatalf("run 1's report changed: %+v", got)
	}
}

// SF-NFR-05: two fresh services and projects (different salts, job ids and observed times)
// on the same files give the same reconciliation digests, finding ids and signatures; the
// salted evidence digests stay out of them.
func TestTwoServicesSameFilesSameDigests(t *testing.T) {
	type result struct {
		rec      domain.Reconciliation
		findings []domain.FindingRecord
	}
	run := func(now time.Time) result {
		w := setup(t, s1ERP, s1WMS)
		w.svc.Now = func() time.Time { return now }
		w.ingest(t, w.erp)
		w.ingest(t, w.wms)
		rec := runRec(t, w, "2026-12-19T10:30:00Z")
		return result{rec, recFindings(t, w, rec.ID)}
	}
	a := run(fixed)
	b := run(fixed.Add(37 * time.Minute))
	if a.rec.Digest != b.rec.Digest || a.rec.ResultDigest != b.rec.ResultDigest {
		t.Fatalf("digests differ across services: %s/%s vs %s/%s", a.rec.Digest, a.rec.ResultDigest, b.rec.Digest, b.rec.ResultDigest)
	}
	if len(a.findings) == 0 || len(a.findings) != len(b.findings) {
		t.Fatalf("findings: %d vs %d", len(a.findings), len(b.findings))
	}
	for i := range a.findings {
		x, y := a.findings[i], b.findings[i]
		if x.ID != y.ID || x.Signature != y.Signature || x.Category != y.Category {
			t.Fatalf("finding %d differs: %s %s vs %s %s", i, x.ID, x.Signature, y.ID, y.Signature)
		}
	}
}

// SF-NFR-05: planning the same finding twice from its pinned case gives the same case
// digest, precondition hash and candidates.
func TestPlanDigestIsReproducible(t *testing.T) {
	c := setupS1Plan(t)
	again := m(c.svc.CreatePlan(c.alice, c.prj, c.finding.ID))
	if again.CaseDigest != c.plan.CaseDigest || again.PreconditionHash != c.plan.PreconditionHash || string(again.Candidates) != string(c.plan.Candidates) {
		t.Fatalf("plan not reproducible:\n%s %s\n%s %s", c.plan.CaseDigest, c.plan.Candidates, again.CaseDigest, again.Candidates)
	}
}

// SF-FR-11: a crosswalk revision is validated: "<entityType>:" logical ids of a declared
// entity type mapping the entry's source, parsable ordered validity, and no overlapping
// approved entries mapping one external id to several logical ids or several external ids
// of one source to one logical id.
func TestCrosswalkRevisionValidatesPrefixAndOverlap(t *testing.T) {
	w := setup(t, s1ERP, s1WMS)
	add := func(es ...domain.CrosswalkEntry) error {
		_, err := w.svc.AddCrosswalk(w.bob, w.project, es, false, "test")
		return err
	}
	e := func(ext, lid, from, to string) domain.CrosswalkEntry {
		return domain.CrosswalkEntry{Source: "warehouse", ExternalID: ext, LogicalID: lid, ValidFrom: from, ValidTo: to}
	}
	for name, bad := range map[string]domain.CrosswalkEntry{
		"no prefix":         e("X", "10482|1", "", ""),
		"unknown type":      e("X", "order:10482", "", ""),
		"source not mapped": {Source: "crm", ExternalID: "X", LogicalID: "order_line:10482|1"},
		"bad bound":         e("X", "order_line:10482|1", "soon", ""),
		"empty window":      e("X", "order_line:10482|1", "2026-02-01", "2026-01-01"),
	} {
		if err := add(bad); code(err) != service.CodeInvalidInput {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if err := add(e("X", "order_line:10482|1", "", "2026-01-01")); err != nil {
		t.Fatal(err)
	}
	// Successive windows of one external id: fine.
	if err := add(e("X", "order_line:10483|1", "2026-01-01", "")); err != nil {
		t.Fatalf("successive windows: %v", err)
	}
	// Overlap: one external id, two logical ids.
	if err := add(e("X", "order_line:10484|1", "2025-06-01", "")); code(err) != service.CodeInvalidInput || !strings.Contains(err.Error(), "maps to") {
		t.Fatalf("overlapping logical ids: %v", err)
	}
	// Overlap: two external ids of one source, one logical id.
	if err := add(e("Y", "order_line:10482|1", "", "")); code(err) != service.CodeInvalidInput || !strings.Contains(err.Error(), "both map") {
		t.Fatalf("overlapping external ids: %v", err)
	}
	// A candidate (not approved) entry never conflicts.
	cand := e("Y", "order_line:10482|1", "", "")
	cand.Status = "candidate"
	if err := add(cand); err != nil {
		t.Fatalf("candidate entry: %v", err)
	}
}

// SF-FR-13 / §8.2: a set field compares without order (connector to finding); a list keeps
// order. Unknown element types are refused at source validation.
func TestSetFieldsCompareWithoutOrder(t *testing.T) {
	dir := t.TempDir()
	put(t, dir, "shop.jsonl", `{"event_id":"S-1","id":"1","tags":["b","a"],"steps":["x","y"],"ts":"2026-12-19T10:00:00Z"}
{"event_id":"S-2","id":"2","tags":["a"],"steps":["x","y"],"ts":"2026-12-19T10:00:00Z"}
`)
	put(t, dir, "crm.jsonl", `{"event_id":"C-1","id":"1","tags":["a","b","a"],"steps":["x","y"],"ts":"2026-12-19T10:00:00Z"}
{"event_id":"C-2","id":"2","tags":["a","c"],"steps":["y","x"],"ts":"2026-12-19T10:00:00Z"}
`)
	rules := `{"name": "tags", "entityTypes": {"customer": {"key": ["id"], "sources": {"shop": {"entityType": "customer"}, "crm": {"entityType": "customer"}}}},
 "invariants": [
  {"id": "tags-eq", "version": 1, "entityType": "customer", "status": "approved", "statement": {"op": "eq", "args": [{"field": "tags", "source": "shop"}, {"field": "tags", "source": "crm"}]}, "requires": ["shop", "crm"]},
  {"id": "steps-eq", "version": 1, "entityType": "customer", "status": "approved", "statement": {"op": "eq", "args": [{"field": "steps", "source": "shop"}, {"field": "steps", "source": "crm"}]}, "requires": ["shop", "crm"]}]}`
	if err := os.WriteFile(filepath.Join(dir, "rules.json"), []byte(rules), 0o600); err != nil {
		t.Fatal(err)
	}
	svc := newSvcAt(t, dir)
	alice, bob := as("alice"), as("bob")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "sets"}))
	if err := svc.AddMember(alice, prj.ID, "bob", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	spec := func(id string) domain.SourceSpec {
		return domain.SourceSpec{SourceID: id, Adapter: "jsonl-v1", Location: id + ".jsonl", SchemaVersion: id + "-v1",
			Scope: domain.SourceScope{EntityType: "customer"}, Keys: map[string][]string{"customer": {"id"}},
			Fields:  map[string]domain.FieldDef{"id": {Type: "id"}, "tags": {Type: "set", Items: &domain.FieldDef{Type: "string"}}, "steps": {Type: "list", Items: &domain.FieldDef{Type: "string"}}},
			EventID: domain.EventIDSpec{Field: "event_id"}, Time: domain.TimeSpec{ObservedZone: "UTC", EventTimeField: "ts"}, Completeness: "declared-complete"}
	}
	bad := spec("bad")
	bad.Fields["tags"] = domain.FieldDef{Type: "set"}
	if errs := service.ValidateSpec(bad); errs["fields.tags"] == "" {
		t.Fatalf("set without items accepted: %v", errs)
	}
	bad.Fields["tags"] = domain.FieldDef{Type: "set", Items: &domain.FieldDef{Type: "set"}}
	if errs := service.ValidateSpec(bad); errs["fields.tags"] == "" {
		t.Fatalf("nested set accepted: %v", errs)
	}
	for _, id := range []string{"shop", "crm"} {
		s := m(svc.CreateSource(alice, prj.ID, spec(id)))
		approveSrc(t, svc, alice, prj.ID, s.ID)
		if r := m(svc.Ingest(alice, prj.ID, s.ID, 0)); r.Batch.Accepted != 2 || r.Batch.Quarantined != 0 {
			t.Fatalf("ingest %s: %+v", id, r.Batch)
		}
	}
	var doc service.RuleDoc
	if err := json.Unmarshal([]byte(rules), &doc); err != nil {
		t.Fatal(err)
	}
	rs := m(svc.CreateRuleSet(alice, prj.ID, doc))
	m(svc.ApproveRuleSet(bob, prj.ID, rs.ID))
	job := m(svc.StartReconciliation(alice, prj.ID, service.ReconcileRequest{RuleSetID: rs.ID, Cutoff: "2026-12-19T10:30:00Z"}, ""))
	if job.State != domain.JobSucceeded {
		t.Fatalf("reconcile: %s %s", job.State, job.Error)
	}
	fs, _ := must2(svc.ListFindings(alice, prj.ID, service.FindingFilter{Limit: 1000}))
	got := map[string]string{}
	for _, f := range fs {
		got[f.RuleID+" "+f.LogicalID] = f.Category
	}
	want := map[string]string{"tags-eq customer:2": "CONFIRMED_MISMATCH", "steps-eq customer:2": "CONFIRMED_MISMATCH"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("findings: %v (customer:1 has equal sets in a different order and must match)", got)
	}
}
