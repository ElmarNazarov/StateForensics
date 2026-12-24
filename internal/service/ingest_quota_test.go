package service_test

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
	"github.com/stateforensics/stateforensics/internal/telemetry/telemetrytest"
)

// Project ingest quotas (§11 quarantine overflow / CDC lag, §17.3 storage budgets; SF-NFR-09,
// SF-NFR-03, SF-NFR-15, SF-FR-38): refusal with an open gap, backpressure at a page boundary,
// never a silently dropped record.

func wmsLines(n int, undeclared map[int]bool) string {
	var b strings.Builder
	for i := 1; i <= n; i++ {
		extra := ""
		if undeclared[i] {
			extra = `,"undeclared":"x"`
		}
		fmt.Fprintf(&b, `{"event_id":"W-%d","external_order_id":"%d","line_no":"1","reserved_qty":"%d","ts":"2026-12-19T10:00:05Z"%s}`+"\n", i, 10480+i, i, extra)
	}
	return b.String()
}

type quotaWorld struct {
	svc     *service.Service
	alice   context.Context
	project string
	src     domain.Source
	dir     string
}

func newQuotaWorld(t *testing.T, body string) *quotaWorld {
	t.Helper()
	dir := t.TempDir()
	svc := newSvcAt(t, dir)
	alice := as("alice")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "quotas"}))
	src := m(svc.CreateSource(alice, prj.ID, wmsSpec()))
	approveSrc(t, svc, alice, prj.ID, src.ID)
	put(t, dir, "wms_reservations.jsonl", body)
	return &quotaWorld{svc: svc, alice: alice, project: prj.ID, src: src, dir: dir}
}

func (w *quotaWorld) setLimits(t *testing.T, l domain.ProjectLimits) service.ProjectLimitsView {
	t.Helper()
	return m(w.svc.SetProjectLimits(w.alice, w.project, l))
}

func (w *quotaWorld) quotaGaps(t *testing.T) (open []domain.Gap, closed []domain.Gap) {
	t.Helper()
	for _, g := range m(w.svc.ListGaps(w.alice, w.project, w.src.ID)) {
		if g.Kind != service.GapQuota {
			continue
		}
		if g.ClosedAt == nil && !g.Resolved {
			open = append(open, g)
		} else {
			closed = append(closed, g)
		}
	}
	return open, closed
}

func (w *quotaWorld) coverage(t *testing.T) string {
	t.Helper()
	cm := m(w.svc.CoverageForTest(w.alice, w.project, []string{w.src.Spec.SourceID}, "2026-12-19T11:00:00Z"))
	st, _ := cm[w.src.Spec.SourceID].(map[string]any)["status"].(string)
	return st
}

func (w *quotaWorld) cursor(t *testing.T) string {
	t.Helper()
	cps := m(w.svc.ListCheckpoints(w.alice, w.project, w.src.ID))
	if len(cps) != 1 {
		t.Fatalf("checkpoints: %+v", cps)
	}
	return cps[0].Cursor
}

func (w *quotaWorld) audited(t *testing.T, action string) bool {
	t.Helper()
	evs, err := w.svc.Audit(w.alice, w.project, 0, 10000)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range evs {
		if e.Action == action {
			return true
		}
	}
	return false
}

func quotaErr(t *testing.T, err error, quota string) {
	t.Helper()
	e := service.AsError(err)
	if err == nil || e == nil || e.Code != service.CodeResourceLimit || e.Status != 429 || !strings.Contains(e.Message, quota) {
		t.Fatalf("want RESOURCE_LIMIT/429 naming %s, got %v", quota, err)
	}
}

