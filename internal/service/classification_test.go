package service_test

import (
	"archive/zip"
	"bytes"
	"io"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

func piiERPSpec() domain.SourceSpec {
	s := erpSpec()
	s.Fields = map[string]domain.FieldDef{"order_no": {Type: "id"}, "line": {Type: "id"}, "qty": {Type: "integer"}, "status": {Type: "string"}, "customer_email": {Type: "string"}}
	s.FieldClassifications = map[string]string{"customer_email": "pii", "qty": "money"}
	return s
}

func bundleFiles(t *testing.T, z []byte) map[string]string {
	t.Helper()
	r, err := zip.NewReader(bytes.NewReader(z), int64(len(z)))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, f := range r.File {
		rc, err := f.Open()
		if err != nil {
			t.Fatal(err)
		}
		b, _ := io.ReadAll(rc)
		rc.Close()
		out[f.Name] = string(b)
	}
	return out
}

// Fields declared pii/secret never leave in clear text: exported events and views carry a
// token instead, events keep the real (restricted) classification, and the bundle still
// replays when the finding does not depend on them.
func TestExportTokenizesRestrictedFields(t *testing.T) {
	c := setupS1PlanWith(t, "testdata/s1-pii", piiERPSpec(), wmsSpec())
	approve(t, c, "approve", "export")
	b := m(c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{PlanID: c.plan.ID}))
	z, _, err := c.svc.DownloadBundle(c.alice, c.prj, b.ID)
	if err != nil {
		t.Fatal(err)
	}
	files := bundleFiles(t, z)
	for name, content := range files {
		if strings.Contains(content, "@example.test") {
			t.Fatalf("%s contains a clear-text restricted value", name)
		}
	}
	if !strings.Contains(files["events.jsonl"], "tok:") || !strings.Contains(files["views.jsonl"], "tok:") {
		t.Fatal("restricted fields were dropped silently instead of tokenized")
	}
	if !strings.Contains(files["events.jsonl"], `"classification":"restricted"`) {
		t.Fatal("events of a source with pii fields must be classified restricted")
	}
	rep := m(c.svc.Replay(c.alice, z, nil))
	if !rep.Valid || !rep.Trusted || !rep.FindingReproduced {
		t.Fatalf("replay of a tokenized bundle: %+v", rep)
	}
}

// When a restricted field is part of the finding itself, tokenizing would hide it in some
// files but not others: the export is refused.
func TestExportRefusesFindingOnRestrictedField(t *testing.T) {
	wms := wmsSpec()
	wms.FieldClassifications = map[string]string{"reserved_qty": "secret"}
	c := setupS1PlanWith(t, "testdata/s1", erpSpec(), wms)
	approve(t, c, "approve", "export")
	if _, err := c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{PlanID: c.plan.ID}); code(err) != service.CodePolicyDenied {
		t.Fatalf("export of a finding on a restricted field: %v", err)
	}
}

// A restricted field that is part of the
// entity key ends up inside identifiers (logical ids, graph node ids, replay.json, the
// manifest scope) where the quoted JSON value never appears. The leak check matches the
// bare value as a substring and covers the manifest, so the export is refused.
func TestExportRefusesRestrictedValueInsideIdentifiers(t *testing.T) {
	erp := erpSpec()
	erp.FieldClassifications = map[string]string{"order_no": "pii"}
	wms := wmsSpec()
	wms.FieldClassifications = map[string]string{"external_order_id": "pii"}
	c := setupS1PlanWith(t, "testdata/s1", erp, wms)
	approve(t, c, "approve", "export")
	b, err := c.svc.ExportBundle(c.alice, c.prj, service.ExportRequest{PlanID: c.plan.ID})
	if code(err) != service.CodePolicyDenied {
		if err == nil {
			z, _, _ := c.svc.DownloadBundle(c.alice, c.prj, b.ID)
			for name, content := range bundleFiles(t, z) {
				if strings.Contains(content, "10482") {
					t.Errorf("%s carries the clear restricted key value", name)
				}
			}
		}
		t.Fatalf("export with a restricted key field: %v", err)
	}
}
