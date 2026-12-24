package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// pathsRecEnv is a project (owner alice, developer dev, reviewer bob) with the S1 rule set
// stored as approved; no source has been read.
func pathsRecEnv(t *testing.T) (*Service, string, domain.RuleSet) {
	t.Helper()
	s, prj := pathsRulesEnv(t)
	if err := s.AddMember(pathsAs("alice"), prj, "dev", domain.RoleDeveloper); err != nil {
		t.Fatal(err)
	}
	doc := pathsS1Rules(t)
	spec, _ := json.Marshal(doc)
	rs := domain.RuleSet{ID: "rs_paths", ProjectID: prj, Name: doc.Name, Version: 1, Spec: spec, Hash: hashJSON(doc.engineRules()), Status: "approved", CreatedBy: "dev", CreatedAt: s.Now()}
	if err := s.Store.Put(context.Background(), storage.KRuleSet, prj, rs.ID, rs); err != nil {
		t.Fatal(err)
	}
	return s, prj, rs
}

// StartReconciliation refuses scheduler-only fields, unapproved rules and malformed or future
// instants before anything is queued.
func TestPathsStartReconciliationValidation(t *testing.T) {
	s, prj, rs := pathsRecEnv(t)
	dev := pathsAs("dev")
	draft := rs
	draft.ID, draft.Status = "rs_paths_draft", "draft"
	if err := s.Store.Put(context.Background(), storage.KRuleSet, prj, draft.ID, draft); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		name string
		ctx  context.Context
		req  ReconcileRequest
		want string
	}{
		{"reviewer", pathsAs("bob"), ReconcileRequest{RuleSetID: rs.ID}, CodePolicyDenied},
		{"schedule id", dev, ReconcileRequest{RuleSetID: rs.ID, ScheduleID: "sch_x"}, CodeInvalidInput},
		{"missing rule set", dev, ReconcileRequest{RuleSetID: "rs_missing"}, CodeNotFound},
		{"draft rule set", dev, ReconcileRequest{RuleSetID: draft.ID}, CodeApprovalRequired},
		{"bad cutoff", dev, ReconcileRequest{RuleSetID: rs.ID, Cutoff: "noon"}, CodeInvalidInput},
		{"bad known_at", dev, ReconcileRequest{RuleSetID: rs.ID, KnownAt: "noon"}, CodeInvalidInput},
		{"future known_at", dev, ReconcileRequest{RuleSetID: rs.ID, KnownAt: s.Now().Add(time.Hour).Format(time.RFC3339)}, CodeInvalidInput},
	}
	for _, c := range cases {
		if _, err := s.StartReconciliation(c.ctx, prj, c.req, ""); pathsCode(err) != c.want {
			t.Errorf("%s: %v, want %s", c.name, err, c.want)
		}
	}
	job, err := s.StartReconciliation(dev, prj, ReconcileRequest{RuleSetID: rs.ID, Cutoff: "2026-12-19T10:00:00Z", KnownAt: "2026-12-19T10:30:00Z"}, "k1")
	if err != nil || job.State != domain.JobQueued {
		t.Fatalf("queued: %+v %v", job, err)
	}
}

