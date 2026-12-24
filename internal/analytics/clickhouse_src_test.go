package analytics

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// srcCH is a fake ClickHouse HTTP interface: answer maps a query prefix to the response body
// and fail to an HTTP status; every request is recorded.
type srcCH struct {
	mu     sync.Mutex
	answer map[string]string
	fail   map[string]int
	reqs   []captured
}

func srcNewCH(t *testing.T) (*srcCH, *ClickHouse) {
	t.Helper()
	f := &srcCH{answer: map[string]string{}, fail: map[string]int{}}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c := captured{query: r.URL.Query().Get("query"), params: map[string]string{}, body: string(b), user: r.Header.Get("X-ClickHouse-User")}
		for k, v := range r.URL.Query() {
			if strings.HasPrefix(k, "param_") {
				c.params[strings.TrimPrefix(k, "param_")] = v[0]
			}
		}
		f.mu.Lock()
		f.reqs = append(f.reqs, c)
		f.mu.Unlock()
		for p, code := range f.fail {
			if strings.HasPrefix(c.query, p) {
				w.WriteHeader(code)
				_, _ = io.WriteString(w, "Code: 81. DB::Exception: "+strings.Repeat("x", 400))
				return
			}
		}
		for p, body := range f.answer {
			if strings.HasPrefix(c.query, p) {
				_, _ = io.WriteString(w, body)
				return
			}
		}
	}))
	t.Cleanup(srv.Close)
	return f, &ClickHouse{Endpoint: srv.URL + "/", Database: "sf_src", User: "sf", Password: "synthetic", BatchSize: 2, HTTP: srv.Client()}
}

func (f *srcCH) queries() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.reqs))
	for i, r := range f.reqs {
		out[i] = r.query
	}
	return out
}

func srcStore(t *testing.T) storage.Store {
	t.Helper()
	st, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = st.Close()
	})
	return st
}

// EnsureSchema creates the database and both tables in the configured database, idempotently.
func TestSrcEnsureSchemaCreatesDatabaseAndTables(t *testing.T) {
	f, ch := srcNewCH(t)
	if err := ch.EnsureSchema(context.Background()); err != nil {
		t.Fatal(err)
	}
	q := f.queries()
	if len(q) != 3 || q[0] != "CREATE DATABASE IF NOT EXISTS sf_src" || !strings.HasPrefix(q[1], "CREATE TABLE IF NOT EXISTS sf_src.sf_events") || !strings.HasPrefix(q[2], "CREATE TABLE IF NOT EXISTS sf_src.sf_findings") {
		t.Fatalf("schema statements: %v", q)
	}
	f.fail["CREATE TABLE"] = http.StatusInternalServerError
	err := ch.EnsureSchema(context.Background())
	if err == nil || !strings.HasPrefix(err.Error(), "clickhouse: HTTP 500: Code: 81.") {
		t.Fatalf("server error: %v", err)
	}
	if len(err.Error()) > len("clickhouse: HTTP 500: ")+300 {
		t.Fatalf("server error message must be truncated: %d bytes", len(err.Error()))
	}
}