// A read that starts over a quota is refused before anything is read: RESOURCE_LIMIT (429),
// an open quota gap (repeated refusals reuse it), the source not complete, the refusal
// audited and counted. A later full read with room closes the gap.
func TestIngestOverStorageQuotaIsRefusedWithOpenGap(t *testing.T) {
	w := newQuotaWorld(t, wmsLines(3, nil))
	r := m(w.svc.Ingest(w.alice, w.project, w.src.ID, 0))
	if r.Batch.Bytes <= 0 || r.Batch.Accepted != 3 {
		t.Fatalf("first read: accepted %d bytes %d", r.Batch.Accepted, r.Batch.Bytes)
	}
	if w.coverage(t) != "complete" {
		t.Fatalf("a complete read must be complete, got %s", w.coverage(t))
	}
	v := w.setLimits(t, domain.ProjectLimits{StorageBytes: r.Batch.Bytes})
	if v.StorageBytes != r.Batch.Bytes || v.StorageBytesUsed < r.Batch.Bytes || v.StorageRecordBytes != r.Batch.Bytes {
		t.Fatalf("limits view: %+v (batch bytes %d)", v, r.Batch.Bytes)
	}
	put(t, w.dir, "wms_reservations.jsonl", wmsLines(4, nil))
	w.svc.Now = func() time.Time { return fixed.Add(time.Minute) }
	_, err := w.svc.Ingest(w.alice, w.project, w.src.ID, 0)
	quotaErr(t, err, service.QuotaStorageBytes)
	if _, err := w.svc.Ingest(w.alice, w.project, w.src.ID, 0); err == nil {
		t.Fatal("second read over quota must be refused too")
	}
	open, _ := w.quotaGaps(t)
	if len(open) != 1 || open[0].From != service.QuotaStorageBytes {
		t.Fatalf("want one open storage_bytes quota gap (refusals reuse it), got %+v", open)
	}
	if st := w.coverage(t); st != "gap" {
		t.Fatalf("a source with a refused read must not be complete, got %s", st)
	}
	src := m(w.svc.GetSource(w.alice, w.project, w.src.ID))
	if src.QuotaLimited != service.QuotaStorageBytes || src.QuotaLimitedAt == nil {
		t.Fatalf("source must show the quota that refused its read: %+v", src)
	}
	if bs := m(w.svc.ListBatches(w.alice, w.project, w.src.ID)); len(bs) != 1 {
		t.Fatalf("a refused read must not record a batch, got %d", len(bs))
	}
	if !w.audited(t, "source.ingest.refused") {
		t.Fatal("refusal not audited")
	}
	reg := w.svc.Metrics.Registry()
	if v := telemetrytest.Value(t, reg, telemetry.MIngestQuotaRefused, map[string]string{"project": w.project, "quota": "storage_bytes", "kind": "pull"}); v != 2 {
		t.Fatalf("refused counter = %v, want 2", v)
	}
	// Room again (limit lifted): the next full read of the changed file closes the quota gap.
	w.setLimits(t, domain.ProjectLimits{})
	w.svc.Now = func() time.Time { return fixed.Add(2 * time.Minute) }
	r = m(w.svc.Ingest(w.alice, w.project, w.src.ID, 0))
	if !r.Batch.FullRead {
		t.Fatalf("expected a full read: %+v", r.Batch)
	}
	open, closed := w.quotaGaps(t)
	if len(open) != 0 || len(closed) != 1 {
		t.Fatalf("the full read must close the quota gap: open %+v closed %+v", open, closed)
	}
	if src := m(w.svc.GetSource(w.alice, w.project, w.src.ID)); src.QuotaLimited != "" {
		t.Fatalf("quota_limited must clear after an unlimited read: %q", src.QuotaLimited)
	}
}

