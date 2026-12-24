package service

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func pathsNeedEngine(t *testing.T) {
	t.Helper()
	if os.Getenv("SF_ENGINE_BIN") == "" {
		t.Skip("SF_ENGINE_BIN not set (build the engine: just engine)")
	}
}

// pathsS1Rules is the S1 rule document of the testdata fixture.
func pathsS1Rules(t *testing.T) RuleDoc {
	t.Helper()
	raw, err := os.ReadFile("testdata/s1/rules.json")
	if err != nil {
		t.Fatal(err)
	}
	var d RuleDoc
	if err := json.Unmarshal(raw, &d); err != nil {
		t.Fatal(err)
	}
	return d
}

// pathsRulesEnv is a project owned by alice with reviewer bob; the clock is fixed.
func pathsRulesEnv(t *testing.T) (*Service, string) {
	t.Helper()
	s := newBareSvc(t)
	now := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	prj, err := s.CreateProject(pathsAs("alice"), CreateProject{Name: "paths-rules"})
	if err != nil {
		t.Fatal(err)
	}
	if err := s.AddMember(pathsAs("alice"), prj.ID, "bob", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	return s, prj.ID
}

// The engine receives only the rule sections that are present.
func TestPathsEngineRulesIncludesPresentSections(t *testing.T) {
	m := RuleDoc{Version: 2, Conversions: json.RawMessage("[1]"), Authorities: json.RawMessage("[]")}.engineRules()
	if m["version"] != 2 || m["conversions"] == nil || m["authorities"] == nil {
		t.Fatalf("sections: %v", m)
	}
	for _, k := range []string{"entityTypes", "invariants"} {
		if _, ok := m[k]; ok {
			t.Fatalf("absent section %s passed to the engine", k)
		}
	}
}

// Rule sets are validated data (SF-FR-10): a name, entity types and invariants are required,
// versions count up per name, and a malformed catalog makes the version invalid.
func TestPathsCreateRuleSetValidation(t *testing.T) {
	pathsNeedEngine(t)
	s, prj := pathsRulesEnv(t)
	alice := pathsAs("alice")
	doc := pathsS1Rules(t)

	if _, err := s.CreateRuleSet(pathsAs("mallory"), prj, doc); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member: %v", err)
	}
	blank := doc
	blank.Name = "   "
	if _, err := s.CreateRuleSet(alice, prj, blank); pathsCode(err) != CodeInvalidInput || !strings.Contains(err.Error(), "name") {
		t.Fatalf("blank name: %v", err)
	}
	noInv := doc
	noInv.Invariants = nil
	if _, err := s.CreateRuleSet(alice, prj, noInv); pathsCode(err) != CodeInvalidInput || !strings.Contains(err.Error(), "invariants") {
		t.Fatalf("no invariants: %v", err)
	}
	v1, err := s.CreateRuleSet(alice, prj, doc)
	if err != nil || v1.Version != 1 || v1.Status != "draft" || v1.Hash == "" {
		t.Fatalf("v1: %+v %v", v1, err)
	}
	badCat := doc
	badCat.Catalog = json.RawMessage(`"not an object"`)
	v2, err := s.CreateRuleSet(alice, prj, badCat)
	if pathsCode(err) != CodeInvalidInput || !strings.Contains(err.Error(), "catalog") {
		t.Fatalf("bad catalog: %v", err)
	}
	if v2.Version != 2 || v2.Status != "invalid" || len(v2.Errors) == 0 {
		t.Fatalf("invalid version must be stored as invalid: %+v", v2)
	}
	// An entity type mapping the pipeline cannot parse is reported as a rule error.
	badET := doc
	badET.Name = "broken-mapping"
	badET.EntityTypes = json.RawMessage(`{"order_line":{"key":"not-a-list","sources":{"erp":{}}}}`)
	rs, err := s.CreateRuleSet(alice, prj, badET)
	if pathsCode(err) != CodeInvalidInput || rs.Status != "invalid" {
		t.Fatalf("unparsable mapping: %+v %v", rs, err)
	}
	// A store failure while saving is returned, not swallowed.
	f := pathsFaults(s)
	f.set("create:"+storage.KRuleSet, errPathsStore)
	if _, err := s.CreateRuleSet(alice, prj, doc); !errors.Is(err, errPathsStore) {
		t.Fatalf("store failure: %v", err)
	}
	f.set("create:"+storage.KRuleSet, nil)

	all, err := s.ListRuleSets(alice, prj)
	if err != nil || len(all) != 3 {
		t.Fatalf("list: %d %v", len(all), err)
	}
	if _, err := s.ListRuleSets(pathsAs("mallory"), prj); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member list: %v", err)
	}
	got, err := s.GetRuleSet(alice, prj, v1.ID)
	if err != nil || got.ID != v1.ID {
		t.Fatalf("get: %+v %v", got, err)
	}
	if _, err := s.GetRuleSet(pathsAs("mallory"), prj, v1.ID); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member get: %v", err)
	}
}

