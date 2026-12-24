package sources

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/xuri/excelize/v2"

	"github.com/stateforensics/stateforensics/internal/domain"
)

var fixedNow = func() time.Time { return time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC) }

func writeFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func readAll(t *testing.T, c Connector, limit int) (recs []RawRecord, rejects []Reject, gaps []domain.Gap, last Page) {
	t.Helper()
	cur := map[string]string{}
	for i := 0; i < 100; i++ {
		pg, err := c.ReadPage(context.Background(), cur, limit)
		if err != nil {
			t.Fatal(err)
		}
		recs = append(recs, pg.Records...)
		rejects = append(rejects, pg.Rejects...)
		gaps = append(gaps, pg.Gaps...)
		cur = pg.Next
		last = pg
		if pg.Done {
			return
		}
	}
	t.Fatal("did not finish")
	return
}

func TestSafeJoinRejectsTraversal(t *testing.T) {
	root := t.TempDir()
	for _, bad := range []string{"../x.csv", "/etc/passwd", "a/../../b", `C:\x`} {
		if _, err := SafeJoin(root, bad); err == nil {
			t.Errorf("SafeJoin(%q) should fail", bad)
		}
	}
	if _, err := SafeJoin(root, "data/x.csv"); err != nil {
		t.Errorf("valid path rejected: %v", err)
	}
}

func TestCSVQuarantinesMalformedRows(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "a.csv", "id,amount\n1,10.00\n2,20.00,extra\n3,\"bad\"quote\n4,40.5\n")
	c, err := Open(domain.SourceSpec{SourceID: "erp", Adapter: "csv-v1", Location: "a.csv", SchemaVersion: "1", Scope: domain.SourceScope{EntityType: "order"}, Completeness: "declared-complete"}, Env{ImportRoot: dir, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	recs, rej, _, last := readAll(t, c, 2)
	if len(recs) != 2 || len(rej) != 2 {
		t.Fatalf("want 2 records + 2 rejects, got %d/%d (%+v)", len(recs), len(rej), rej)
	}
	if *recs[1].Fields["amount"] != "40.5" || recs[0].EntityType != "order" || *recs[0].Op != "SNAPSHOT" {
		t.Fatalf("unexpected record %+v", recs[1])
	}
	if last.Completeness != "declared-complete" || !strings.HasPrefix(last.Boundary["input_digest"], "sha256:") {
		t.Fatalf("bad completeness/boundary %+v", last)
	}
	// Deterministic event ids across re-reads (idempotent ingestion depends on it).
	c2, _ := Open(domain.SourceSpec{SourceID: "erp", Adapter: "csv-v1", Location: "a.csv", SchemaVersion: "1"}, Env{ImportRoot: dir, Now: fixedNow})
	recs2, _, _, _ := readAll(t, c2, 100)
	if *recs2[0].EventID != *recs[0].EventID {
		t.Fatal("event ids are not stable")
	}
}

func TestCSVRejectsDuplicateHeader(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "d.csv", "id,id\n1,2\n")
	if _, err := Open(domain.SourceSpec{Adapter: "csv-v1", Location: "d.csv"}, Env{ImportRoot: dir}); err == nil {
		t.Fatal("duplicate header must fail")
	}
}

func TestJSONLPreservesNumbersAndQuarantines(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "e.jsonl", `{"id":"a","amount":12345678901234567890.12,"meta":{"k":"v"}}`+"\n{broken\n[1,2]\n")
	c, err := Open(domain.SourceSpec{SourceID: "s", Adapter: "jsonl-v1", Location: "e.jsonl", EventID: domain.EventIDSpec{Field: "id"}}, Env{ImportRoot: dir, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	recs, rej, _, _ := readAll(t, c, 10)
	if len(recs) != 1 || len(rej) != 2 {
		t.Fatalf("got %d recs %d rejects", len(recs), len(rej))
	}
	if *recs[0].Fields["amount"] != "12345678901234567890.12" || *recs[0].Fields["meta.k"] != "v" || *recs[0].EventID != "a" {
		t.Fatalf("bad record %+v", recs[0].Fields)
	}
	if _, ok := recs[0].Fields["id"]; ok {
		t.Fatal("event id field should be lifted out of fields")
	}
}

func TestXLSXFormulaCellsQuarantinedAndMacrosRefused(t *testing.T) {
	dir := t.TempDir()
	f := excelize.NewFile()
	_ = f.SetSheetRow("Sheet1", "A1", &[]any{"id", "amount"})
	_ = f.SetSheetRow("Sheet1", "A2", &[]any{"1", "10.00"})
	_ = f.SetCellValue("Sheet1", "A3", "2")
	_ = f.SetCellFormula("Sheet1", "B3", "B2*2")
	if err := f.SaveAs(filepath.Join(dir, "w.xlsx")); err != nil {
		t.Fatal(err)
	}
	c, err := Open(domain.SourceSpec{SourceID: "x", Adapter: "xlsx-v1", Location: "w.xlsx"}, Env{ImportRoot: dir, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	recs, rej, _, _ := readAll(t, c, 10)
	if len(recs) != 1 || len(rej) != 1 || rej[0].Reason != "formula_cell" {
		t.Fatalf("got %d recs, rejects %+v", len(recs), rej)
	}
	if *recs[0].Fields["amount"] != "10.00" {
		t.Fatalf("cached text not preserved: %q", *recs[0].Fields["amount"])
	}
	writeFile(t, dir, "m.xlsx", "not a zip")
	if _, err := Open(domain.SourceSpec{Adapter: "xlsx-v1", Location: "m.xlsx"}, Env{ImportRoot: dir}); err == nil {
		t.Fatal("invalid workbook must fail")
	}
}

func TestOTLPSpansKeepTraceLinks(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "t.json", `{"resourceSpans":[{"scopeSpans":[{"spans":[
	 {"traceId":"t1","spanId":"s1","name":"post","startTimeUnixNano":"1700000000000000000"},
	 {"traceId":"t1","spanId":"s2","parentSpanId":"s1","name":"consume","attributes":[{"key":"order.id","value":{"stringValue":"O-1"}}]}]}]}]}`)
	c, err := Open(domain.SourceSpec{SourceID: "otel", Adapter: "otlp-json-v1", Location: "t.json"}, Env{ImportRoot: dir, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	recs, _, _, _ := readAll(t, c, 10)
	if len(recs) != 2 || *recs[1].ParentSpanRef != "s1" || *recs[1].TraceRef != "t1" || *recs[1].Fields["order.id"] != "O-1" || recs[0].EventTime == nil {
		t.Fatalf("bad spans %+v", recs)
	}
}

func odataServer(t *testing.T, failPage2 bool) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("connector issued %s", r.Method)
		}
		if r.Header.Get("Authorization") != "Bearer zq-secret-77" {
			w.WriteHeader(401)
			return
		}
		switch r.URL.Query().Get("$skiptoken") {
		case "":
			fmt.Fprintf(w, `{"value":[{"Ref_Key":"1","Amount":"10.00"},{"Ref_Key":"2","Amount":"20.00"}],"@odata.nextLink":"%s/Orders?$skiptoken=2"}`, srv.URL)
		case "2":
			if failPage2 {
				w.WriteHeader(503)
				return
			}
			fmt.Fprint(w, `{"value":[{"Ref_Key":"3","Amount":"30.00"}],"@odata.deltaLink":"delta-abc"}`)
		}
	}))
	return srv
}