// Findings are re-sent with their current state and the sync version; superseded findings
// are flagged, and the project id is bound only as a parameter.
func TestSrcSyncFindingsSendsCurrentState(t *testing.T) {
	st := srcStore(t)
	ctx := context.Background()
	at := time.Date(2026, 12, 20, 10, 11, 12, 345e6, time.UTC)
	for _, fr := range []domain.FindingRecord{
		{ID: "fnd-1", ProjectID: "prj-a", Status: "CONFIRMED_MISMATCH", Category: "missing", EntityType: "order", RuleID: "R1", Severity: "high", Revision: 2, CreatedAt: at},
		{ID: "fnd-2", ProjectID: "prj-a", Status: "SUSPECTED_GAP", Category: "gap", Superseded: true, CreatedAt: at},
	} {
		if err := st.Create(ctx, storage.KFinding, "prj-a", fr.ID, fr); err != nil {
			t.Fatal(err)
		}
	}
	f, ch := srcNewCH(t)
	n, err := ch.SyncFindings(ctx, st, "prj-a", 42)
	if err != nil || n != 2 {
		t.Fatalf("sent %d: %v", n, err)
	}
	rows := map[string]findingRow{}
	for _, r := range f.reqs {
		if !strings.HasPrefix(r.query, "INSERT INTO sf_src.sf_findings FORMAT JSONEachRow") {
			t.Fatalf("unexpected query %q", r.query)
		}
		for _, line := range strings.Split(strings.TrimSpace(r.body), "\n") {
			var fr findingRow
			if err := json.Unmarshal([]byte(line), &fr); err != nil {
				t.Fatal(err)
			}
			rows[fr.ID] = fr
		}
	}
	a, b := rows["fnd-1"], rows["fnd-2"]
	if a.ProjectID != "prj-a" || a.Version != 42 || a.Superseded != 0 || a.Revision != 2 || a.CreatedAt != "2026-12-20 10:11:12.345" || a.RuleID != "R1" {
		t.Fatalf("finding row: %+v", a)
	}
	if b.Superseded != 1 || b.Status != "SUSPECTED_GAP" {
		t.Fatalf("superseded row: %+v", b)
	}
	f.fail["INSERT"] = http.StatusBadRequest
	if _, err := ch.SyncFindings(ctx, st, "prj-a", 43); err == nil || !strings.Contains(err.Error(), "HTTP 400") {
		t.Fatalf("insert failure must surface: %v", err)
	}
	// A project without findings sends nothing.
	if n, err := ch.SyncFindings(ctx, st, "prj-empty", 1); err != nil || n != 0 {
		t.Fatalf("empty project: %d %v", n, err)
	}
}

// Rebuild deletes the project's rows from both tables, then re-sends events and findings.
func TestSrcRebuildDeletesThenResyncs(t *testing.T) {
	st := srcStore(t)
	ledger(t, st, "prj-a", "erp", 3)
	f, ch := srcNewCH(t)
	f.answer["SELECT max(seq)"] = "\\N\n"
	ev, fd, err := ch.Rebuild(context.Background(), st, "prj-a")
	if err != nil || ev != 3 || fd != 0 {
		t.Fatalf("rebuild: %d %d %v", ev, fd, err)
	}
	q := f.queries()
	if !strings.HasPrefix(q[0], "DELETE FROM sf_src.sf_events WHERE project_id = {p:String}") || !strings.HasPrefix(q[1], "DELETE FROM sf_src.sf_findings") {
		t.Fatalf("rebuild must delete first: %v", q)
	}
	if f.reqs[0].params["p"] != "prj-a" {
		t.Fatalf("delete must bind the project: %v", f.reqs[0].params)
	}
	inserts := 0
	for _, s := range q {
		if strings.HasPrefix(s, "INSERT INTO sf_src.sf_events") {
			inserts++
		}
	}
	if inserts != 2 { // batch size 2: 2 + 1 events
		t.Fatalf("event batches: %d (%v)", inserts, q)
	}
	f.fail["DELETE FROM sf_src.sf_findings"] = http.StatusForbidden
	if _, _, err := ch.Rebuild(context.Background(), st, "prj-a"); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Fatalf("delete failure: %v", err)
	}
	delete(f.fail, "DELETE FROM sf_src.sf_findings")
	f.fail["SELECT max(seq)"] = http.StatusBadGateway
	if _, _, err := ch.Rebuild(context.Background(), st, "prj-a"); err == nil || !strings.Contains(err.Error(), "HTTP 502") {
		t.Fatalf("watermark failure: %v", err)
	}
	delete(f.fail, "SELECT max(seq)")
	f.answer["SELECT max(seq)"] = "not-a-number"
	if _, err := ch.SyncEvents(context.Background(), st, "prj-a"); err == nil {
		t.Fatal("an unparsable watermark must fail")
	}
	f.answer["SELECT max(seq)"] = "0"
	f.fail["INSERT INTO sf_src.sf_events"] = http.StatusInternalServerError
	if n, err := ch.SyncEvents(context.Background(), st, "prj-a"); err == nil || n != 0 {
		t.Fatalf("insert failure: %d %v", n, err)
	}
}

