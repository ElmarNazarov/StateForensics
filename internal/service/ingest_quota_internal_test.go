package service

import (
	"context"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
	"github.com/stateforensics/stateforensics/internal/telemetry/telemetrytest"
)

// Deployment ingest quotas come from SF_QUOTA_* (empty = unlimited, one-day period); invalid
// values stop start-up with a message naming the variable.
func TestParseIngestQuotas(t *testing.T) {
	q, err := ParseIngestQuotas("", "", "", "")
	if err != nil || q != (IngestQuotas{IngestPeriod: 24 * time.Hour}) {
		t.Fatalf("defaults: %+v %v", q, err)
	}
	q, err = ParseIngestQuotas("5000", "10GiB", "512 MiB", "1h")
	if err != nil || q.QuarantineRecords != 5000 || q.StorageBytes != 10<<30 || q.IngestBytes != 512<<20 || q.IngestPeriod != time.Hour {
		t.Fatalf("parsed: %+v %v", q, err)
	}
	for _, bad := range [][4]string{{"-1", "", "", ""}, {"", "lots", "", ""}, {"10KiB", "", "", ""}, {"", "", "-3", ""}, {"", "", "", "30s"}, {"", "", "", "yesterday"}, {"", "99999999999TiB", "", ""}} {
		if _, err := ParseIngestQuotas(bad[0], bad[1], bad[2], bad[3]); err == nil {
			t.Errorf("%q must be refused", bad)
		}
	}
}

// Ingest periods are aligned to the Unix epoch in UTC: one day runs from UTC midnight.
func TestIngestPeriodStartIsUTCAligned(t *testing.T) {
	s := &Service{Cfg: Config{IngestQuotas: IngestQuotas{IngestPeriod: 24 * time.Hour}}}
	at := time.Date(2026, 12, 19, 23, 30, 0, 0, time.FixedZone("UTC+3", 3*3600))
	if got := s.periodStart(at); !got.Equal(time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)) {
		t.Fatalf("day period start %v", got)
	}
	s.Cfg.IngestQuotas.IngestPeriod = time.Hour
	if got := s.periodStart(at); !got.Equal(time.Date(2026, 12, 19, 20, 0, 0, 0, time.UTC)) {
		t.Fatalf("hour period start %v", got)
	}
}

// A project value applies when set and within the deployment maximum; 0 is the deployment
// value; a deployment value of 0 is unlimited and caps nothing.
func TestEffectiveQuota(t *testing.T) {
	for _, c := range []struct{ project, deployment, want int64 }{{0, 0, 0}, {0, 100, 100}, {50, 100, 50}, {150, 100, 100}, {7, 0, 7}} {
		if got := effectiveQuota(c.project, c.deployment); got != c.want {
			t.Errorf("effectiveQuota(%d, %d) = %d, want %d", c.project, c.deployment, got, c.want)
		}
	}
	st := quotaState{limits: quotaLimits{QuotaQuarantineRecords: 3, QuotaStorageBytes: 100, QuotaIngestBytes: 0},
		usage: quotaUsage{QuarantineRecords: 1, ArtifactBytes: 40, RecordBytes: 40, PeriodBytes: 1 << 40}}
	if q := st.reached(0, 0); q != "" {
		t.Fatalf("under every limit, got %q (an unlimited quota never refuses)", q)
	}
	if q := st.reached(20, 0); q != QuotaStorageBytes {
		t.Fatalf("storage reached with the run's bytes, got %q", q)
	}
	if q := st.reached(0, 2); q != QuotaQuarantineRecords {
		t.Fatalf("quarantine reached with the run's records, got %q", q)
	}
	if q := st.reached(20, 2, QuotaIngestBytes); q != "" {
		t.Fatalf("only the named quotas are checked, got %q", q)
	}
}

