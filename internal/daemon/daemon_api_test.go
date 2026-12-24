package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/analytics"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// apiCH is a fake ClickHouse HTTP interface: it records each statement with its bound
// parameters, answers the watermark and project-list queries, and fails statements that
// start with any prefix in fail.
type apiCH struct {
	mu      sync.Mutex
	queries []string
	params  []map[string]string
	indexed string
	fail    []string
}

func (f *apiCH) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, _ = io.ReadAll(r.Body)
	q := r.URL.Query().Get("query")
	p := map[string]string{}
	for k, v := range r.URL.Query() {
		if strings.HasPrefix(k, "param_") {
			p[strings.TrimPrefix(k, "param_")] = v[0]
		}
	}
	f.mu.Lock()
	f.queries = append(f.queries, q)
	f.params = append(f.params, p)
	f.mu.Unlock()
	for _, pre := range f.fail {
		if strings.HasPrefix(q, pre) {
			http.Error(w, "Code: 60. DB::Exception: synthetic failure", http.StatusInternalServerError)
			return
		}
	}
	switch {
	case strings.HasPrefix(q, "SELECT max(seq)"):
		_, _ = io.WriteString(w, "0\n")
	case strings.HasPrefix(q, "SELECT DISTINCT project_id"):
		_, _ = io.WriteString(w, f.indexed)
	}
}

// count returns how many recorded statements start with prefix, and the params of the last.
func (f *apiCH) count(prefix string) (int, map[string]string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	n, last := 0, map[string]string(nil)
	for i, q := range f.queries {
		if strings.HasPrefix(q, prefix) {
			n++
			last = f.params[i]
		}
	}
	return n, last
}

func apiNewCH(t *testing.T, f *apiCH) *analytics.ClickHouse {
	t.Helper()
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return &analytics.ClickHouse{Endpoint: srv.URL, Database: "sf_test"}
}

// apiSeedAnalytics stores two projects, each with ledger events and findings.
func apiSeedAnalytics(t *testing.T, st storage.Store) {
	t.Helper()
	ctx := context.Background()
	for i, pid := range []string{"prj_a", "prj_b"} {
		if err := st.Put(ctx, storage.KProject, pid, pid, domain.Project{ID: pid, Name: pid}); err != nil {
			t.Fatal(err)
		}
		evs := make([]domain.LedgerEvent, i+2)
		for j := range evs {
			evs[j] = domain.LedgerEvent{Source: "erp", Partition: "p0", Offset: fmt.Sprint(j), EventID: fmt.Sprintf("%s-%d", pid, j), ContentDigest: fmt.Sprintf("sha256:%d", j),
				Digest: "d", EntityType: "order", ObservedTime: "2026-12-21T00:00:00Z", BatchID: "bat", Event: json.RawMessage(`{"k":1}`)}
		}
		if _, err := st.AppendEvents(ctx, pid, evs); err != nil {
			t.Fatal(err)
		}
		f := domain.FindingRecord{ID: "fnd_" + pid, ReconciliationID: "rec_1", Category: "CONFIRMED_MISMATCH", Status: "OPEN", CreatedAt: time.Unix(1000, 0)}
		if err := st.Put(ctx, storage.KFinding, pid, f.ID, f); err != nil {
			t.Fatal(err)
		}
	}
}

// §17: an incremental pass appends each project's new events and re-sends its findings; a
// rebuild re-derives every project and drops indexed projects the store no longer has.
func TestApiSyncAnalyticsIncrementalAndRebuild(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	apiSeedAnalytics(t, svc.Store)
	f := &apiCH{}
	ch := apiNewCH(t, f)
	st, err := SyncAnalytics(ctx, svc.Store, ch, false)
	if err != nil {
		t.Fatal(err)
	}
	if st != (AnalyticsStats{Projects: 2, Events: 5, Findings: 2}) {
		t.Fatalf("incremental stats %+v", st)
	}
	if n, _ := f.count("DELETE"); n != 0 {
		t.Fatalf("an incremental pass deleted rows (%d statements)", n)
	}
	if n, _ := f.count("INSERT INTO sf_test.sf_findings"); n != 2 {
		t.Fatalf("finding inserts %d, want one per project", n)
	}

	f2 := &apiCH{indexed: "prj_a\nprj_b\nprj_gone\n"}
	st, err = SyncAnalytics(ctx, svc.Store, apiNewCH(t, f2), true)
	if err != nil {
		t.Fatal(err)
	}
	if st != (AnalyticsStats{Projects: 2, Events: 5, Findings: 2, Dropped: 1}) {
		t.Fatalf("rebuild stats %+v", st)
	}
	// Two per rebuilt project (events, findings) and two for the dropped one.
	n, last := f2.count("DELETE FROM sf_test.")
	if n != 6 || last["p"] != "prj_gone" {
		t.Fatalf("deletes %d, last bound project %v", n, last)
	}
}