// The reconciliation job fails cleanly, and marks its reconciliation FAILED, at every step
// whose input cannot be read.
func TestPathsRunReconciliationFailureSteps(t *testing.T) {
	pathsNeedEngine(t)
	s, prj, rs := pathsRecEnv(t)
	ctx := context.Background()
	job := func(i int) *domain.Job {
		return &domain.Job{ID: fmt.Sprintf("job_paths_rec%d", i), ProjectID: prj, CreatedBy: "dev"}
	}
	req := ReconcileRequest{RuleSetID: rs.ID, Cutoff: "2026-12-19T10:00:00Z"}
	if _, err := s.runReconciliation(ctx, job(0), ReconcileRequest{RuleSetID: "rs_missing"}); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing rule set: %v", err)
	}
	for id, spec := range map[string]string{"rs_paths_notdoc": "[]", "rs_paths_badet": `{"name":"x","entityTypes":[1]}`} {
		bad := rs
		bad.ID, bad.Spec = id, json.RawMessage(spec)
		if err := s.Store.Put(ctx, storage.KRuleSet, prj, id, bad); err != nil {
			t.Fatal(err)
		}
		if _, err := s.runReconciliation(ctx, job(0), ReconcileRequest{RuleSetID: id}); err == nil {
			t.Fatalf("rule set %s must fail", id)
		}
	}
	if _, err := s.runReconciliation(ctx, job(0), ReconcileRequest{RuleSetID: rs.ID, KnownAt: "noon"}); pathsCode(err) != CodeInvalidInput {
		t.Fatalf("bad known_at: %v", err)
	}
	f := pathsFaults(s)
	f.set("create:"+storage.KReconciliation, errPathsStore)
	if _, err := s.runReconciliation(ctx, job(0), req); !errors.Is(err, errPathsStore) {
		t.Fatalf("record failure: %v", err)
	}
	f.set("create:"+storage.KReconciliation, nil)

	steps := []string{"list:" + storage.KSource, "listevents:*", "create:" + storage.KArtifact, "list:" + storage.KCrosswalk, "list:" + storage.KFinding}
	for i, key := range steps {
		f.set(key, errPathsStore)
		_, err := s.runReconciliation(ctx, job(i+1), req)
		f.set(key, nil)
		if !errors.Is(err, errPathsStore) {
			t.Fatalf("%s: %v", key, err)
		}
		var recs []domain.Reconciliation
		if err := listAll(ctx, s.Store, storage.KReconciliation, prj, map[string]any{"job_id": job(i + 1).ID}, &recs); err != nil || len(recs) != 1 {
			t.Fatalf("%s: records %v %v", key, recs, err)
		}
		if recs[0].State != domain.RecFailed || !strings.Contains(recs[0].Error, "injected") {
			t.Fatalf("%s: reconciliation %s %q", key, recs[0].State, recs[0].Error)
		}
	}
	// A cancelled context marks the record CANCELLED.
	cctx, cancel := context.WithCancel(ctx)
	f.set("list:"+storage.KSource, errPathsStore)
	cancel()
	_, _ = s.runReconciliation(cctx, job(9), req)
	f.set("list:"+storage.KSource, nil)
	var recs []domain.Reconciliation
	_ = listAll(ctx, s.Store, storage.KReconciliation, prj, map[string]any{"job_id": job(9).ID}, &recs)
	if len(recs) != 1 || recs[0].State != domain.RecCancelled {
		t.Fatalf("cancelled run: %+v", recs)
	}
	// A retry of a job finalizes the earlier attempt's dangling record, then completes.
	dangling := domain.Reconciliation{ID: "rec_paths_dangling", ProjectID: prj, State: domain.RecMatching, JobID: job(20).ID}
	if err := s.Store.Put(ctx, storage.KReconciliation, prj, dangling.ID, dangling); err != nil {
		t.Fatal(err)
	}
	res, err := s.runReconciliation(ctx, job(20), req)
	if err != nil {
		t.Fatal(err)
	}
	if res.(map[string]any)["stored_findings"] != 0 {
		t.Fatalf("empty ledger: %v", res)
	}
	var d domain.Reconciliation
	_ = s.Store.Get(ctx, storage.KReconciliation, prj, dangling.ID, &d)
	if d.State != domain.RecFailed || !strings.Contains(d.Error, "superseded by a retry") {
		t.Fatalf("dangling attempt: %+v", d)
	}
}