// A read that reaches a quota mid-run stops at the page boundary before reading the next page:
// the checkpoint covers only the appended page, the read is partial with a quota gap, the
// source shows it, and nothing read is lost. The ingest-bytes quota resets with the period.
func TestIngestBackpressureStopsBeforeNextPage(t *testing.T) {
	w := newQuotaWorld(t, wmsLines(4, nil))
	w.svc.Cfg.IngestPageRecords = 1
	w.setLimits(t, domain.ProjectLimits{IngestBytes: 1})
	r := m(w.svc.Ingest(w.alice, w.project, w.src.ID, 0))
	if r.Pages != 1 || r.Batch.Accepted != 1 || r.Batch.QuotaStopped != service.QuotaIngestBytes || r.Completeness != "gap" {
		t.Fatalf("backpressure: pages %d accepted %d stopped %q completeness %s", r.Pages, r.Batch.Accepted, r.Batch.QuotaStopped, r.Completeness)
	}
	if c := w.cursor(t); c != "1" {
		t.Fatalf("checkpoint must cover only the appended page, got %q", c)
	}
	open, _ := w.quotaGaps(t)
	if len(open) != 1 || open[0].From != service.QuotaIngestBytes {
		t.Fatalf("want an open ingest_bytes quota gap, got %+v", open)
	}
	src := m(w.svc.GetSource(w.alice, w.project, w.src.ID))
	if src.State != domain.SrcGapDetected || src.QuotaLimited != service.QuotaIngestBytes || src.Completeness != "gap" {
		t.Fatalf("source after backpressure: state %s quota_limited %q completeness %s", src.State, src.QuotaLimited, src.Completeness)
	}
	if st := w.coverage(t); st != "gap" {
		t.Fatalf("a read stopped by a quota must not be complete, got %s", st)
	}
	if !w.audited(t, "source.ingest.backpressure") {
		t.Fatal("backpressure not audited")
	}
	if v := telemetrytest.Value(t, w.svc.Metrics.Registry(), telemetry.MIngestBackpressure, map[string]string{"project": w.project, "quota": "ingest_bytes"}); v != 1 {
		t.Fatalf("backpressure counter = %v, want 1", v)
	}
	// Still in the same period: the next read starts over the quota and is refused.
	_, err := w.svc.Ingest(w.alice, w.project, w.src.ID, 0)
	quotaErr(t, err, service.QuotaIngestBytes)
	if c := w.cursor(t); c != "1" {
		t.Fatalf("a refused read must not move the checkpoint, got %q", c)
	}
	// The next period starts with no ingest bytes: the read continues at the checkpoint.
	w.svc.Now = func() time.Time { return fixed.Add(24 * time.Hour) }
	v := m(w.svc.GetProjectLimits(w.alice, w.project))
	if v.IngestBytesUsed != 0 || !v.IngestPeriodStart.Equal(time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)) || v.IngestPeriodSeconds != 86400 {
		t.Fatalf("new period: %+v", v)
	}
	r = m(w.svc.Ingest(w.alice, w.project, w.src.ID, 0))
	if r.Batch.Accepted != 1 || r.Batch.QuotaStopped != service.QuotaIngestBytes || w.cursor(t) != "2" {
		t.Fatalf("next period: accepted %d stopped %q cursor %s", r.Batch.Accepted, r.Batch.QuotaStopped, w.cursor(t))
	}
	// Nothing read was dropped: the ledger holds exactly the two appended records.
	total := 0
	for _, b := range m(w.svc.ListBatches(w.alice, w.project, w.src.ID)) {
		total += b.Accepted
	}
	if total != 2 {
		t.Fatalf("ledger records %d, want 2", total)
	}
}

// Quarantined records of a page already read are all kept, even past the quarantine quota;
// the read then stops before the next page and later reads are refused while the quota is
// reached.
func TestQuarantineQuotaKeepsReadPageAndStops(t *testing.T) {
	w := newQuotaWorld(t, wmsLines(4, map[int]bool{1: true, 2: true}))
	w.svc.Cfg.IngestPageRecords = 2
	w.setLimits(t, domain.ProjectLimits{QuarantineRecords: 1})
	r := m(w.svc.Ingest(w.alice, w.project, w.src.ID, 0))
	if r.Batch.Quarantined != 2 || r.Batch.Accepted != 0 || r.Batch.QuotaStopped != service.QuotaQuarantineRecords || r.Pages != 1 {
		t.Fatalf("quarantine quota: quarantined %d accepted %d stopped %q pages %d", r.Batch.Quarantined, r.Batch.Accepted, r.Batch.QuotaStopped, r.Pages)
	}
	if qs := m(w.svc.ListQuarantine(w.alice, w.project, w.src.ID)); len(qs) != 2 {
		t.Fatalf("both quarantined records of the read page must be kept, got %d", len(qs))
	}
	if c := w.cursor(t); c != "2" {
		t.Fatalf("checkpoint %q, want 2", c)
	}
	v := m(w.svc.GetProjectLimits(w.alice, w.project))
	if v.QuarantineRecords != 1 || v.QuarantineRecordsUsed != 2 {
		t.Fatalf("limits view: %+v", v)
	}
	_, err := w.svc.Ingest(w.alice, w.project, w.src.ID, 0)
	quotaErr(t, err, service.QuotaQuarantineRecords)
}