// A failing index or store stops the pass with the error (the next interval retries).
func TestApiSyncAnalyticsStopsOnErrors(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		rebuild bool
		fail    []string
		indexed string
	}{
		{"watermark", false, []string{"SELECT max(seq)"}, ""},
		{"findings insert", false, []string{"INSERT INTO sf_test.sf_findings"}, ""},
		{"rebuild delete", true, []string{"DELETE"}, ""},
		{"index project list", true, []string{"SELECT DISTINCT"}, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			svc := newSvc(t)
			apiSeedAnalytics(t, svc.Store)
			_, err := SyncAnalytics(ctx, svc.Store, apiNewCH(t, &apiCH{fail: c.fail, indexed: c.indexed}), c.rebuild)
			if err == nil || !strings.Contains(err.Error(), "synthetic failure") {
				t.Fatalf("want the index failure, got %v", err)
			}
		})
	}
	svc := newSvc(t)
	ch := apiNewCH(t, &apiCH{})
	failing := &apiFailStore{Store: svc.Store, listErr: errors.New("store offline")}
	if _, err := SyncAnalytics(ctx, failing, ch, false); err == nil || err.Error() != "store offline" {
		t.Fatalf("store failure: %v", err)
	}
}

// The analytics loop creates the schema once, then rebuilds on its first pass; a worker
// that does not hold the lease does nothing, and a schema failure stops the pass.
func TestApiAnalyticsLoop(t *testing.T) {
	ctx := context.Background()
	run := func(t *testing.T, svc *service.Service, f *apiCH, until string) {
		t.Helper()
		lctx, cancel := context.WithCancel(ctx)
		done := make(chan struct{})
		go func() { Analytics(lctx, svc, apiNewCH(t, f), time.Hour); close(done) }()
		deadline := time.Now().Add(10 * time.Second)
		for {
			if n, _ := f.count(until); n > 0 {
				break
			}
			if time.Now().After(deadline) {
				cancel()
				t.Fatalf("no %q statement reached the index", until)
			}
			time.Sleep(5 * time.Millisecond)
		}
		cancel()
		select {
		case <-done:
		case <-time.After(10 * time.Second):
			t.Fatal("analytics loop did not stop")
		}
	}
	t.Run("rebuild", func(t *testing.T) {
		svc := newSvc(t)
		apiSeedAnalytics(t, svc.Store)
		f := &apiCH{indexed: "prj_a\nprj_b\n"}
		run(t, svc, f, "SELECT DISTINCT project_id")
		if n, _ := f.count("CREATE"); n != 3 {
			t.Fatalf("schema statements %d, want 3", n)
		}
		if n, _ := f.count("DELETE FROM sf_test."); n != 4 {
			t.Fatalf("the first pass must rebuild both projects, deletes %d", n)
		}
	})
	t.Run("schema failure", func(t *testing.T) {
		svc := newSvc(t)
		apiSeedAnalytics(t, svc.Store)
		f := &apiCH{fail: []string{"CREATE DATABASE"}}
		run(t, svc, f, "CREATE DATABASE")
		if n, _ := f.count("SELECT"); n != 0 {
			t.Fatalf("synced after a schema failure (%d selects)", n)
		}
	})
	t.Run("lease held elsewhere", func(t *testing.T) {
		svc := newSvc(t)
		if ok, err := svc.Store.AcquireLease(ctx, "analytics:clickhouse", "other-worker", time.Hour); err != nil || !ok {
			t.Fatalf("lease: %v %v", ok, err)
		}
		f := &apiCH{}
		cctx, cancel := context.WithCancel(ctx)
		cancel() // one pass, then return
		Analytics(cctx, svc, apiNewCH(t, f), time.Hour)
		if n, _ := f.count(""); n != 0 {
			t.Fatalf("a worker without the lease sent %d statements", n)
		}
	})
}

