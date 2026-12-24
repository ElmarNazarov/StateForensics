package analytics

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

func ledger(t *testing.T, st storage.Store, project, source string, n int) {
	t.Helper()
	evs := make([]domain.LedgerEvent, n)
	for i := range evs {
		evs[i] = domain.LedgerEvent{Source: source, Partition: "p0", Offset: fmt.Sprint(i), EventID: fmt.Sprintf("%s-%d", source, i), ContentDigest: fmt.Sprintf("sha256:%d", i),
			Digest: "d", EntityType: "order", ObservedTime: "2026-12-21T00:00:00Z", BatchID: "bat", Event: json.RawMessage(`{"k":"` + fmt.Sprint(i) + `"}`)}
	}
	if _, err := st.AppendEvents(context.Background(), project, evs); err != nil {
		t.Fatal(err)
	}
}

type captured struct {
	query  string
	params map[string]string
	body   string
	user   string
}

func fakeCH(t *testing.T, maxSeq string) (*httptest.Server, *[]captured) {
	var mu sync.Mutex
	var reqs []captured
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		c := captured{query: r.URL.Query().Get("query"), params: map[string]string{}, body: string(b), user: r.Header.Get("X-ClickHouse-User")}
		for k, v := range r.URL.Query() {
			if strings.HasPrefix(k, "param_") {
				c.params[strings.TrimPrefix(k, "param_")] = v[0]
			}
		}
		mu.Lock()
		reqs = append(reqs, c)
		mu.Unlock()
		if strings.HasPrefix(c.query, "SELECT max(seq)") {
			_, _ = io.WriteString(w, maxSeq+"\n")
		}
	}))
	t.Cleanup(srv.Close)
	return srv, &reqs
}

// The project id travels only as a bound query parameter, never inside the SQL text, and
// rows sent are exactly the ledger events after the indexed watermark, tagged with the project.
func TestSyncEventsIsIncrementalAndTenantScoped(t *testing.T) {
	st, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	evil := "prj-a' OR 1=1 --"
	ledger(t, st, evil, "erp", 5)
	ledger(t, st, "prj-b", "erp", 3)
	srv, reqs := fakeCH(t, "2")
	ch := &ClickHouse{Endpoint: srv.URL, Database: "sf_test", User: "sf", Password: "synthetic", BatchSize: 2}
	n, err := ch.SyncEvents(context.Background(), st, evil)
	if err != nil {
		t.Fatal(err)
	}
	if n != 3 {
		t.Fatalf("want the 3 events after seq 2, sent %d", n)
	}
	rows := 0
	for _, r := range *reqs {
		if strings.Contains(r.query, evil) || strings.Contains(r.query, "prj-") {
			t.Fatalf("project id spliced into SQL: %q", r.query)
		}
		if r.user != "sf" {
			t.Fatal("credentials must be sent as headers")
		}
		if strings.HasPrefix(r.query, "SELECT max(seq)") && r.params["p"] != evil {
			t.Fatalf("watermark query must bind the project, got %v", r.params)
		}
		if strings.HasPrefix(r.query, "INSERT INTO sf_test.sf_events") {
			for _, line := range strings.Split(strings.TrimSpace(r.body), "\n") {
				var row eventRow
				if err := json.Unmarshal([]byte(line), &row); err != nil {
					t.Fatal(err)
				}
				if row.ProjectID != evil || row.Seq <= 2 {
					t.Fatalf("unexpected row %+v", row)
				}
				rows++
			}
		}
	}
	if rows != 3 {
		t.Fatalf("inserted %d rows, want 3", rows)
	}
}

func TestClickHouseConfigurationIsValidated(t *testing.T) {
	ctx := context.Background()
	if _, err := (&ClickHouse{Endpoint: "http://u:p@ch:8123", Database: "sf"}).do(ctx, "SELECT 1", nil, nil); err == nil || !strings.Contains(err.Error(), "credentials") {
		t.Fatalf("credentials in the URL must be refused, got %v", err)
	}
	if _, err := (&ClickHouse{Endpoint: "file:///etc/passwd", Database: "sf"}).do(ctx, "SELECT 1", nil, nil); err == nil {
		t.Fatal("non-http endpoint must be refused")
	}
	if err := (&ClickHouse{Endpoint: "http://ch:8123", Database: "sf; DROP TABLE x"}).EnsureSchema(ctx); err == nil {
		t.Fatal("database name must be a plain identifier")
	}
	t.Setenv("SF_CLICKHOUSE_URL", "")
	if FromEnv() != nil {
		t.Fatal("no URL, no index")
	}
	t.Setenv("SF_CLICKHOUSE_URL", "http://clickhouse:8123")
	if c := FromEnv(); c == nil || c.Database != "stateforensics" {
		t.Fatal("default database")
	}
}

