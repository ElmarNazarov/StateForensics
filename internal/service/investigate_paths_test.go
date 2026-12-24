package service

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// pathsFailingAI is an AI provider that always fails.
type pathsFailingAI struct{}

func (pathsFailingAI) Name() string { return "paths-failing" }
func (pathsFailingAI) Propose(context.Context, AIRequest) ([]json.RawMessage, error) {
	return nil, errors.New("provider down")
}

// The evidence-graph request carries optional inputs only when present.
func TestPathsGraphInputOptionalFields(t *testing.T) {
	c := &caseContext{Finding: domain.FindingRecord{LogicalID: "order_line:1", Finding: json.RawMessage("{}")}}
	in := c.graphInput()
	for _, k := range []string{"completeness", "cutoff", "identity", "crosswalk_revision"} {
		if _, ok := in[k]; ok {
			t.Fatalf("absent input %s sent", k)
		}
	}
	c.Completeness, c.Cutoff, c.Identity, c.CrosswalkRevision = map[string]any{"erp": 1}, "2026-12-19T10:00:00Z", []json.RawMessage{json.RawMessage("{}")}, 3
	in = c.graphInput()
	if in["cutoff"] != c.Cutoff || in["crosswalk_revision"] != 3 || in["identity"] == nil || in["completeness"] == nil {
		t.Fatalf("present inputs: %v", in)
	}
	req := reconcileRequest(nil, "c", nil, nil, map[string]json.RawMessage{"unresolved": json.RawMessage("[1]"), "orphaned": json.RawMessage("null")})
	if _, ok := req["orphaned"]; ok || req["unresolved"] == nil {
		t.Fatalf("case inputs: %v", req)
	}
}

// A case is rebuilt only from the run's frozen inputs; when they cannot be reproduced the
// case is INCONCLUSIVE, never silently rebuilt from current data (SF-FR-23, SF-NFR-05).
func TestPathsCaseInputsFrozenOrInconclusive(t *testing.T) {
	s, prj, rs := pathsRecEnv(t)
	ctx := context.Background()
	ev := func() string { return filepath.Join(t.TempDir(), "ev.jsonl") }
	put := func(b []byte) string {
		a, err := s.putArtifact(ctx, prj, "x.json", "sanitized", b, 3600e9)
		if err != nil {
			t.Fatal(err)
		}
		return a.Digest
	}
	missing := "sha256:" + strings.Repeat("0", 64)
	garbled := put([]byte("not json"))
	base := domain.Reconciliation{ID: "rec_paths", ProjectID: prj, RuleSetID: rs.ID, Sources: []string{"erp"}, Cutoff: "2026-12-19T10:00:00Z", EventsDigest: "sha256:x"}
	cases := []struct {
		name string
		mut  func(*domain.Reconciliation)
		want string
	}{
		{"unpinned run", func(r *domain.Reconciliation) { r.EventsDigest = "" }, "predates pinned inputs"},
		{"ledger changed", func(r *domain.Reconciliation) { r.LedgerSeq, r.EventCount = 5, 1 }, "changed since the run"},
		{"crosswalk revision gone", func(r *domain.Reconciliation) { r.CrosswalkRevision = 7 }, "crosswalk revision 7"},
		{"snapshot artifact expired", func(r *domain.Reconciliation) { r.SnapshotAbsentArtifact = missing }, "snapshot membership"},
		{"snapshot artifact garbled", func(r *domain.Reconciliation) { r.SnapshotAbsentArtifact = garbled }, "snapshot membership"},
		{"quarantine artifact expired", func(r *domain.Reconciliation) { r.QuarantinedArtifact = missing }, "quarantined identities"},
		{"quarantine artifact garbled", func(r *domain.Reconciliation) { r.QuarantinedArtifact = garbled }, "quarantined identities"},
	}
	for _, c := range cases {
		rec := base
		c.mut(&rec)
		_, err := s.caseInputs(ctx, prj, rec, "", ev())
		if pathsCode(err) != CodeInconclusive || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: %v", c.name, err)
		}
	}
	ok := base
	ok.SnapshotAbsentArtifact = put([]byte(`[{"source":"erp","entity_type":"order_line","key":"9","as_of":"2026-12-19T09:00:00Z"}]`))
	ok.QuarantinedArtifact = put([]byte("[]"))
	in, err := s.caseInputs(ctx, prj, ok, "", ev())
	if err != nil || len(in.absent) != 1 || in.completeness == nil || in.cutoff != ok.Cutoff {
		t.Fatalf("frozen inputs: %+v %v", in, err)
	}
	// Current inputs (explicit cutoff): store failures surface.
	f := pathsFaults(s)
	for _, key := range []string{"list:" + storage.KSource, "listevents:*", "list:" + storage.KCrosswalk} {
		f.set(key, errPathsStore)
		if _, err := s.caseInputs(ctx, prj, base, "2026-12-19T11:00:00Z", ev()); !errors.Is(err, errPathsStore) {
			t.Errorf("%s: %v", key, err)
		}
		f.set(key, nil)
	}
	f.set("listevents:*", errPathsStore)
	frozen := base
	frozen.LedgerSeq = 3
	if _, err := s.caseInputs(ctx, prj, frozen, "", ev()); !errors.Is(err, errPathsStore) {
		t.Errorf("frozen ledger failure: %v", err)
	}
	f.set("listevents:*", nil)
	cur, err := s.caseInputs(ctx, prj, base, "2026-12-19T11:00:00Z", ev())
	if err != nil || cur.cutoff != "2026-12-19T11:00:00Z" || cur.absent == nil {
		t.Fatalf("current inputs: %+v %v", cur, err)
	}
}