func httpEnv(srv *httptest.Server) Env {
	u, _ := url.Parse(srv.URL)
	os.Setenv("SF_SECRET_TEST_ODATA_TOKEN", "zq-secret-77")
	return Env{AllowHosts: []string{u.Host}, HTTP: srv.Client(), Now: fixedNow, Secrets: EnvSecrets{}}
}

func TestODataPaginationAndDelta(t *testing.T) {
	srv := odataServer(t, false)
	defer srv.Close()
	spec := domain.SourceSpec{SourceID: "1c", Adapter: "odata-v4", Location: srv.URL, SecretRef: "env://SF_SECRET_TEST_ODATA_TOKEN", Scope: domain.SourceScope{EntitySets: []string{"Orders"}}, EventID: domain.EventIDSpec{Field: "Ref_Key"},
		Completeness: "declared-complete"}
	c, err := Open(spec, httpEnv(srv))
	if err != nil {
		t.Fatal(err)
	}
	recs, _, gaps, last := readAll(t, c, 2)
	if len(recs) != 3 || len(gaps) != 0 || last.Boundary["delta:Orders"] != "delta-abc" || last.Completeness != "declared-complete" {
		t.Fatalf("recs=%d gaps=%v last=%+v", len(recs), gaps, last)
	}
}

// A paginated API read is complete only when the source owner
// declared it (approved spec.completeness); otherwise it is heuristic and never supports
// absence inference.
func TestHTTPWithoutDeclarationIsHeuristic(t *testing.T) {
	srv := odataServer(t, false)
	defer srv.Close()
	spec := domain.SourceSpec{SourceID: "1c", Adapter: "odata-v4", Location: srv.URL, SecretRef: "env://SF_SECRET_TEST_ODATA_TOKEN", Scope: domain.SourceScope{EntitySets: []string{"Orders"}}}
	c, _ := Open(spec, httpEnv(srv))
	recs, _, _, last := readAll(t, c, 2)
	if len(recs) != 3 || last.Completeness != "heuristic" {
		t.Fatalf("undeclared API read must be heuristic: recs=%d completeness=%q", len(recs), last.Completeness)
	}
}

// pagedODataServer is a standard-conformant OData v4 service: $top caps the total result,
// the page size follows Prefer: odata.maxpagesize, and paging is server-driven (nextLink).
func pagedODataServer(t *testing.T, rows int, seen *[]*http.Request) *httptest.Server {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*seen = append(*seen, r)
		q := r.URL.Query()
		total := rows
		if v := q.Get("$top"); v != "" {
			fmt.Sscan(v, &total)
		}
		size := 1000
		if p := r.Header.Get("Prefer"); strings.HasPrefix(p, "odata.maxpagesize=") {
			fmt.Sscan(strings.TrimPrefix(p, "odata.maxpagesize="), &size)
		}
		skip := 0
		fmt.Sscan(q.Get("$skiptoken"), &skip)
		var items []string
		for i := skip; i < total && i < skip+size; i++ {
			items = append(items, fmt.Sprintf(`{"Ref_Key":"%d","Amount":"1.00"}`, i))
		}
		next := ""
		if skip+size < total {
			nq := url.Values{"$skiptoken": {fmt.Sprint(skip + size)}}
			if f := q.Get("$filter"); f != "" {
				nq.Set("$filter", f)
			}
			next = fmt.Sprintf(`,"@odata.nextLink":%q`, srv.URL+r.URL.Path+"?"+nq.Encode())
		}
		fmt.Fprintf(w, `{"value":[%s]%s}`, strings.Join(items, ","), next)
	}))
	return srv
}

// The connector never sends $top (which caps the total in
// standard OData); it asks for server-driven pages and follows nextLink until the end, and
// keeps a query the approved location already carries.
func TestODataReadsWholeCollectionWithServerPaging(t *testing.T) {
	var seen []*http.Request
	srv := pagedODataServer(t, 7, &seen)
	defer srv.Close()
	spec := domain.SourceSpec{SourceID: "1c", Adapter: "odata-v4", Location: srv.URL + "/odata?$filter=" + url.QueryEscape("Posted eq true"), Scope: domain.SourceScope{EntitySets: []string{"Orders"}},
		EventID: domain.EventIDSpec{Field: "Ref_Key"}, Completeness: "declared-complete"}
	env := httpEnv(srv)
	spec.SecretRef = ""
	c, err := Open(spec, env)
	if err != nil {
		t.Fatal(err)
	}
	recs, _, gaps, last := readAll(t, c, 3)
	if len(recs) != 7 || len(gaps) != 0 || last.Completeness != "declared-complete" {
		t.Fatalf("whole collection must be read: recs=%d gaps=%v completeness=%q", len(recs), gaps, last.Completeness)
	}
	if len(seen) != 3 {
		t.Fatalf("expected 3 server-driven pages, got %d requests", len(seen))
	}
	first := seen[0]
	if first.URL.Path != "/odata/Orders" || first.URL.Query().Get("$filter") != "Posted eq true" || first.URL.Query().Has("$top") {
		t.Fatalf("first request %s must keep the location query and carry no $top", first.URL)
	}
	if first.Header.Get("Prefer") != "odata.maxpagesize=3" {
		t.Fatalf("Prefer header = %q", first.Header.Get("Prefer"))
	}
}