// The chain scope of a run before a newer completed run is historical; legacy heads without
// scope continue under the live scope.
func TestPathsFindingScopeAndPreviousHeads(t *testing.T) {
	s, prj, _ := pathsRecEnv(t)
	ctx := context.Background()
	live := domain.Reconciliation{ID: "rec_live", ProjectID: prj, FindingScope: "erp-warehouse", State: domain.RecCompleted, Cutoff: "2026-12-19T10:00:00Z"}
	if err := s.Store.Put(ctx, storage.KReconciliation, prj, live.ID, live); err != nil {
		t.Fatal(err)
	}
	scope, err := s.findingScope(ctx, prj, "erp-warehouse", "2026-12-18T10:00:00+01:00")
	if err != nil || scope != "erp-warehouse@2026-12-18T09:00:00.000Z" {
		t.Fatalf("historical scope: %q %v", scope, err)
	}
	if scope, _ := s.findingScope(ctx, prj, "erp-warehouse", "2026-12-20T00:00:00Z"); scope != "erp-warehouse" {
		t.Fatalf("live scope: %q", scope)
	}
	if normInstant("not-a-time") != "not-a-time" {
		t.Fatal("unparsable instants are returned unchanged")
	}
	for _, fr := range []domain.FindingRecord{
		{ID: "f_scoped", ProjectID: prj, Scope: "erp-warehouse", RuleID: "r1", Finding: json.RawMessage(`{"v":1}`), Latest: json.RawMessage(`{"v":2}`)},
		{ID: "f_legacy", ProjectID: prj, RuleID: "r1", Finding: json.RawMessage(`{"v":3}`)},
		{ID: "f_other_rule", ProjectID: prj, RuleID: "r9", Finding: json.RawMessage(`{"v":4}`)},
	} {
		if err := s.Store.Put(ctx, storage.KFinding, prj, fr.ID, fr); err != nil {
			t.Fatal(err)
		}
	}
	prev, err := s.previousFindings(ctx, prj, "erp-warehouse", "erp-warehouse", map[string][]string{"r1": {"erp"}})
	if err != nil {
		t.Fatal(err)
	}
	got := []string{}
	for _, p := range prev {
		got = append(got, string(p))
	}
	if strings.Join(got, ",") != `{"v":2},{"v":3}` && strings.Join(got, ",") != `{"v":3},{"v":2}` {
		t.Fatalf("previous heads: %v", got)
	}
	f := pathsFaults(s)
	f.set("list:"+storage.KReconciliation, errPathsStore)
	if _, err := s.findingScope(ctx, prj, "erp-warehouse", "2026-12-18T10:00:00Z"); !errors.Is(err, errPathsStore) {
		t.Fatalf("scope failure: %v", err)
	}
	if _, err := s.ListReconciliations(pathsAs("alice"), prj); !errors.Is(err, errPathsStore) {
		t.Fatalf("list failure: %v", err)
	}
	if _, err := s.ListReconciliations(pathsAs("mallory"), prj); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member list: %v", err)
	}
	f.set("list:"+storage.KReconciliation, nil)
	f.set("list:"+storage.KFindingOccurrence, errPathsStore)
	if _, _, err := s.ListFindings(pathsAs("alice"), prj, FindingFilter{ReconciliationID: "rec_live"}); !errors.Is(err, errPathsStore) {
		t.Fatalf("occurrence list failure: %v", err)
	}
	if _, err := s.Coverage(pathsAs("alice"), prj, "rec_missing"); pathsCode(err) != CodeNotFound {
		t.Fatalf("coverage of a missing run: %v", err)
	}
	cv, err := s.Coverage(pathsAs("alice"), prj, live.ID)
	if err != nil || cv["cutoff"] != live.Cutoff {
		t.Fatalf("coverage: %v %v", cv, err)
	}
}

// Findings are reviewed with a fixed set of dispositions by members who may review matches.
func TestPathsReviewFindingDispositions(t *testing.T) {
	s, prj, _ := pathsRecEnv(t)
	ctx := context.Background()
	if err := s.Store.Put(ctx, storage.KFinding, prj, "f1", domain.FindingRecord{ID: "f1", ProjectID: prj}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.GetFinding(pathsAs("mallory"), prj, "f1"); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member get: %v", err)
	}
	if _, err := s.ReviewFinding(pathsAs("dev"), prj, "f1", "confirmed"); pathsCode(err) != CodePolicyDenied {
		t.Fatalf("developer review: %v", err)
	}
	if _, err := s.ReviewFinding(pathsAs("bob"), prj, "f1", "fine"); pathsCode(err) != CodeInvalidInput {
		t.Fatalf("unknown disposition: %v", err)
	}
	if _, err := s.ReviewFinding(pathsAs("bob"), prj, "f_missing", "confirmed"); pathsCode(err) != CodeNotFound {
		t.Fatalf("missing finding: %v", err)
	}
	f, err := s.ReviewFinding(pathsAs("bob"), prj, "f1", "expected_difference")
	if err != nil || f.Review != "expected_difference" || f.ReviewedBy != "bob" {
		t.Fatalf("review: %+v %v", f, err)
	}
}

// Validity bounds are passed to the engine only when set.
func TestPathsCrosswalkForEngineBounds(t *testing.T) {
	out := crosswalkForEngine(domain.CrosswalkRevision{Entries: []domain.CrosswalkEntry{
		{Source: "erp", ExternalID: "1", LogicalID: "o:1", Status: "approved", ValidFrom: "2026-01-01", ValidTo: "2026-02-01"},
		{Source: "erp", ExternalID: "2", LogicalID: "o:2", Status: "approved"},
	}})
	if out[0]["validFrom"] != "2026-01-01" || out[0]["validTo"] != "2026-02-01" {
		t.Fatalf("bounds: %v", out[0])
	}
	if _, ok := out[1]["validFrom"]; ok {
		t.Fatalf("unset bound passed: %v", out[1])
	}
}