// Approval is four-eyes unless both policy and deployment allow self-approval, which is
// audited; invalid rule sets are never approved and re-approving is a no-op.
func TestPathsApproveRuleSetPaths(t *testing.T) {
	s, prj := pathsRulesEnv(t)
	ctx := context.Background()
	for id, st := range map[string]string{"rs_inv": "invalid", "rs_draft": "draft", "rs_self": "draft"} {
		rs := domain.RuleSet{ID: id, ProjectID: prj, Name: id, Version: 1, Status: st, CreatedBy: "alice", CreatedAt: s.Now()}
		if err := s.Store.Put(ctx, storage.KRuleSet, prj, id, rs); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ApproveRuleSet(pathsAs("mallory"), prj, "rs_draft"); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member: %v", err)
	}
	if _, err := s.ApproveRuleSet(pathsAs("bob"), prj, "rs_inv"); pathsCode(err) != CodeInvalidInput {
		t.Fatalf("invalid: %v", err)
	}
	if _, err := s.ApproveRuleSet(pathsAs("alice"), prj, "rs_draft"); pathsCode(err) != CodePolicyDenied {
		t.Fatalf("author approving: %v", err)
	}
	rs, err := s.ApproveRuleSet(pathsAs("bob"), prj, "rs_draft")
	if err != nil || rs.Status != "approved" || rs.ApprovedBy != "bob" {
		t.Fatalf("approve: %+v %v", rs, err)
	}
	again, err := s.ApproveRuleSet(pathsAs("alice"), prj, "rs_draft")
	if err != nil || again.ApprovedBy != "bob" {
		t.Fatalf("re-approval must keep the first approval: %+v %v", again, err)
	}
	// Self-approval when the deployment and the project policy both allow it.
	s.Cfg.AllowSelfApproval = true
	yes, no := true, false
	if _, err := s.SetPolicy(pathsAs("alice"), prj, PolicyUpdate{AllowSelfApproval: &yes, ExportAllowed: &no}); err != nil {
		t.Fatal(err)
	}
	self, err := s.ApproveRuleSet(pathsAs("alice"), prj, "rs_self")
	if err != nil || self.Status != "approved" || self.ApprovedBy != "alice" || self.PolicyVersion != 1 {
		t.Fatalf("self-approval: %+v %v", self, err)
	}
	evs, _ := s.Audit(pathsAs("alice"), prj, 0, 0)
	found := false
	for _, e := range evs {
		if e.Action == "rules.approve" && e.Object == "rs_self" && strings.Contains(string(e.Detail), `"self_approved":true`) {
			found = true
		}
	}
	if !found {
		t.Fatal("self-approval must be audited as such")
	}
	// The policy cannot be read: approval fails closed.
	f := pathsFaults(s)
	f.set("get:"+auth.KPolicy, errPathsStore)
	if _, err := s.ApproveRuleSet(pathsAs("bob"), prj, "rs_draft"); err == nil {
		t.Fatal("approval with an unreadable policy must fail")
	}
}