// apiFailStore fails List and Create with chosen errors.
type apiFailStore struct {
	storage.Store
	listErr, createErr error
}

func (s *apiFailStore) List(ctx context.Context, kind, project string, q storage.ListQuery, out any) (string, error) {
	if s.listErr != nil {
		return "", s.listErr
	}
	return s.Store.List(ctx, kind, project, q, out)
}

func (s *apiFailStore) Create(ctx context.Context, kind, project, id string, v any) error {
	if s.createErr != nil {
		return s.createErr
	}
	return s.Store.Create(ctx, kind, project, id, v)
}

// The connector polls nothing when the store cannot list sources.
func TestApiPollStreamingStoreFailure(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	if err := svc.Store.Put(ctx, storage.KSource, "p", "src_a", domain.Source{ID: "src_a", ProjectID: "p", State: domain.SrcStreaming, Approved: true}); err != nil {
		t.Fatal(err)
	}
	svc.Store = &apiFailStore{Store: svc.Store, listErr: errors.New("store offline")}
	if polled := pollStreaming(ctx, svc, time.Minute); len(polled) != 0 {
		t.Fatalf("polled %v with a failing store", polled)
	}
}

// Connector runs a poll pass at once: a streaming source gets an ingest job.
func TestApiConnectorPollsOnStart(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	if err := svc.Store.Put(ctx, storage.KSource, "p", "src_a", domain.Source{ID: "src_a", ProjectID: "p", State: domain.SrcStreaming, Approved: true}); err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	cancel()
	Connector(cctx, svc, time.Minute)
	busy := ingestInFlight(ctx, svc)
	if !busy["p/src_a"] {
		t.Fatalf("no ingest job queued for the streaming source: %v", busy)
	}
}

func TestApiEnvHelpers(t *testing.T) {
	t.Setenv("SF_TEST_API_ENV", "")
	if Env("SF_TEST_API_ENV", "def") != "def" || EnvInt("SF_TEST_API_ENV", 7) != 7 {
		t.Fatal("unset variables must use the default")
	}
	t.Setenv("SF_TEST_API_ENV", "12")
	if Env("SF_TEST_API_ENV", "def") != "12" || EnvInt("SF_TEST_API_ENV", 7) != 12 {
		t.Fatal("set variables must be used")
	}
	for _, bad := range []string{"0", "-3", "ten"} {
		t.Setenv("SF_TEST_API_ENV", bad)
		if EnvInt("SF_TEST_API_ENV", 7) != 7 {
			t.Fatalf("EnvInt(%q) must fall back to the default", bad)
		}
	}
	svc := newSvc(t)
	if anchorInterval(svc) != service.DefaultAuditAnchorInterval || backupInterval(svc) != service.DefaultBackupInterval {
		t.Fatal("default intervals")
	}
	svc.Cfg.AuditAnchorInterval, svc.Cfg.BackupInterval = 3*time.Minute, 4*time.Minute
	if anchorInterval(svc) != 3*time.Minute || backupInterval(svc) != 4*time.Minute {
		t.Fatal("configured intervals")
	}
}