// loadCase fails on a missing finding, reconciliation or rule set, or an unreadable rule set.
func TestPathsLoadCaseMissingRecords(t *testing.T) {
	s, prj, rs := pathsRecEnv(t)
	ctx := context.Background()
	if _, err := s.loadCase(ctx, prj, "f_missing", ""); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing finding: %v", err)
	}
	put := func(kind, id string, v any) {
		if err := s.Store.Put(ctx, kind, prj, id, v); err != nil {
			t.Fatal(err)
		}
	}
	put(storage.KFinding, "f1", domain.FindingRecord{ID: "f1", ProjectID: prj, ReconciliationID: "rec1", LogicalID: "order_line:1"})
	if _, err := s.loadCase(ctx, prj, "f1", ""); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing reconciliation: %v", err)
	}
	put(storage.KReconciliation, "rec1", domain.Reconciliation{ID: "rec1", ProjectID: prj, RuleSetID: "rs_gone"})
	if _, err := s.loadCase(ctx, prj, "f1", ""); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing rule set: %v", err)
	}
	bad := rs
	bad.ID, bad.Spec = "rs_bad", json.RawMessage("[]")
	put(storage.KRuleSet, bad.ID, bad)
	put(storage.KReconciliation, "rec1", domain.Reconciliation{ID: "rec1", ProjectID: prj, RuleSetID: bad.ID})
	if _, err := s.loadCase(ctx, prj, "f1", ""); err == nil {
		t.Fatal("unreadable rule set must fail")
	}
}

// Investigation needs authority, a reproducible case, and AI only when enabled; a failing
// provider is inconclusive (AI output is never trusted).
func TestPathsInvestigateRefusals(t *testing.T) {
	pathsNeedEngine(t)
	s, prj, rs := pathsRecEnv(t)
	ctx := context.Background()
	dev := pathsAs("dev")
	if _, err := s.Investigate(pathsAs("mallory"), prj, "f1", InvestigateRequest{}); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member: %v", err)
	}
	if _, err := s.Investigate(dev, prj, "f_missing", InvestigateRequest{}); pathsCode(err) != CodeNotFound {
		t.Fatalf("missing finding: %v", err)
	}
	// A finding of a run over an empty ledger: the case is reproducible.
	rec := domain.Reconciliation{ID: "rec1", ProjectID: prj, RuleSetID: rs.ID, Sources: []string{"erp", "warehouse"}, Cutoff: "2026-12-19T10:00:00Z", EventsDigest: "sha256:empty", State: domain.RecCompleted}
	fnd := domain.FindingRecord{ID: "f1", ProjectID: prj, ReconciliationID: rec.ID, LogicalID: "order_line:x", Category: "SOURCE_GAP",
		Finding: json.RawMessage(`{"finding_id":"f1","signature":"sig","category":"SOURCE_GAP","status":"open","logical_id":"order_line:x","entity_type":"order_line","rule_id":"warehouse-reserved-eq-erp-qty","rule_version":1,"severity":"high","revision":1,"supersedes":null,"cutoff":"2026-12-19T10:00:00Z","comparable_cutoff":"2026-12-19T10:00:00Z","reason":"no complete read","unknowns":[],"occurrences":[],"evidence":[]}`)}
	if err := s.Store.Put(ctx, storage.KReconciliation, prj, rec.ID, rec); err != nil {
		t.Fatal(err)
	}
	if err := s.Store.Put(ctx, storage.KFinding, prj, fnd.ID, fnd); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Investigate(dev, prj, fnd.ID, InvestigateRequest{UseAI: true}); pathsCode(err) != CodePolicyDenied {
		t.Fatalf("AI disabled: %v", err)
	}
	var pr domain.Project
	if err := s.Store.Get(ctx, storage.KProject, prj, prj, &pr); err != nil {
		t.Fatal(err)
	}
	pr.AIEnabled, pr.AIProvider = true, "local"
	if err := s.Store.Put(ctx, storage.KProject, prj, prj, pr); err != nil {
		t.Fatal(err)
	}
	s.AI = pathsFailingAI{}
	if _, err := s.Investigate(dev, prj, fnd.ID, InvestigateRequest{UseAI: true}); pathsCode(err) != CodeInconclusive || !strings.Contains(err.Error(), "AI provider failed") {
		t.Fatalf("failing provider: %v", err)
	}
	f := pathsFaults(s)
	f.set("create:"+storage.KInvestigation, errPathsStore)
	if _, err := s.Investigate(dev, prj, fnd.ID, InvestigateRequest{}); !errors.Is(err, errPathsStore) {
		t.Fatalf("store failure: %v", err)
	}
}