// A page that failed in one read leaves a
// "gap:" cursor; the next read restarts that collection from its start (a fresh read) instead
// of carrying the gap forever.
func TestHTTPNewReadRestartsCollectionAfterFailedPage(t *testing.T) {
	fail := true
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("$skiptoken") == "2" {
			if fail {
				w.WriteHeader(503)
				return
			}
			fmt.Fprint(w, `{"value":[{"Ref_Key":"3"}]}`)
			return
		}
		fmt.Fprintf(w, `{"value":[{"Ref_Key":"1"},{"Ref_Key":"2"}],"@odata.nextLink":"%s/Orders?$skiptoken=2"}`, srv.URL)
	}))
	defer srv.Close()
	spec := domain.SourceSpec{SourceID: "1c", Adapter: "odata-v4", Location: srv.URL, Scope: domain.SourceScope{EntitySets: []string{"Orders"}}, EventID: domain.EventIDSpec{Field: "Ref_Key"}, Completeness: "declared-complete"}
	c1, _ := Open(spec, httpEnv(srv))
	_, _, gaps, last := readAll(t, c1, 2)
	if len(gaps) != 1 || !strings.HasPrefix(last.Next["set:Orders"], "gap:") {
		t.Fatalf("first read: gaps=%v next=%v", gaps, last.Next)
	}
	fail = false
	c2, _ := Open(spec, httpEnv(srv))
	cur := last.Next
	var recs []RawRecord
	fresh := false
	for i := 0; i < 10; i++ {
		pg, err := c2.ReadPage(context.Background(), cur, 2)
		if err != nil {
			t.Fatal(err)
		}
		if i == 0 {
			fresh = pg.Fresh
		}
		if len(pg.Gaps) != 0 {
			t.Fatalf("second read must not report the old gap again: %v", pg.Gaps)
		}
		recs = append(recs, pg.Records...)
		cur = pg.Next
		if pg.Done {
			break
		}
	}
	if len(recs) != 3 || !fresh || !strings.HasPrefix(cur["set:Orders"], "done:") {
		t.Fatalf("the new read must re-read the collection from its start: recs=%d fresh=%v next=%v", len(recs), fresh, cur)
	}
}

// Retry-After on 429/503 is honoured before the next attempt.
func TestHTTPHonoursRetryAfter(t *testing.T) {
	var times []time.Time
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		times = append(times, time.Now())
		if len(times) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(429)
			return
		}
		fmt.Fprint(w, `{"value":[{"Ref_Key":"1"}]}`)
	}))
	defer srv.Close()
	spec := domain.SourceSpec{SourceID: "1c", Adapter: "odata-v4", Location: srv.URL, Scope: domain.SourceScope{EntitySets: []string{"Orders"}}}
	c, _ := Open(spec, httpEnv(srv))
	recs, _, gaps, _ := readAll(t, c, 10)
	if len(recs) != 1 || len(gaps) != 0 || len(times) != 2 {
		t.Fatalf("recs=%d gaps=%v requests=%d", len(recs), gaps, len(times))
	}
	if d := times[1].Sub(times[0]); d < 900*time.Millisecond {
		t.Fatalf("retried after %s, Retry-After asked for 1s", d)
	}
}

// Delta links are followed by the next read: changed entities are new observations, removed
// entities with their key properties become deletions, removed entities identified only by
// @id are quarantined (their key is unknown), and an expired delta link falls back to a full
// fresh read of the collection.
func TestODataFollowsDeltaLink(t *testing.T) {
	expired := false
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("$deltatoken") {
		case "":
			fmt.Fprintf(w, `{"value":[{"Ref_Key":"1","Amount":"10.00"},{"Ref_Key":"2","Amount":"20.00"}],"@odata.deltaLink":"%s/Orders?$deltatoken=d1"}`, srv.URL)
		case "d1":
			if expired {
				w.WriteHeader(410)
				return
			}
			fmt.Fprintf(w, `{"value":[{"Ref_Key":"1","Amount":"11.00"},{"@removed":{"reason":"deleted"},"Ref_Key":"2"},{"@odata.removed":{"reason":"deleted"},"@id":"Orders('9')"}],"@odata.deltaLink":"%s/Orders?$deltatoken=d2"}`, srv.URL)
		default:
			fmt.Fprint(w, `{"value":[]}`)
		}
	}))
	defer srv.Close()
	spec := domain.SourceSpec{SourceID: "1c", Adapter: "odata-v4", Location: srv.URL, Scope: domain.SourceScope{EntitySets: []string{"Orders"}, EntityType: "order"},
		Keys: map[string][]string{"order": {"Ref_Key"}}, Completeness: "declared-complete"}
	c1, _ := Open(spec, httpEnv(srv))
	_, _, _, last := readAll(t, c1, 10)
	if last.Next["set:Orders"] != "done:"+srv.URL+"/Orders?$deltatoken=d1" {
		t.Fatalf("delta link not kept: %v", last.Next)
	}
	c2, _ := Open(spec, httpEnv(srv))
	pg, err := c2.ReadPage(context.Background(), last.Next, 10)
	if err != nil {
		t.Fatal(err)
	}
	if pg.Fresh || pg.Method != "api-delta" || !pg.Done || pg.Completeness != "declared-complete" {
		t.Fatalf("delta read: fresh=%v method=%q done=%v completeness=%q", pg.Fresh, pg.Method, pg.Done, pg.Completeness)
	}
	if len(pg.Records) != 2 || *pg.Records[0].Fields["Amount"] != "11.00" || *pg.Records[1].Op != "DELETE" || *pg.Records[1].Fields["Ref_Key"] != "2" {
		t.Fatalf("delta records: %+v", pg.Records)
	}
	if len(pg.Rejects) != 1 || !strings.Contains(pg.Rejects[0].Reason, "key") {
		t.Fatalf("a removed entity without key properties must be quarantined: %+v", pg.Rejects)
	}
	if pg.Next["set:Orders"] != "done:"+srv.URL+"/Orders?$deltatoken=d2" {
		t.Fatalf("next delta link: %v", pg.Next)
	}
	// Expired delta link: a full fresh read of the collection.
	expired = true
	c3, _ := Open(spec, httpEnv(srv))
	pg, err = c3.ReadPage(context.Background(), last.Next, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Records) != 2 || !pg.Fresh || len(pg.Gaps) != 0 || pg.Method != "api-pagination" {
		t.Fatalf("expired delta must fall back to a full read: %+v", pg)
	}
}