// Storage usage counts unexpired CAS artifacts plus ledger record bytes; expired artifacts do
// not count. A read over the storage quota is refused.
func TestStorageQuotaCountsUnexpiredArtifactsAndRecords(t *testing.T) {
	w := newQuotaWorld(t, wmsLines(2, nil))
	r := m(w.svc.Ingest(w.alice, w.project, w.src.ID, 0))
	before := m(w.svc.GetProjectLimits(w.alice, w.project))
	if before.StorageRecordBytes != r.Batch.Bytes {
		t.Fatalf("record bytes %d, want %d", before.StorageRecordBytes, r.Batch.Bytes)
	}
	ctx := context.Background()
	for i, a := range []domain.Artifact{
		{ID: "art_live", ProjectID: w.project, Bytes: 1000, ExpiresAt: fixed.Add(time.Hour), CreatedAt: fixed},
		{ID: "art_gone", ProjectID: w.project, Bytes: 5000, ExpiresAt: fixed.Add(-time.Hour), CreatedAt: fixed},
	} {
		a.Digest, a.Classification, a.Kind = fmt.Sprintf("sha256:%064d", i), "sanitized", "test"
		if err := w.svc.Store.Create(ctx, storage.KArtifact, w.project, a.ID, a); err != nil {
			t.Fatal(err)
		}
	}
	after := m(w.svc.GetProjectLimits(w.alice, w.project))
	if after.StorageArtifactBytes-before.StorageArtifactBytes != 1000 || after.StorageBytesUsed != after.StorageArtifactBytes+after.StorageRecordBytes {
		t.Fatalf("storage usage: before %+v after %+v", before, after)
	}
	w.setLimits(t, domain.ProjectLimits{StorageBytes: after.StorageBytesUsed})
	_, err := w.svc.Ingest(w.alice, w.project, w.src.ID, 0)
	quotaErr(t, err, service.QuotaStorageBytes)
}

// Ledger records that retention purges (superseded history) no longer count towards the
// project's storage quota.
func TestRetentionPurgeFreesStorageQuota(t *testing.T) {
	w := setup(t, s1ERP, `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}
`)
	w.ingest(t, w.wms)
	w.svc.Now = func() time.Time { return fixed.Add(10 * 24 * time.Hour) }
	put(t, w.dir, "wms_reservations.jsonl", `{"event_id":"W-3","external_order_id":"10482","line_no":"1","reserved_qty":"10","ts":"2026-12-29T10:00:05Z"}
`)
	w.ingest(t, w.wms)
	before := m(w.svc.GetProjectLimits(w.alice, w.project)).StorageRecordBytes
	w.svc.Now = func() time.Time { return fixed.Add(31 * 24 * time.Hour) }
	if n := w.svc.PurgeExpired(as("system"))["events"]; n != 1 {
		t.Fatalf("purge removed %d events, want the superseded W-1", n)
	}
	purged := w.source(t, w.wms).LedgerBytesPurged
	after := m(w.svc.GetProjectLimits(w.alice, w.project)).StorageRecordBytes
	if purged <= 0 || after != before-purged {
		t.Fatalf("storage record bytes before %d after %d purged %d", before, after, purged)
	}
}

