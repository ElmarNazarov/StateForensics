package service_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

// A sanitized bundle carries no clear identifier: logical ids, entity keys and event ids are
// project-keyed tokens, the finding, graph and hypotheses are re-derived from the tokenized
// evidence, tables come as Parquet too, and offline replay reproduces the finding and graph
// from the Parquet tables with identical digests. Tokens reverse only through the project.
func TestExportTokenizesIdentifiersAndReplaysFromParquet(t *testing.T) {
	c := setupS1Plan(t)
	approve(t, c, "approve", "export")
	b := m(c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{PlanID: c.plan.ID}))
	z, _, err := c.svc.DownloadBundle(c.alice, c.prj, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	files := bundleFiles(t, z)
	for name, content := range files {
		if strings.HasSuffix(name, ".parquet") {
			if !strings.HasPrefix(content, "PAR1") {
				t.Errorf("%s is not a Parquet file", name)
			}
			continue
		}
		for _, clear := range []string{"10482", "W-1", c.finding.LogicalID} {
			if strings.Contains(content, clear) {
				t.Errorf("%s carries the clear identifier %q", name, clear)
			}
		}
	}
	for _, want := range []string{"events.parquet", "views.parquet", "events.jsonl", "views.jsonl", "finding.json", "graph.json", "divergence.json"} {
		if _, ok := files[want]; !ok {
			t.Errorf("bundle lacks %s", want)
		}
	}
	var man struct {
		Scope  map[string]any    `json:"scope"`
		Policy map[string]string `json:"policy"`
	}
	if err := json.Unmarshal([]byte(files["manifest.json"]), &man); err != nil {
		t.Fatal(err)
	}
	lid, _ := man.Scope["logical_id"].(string)
	if !strings.HasPrefix(lid, "order_line:idt_") || !strings.HasPrefix(man.Policy["identifiers"], "tokenized") {
		t.Fatalf("manifest scope/policy: %v %v", man.Scope, man.Policy)
	}
	rep := m(c.svc.Replay(c.alice, z, nil))
	if !rep.Valid || !rep.Trusted || !rep.FindingReproduced || !rep.GraphDigestMatch || rep.ReproducedCategory != "CONFIRMED_MISMATCH" {
		t.Fatalf("replay of a tokenized bundle: %+v", rep)
	}
	if rep.TableDigestMatch == nil || !*rep.TableDigestMatch || len(rep.TablesRead) != 2 {
		t.Fatalf("replay did not read the Parquet tables back with identical digests: %+v", rep)
	}
	tok := strings.TrimPrefix(lid, "order_line:")
	res := m(c.svc.DetokenizeIdentifiers(c.alice, c.prj, service.DetokenizeRequest{Tokens: []string{tok, "idt_aaaa"}}))
	if res.Identifiers[tok] != strings.TrimPrefix(c.finding.LogicalID, "order_line:") || len(res.Unresolved) != 1 {
		t.Fatalf("detokenize: %+v (finding %s)", res, c.finding.LogicalID)
	}
	if _, err := c.svc.DetokenizeIdentifiers(as("mallory"), c.prj, service.DetokenizeRequest{Tokens: []string{tok}}); err == nil {
		t.Fatal("a non-member reversed an identifier token")
	}
	// The same project tokenizes the same identifier the same way in a later bundle.
	b2 := m(c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{FindingID: c.finding.ID}))
	z2, _, _ := c.svc.DownloadBundle(c.alice, c.prj, b2.ID)
	if !strings.Contains(bundleFiles(t, z2)["replay.json"], tok) {
		t.Fatal("identifier tokens are not stable across bundles of one project")
	}
}

// A finding of a category other than CONFIRMED_MISMATCH has no recovery plan; it is
// exported on a finding-scoped export approval by a reviewer other than the exporter, and
// replays to the same category. MATCHED/INFRA_ERROR are not cases and stay unsupported.
func TestFindingExportOfSourceGapFindingNeedsFindingApproval(t *testing.T) {
	wms := `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-19T10:00:05Z"}
{"event_id":"W-2","external_order_id":"10483","line_no":"1","reserved_qty":"5","ts":"2026-12-19T10:00:05Z","drift_column":"x"}
`
	w := setup(t, s1ERP, wms)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	w.reconcile(t, "2026-12-19T10:30:00Z")
	fs, _ := must2(w.svc.ListFindings(w.alice, w.project, service.FindingFilter{Category: "SOURCE_GAP"}))
	if len(fs) == 0 {
		t.Fatal("no SOURCE_GAP finding")
	}
	f := fs[0]
	if _, err := w.svc.ExportBundle(w.alice, w.project, service.ExportRequest{FindingID: f.ID}); code(err) != service.CodeApprovalRequired {
		t.Fatalf("export of a SOURCE_GAP finding without approval: %v", err)
	}
	if _, err := w.svc.ApproveFindingExport(w.alice, w.project, f.ID, service.ApprovalRequest{Decision: "approve", Scope: "lab_rehearsal"}); code(err) != service.CodeInvalidInput {
		t.Fatalf("finding approval with lab scope: %v", err)
	}
	bob := w.bob
	m(w.svc.ApproveFindingExport(bob, w.project, f.ID, service.ApprovalRequest{Decision: "approve"}))
	if _, err := w.svc.ExportBundle(bob, w.project, service.ExportRequest{FindingID: f.ID}); code(err) != service.CodeApprovalRequired {
		t.Fatalf("the approving reviewer exported on their own approval: %v", err)
	}
	b := m(w.svc.ExportBundle(w.alice, w.project, service.ExportRequest{FindingID: f.ID}))
	z, _, err := w.svc.DownloadBundle(w.alice, w.project, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	rep := m(w.svc.Replay(w.alice, z, nil))
	if !rep.Valid || !rep.Trusted || !rep.FindingReproduced || rep.ReproducedCategory != "SOURCE_GAP" {
		t.Fatalf("replay of a SOURCE_GAP bundle: %+v", rep)
	}
	// A policy change makes the approval stale, as for plan approvals: a new one is needed.
	no, yes := false, true
	m(w.svc.SetPolicy(w.alice, w.project, service.PolicyUpdate{ExpectedVersion: 0, AllowSelfApproval: &no, ExportAllowed: &yes}))
	if _, err := w.svc.ExportBundle(w.alice, w.project, service.ExportRequest{FindingID: f.ID}); code(err) != service.CodeApprovalRequired {
		t.Fatalf("export on an approval made under an earlier policy: %v", err)
	}
	m(w.svc.ApproveFindingExport(bob, w.project, f.ID, service.ApprovalRequest{Decision: "approve"}))
	m(w.svc.ExportBundle(w.alice, w.project, service.ExportRequest{FindingID: f.ID}))
	if err := w.svc.AddMember(w.alice, w.project, "carol", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	m(w.svc.ApproveFindingExport(as("carol"), w.project, f.ID, service.ApprovalRequest{Decision: "reject"}))
	if _, err := w.svc.ExportBundle(w.alice, w.project, service.ExportRequest{FindingID: f.ID}); code(err) != service.CodeApprovalRequired {
		t.Fatalf("export after a reviewer rejected it: %v", err)
	}
}