// Crosswalk revisions: entries are validated against the project's entity types, merged or
// replaced, conflicts in overlapping validity are refused (SF-FR-11), and old revisions stay
// readable.
func TestPathsCrosswalkRevisions(t *testing.T) {
	s, prj := pathsRulesEnv(t)
	ctx := context.Background()
	alice := pathsAs("alice")
	if _, err := s.GetCrosswalk(pathsAs("mallory"), prj); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member: %v", err)
	}
	if _, err := s.AddCrosswalk(pathsAs("mallory"), prj, nil, false, ""); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member add: %v", err)
	}
	bad := []struct {
		name string
		e    domain.CrosswalkEntry
		want string
	}{
		{"missing ids", domain.CrosswalkEntry{Source: "erp"}, "required"},
		{"bad status", domain.CrosswalkEntry{Source: "erp", ExternalID: "1", LogicalID: "order_line:1", Status: "maybe"}, "status"},
		{"no entity type", domain.CrosswalkEntry{Source: "erp", ExternalID: "1", LogicalID: "plain"}, "<entityType>:<key>"},
		{"bad bound", domain.CrosswalkEntry{Source: "erp", ExternalID: "1", LogicalID: "order_line:1", ValidFrom: "yesterday"}, "validity bound"},
		{"bad upper bound", domain.CrosswalkEntry{Source: "erp", ExternalID: "1", LogicalID: "order_line:1", ValidTo: "soon"}, "validity bound"},
		{"empty window", domain.CrosswalkEntry{Source: "erp", ExternalID: "1", LogicalID: "order_line:1", ValidFrom: "2026-02-01", ValidTo: "2026-01-01"}, "validFrom must be before validTo"},
	}
	for _, c := range bad {
		_, err := s.AddCrosswalk(alice, prj, []domain.CrosswalkEntry{c.e}, false, "")
		if pathsCode(err) != CodeInvalidInput || !strings.Contains(err.Error(), c.want) {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	// Without a rule set any entity type is accepted; the status defaults to approved.
	r1, err := s.AddCrosswalk(alice, prj, []domain.CrosswalkEntry{{Source: "erp", ExternalID: "A-1", LogicalID: "order_line:1", ValidFrom: "2026-01-01T00:00:00Z"}}, false, "initial")
	if err != nil || r1.Revision != 1 || r1.Entries[0].Status != "approved" {
		t.Fatalf("r1: %+v %v", r1, err)
	}
	// With a rule set, entity types and their sources are checked.
	rs := domain.RuleSet{ID: "rs_xw", ProjectID: prj, Name: "x", Version: 1, Status: "draft", Spec: pathsRuleSpec(t, "erp")}
	broken := domain.RuleSet{ID: "rs_xw_broken", ProjectID: prj, Name: "y", Version: 1, Status: "draft", Spec: json.RawMessage("[]")}
	odd := domain.RuleSet{ID: "rs_xw_odd", ProjectID: prj, Name: "z", Version: 1, Status: "draft", Spec: json.RawMessage(`{"entityTypes":[1]}`)}
	for _, r := range []domain.RuleSet{rs, broken, odd} {
		if err := s.Store.Put(ctx, storage.KRuleSet, prj, r.ID, r); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.AddCrosswalk(alice, prj, []domain.CrosswalkEntry{{Source: "erp", ExternalID: "B", LogicalID: "invoice:1"}}, false, ""); err == nil || !strings.Contains(err.Error(), "not declared") {
		t.Fatalf("undeclared entity type: %v", err)
	}
	if _, err := s.AddCrosswalk(alice, prj, []domain.CrosswalkEntry{{Source: "wms", ExternalID: "B", LogicalID: "order_line:1"}}, false, ""); err == nil || !strings.Contains(err.Error(), "does not map source") {
		t.Fatalf("unmapped source: %v", err)
	}
	// Conflicts with the existing approved entry in overlapping validity.
	if _, err := s.AddCrosswalk(alice, prj, []domain.CrosswalkEntry{{Source: "erp", ExternalID: "A-1", LogicalID: "order_line:2", ValidFrom: "2026-01-01T00:00:00Z"}}, false, ""); err != nil {
		// Same key (source, namespace, external id, validFrom) replaces the old entry.
		t.Fatalf("re-pointing the same key: %v", err)
	}
	if _, err := s.AddCrosswalk(alice, prj, []domain.CrosswalkEntry{{Source: "erp", ExternalID: "A-1", LogicalID: "order_line:3", ValidFrom: "2026-03-01"}}, false, ""); err == nil || !strings.Contains(err.Error(), "maps to") {
		t.Fatalf("external id mapped twice: %v", err)
	}
	if _, err := s.AddCrosswalk(alice, prj, []domain.CrosswalkEntry{{Source: "erp", ExternalID: "A-9", LogicalID: "order_line:2"}}, false, ""); err == nil || !strings.Contains(err.Error(), "both map to") {
		t.Fatalf("logical id mapped twice: %v", err)
	}
	// Disjoint validity and candidate entries do not conflict.
	r3, err := s.AddCrosswalk(alice, prj, []domain.CrosswalkEntry{
		{Source: "erp", ExternalID: "A-1", LogicalID: "order_line:4", ValidFrom: "2025-01-01", ValidTo: "2025-12-31"},
		{Source: "erp", ExternalID: "A-1", LogicalID: "order_line:5", Status: "candidate"},
	}, false, "")
	if err != nil || r3.Revision != 3 || len(r3.Entries) != 3 {
		t.Fatalf("r3: %+v %v", r3, err)
	}
	// Replace drops everything not in the new set.
	r4, err := s.AddCrosswalk(alice, prj, []domain.CrosswalkEntry{{Source: "erp", ExternalID: "Z", LogicalID: "order_line:9"}}, true, "reset")
	if err != nil || r4.Revision != 4 || r4.Parent != 3 || len(r4.Entries) != 1 {
		t.Fatalf("replace: %+v %v", r4, err)
	}
	cur, err := s.GetCrosswalk(alice, prj)
	if err != nil || cur.Revision != 4 {
		t.Fatalf("latest: %+v %v", cur, err)
	}
	old, err := s.crosswalkRevision(ctx, prj, 1)
	if err != nil || len(old.Entries) != 1 || old.Entries[0].LogicalID != "order_line:1" {
		t.Fatalf("revision 1 must stay immutable: %+v %v", old, err)
	}
	if empty, err := s.crosswalkRevision(ctx, prj, 0); err != nil || len(empty.Entries) != 0 {
		t.Fatalf("revision 0: %+v %v", empty, err)
	}
	if _, err := s.crosswalkRevision(ctx, prj, 99); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing revision: %v", err)
	}
	// Store failures surface.
	f := pathsFaults(s)
	f.set("list:"+storage.KCrosswalk, errPathsStore)
	if _, err := s.crosswalkRevision(ctx, prj, 1); !errors.Is(err, errPathsStore) {
		t.Fatalf("revision list failure: %v", err)
	}
	if _, err := s.GetCrosswalk(alice, prj); !errors.Is(err, errPathsStore) {
		t.Fatalf("latest list failure: %v", err)
	}
	if _, err := s.AddCrosswalk(alice, prj, []domain.CrosswalkEntry{{Source: "erp", ExternalID: "Q", LogicalID: "order_line:7"}}, false, ""); !errors.Is(err, errPathsStore) {
		t.Fatalf("add with list failure: %v", err)
	}
	f.set("list:"+storage.KCrosswalk, nil)
	f.set("create:"+storage.KCrosswalk, errPathsStore)
	if _, err := s.AddCrosswalk(alice, prj, []domain.CrosswalkEntry{{Source: "erp", ExternalID: "Q", LogicalID: "order_line:7"}}, false, ""); !errors.Is(err, errPathsStore) {
		t.Fatalf("create failure: %v", err)
	}
	f.set("create:"+storage.KCrosswalk, nil)
	f.set("list:"+storage.KRuleSet, errPathsStore)
	if _, err := s.AddCrosswalk(alice, prj, []domain.CrosswalkEntry{{Source: "erp", ExternalID: "Q", LogicalID: "order_line:7"}}, false, ""); !errors.Is(err, errPathsStore) {
		t.Fatalf("rule set list failure: %v", err)
	}
}

// Overlap detection ignores entries with unparsable bounds and pairs without a new entry.
func TestPathsCrosswalkOverlapEdges(t *testing.T) {
	old := domain.CrosswalkEntry{Source: "erp", ExternalID: "1", LogicalID: "o:1", Status: "approved"}
	oldDup := domain.CrosswalkEntry{Source: "erp", ExternalID: "1", LogicalID: "o:2", Status: "approved"}
	if p := crosswalkOverlap([]domain.CrosswalkEntry{old, oldDup}, nil); p != "" {
		t.Fatalf("conflicts between existing entries are not re-reported: %s", p)
	}
	broken := domain.CrosswalkEntry{Source: "erp", ExternalID: "1", LogicalID: "o:3", Status: "approved", ValidFrom: "bad"}
	if p := crosswalkOverlap([]domain.CrosswalkEntry{old, broken}, []domain.CrosswalkEntry{broken}); p != "" {
		t.Fatalf("unparsable bound: %s", p)
	}
	if p := crosswalkOverlap([]domain.CrosswalkEntry{broken, old}, []domain.CrosswalkEntry{broken}); p != "" {
		t.Fatalf("unparsable first bound: %s", p)
	}
	if b, err := parseBound("2026-01-02"); err != nil || b.Day() != 2 {
		t.Fatalf("date bound: %v %v", b, err)
	}
}

// Match candidates are listed by decision and reviewed by a human; acceptance writes an
// approved crosswalk entry, a decided candidate cannot flip.
func TestPathsMatchCandidateReview(t *testing.T) {
	s, prj := pathsRulesEnv(t)
	ctx := context.Background()
	alice := pathsAs("alice")
	for _, c := range []domain.MatchCandidate{
		{ID: "mc_1", ProjectID: prj, Source: "erp", ExternalID: "E-1", LogicalID: "order_line:1", Score: 0.9, Decision: "pending"},
		{ID: "mc_2", ProjectID: prj, Source: "erp", ExternalID: "E-2", LogicalID: "order_line:2", Score: 0.5, Decision: "pending"},
		{ID: "mc_3", ProjectID: prj, Source: "erp", ExternalID: "E-3", LogicalID: "order_line:1", Score: 0.4, Decision: "pending"},
	} {
		if err := s.Store.Put(ctx, storage.KCandidate, prj, c.ID, c); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.ListCandidates(pathsAs("mallory"), prj, ""); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member: %v", err)
	}
	all, err := s.ListCandidates(alice, prj, "")
	if err != nil || len(all) != 3 {
		t.Fatalf("list: %d %v", len(all), err)
	}
	if _, err := s.ReviewCandidate(pathsAs("mallory"), prj, "mc_1", "accept"); pathsCode(err) != CodeNotFound {
		t.Fatalf("non-member review: %v", err)
	}
	if _, err := s.ReviewCandidate(alice, prj, "mc_1", "maybe"); pathsCode(err) != CodeInvalidInput {
		t.Fatalf("bad decision: %v", err)
	}
	if _, err := s.ReviewCandidate(alice, prj, "mc_missing", "accept"); !errors.Is(err, storage.ErrNotFound) {
		t.Fatalf("missing candidate: %v", err)
	}
	c, err := s.ReviewCandidate(alice, prj, "mc_1", "accept")
	if err != nil || c.Decision != "accepted" || c.ReviewedBy != "alice" {
		t.Fatalf("accept: %+v %v", c, err)
	}
	xw, _ := s.GetCrosswalk(alice, prj)
	if xw.Revision != 1 || len(xw.Entries) != 1 || xw.Entries[0].ReviewID != "mc_1" || xw.Entries[0].Confidence != "reviewed" {
		t.Fatalf("accepted candidate must write a reviewed entry: %+v", xw)
	}
	// Accepting again is idempotent in decision; flipping is a conflict.
	if _, err := s.ReviewCandidate(alice, prj, "mc_1", "reject"); pathsCode(err) != CodeConflict {
		t.Fatalf("flip: %v", err)
	}
	if c, err := s.ReviewCandidate(alice, prj, "mc_2", "reject"); err != nil || c.Decision != "rejected" {
		t.Fatalf("reject: %+v %v", c, err)
	}
	pending, err := s.ListCandidates(alice, prj, "pending")
	if err != nil || len(pending) != 1 || pending[0].ID != "mc_3" {
		t.Fatalf("pending filter: %+v %v", pending, err)
	}
	// Accepting a candidate whose logical id is already mapped by another external id fails
	// at the crosswalk, after the decision is recorded.
	if _, err := s.ReviewCandidate(alice, prj, "mc_3", "accept"); pathsCode(err) != CodeInvalidInput {
		t.Fatalf("conflicting acceptance: %v", err)
	}
}