// The count and project queries parse ClickHouse TabSeparated output.
func TestSrcCountsAndProjectsParseTabSeparated(t *testing.T) {
	f, ch := srcNewCH(t)
	ctx := context.Background()
	f.answer["SELECT source, count()"] = "erp\t20\nmalformed line\nwms\t5\n"
	f.answer["SELECT status, count()"] = "CONFIRMED_MISMATCH\t3\nSUSPECTED_GAP\t1\n"
	f.answer["SELECT DISTINCT project_id"] = "prj-a\nprj-b\n\n"
	ev, err := ch.EventCounts(ctx, "prj-a")
	if err != nil || len(ev) != 2 || ev["erp"] != 20 || ev["wms"] != 5 {
		t.Fatalf("event counts: %v %v", ev, err)
	}
	fc, err := ch.FindingCounts(ctx, "prj-a")
	if err != nil || fc["CONFIRMED_MISMATCH"] != 3 || fc["SUSPECTED_GAP"] != 1 {
		t.Fatalf("finding counts: %v %v", fc, err)
	}
	ps, err := ch.Projects(ctx)
	if err != nil || strings.Join(ps, ",") != "prj-a,prj-b" {
		t.Fatalf("projects: %v %v", ps, err)
	}
	for _, r := range f.reqs {
		if strings.Contains(r.query, "prj-a") {
			t.Fatalf("project id spliced into SQL: %q", r.query)
		}
		if strings.Contains(r.query, "count()") && (r.params["p"] != "prj-a" || !strings.Contains(r.query, "FINAL")) {
			t.Fatalf("count query must read FINAL and bind the project: %q %v", r.query, r.params)
		}
	}
	f.answer["SELECT source, count()"] = "erp\tmany\n"
	if _, err := ch.EventCounts(ctx, "prj-a"); err == nil {
		t.Fatal("a non-numeric count must fail")
	}
	f.fail["SELECT"] = http.StatusServiceUnavailable
	if _, err := ch.EventCounts(ctx, "prj-a"); err == nil {
		t.Fatal("event counts error")
	}
	if _, err := ch.FindingCounts(ctx, "prj-a"); err == nil {
		t.Fatal("finding counts error")
	}
	if _, err := ch.Projects(ctx); err == nil {
		t.Fatal("projects error")
	}
}

// Every operation refuses a database name that is not a plain identifier before any request,
// and an unreachable endpoint is reported as an error.
func TestSrcInvalidDatabaseAndUnreachableEndpoint(t *testing.T) {
	f, ch := srcNewCH(t)
	ch.Database = "sf-src; DROP"
	ctx := context.Background()
	st := srcStore(t)
	errs := []error{}
	_, err := ch.SyncEvents(ctx, st, "p")
	errs = append(errs, err)
	_, err = ch.SyncFindings(ctx, st, "p", 1)
	errs = append(errs, err)
	errs = append(errs, ch.DeleteProject(ctx, "p"))
	_, err = ch.EventCounts(ctx, "p")
	errs = append(errs, err)
	_, err = ch.FindingCounts(ctx, "p")
	errs = append(errs, err)
	_, err = ch.Projects(ctx)
	errs = append(errs, err)
	for i, err := range errs {
		if err == nil || !strings.Contains(err.Error(), "not a plain identifier") {
			t.Fatalf("operation %d: %v", i, err)
		}
	}
	if len(f.queries()) != 0 {
		t.Fatalf("no request may be sent with an invalid database: %v", f.queries())
	}
	down := &ClickHouse{Endpoint: "http://127.0.0.1:1", Database: "sf_src"}
	if down.client().Timeout != 2*time.Minute {
		t.Fatal("default client timeout")
	}
	down.HTTP = &http.Client{Timeout: time.Second}
	if _, err := down.Projects(ctx); err == nil {
		t.Fatal("unreachable endpoint must fail")
	}
	if _, err := (&ClickHouse{Endpoint: "http://[::1", Database: "sf_src"}).Projects(ctx); err == nil || !strings.Contains(err.Error(), "clickhouse endpoint") {
		t.Fatalf("unparsable endpoint: %v", err)
	}
}