// Records missing from a source's latest complete snapshot are reported absent only when all
// their events come from that snapshot or earlier; snapshots of unknown time are ignored.
func TestPathsSnapshotAbsentKeys(t *testing.T) {
	s, prj, _ := pathsRecEnv(t)
	ctx := context.Background()
	snapAt := s.Now().Add(-time.Hour)
	for _, src := range []domain.Source{
		{ID: "src_erp", ProjectID: prj, Spec: domain.SourceSpec{SourceID: "erp"}},
		{ID: "src_wms", ProjectID: prj, Spec: domain.SourceSpec{SourceID: "warehouse"}},
	} {
		if err := s.Store.Put(ctx, storage.KSource, prj, src.ID, src); err != nil {
			t.Fatal(err)
		}
	}
	k := func(key string) string { v := key; return entityKey("order_line", &v, "") }
	if err := s.Store.Put(ctx, storage.KSnapshotMembers, prj, "src_erp", snapshotMembers{SourceID: "src_erp", BatchID: "b1", BatchRevision: 1, Keys: []string{k("1")}}); err != nil {
		t.Fatal(err)
	}
	// The warehouse snapshot names a batch that is not recorded: its time is unknown.
	if err := s.Store.Put(ctx, storage.KSnapshotMembers, prj, "src_wms", snapshotMembers{SourceID: "src_wms", BatchID: "b_unknown", BatchRevision: 1}); err != nil {
		t.Fatal(err)
	}
	for _, b := range []domain.IngestBatch{{ID: "b0", SourceID: "src_erp", Revision: 0, CreatedAt: snapAt.Add(-time.Hour)}, {ID: "b1", SourceID: "src_erp", Revision: 1, CreatedAt: snapAt}} {
		if err := s.Store.Put(ctx, storage.KBatch, prj, b.ID, b); err != nil {
			t.Fatal(err)
		}
	}
	ev := func(src, key, batch string, n int) domain.LedgerEvent {
		body, _ := json.Marshal(map[string]any{"event_id": fmt.Sprintf("%s-%d", src, n), "source": src, "source_key": key, "entity_type": "order_line"})
		return domain.LedgerEvent{ProjectID: prj, Source: src, Partition: "p", EventID: fmt.Sprintf("%s-%d", src, n), ContentDigest: fmt.Sprintf("c%d", n), Digest: fmt.Sprintf("d%s%d", src, n),
			EntityType: "order_line", ObservedTime: s.Now().Add(-30 * time.Minute).Format(time.RFC3339), BatchID: batch, Event: body}
	}
	if _, err := s.Store.AppendEvents(ctx, prj, []domain.LedgerEvent{
		ev("erp", "1", "b1", 1), ev("erp", "3", "b0", 2), ev("erp", "2", "b1", 3), ev("erp", "4", "b_later", 4), ev("warehouse", "9", "b_unknown", 5),
	}); err != nil {
		t.Fatal(err)
	}
	got, err := s.snapshotAbsent(ctx, prj, []string{"erp", "warehouse", "unregistered"}, s.Now())
	if err != nil {
		t.Fatal(err)
	}
	keys := []string{}
	for _, a := range got {
		if a.Source != "erp" || a.AsOf != snapAt.UTC().Format(time.RFC3339Nano) {
			t.Fatalf("absent key: %+v", a)
		}
		keys = append(keys, a.Key)
	}
	if strings.Join(keys, ",") != "2,3" {
		t.Fatalf("absent keys = %v, want 2,3 (4 comes from a later batch, 1 is in the snapshot)", keys)
	}
	// Known only before the snapshot was taken: absence is unknown at any cutoff.
	early, err := s.snapshotAbsent(ctx, prj, []string{"erp"}, snapAt.Add(-time.Minute))
	if err != nil {
		t.Fatal(err)
	}
	for _, a := range early {
		if a.AsOf != unknownAsOf {
			t.Fatalf("snapshot after the knowledge time: %+v", a)
		}
	}
	n, absent, err := s.writeEvents(ctx, prj, []string{"erp"}, filepath.Join(t.TempDir(), "ev.jsonl"))
	if err != nil || n != 4 || len(absent) != 2 {
		t.Fatalf("writeEvents: %d %v %v", n, absent, err)
	}
	if _, _, err := s.writeEvents(ctx, prj, []string{"erp"}, filepath.Join(t.TempDir(), "missing-dir", "ev.jsonl")); err == nil {
		t.Fatal("unwritable events file must fail")
	}
	f := pathsFaults(s)
	f.set("list:"+storage.KBatch, errPathsStore)
	if _, err := s.snapshotAbsent(ctx, prj, []string{"erp"}, s.Now()); !errors.Is(err, errPathsStore) {
		t.Fatalf("batch failure: %v", err)
	}
	if _, _, err := s.writeEvents(ctx, prj, []string{"erp"}, filepath.Join(t.TempDir(), "ev.jsonl")); !errors.Is(err, errPathsStore) {
		t.Fatalf("writeEvents batch failure: %v", err)
	}
	f.set("list:"+storage.KBatch, nil)
	f.set("listevents:*", errPathsStore)
	if _, err := s.snapshotAbsent(ctx, prj, []string{"erp"}, s.Now()); !errors.Is(err, errPathsStore) {
		t.Fatalf("ledger failure: %v", err)
	}
}