// HTTP Basic (the standard 1C publication auth) and OAuth2
// client credentials with an allowlisted token URL, refreshed once on 401; credentials never
// appear in errors or gaps.
func TestHTTPBasicAndOAuth2ClientCredentials(t *testing.T) {
	tokens, tokenReqs := 0, 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/token":
			tokenReqs++
			user, pass, ok := r.BasicAuth()
			_ = r.ParseForm()
			if r.Method != http.MethodPost || !ok || user != "client-a" || pass != "s3cr3t-c" || r.PostForm.Get("grant_type") != "client_credentials" || r.PostForm.Get("scope") != "orders.read" {
				w.WriteHeader(400)
				return
			}
			tokens++
			fmt.Fprintf(w, `{"access_token":"tok-%d","token_type":"Bearer","expires_in":3600}`, tokens)
		case "/basic/Orders":
			if u, p, ok := r.BasicAuth(); !ok || u != "svc-reader" || p != "pa55:word" {
				w.WriteHeader(401)
				return
			}
			fmt.Fprint(w, `{"value":[{"Ref_Key":"1"}]}`)
		case "/oauth/Orders":
			if r.Method != http.MethodGet {
				t.Errorf("data request with %s", r.Method)
			}
			// tok-1 has expired at the server: the connector must fetch tok-2 once.
			if r.Header.Get("Authorization") != "Bearer tok-2" {
				w.WriteHeader(401)
				return
			}
			fmt.Fprint(w, `{"value":[{"Ref_Key":"1"},{"Ref_Key":"2"}]}`)
		}
	}))
	defer srv.Close()
	env := httpEnv(srv)
	os.Setenv("SF_SECRET_TEST_BASIC", "svc-reader:pa55:word")
	os.Setenv("SF_SECRET_TEST_CLIENT", "client-a:s3cr3t-c")
	basic := domain.SourceSpec{SourceID: "1c", Adapter: "odata-v3", Location: srv.URL + "/basic", SecretRef: "env://SF_SECRET_TEST_BASIC", Scope: domain.SourceScope{EntitySets: []string{"Orders"}},
		Auth: &domain.HTTPAuth{Type: "basic"}}
	c, err := Open(basic, env)
	if err != nil {
		t.Fatal(err)
	}
	if recs, _, gaps, _ := readAll(t, c, 10); len(recs) != 1 || len(gaps) != 0 {
		t.Fatalf("basic auth read: recs=%d gaps=%v", len(recs), gaps)
	}
	oauth := domain.SourceSpec{SourceID: "1c", Adapter: "odata-v4", Location: srv.URL + "/oauth", SecretRef: "env://SF_SECRET_TEST_CLIENT", Scope: domain.SourceScope{EntitySets: []string{"Orders"}},
		Auth: &domain.HTTPAuth{Type: "oauth2-client-credentials", TokenURL: srv.URL + "/token", Scopes: []string{"orders.read"}}}
	c, err = Open(oauth, env)
	if err != nil {
		t.Fatal(err)
	}
	recs, _, gaps, _ := readAll(t, c, 10)
	if len(recs) != 2 || len(gaps) != 0 || tokenReqs != 2 {
		t.Fatalf("oauth2 read: recs=%d gaps=%v token requests=%d (want one refresh after 401)", len(recs), gaps, tokenReqs)
	}
	// A token endpoint outside the egress allowlist is refused.
	bad := oauth
	bad.Auth = &domain.HTTPAuth{Type: "oauth2-client-credentials", TokenURL: "http://idp.example.invalid/token"}
	if _, err := Open(bad, env); err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("token URL outside the allowlist: %v", err)
	}
	// ... and so is one with another scheme than the approved location.
	bad.Auth = &domain.HTTPAuth{Type: "oauth2-client-credentials", TokenURL: strings.Replace(srv.URL, "http://", "https://", 1) + "/token"}
	if _, err := Open(bad, env); err == nil || !strings.Contains(err.Error(), "scheme") {
		t.Fatalf("token URL with another scheme: %v", err)
	}
	// A refused token request is a failed read classified as an authentication problem
	// (INFRA_ERROR, not a data gap), and never leaks the client secret.
	os.Setenv("SF_SECRET_TEST_CLIENT", "client-a:wrong-secret-x")
	c, _ = Open(oauth, env)
	_, err = c.ReadPage(context.Background(), map[string]string{}, 10)
	if err == nil || InfraCode(err) != "auth" || strings.Contains(err.Error(), "wrong-secret-x") || strings.Contains(err.Error(), "tok-") {
		t.Fatalf("failed token request: %v (code %q)", err, InfraCode(err))
	}
}