// §11: the interval anchor signs the audit head once per interval across workers (lease).
func TestApiIntervalAnchorTakesTheLease(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	if _, err := svc.Store.AppendAudit(ctx, domain.AuditEvent{ProjectID: storage.GlobalProject, Actor: "alice", Action: "test.event", Time: time.Now()}); err != nil {
		t.Fatal(err)
	}
	intervalAnchor(ctx, svc, "w1")
	intervalAnchor(ctx, svc, "w2") // lease still held by w1
	anchors, err := svc.Store.ListAuditAnchors(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(anchors) != 1 || anchors[0].Reason != "interval" {
		t.Fatalf("anchors %+v, want exactly one interval anchor", anchors)
	}
}

// Scheduled backups are written by the lease holder only; a failing backup is logged.
func TestApiScheduledBackup(t *testing.T) {
	svc := newSvc(t)
	ctx := context.Background()
	dir := t.TempDir()
	svc.Cfg.BackupDir = dir
	if err := svc.Store.Put(ctx, storage.KProject, "prj_a", "prj_a", domain.Project{ID: "prj_a", Name: "a"}); err != nil {
		t.Fatal(err)
	}
	scheduledBackup(ctx, svc, "w1")
	scheduledBackup(ctx, svc, "w2")
	backups, _ := filepath.Glob(filepath.Join(dir, "*.json*"))
	if len(backups) != 1 {
		entries, _ := os.ReadDir(dir)
		t.Fatalf("backups %v (dir %v), want exactly one", backups, entries)
	}
	// A backup directory that cannot be created fails the backup without a panic.
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	svc2 := newSvc(t)
	svc2.Cfg.BackupDir = blocker
	scheduledBackup(ctx, svc2, "w1")
	if _, err := os.Stat(filepath.Join(blocker, "cas")); err == nil {
		t.Fatal("backup written below a file")
	}
}

// The bootstrap admin token is not issued when the store refuses the marker, and a data
// directory that cannot hold the token file is an error.
func TestApiBootstrapAdminFailures(t *testing.T) {
	ctx := context.Background()
	svc := newSvc(t)
	if err := BootstrapAdmin(ctx, svc, t.TempDir(), ""); err != nil {
		t.Fatalf("no subject: %v", err)
	}
	svc.Store = &apiFailStore{Store: svc.Store, createErr: errors.New("store offline")}
	if err := BootstrapAdmin(ctx, svc, t.TempDir(), "admin"); err == nil || err.Error() != "store offline" {
		t.Fatalf("marker refused: %v", err)
	}
	svc2 := newSvc(t)
	if err := BootstrapAdmin(ctx, svc2, filepath.Join(t.TempDir(), "missing", "dir"), "admin"); err == nil {
		t.Fatal("unwritable token file must be an error")
	}
}

// §17.3: Observe installs logging and tracing and registers build info, runtime collectors
// and the store-derived gauges (unless SF_METRICS_STATE=0); an unknown exporter is an error.
func TestApiObserve(t *testing.T) {
	prev := slog.Default()
	t.Cleanup(func() { slog.SetDefault(prev) })
	ctx := context.Background()
	t.Setenv("SF_OTEL_EXPORTER", "none")
	svc := newSvc(t)
	flush, err := Observe(ctx, "worker", svc, true)
	if err != nil {
		t.Fatal(err)
	}
	defer flush()
	mfs, err := svc.Metrics.Registry().Gather()
	if err != nil {
		t.Fatal(err)
	}
	names := map[string]bool{}
	for _, mf := range mfs {
		names[mf.GetName()] = true
	}
	if !names["sf_build_info"] || !names["go_goroutines"] {
		t.Fatalf("metrics after Observe: %v", names)
	}
	t.Setenv("SF_METRICS_STATE", "0")
	svc2 := newSvc(t)
	flush2, err := Observe(ctx, "connector", svc2, false)
	if err != nil {
		t.Fatal(err)
	}
	flush2()
	t.Setenv("SF_OTEL_EXPORTER", "zipkin")
	if _, err := Observe(ctx, "worker", newSvc(t), false); err == nil {
		t.Fatal("unknown exporter must be an error")
	}
}

// ServeProcessMetrics is off without SF_METRICS_LISTEN, serves /healthz and token-protected
// /metrics when set, and reports listen and token-file errors.
func TestApiServeProcessMetrics(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	svc := newSvc(t)
	t.Setenv("SF_METRICS_LISTEN", "")
	if err := ServeProcessMetrics(ctx, svc); err != nil {
		t.Fatal(err)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := ln.Addr().String()
	_ = ln.Close()
	tokFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokFile, []byte("metrics-test-token\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("SF_METRICS_LISTEN", addr)
	t.Setenv("SF_METRICS_TOKEN_FILE", tokFile)
	if err := ServeProcessMetrics(ctx, svc); err != nil {
		t.Fatal(err)
	}
	resp, err := http.Get("http://" + addr + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("metrics without token: %d", resp.StatusCode)
	}
	req, _ := http.NewRequest("GET", "http://"+addr+"/metrics", nil)
	req.Header.Set("Authorization", "Bearer metrics-test-token")
	if resp, err = http.DefaultClient.Do(req); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Fatalf("metrics with token: %d", resp.StatusCode)
	}
	// The address is taken now.
	if err := ServeProcessMetrics(ctx, svc); err == nil {
		t.Fatal("listening twice on one address must fail")
	}
	t.Setenv("SF_METRICS_TOKEN_FILE", filepath.Join(t.TempDir(), "missing"))
	if err := ServeProcessMetrics(ctx, svc); err == nil {
		t.Fatal("a missing token file must be an error")
	}
}