// Live check against a real ClickHouse (SF_TEST_CLICKHOUSE_URL, e.g. a local container; see
// just go-test-clickhouse): schema, incremental sync, idempotent re-send, per-project
// isolation, finding states and rebuild after a purge.
func TestClickHouseLive(t *testing.T) {
	ep := os.Getenv("SF_TEST_CLICKHOUSE_URL")
	if ep == "" {
		t.Skip("SF_TEST_CLICKHOUSE_URL not set")
	}
	ctx := context.Background()
	ch := &ClickHouse{Endpoint: ep, Database: fmt.Sprintf("sf_test_%d", time.Now().UnixNano()), User: os.Getenv("SF_TEST_CLICKHOUSE_USER"), Password: os.Getenv("SF_TEST_CLICKHOUSE_PASSWORD"), BatchSize: 7}
	t.Cleanup(func() { _, _ = ch.do(context.Background(), "DROP DATABASE IF EXISTS "+ch.Database, nil, nil) })
	if err := ch.EnsureSchema(ctx); err != nil {
		t.Fatal(err)
	}
	if err := ch.EnsureSchema(ctx); err != nil {
		t.Fatalf("schema must be idempotent: %v", err)
	}
	st, err := storage.NewFileStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })
	ledger(t, st, "prj-a", "erp", 20)
	ledger(t, st, "prj-a", "wms", 5)
	ledger(t, st, "prj-b", "erp", 3)
	for _, p := range []string{"prj-a", "prj-b"} {
		if _, err := ch.SyncEvents(ctx, st, p); err != nil {
			t.Fatal(err)
		}
	}
	a, _ := ch.EventCounts(ctx, "prj-a")
	b, _ := ch.EventCounts(ctx, "prj-b")
	if a["erp"] != 20 || a["wms"] != 5 || b["erp"] != 3 || len(b) != 1 {
		t.Fatalf("counts a=%v b=%v", a, b)
	}
	if n, err := ch.SyncEvents(ctx, st, "prj-a"); err != nil || n != 0 {
		t.Fatalf("second sync must send nothing, sent %d (%v)", n, err)
	}
	ledger(t, st, "prj-a", "erp2", 4)
	if n, _ := ch.SyncEvents(ctx, st, "prj-a"); n != 4 {
		t.Fatalf("incremental sync sent %d, want 4", n)
	}
	// Findings: latest version wins.
	f := domain.FindingRecord{ID: "fnd-1", ProjectID: "prj-a", Status: "SUSPECTED_GAP", Category: "missing", CreatedAt: time.Now()}
	if err := st.Create(ctx, storage.KFinding, "prj-a", f.ID, f); err != nil {
		t.Fatal(err)
	}
	if _, err := ch.SyncFindings(ctx, st, "prj-a", 1); err != nil {
		t.Fatal(err)
	}
	var cur domain.FindingRecord
	_ = st.Update(ctx, storage.KFinding, "prj-a", f.ID, &cur, func() error { cur.Status = "CONFIRMED_MISMATCH"; return nil })
	if _, err := ch.SyncFindings(ctx, st, "prj-a", 2); err != nil {
		t.Fatal(err)
	}
	fc, err := ch.FindingCounts(ctx, "prj-a")
	if err != nil || fc["CONFIRMED_MISMATCH"] != 1 || len(fc) != 1 {
		t.Fatalf("finding counts %v %v", fc, err)
	}
	// Retention purge in the store reaches the index on rebuild.
	evs, _ := st.ListEvents(ctx, "prj-a", storage.EventFilter{Sources: []string{"wms"}})
	if _, err := st.PurgeEvents(ctx, "prj-a", "wms", []int64{evs[0].Seq, evs[1].Seq}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ch.Rebuild(ctx, st, "prj-a"); err != nil {
		t.Fatal(err)
	}
	a, _ = ch.EventCounts(ctx, "prj-a")
	if a["wms"] != 3 || a["erp"] != 20 {
		t.Fatalf("after purge and rebuild: %v", a)
	}
	if err := ch.DeleteProject(ctx, "prj-b"); err != nil {
		t.Fatal(err)
	}
	if b, _ = ch.EventCounts(ctx, "prj-b"); len(b) != 0 {
		t.Fatalf("deleted project still indexed: %v", b)
	}
	ps, _ := ch.Projects(ctx)
	if len(ps) != 1 || ps[0] != "prj-a" {
		t.Fatalf("projects %v", ps)
	}
}