// A webhook push over a quota is refused with 429 and not acknowledged: its replay keys are
// released, so the same signed delivery is accepted once there is room.
func TestWebhookOverQuotaRefusedAndRetryAccepted(t *testing.T) {
	svc := newSvc(t)
	ctx := as("alice")
	prj := m(svc.CreateProject(ctx, service.CreateProject{Name: "wh-quota"}))
	t.Setenv(sources.ProjectSecretEnvPrefix(prj.ID)+"WH_QUOTA", "whsec-quota")
	src := m(svc.CreateSource(ctx, prj.ID, webhookSpec("env://"+sources.ProjectSecretEnvPrefix(prj.ID)+"WH_QUOTA")))
	approveSrc(t, svc, ctx, prj.ID, src.ID)
	first := []byte(`{"event_id":"e-1","order_id":"A1"}`)
	if n, err := svc.ReceiveWebhook(ctx, prj.ID, src.ID, sources.SignWebhook([]byte("whsec-quota"), fixed, first), "n-1", first); err != nil || n != 1 {
		t.Fatalf("first delivery: n=%d err=%v", n, err)
	}
	m(svc.SetProjectLimits(ctx, prj.ID, domain.ProjectLimits{IngestBytes: 1}))
	second := []byte(`{"event_id":"e-2","order_id":"A2"}`)
	sig := sources.SignWebhook([]byte("whsec-quota"), fixed, second)
	_, err := svc.ReceiveWebhook(ctx, prj.ID, src.ID, sig, "n-2", second)
	quotaErr(t, err, service.QuotaIngestBytes)
	if v := telemetrytest.Value(t, svc.Metrics.Registry(), telemetry.MIngestQuotaRefused, map[string]string{"project": prj.ID, "quota": "ingest_bytes", "kind": "push"}); v != 1 {
		t.Fatalf("push refusals = %v, want 1", v)
	}
	if bs := m(svc.ListBatches(ctx, prj.ID, src.ID)); len(bs) != 1 {
		t.Fatalf("a refused push must not record a batch: %d batches", len(bs))
	}
	m(svc.SetProjectLimits(ctx, prj.ID, domain.ProjectLimits{}))
	if n, err := svc.ReceiveWebhook(ctx, prj.ID, src.ID, sig, "n-2", second); err != nil || n != 1 {
		t.Fatalf("retry of the refused delivery must be accepted: n=%d err=%v", n, err)
	}
}

// Limits are validated (no negative value, none above the deployment maximum), only a project
// admin sets them, every member reads them, and /v1/capabilities shows the deployment values.
func TestProjectQuotaLimitsValidationAndAuthz(t *testing.T) {
	svc := newSvc(t)
	svc.Cfg.IngestQuotas = service.IngestQuotas{QuarantineRecords: 100, StorageBytes: 1 << 20, IngestPeriod: time.Hour}
	alice, bob := as("alice"), as("bob")
	prj := m(svc.CreateProject(alice, service.CreateProject{Name: "limits"}))
	if err := svc.AddMember(alice, prj.ID, "bob", domain.RoleReviewer); err != nil {
		t.Fatal(err)
	}
	v := m(svc.GetProjectLimits(bob, prj.ID))
	if v.QuarantineRecords != 100 || v.QuarantineRecordsMax != 100 || v.StorageBytes != 1<<20 || v.IngestBytes != 0 || v.IngestBytesMax != 0 || v.IngestPeriodSeconds != 3600 {
		t.Fatalf("deployment defaults: %+v", v)
	}
	for name, l := range map[string]domain.ProjectLimits{
		"quarantine_records": {QuarantineRecords: -1},
		"storage_bytes":      {StorageBytes: 1<<20 + 1},
		"ingest_bytes":       {IngestBytes: -5},
	} {
		_, err := svc.SetProjectLimits(alice, prj.ID, l)
		if e := service.AsError(err); e == nil || e.Code != service.CodeInvalidInput || e.Fields[name] == "" {
			t.Errorf("%s: want INVALID_INPUT naming the field, got %v", name, err)
		}
	}
	if _, err := svc.SetProjectLimits(bob, prj.ID, domain.ProjectLimits{QuarantineRecords: 10}); code(err) != service.CodePolicyDenied {
		t.Fatalf("a reviewer must not set limits, got %v", err)
	}
	v = m(svc.SetProjectLimits(alice, prj.ID, domain.ProjectLimits{QuarantineRecords: 10, IngestBytes: 1 << 40}))
	if v.QuarantineRecords != 10 || v.StorageBytes != 1<<20 || v.IngestBytes != 1<<40 {
		t.Fatalf("project limits: %+v (ingest_bytes has no deployment maximum)", v)
	}
	c := svc.Capabilities(context.Background()).Limits
	if c.QuarantineRecordsMax != 100 || c.StorageBytesMax != 1<<20 || c.IngestBytesMax != 0 || c.IngestPeriodSeconds != 3600 {
		t.Fatalf("capabilities: %+v", c)
	}
}