// §13 alerts on storage quota and invariant drift: per-project ingest quota usage ratios
// (only quotas with a limit) and open confirmed mismatches (chain heads, not superseded, not
// dispositioned false_positive or expected_difference) are store-derived gauges.
func TestIngestQuotaAndInvariantDriftGauges(t *testing.T) {
	s := newBareSvc(t)
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	s.Now = func() time.Time { return now }
	s.Cfg.IngestQuotas = IngestQuotas{StorageBytes: 1000, IngestPeriod: 24 * time.Hour}
	bg := context.Background()
	const other = "prj_01jzzzzzzzzzzzzzzzzzzzzzzz"
	must(t, s.Store.Create(bg, storage.KProject, tPrj, tPrj, domain.Project{ID: tPrj, Name: "a", Limits: domain.ProjectLimits{QuarantineRecords: 4, IngestBytes: 400}}))
	must(t, s.Store.Create(bg, storage.KProject, other, other, domain.Project{ID: other, Name: "b"}))
	must(t, s.Store.Create(bg, storage.KSource, tPrj, "src_1", domain.Source{ID: "src_1", ProjectID: tPrj, LedgerBytesPurged: 50}))
	must(t, s.Store.Create(bg, storage.KBatch, tPrj, "bat_old", domain.IngestBatch{ID: "bat_old", SourceID: "src_1", Bytes: 300, CreatedAt: now.Add(-24 * time.Hour)}))
	must(t, s.Store.Create(bg, storage.KBatch, tPrj, "bat_new", domain.IngestBatch{ID: "bat_new", SourceID: "src_1", Bytes: 100, CreatedAt: now.Add(-time.Hour)}))
	must(t, s.Store.Create(bg, storage.KArtifact, tPrj, "art_1", domain.Artifact{ID: "art_1", ProjectID: tPrj, Bytes: 150, ExpiresAt: now.Add(time.Hour)}))
	must(t, s.Store.Create(bg, storage.KArtifact, tPrj, "art_2", domain.Artifact{ID: "art_2", ProjectID: tPrj, Bytes: 999, ExpiresAt: now.Add(-time.Hour)}))
	for i, st := range []string{"", "", "reprocessed"} {
		id := "qr_" + string(rune('a'+i))
		must(t, s.Store.Create(bg, storage.KQuarantine, tPrj, id, domain.QuarantineRecord{ID: id, SourceID: "src_1", Status: st, ExpiresAt: now.Add(time.Hour)}))
	}
	finding := func(id, cat string, superseded bool, review string) {
		t.Helper()
		must(t, s.Store.Create(bg, storage.KFinding, tPrj, id, domain.FindingRecord{ID: id, ProjectID: tPrj, Category: cat, Superseded: superseded, Review: review}))
	}
	finding("f1", "CONFIRMED_MISMATCH", false, "")
	finding("f2", "CONFIRMED_MISMATCH", false, "acknowledged")
	finding("f3", "CONFIRMED_MISMATCH", true, "")
	finding("f4", "CONFIRMED_MISMATCH", false, "false_positive")
	finding("f5", "POSSIBLE_MISMATCH", false, "")
	if err := s.EnableStateMetrics(0); err != nil {
		t.Fatal(err)
	}
	reg := s.Metrics.Registry()
	check := func(name string, labels map[string]string, want float64) {
		t.Helper()
		if got := telemetrytest.Value(t, reg, name, labels); got < want-1e-9 || got > want+1e-9 {
			t.Errorf("%s%v = %v, want %v", name, labels, got, want)
		}
	}
	// storage: 150 (unexpired artifact) + 400 batch bytes - 50 purged = 500 of 1000.
	check(telemetry.MIngestQuotaUsage, map[string]string{"project": tPrj, "quota": "storage_bytes"}, 0.5)
	// ingest bytes this period: 100 of 400.
	check(telemetry.MIngestQuotaUsage, map[string]string{"project": tPrj, "quota": "ingest_bytes"}, 0.25)
	// open quarantined records: 2 of 4.
	check(telemetry.MIngestQuotaUsage, map[string]string{"project": tPrj, "quota": "quarantine_records"}, 0.5)
	check(telemetry.MIngestQuotaUsage, map[string]string{"project": other, "quota": "storage_bytes"}, 0)
	check(telemetry.MOpenConfirmed, map[string]string{"project": tPrj}, 2)
	check(telemetry.MOpenConfirmed, map[string]string{"project": other}, 0)
	mfs, _ := reg.Gather()
	for _, mf := range mfs {
		if mf.GetName() != telemetry.MIngestQuotaUsage {
			continue
		}
		for _, mm := range mf.GetMetric() {
			labels := map[string]string{}
			for _, l := range mm.GetLabel() {
				labels[l.GetName()] = l.GetValue()
			}
			if labels["project"] == other && labels["quota"] != "storage_bytes" {
				t.Errorf("no usage gauge for a quota without a limit: %v", labels)
			}
		}
	}
}