// A source that cannot be reached at all fails the read
// with an infrastructure classification instead of reporting a data gap.
func TestHTTPUnreachableSourceIsInfraError(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }))
	env := httpEnv(srv)
	spec := domain.SourceSpec{SourceID: "1c", Adapter: "odata-v4", Location: srv.URL, Scope: domain.SourceScope{EntitySets: []string{"Orders"}}}
	c, _ := Open(spec, env)
	if _, err := c.ReadPage(context.Background(), map[string]string{}, 10); InfraCode(err) != "network" {
		t.Fatalf("503 on every first page: %v (code %q)", err, InfraCode(err))
	}
	srv.Close()
	c, _ = Open(spec, env)
	if _, err := c.ReadPage(context.Background(), map[string]string{}, 10); InfraCode(err) != "network" {
		t.Fatalf("connection refused: %v (code %q)", err, InfraCode(err))
	}
}

func TestODataMissingPageBecomesGap(t *testing.T) {
	srv := odataServer(t, true)
	defer srv.Close()
	spec := domain.SourceSpec{SourceID: "1c", Adapter: "odata-v4", Location: srv.URL, SecretRef: "env://SF_SECRET_TEST_ODATA_TOKEN", Scope: domain.SourceScope{EntitySets: []string{"Orders"}}}
	c, _ := Open(spec, httpEnv(srv))
	recs, _, gaps, last := readAll(t, c, 2)
	if len(recs) != 2 || len(gaps) != 1 || last.Completeness != "partial" {
		t.Fatalf("missing page must produce a gap and partial completeness: recs=%d gaps=%v %+v", len(recs), gaps, last)
	}
	if strings.Contains(fmt.Sprint(gaps), "zq-secret-77") {
		t.Fatal("secret leaked into gap reason")
	}
}

func TestHTTPEgressDeniedByDefault(t *testing.T) {
	_, err := Open(domain.SourceSpec{Adapter: "rest-v1", Location: "https://example.invalid/api"}, Env{})
	if err == nil || !strings.Contains(err.Error(), "allowlist") {
		t.Fatalf("expected allowlist refusal, got %v", err)
	}
}

