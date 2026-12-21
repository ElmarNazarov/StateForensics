package service_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/prometheus/common/expfmt"

	"github.com/stateforensics/stateforensics/internal/telemetry"
	"github.com/stateforensics/stateforensics/internal/telemetry/telemetrytest"
)

const canaryERP = "order_no,line,qty,status,updated_at\n9917001,1,10,APPROVED,2026-12-19T10:00:00Z\n9917002,1,5,APPROVED,2026-12-19T10:00:00Z\n9917003,x,bad,APPROVED,2026-12-19T10:00:00Z\n"
const canaryWMS = `{"order_no":"9917001","line":1,"qty":10,"status":"RESERVED","updated_at":"2026-12-19T10:00:00Z"}` + "\n"

// SF-FR-38 / §11: ingest outcomes, findings by category (pending/confirmed rates), job
// outcomes and evidence bytes are counted with project/source ids and enums only; none of the
// business keys of the ingested records (order numbers) or the operator's source names
// appear in the exposition.
func TestIngestAndReconcileMetricsAreSanitized(t *testing.T) {
	w := setup(t, canaryERP, canaryWMS)
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	w.reconcile(t, "2026-12-19T11:00:00Z")
	reg := w.svc.Metrics.Registry()
	if v := telemetrytest.Value(t, reg, telemetry.MIngestRecords, map[string]string{"project": w.project, "source": w.erp.ID, "outcome": "accepted"}); v != 2 {
		t.Errorf("erp accepted = %v, want 2", v)
	}
	if v := telemetrytest.Value(t, reg, telemetry.MIngestRecords, map[string]string{"project": w.project, "source": w.erp.ID, "outcome": "quarantined"}); v != 1 {
		t.Errorf("erp quarantined = %v, want 1", v)
	}
	if v := telemetrytest.Value(t, reg, telemetry.MIngestBatches, map[string]string{"project": w.project, "source": w.wms.ID}); v != 1 {
		t.Errorf("wms batches = %v, want 1", v)
	}
	if v := telemetrytest.Value(t, reg, telemetry.MGapsDetected, map[string]string{"project": w.project, "source": w.erp.ID}); v < 1 {
		t.Errorf("quarantine gap not counted: %v", v)
	}
	total := 0.0
	for cat, n := range w.lastCounts {
		got := telemetrytest.Value(t, reg, telemetry.MFindings, map[string]string{"project": w.project, "category": cat})
		if got != float64(n) {
			t.Errorf("findings %s = %v, want %d", cat, got, n)
		}
		total += got
	}
	if total == 0 {
		t.Fatal("no findings counted")
	}
	if v := telemetrytest.Value(t, reg, telemetry.MJobsFinished, map[string]string{"kind": "reconcile", "state": "SUCCEEDED", "code": "none"}); v != 1 {
		t.Errorf("reconcile jobs = %v", v)
	}
	if v := telemetrytest.Value(t, reg, telemetry.MArtifactBytes, map[string]string{"class": "sanitized"}); v <= 0 {
		t.Errorf("artifact bytes = %v", v)
	}
	var buf bytes.Buffer
	mfs, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	enc := expfmt.NewEncoder(&buf, expfmt.NewFormat(expfmt.TypeTextPlain))
	for _, mf := range mfs {
		if err := enc.Encode(mf); err != nil {
			t.Fatal(err)
		}
	}
	text := buf.String()
	for _, leak := range []string{"9917001", "9917002", "9917003", `"erp"`, `"wms"`, "order_line", "RESERVED"} {
		if strings.Contains(text, leak) {
			t.Fatalf("metrics exposition carries business data %q", leak)
		}
	}
	_ = context.Background()
}