func TestDebeziumFixtureBoundaryAndOffsetGap(t *testing.T) {
	dir := t.TempDir()
	lines := []string{
		`{"topic":"erp.orders","partition":0,"offset":0,"value":{"payload":{"op":"r","after":{"id":"O-1","status":"NEW"},"source":{"snapshot":"true","lsn":10,"ts_ms":1700000000000}}}}`,
		`{"topic":"erp.orders","partition":0,"offset":1,"value":{"payload":{"op":"r","after":{"id":"O-2","status":"NEW"},"source":{"snapshot":"last","lsn":10,"ts_ms":1700000000000}}}}`,
		`{"topic":"erp.orders","partition":0,"offset":2,"value":{"payload":{"op":"u","before":{"id":"O-1","status":"NEW"},"after":{"id":"O-1","status":"PAID"},"source":{"snapshot":"false","lsn":11,"txId":77,"ts_ms":1700000001000}}}}`,
		`{"topic":"erp.orders","partition":0,"offset":5,"value":{"payload":{"op":"d","before":{"id":"O-2","status":"NEW"},"source":{"lsn":12,"txId":78}}}}`,
		`{"topic":"erp.orders","partition":0,"offset":6,"value":null}`,
		`{"topic":"erp.orders","partition":0,"offset":7,"value":{"payload":{"op":"x"}}}`,
	}
	writeFile(t, dir, "cdc.jsonl", strings.Join(lines, "\n"))
	spec := domain.SourceSpec{SourceID: "erp-cdc", Adapter: "debezium-postgres-v1", Location: "cdc.jsonl", Scope: domain.SourceScope{EntityType: "order"}}
	c, err := Open(spec, Env{ImportRoot: dir, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	pg1, err := c.ReadPage(context.Background(), map[string]string{}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if pg1.Boundary["erp.orders:0"] != "snapshot-complete@1" || *pg1.Records[0].Op != "SNAPSHOT" {
		t.Fatalf("snapshot boundary missing: %+v", pg1.Boundary)
	}
	pg2, _ := c.ReadPage(context.Background(), pg1.Next, 10)
	if len(pg2.Records) != 2 || *pg2.Records[0].Op != "UPDATE" || *pg2.Records[0].TransactionRef != "77" || *pg2.Records[0].Fields["status"] != "PAID" {
		t.Fatalf("bad stream records %+v", pg2.Records)
	}
	if *pg2.Records[1].Op != "DELETE" || *pg2.Records[1].Fields["id"] != "O-2" {
		t.Fatal("delete must carry before-state")
	}
	if len(pg2.Gaps) != 1 || pg2.Gaps[0].From != "3" || pg2.Gaps[0].To != "5" {
		t.Fatalf("offset gap not reported: %+v", pg2.Gaps)
	}
	if len(pg2.Rejects) != 1 || pg2.Next["erp.orders:0"] != "8" {
		t.Fatalf("rejects=%+v next=%v", pg2.Rejects, pg2.Next)
	}
	// Re-reading from the same cursor yields identical event ids (at-least-once dedup).
	pg2b, _ := c.ReadPage(context.Background(), pg1.Next, 10)
	if *pg2b.Records[0].EventID != *pg2.Records[0].EventID {
		t.Fatal("event ids not stable across re-reads")
	}
}

// The stream watermark is the start time of a read
// that caught up with the end offsets captured when it started (provider-offered completion),
// never the wall-clock time of each message; a read that stopped before the end reports
// partial completeness and no watermark.
func TestStreamWatermarkIsReadStartOfCaughtUpRead(t *testing.T) {
	dir := t.TempDir()
	var lines []string
	for p := 0; p < 2; p++ {
		for o := 0; o < 3; o++ {
			lines = append(lines, fmt.Sprintf(`{"topic":"wms","partition":%d,"offset":%d,"value":{"event_id":"E-%d-%d","ts":"2026-02-01T00:00:00Z"}}`, p, o, p, o))
		}
	}
	writeFile(t, dir, "events.jsonl", strings.Join(lines, "\n"))
	spec := domain.SourceSpec{SourceID: "wms", Adapter: "kafka-v1", Location: "events.jsonl", EventID: domain.EventIDSpec{Field: "event_id"}, Scope: domain.SourceScope{EntityType: "reservation"}}
	clock := fixedNow()
	env := Env{ImportRoot: dir, Now: func() time.Time { return clock }}
	c, err := Open(spec, env)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := c.ReadPage(context.Background(), map[string]string{}, 4)
	if err != nil {
		t.Fatal(err)
	}
	if pg.Done || pg.Watermark != "" || pg.Completeness != "partial" {
		t.Fatalf("a page before the end offsets: done=%v watermark=%q completeness=%q", pg.Done, pg.Watermark, pg.Completeness)
	}
	clock = clock.Add(time.Minute) // later pages of the same read keep the read-start bound
	pg2, _ := c.ReadPage(context.Background(), pg.Next, 4)
	want := fixedNow().UTC().Format(time.RFC3339Nano)
	if !pg2.Done || pg2.Watermark != want || pg2.Completeness != "offset-watermark" {
		t.Fatalf("caught-up read: done=%v watermark=%q (want %s) completeness=%q", pg2.Done, pg2.Watermark, want, pg2.Completeness)
	}
	if pg2.PartitionWatermarks["wms:0"] != want || pg2.PartitionWatermarks["wms:1"] != want {
		t.Fatalf("per-partition watermarks: %v", pg2.PartitionWatermarks)
	}
	// A new read with nothing new: caught up at its own start.
	c2, _ := Open(spec, env)
	pg3, _ := c2.ReadPage(context.Background(), pg2.Next, 4)
	if !pg3.Done || len(pg3.Records) != 0 || pg3.Watermark != clock.UTC().Format(time.RFC3339Nano) {
		t.Fatalf("empty caught-up read: %+v", pg3)
	}
}

// SF-FR-09: offsets delivered out of order within one read (0, 1, 3, 2, 4) are all
// observed: no gap is recorded, and the cursor never moves backwards.
func TestStreamOutOfOrderOffsetsWithinAReadAreNoGap(t *testing.T) {
	dir := t.TempDir()
	var lines []string
	for _, o := range []int{0, 1, 3, 2, 4} {
		lines = append(lines, fmt.Sprintf(`{"topic":"wms","partition":0,"offset":%d,"value":{"event_id":"E%d"}}`, o, o))
	}
	writeFile(t, dir, "events.jsonl", strings.Join(lines, "\n"))
	spec := domain.SourceSpec{SourceID: "wms", Adapter: "kafka-v1", Location: "events.jsonl", EventID: domain.EventIDSpec{Field: "event_id"}}
	c, _ := Open(spec, Env{ImportRoot: dir, Now: fixedNow})
	pg, err := c.ReadPage(context.Background(), map[string]string{}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Gaps) != 0 || len(pg.Records) != 5 || pg.Next["wms:0"] != "5" {
		t.Fatalf("out-of-order offsets: gaps=%+v records=%d next=%v", pg.Gaps, len(pg.Records), pg.Next)
	}
	// A truly missing offset is still a gap.
	writeFile(t, dir, "events.jsonl", strings.Join([]string{lines[0], lines[1], lines[2], lines[4]}, "\n"))
	c, _ = Open(spec, Env{ImportRoot: dir, Now: fixedNow})
	pg, _ = c.ReadPage(context.Background(), map[string]string{}, 10)
	if len(pg.Gaps) != 1 || pg.Gaps[0].From != "2" || pg.Gaps[0].To != "3" {
		t.Fatalf("missing offset 2: %+v", pg.Gaps)
	}
}

// SF-FR-06 / SF-FR-09: a change missing inside a Debezium transaction (total_order jumps
// from 1 to 3 while the offsets are contiguous) is a gap ending at the offset after the jump.
func TestDebeziumMissingChangeInsideTransactionIsGap(t *testing.T) {
	dir := t.TempDir()
	ev := func(off int, id string, tx, order int) string {
		return fmt.Sprintf(`{"topic":"core","partition":0,"offset":%d,"value":{"op":"u","after":{"id":"%s","balance":"1"},"source":{"txId":%d,"lsn":%d},"transaction":{"id":"%d:%d","total_order":%d,"data_collection_order":%d}}}`, off, id, tx, 100+off, tx, 100+off, order, order)
	}
	spec := domain.SourceSpec{SourceID: "core", Adapter: "debezium-postgres-v1", Location: "cdc.jsonl", Scope: domain.SourceScope{EntityType: "account"}}
	read := func(lines ...string) Page {
		writeFile(t, dir, "cdc.jsonl", strings.Join(lines, "\n"))
		c, err := Open(spec, Env{ImportRoot: dir, Now: fixedNow})
		if err != nil {
			t.Fatal(err)
		}
		pg, err := c.ReadPage(context.Background(), map[string]string{}, 20)
		if err != nil {
			t.Fatal(err)
		}
		return pg
	}
	pg := read(ev(0, "A-1", 8000, 1), ev(1, "A-2", 8000, 2), ev(2, "A-1", 8100, 1), ev(3, "A-3", 8100, 3), ev(4, "A-4", 8200, 1))
	if len(pg.Gaps) != 1 || pg.Gaps[0].Partition != "core:0" || pg.Gaps[0].To != "3" || !strings.Contains(pg.Gaps[0].Reason, "transaction 8100") {
		t.Fatalf("missing total_order 2 of transaction 8100: %+v", pg.Gaps)
	}
	// Complete transactions: no gap.
	pg = read(ev(0, "A-1", 8000, 1), ev(1, "A-2", 8000, 2), ev(2, "A-1", 8100, 1), ev(3, "A-3", 8100, 2))
	if len(pg.Gaps) != 0 {
		t.Fatalf("complete transactions: %+v", pg.Gaps)
	}
}

// Offsets the broker no longer holds (retention) before the first read, or between the
// checkpoint and the earliest retained offset, are gaps: never silently skipped.
func TestStreamRetentionBeforeReadIsGap(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "events.jsonl", `{"topic":"wms","partition":0,"offset":5,"value":{"event_id":"E5"}}
{"topic":"wms","partition":0,"offset":6,"value":{"event_id":"E6"}}`)
	spec := domain.SourceSpec{SourceID: "wms", Adapter: "kafka-v1", Location: "events.jsonl", EventID: domain.EventIDSpec{Field: "event_id"}}
	c, _ := Open(spec, Env{ImportRoot: dir, Now: fixedNow})
	pg, _ := c.ReadPage(context.Background(), map[string]string{}, 10)
	if len(pg.Gaps) != 1 || pg.Gaps[0].From != "0" || pg.Gaps[0].To != "5" || len(pg.Records) != 2 || pg.Next["wms:0"] != "7" {
		t.Fatalf("first read after retention: gaps=%+v records=%d next=%v", pg.Gaps, len(pg.Records), pg.Next)
	}
	c2, _ := Open(spec, Env{ImportRoot: dir, Now: fixedNow})
	pg, _ = c2.ReadPage(context.Background(), map[string]string{"wms:0": "2"}, 10)
	if len(pg.Gaps) != 1 || pg.Gaps[0].From != "2" || pg.Gaps[0].To != "5" {
		t.Fatalf("checkpoint before the earliest retained offset: %+v", pg.Gaps)
	}
}

// SF-FR-07, SF-T-07: a queue is read only when the approved spec declares it a dedicated
// mirror (scope.mirrorOf names the business queue it copies); its name proves nothing.
func TestRabbitRefusesNonMirrorQueue(t *testing.T) {
	for _, sc := range []domain.SourceScope{
		{Queue: "orders"},                     // no declaration
		{Queue: "orders-mirror"},              // a name is not a declaration
		{Queue: "orders", MirrorOf: "orders"}, // the business queue itself
		{MirrorOf: "orders"},                  // no queue
	} {
		_, err := Open(domain.SourceSpec{Adapter: "rabbitmq-mirror-v1", Location: "amqp://mq.internal:5672/", Scope: sc}, Env{AllowHosts: []string{"mq.internal"}})
		if err == nil || !strings.Contains(err.Error(), "mirror") {
			t.Errorf("scope %+v: expected mirror-queue refusal, got %v", sc, err)
		}
		if p := RabbitScopeProblem(domain.SourceSpec{Adapter: "rabbitmq-mirror-v1", Scope: sc}); p == "" {
			t.Errorf("scope %+v: RabbitScopeProblem accepted it", sc)
		}
	}
	if p := RabbitScopeProblem(domain.SourceSpec{Adapter: "rabbitmq-mirror-v1", Scope: domain.SourceScope{Queue: "sf-copy", MirrorOf: "orders"}}); p != "" {
		t.Fatalf("declared mirror refused: %s", p)
	}
}

func TestSQLRequiresApprovedTablesAndSecret(t *testing.T) {
	if _, err := Open(domain.SourceSpec{Adapter: "postgres-snapshot-v1"}, Env{}); err == nil {
		t.Fatal("tables required")
	}
	if _, err := Open(domain.SourceSpec{Adapter: "postgres-snapshot-v1", Scope: domain.SourceScope{Tables: []string{"orders; drop table x"}}}, Env{}); err == nil {
		t.Fatal("identifier injection must be refused")
	}
	if _, err := Open(domain.SourceSpec{Adapter: "postgres-snapshot-v1", Scope: domain.SourceScope{Tables: []string{"public.orders"}}}, Env{}); err == nil {
		t.Fatal("dsn secret required")
	}
	e := redact(errors.New("dial postgres://ro:hunter2@db/x failed"), "postgres://ro:hunter2@db/x")
	if strings.Contains(e.Error(), "hunter2") {
		t.Fatal("secret not redacted")
	}
}

func TestWebhookSignatureReplayAndStale(t *testing.T) {
	spec := domain.SourceSpec{SourceID: "wh", Adapter: "webhook-v1", EventID: domain.EventIDSpec{Field: "event_id"}}
	secret := []byte("s3cret")
	now := fixedNow()
	body := []byte(`{"event_id":"e1","order":"O-1"}`)
	sig := SignWebhook(secret, now, body)
	n := &MemNonces{}
	recs, err := VerifyWebhook(context.Background(), spec, secret, sig, "", body, now, n)
	if err != nil || len(recs) != 1 || *recs[0].EventID != "e1" {
		t.Fatalf("valid webhook rejected: %v", err)
	}
	if _, err := VerifyWebhook(context.Background(), spec, secret, sig, "", body, now, n); !errors.Is(err, ErrWebhookReplay) {
		t.Fatalf("replay not detected: %v", err)
	}
	if _, err := VerifyWebhook(context.Background(), spec, secret, sig, "", []byte(`{"event_id":"e2"}`), now, &MemNonces{}); !errors.Is(err, ErrWebhookSignature) {
		t.Fatalf("tampered body accepted: %v", err)
	}
	old := SignWebhook(secret, now.Add(-time.Hour), body)
	if _, err := VerifyWebhook(context.Background(), spec, secret, old, "", body, now, &MemNonces{}); !errors.Is(err, ErrWebhookStale) {
		t.Fatalf("stale webhook accepted: %v", err)
	}
	if _, err := VerifyWebhook(context.Background(), spec, []byte("other"), sig, "", body, now, &MemNonces{}); !errors.Is(err, ErrWebhookSignature) {
		t.Fatal("wrong secret accepted")
	}
}

// A new read of an OData/REST source re-reads collections an earlier read
// finished; an unchanged item keeps its event id, a changed one gets a new id. (A collection
// that returned a delta link is followed by its delta link instead: TestODataFollowsDeltaLink.)
func TestHTTPReReadsFinishedCollection(t *testing.T) {
	amount := "10.00"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"value":[{"Ref_Key":"1","Amount":"%s"},{"Ref_Key":"2","Amount":"20.00"}]}`, amount)
	}))
	defer srv.Close()
	spec := domain.SourceSpec{SourceID: "1c", Adapter: "odata-v4", Location: srv.URL, SecretRef: "env://SF_SECRET_TEST_ODATA_TOKEN", Scope: domain.SourceScope{EntitySets: []string{"Orders"}},
		Completeness: "declared-complete"}
	c1, _ := Open(spec, httpEnv(srv))
	first, _, _, last := readAll(t, c1, 10)
	if len(first) != 2 || !strings.HasPrefix(last.Next["set:Orders"], "done:") || !last.Fresh {
		t.Fatalf("first read: %d records, last=%+v", len(first), last)
	}
	amount = "11.00"
	c2, _ := Open(spec, httpEnv(srv))
	pg, err := c2.ReadPage(context.Background(), last.Next, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Records) != 2 || !pg.Done || !pg.Fresh || pg.Completeness != "declared-complete" {
		t.Fatalf("a new read must re-read the finished collection: %+v", pg)
	}
	if *pg.Records[0].EventID == *first[0].EventID || *pg.Records[1].EventID != *first[1].EventID {
		t.Fatalf("event ids must follow content: %s/%s vs %s/%s", *first[0].EventID, *first[1].EventID, *pg.Records[0].EventID, *pg.Records[1].EventID)
	}
	// Within one read, a finished collection is not read again.
	if pg2, _ := c2.ReadPage(context.Background(), pg.Next, 10); len(pg2.Records) != 0 || !pg2.Done {
		t.Fatalf("finished collection re-read within the same read: %+v", pg2)
	}
}

// Every SQL ingest takes a new snapshot and reads it from the first row, never
// from the row index an earlier snapshot stopped at.
func TestSQLNewSnapshotIgnoresStaleCursor(t *testing.T) {
	orig := takeSnapshot
	defer func() { takeSnapshot = orig }()
	takeSnapshot = func(c *sqlConnector, _ context.Context) error {
		for _, id := range []string{"1", "2"} {
			c.rows = append(c.rows, row{fields: map[string]*string{"id": sp(id)}})
		}
		c.bound, c.loaded = map[string]string{"pg_snapshot": "100:100:"}, true
		return nil
	}
	c := &sqlConnector{spec: domain.SourceSpec{SourceID: "erp", Scope: domain.SourceScope{EntityType: "order"}}, env: Env{Now: fixedNow}}
	pg, err := c.ReadPage(context.Background(), map[string]string{"snapshot": "2"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(pg.Records) != 2 || !pg.Done || !pg.Fresh {
		t.Fatalf("new snapshot must be read from the start: %+v", pg)
	}
	if pg, _ = c.ReadPage(context.Background(), pg.Next, 10); len(pg.Records) != 0 || pg.Fresh {
		t.Fatalf("within one snapshot the cursor is honoured: %+v", pg)
	}
}

// Records carry the source's declared classification instead of a hard-coded "synthetic".
func TestBuildRecordCarriesDeclaredClassification(t *testing.T) {
	v := "x"
	fields := map[string]*string{"email": &v, "qty": &v}
	now := time.Date(2026, 12, 19, 0, 0, 0, 0, time.UTC)
	spec := domain.SourceSpec{SourceID: "crm", SchemaVersion: "v1", Keys: map[string][]string{"customer": {"id"}}}
	if c := buildRecord(spec, "p0", "1", fields, now).Classification; c == "synthetic" || c == "restricted" {
		t.Fatalf("unclassified source record labelled %q", c)
	}
	spec.FieldClassifications = map[string]string{"email": "pii", "qty": "money"}
	if c := buildRecord(spec, "p0", "1", fields, now).Classification; c != "restricted" {
		t.Fatalf("record with a pii field labelled %q, want restricted", c)
	}
	spec.FieldClassifications = map[string]string{"token": "secret"}
	if c := buildRecord(spec, "p0", "1", fields, now).Classification; c != "restricted" {
		t.Fatalf("record of a source with a secret field labelled %q, want restricted", c)
	}
}

// A REST collection that returns a delta link (a URL) is followed by the next read, like an
// OData v4 delta link; an opaque delta token is never turned into a request.
func TestRESTFollowsDeltaLink(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Query().Get("since") {
		case "":
			fmt.Fprint(w, `{"items":[{"id":"1","amount":"10.00"},{"id":"2","amount":"20.00"}],"deltaLink":"/orders?since=d1"}`)
		case "d1":
			fmt.Fprint(w, `{"items":[{"id":"2","amount":"21.00"},{"@removed":{"reason":"deleted"},"id":"1"}],"delta_link":"/orders?since=d2"}`)
		default:
			fmt.Fprint(w, `{"items":[]}`)
		}
	}))
	defer srv.Close()
	spec := domain.SourceSpec{SourceID: "api", Adapter: "rest-v1", Location: srv.URL + "/orders", Scope: domain.SourceScope{EntityType: "order"},
		Keys: map[string][]string{"order": {"id"}}, Completeness: "declared-complete"}
	c1, _ := Open(spec, httpEnv(srv))
	_, _, _, last := readAll(t, c1, 10)
	if last.Next["set:"] != "done:/orders?since=d1" {
		t.Fatalf("delta link not kept: %v", last.Next)
	}
	c2, _ := Open(spec, httpEnv(srv))
	pg, err := c2.ReadPage(context.Background(), last.Next, 10)
	if err != nil {
		t.Fatal(err)
	}
	if pg.Fresh || pg.Method != "api-delta" || len(pg.Records) != 2 || *pg.Records[0].Fields["amount"] != "21.00" || *pg.Records[1].Op != "DELETE" {
		t.Fatalf("delta read: fresh=%v method=%q records=%+v", pg.Fresh, pg.Method, pg.Records)
	}
	if pg.Next["set:"] != "done:/orders?since=d2" {
		t.Fatalf("next delta link: %v", pg.Next)
	}
	// An opaque token (not a link) is not followed: the next read is a full fresh read.
	c3, _ := Open(spec, httpEnv(srv))
	pg, err = c3.ReadPage(context.Background(), map[string]string{"set:": "done:opaque-token"}, 10)
	if err != nil {
		t.Fatal(err)
	}
	if !pg.Fresh || pg.Method != "api-pagination" || len(pg.Records) != 2 {
		t.Fatalf("opaque delta token must fall back to a full read: %+v", pg)
	}
}
