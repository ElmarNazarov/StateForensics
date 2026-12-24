package sources

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// deltaTokenServer is a synthetic REST API with an opaque incremental-token protocol: a read
// without a token returns the whole collection and token t1; t1 returns the changes since and
// rotates to t2; t2 has expired (410 Gone); any other token is refused (400). tokenOf reads the
// token from the request (query parameter or header).
func deltaTokenServer(t *testing.T, tokenOf func(*http.Request) string) (*httptest.Server, *[]string) {
	t.Helper()
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		tok := tokenOf(r)
		mu.Lock()
		seen = append(seen, tok)
		mu.Unlock()
		switch tok {
		case "":
			fmt.Fprint(w, `{"items":[{"id":"1","amount":"10.00"},{"id":"2","amount":"20.00"}],"delta_token":"t1"}`)
		case "t1":
			fmt.Fprint(w, `{"items":[{"id":"2","amount":"21.00"},{"@removed":{"reason":"deleted"},"id":"1"}],"delta_token":"t2"}`)
		case "t2":
			http.Error(w, "sync token expired", http.StatusGone)
		default:
			http.Error(w, "invalid token", http.StatusBadRequest)
		}
	}))
	return srv, &seen
}

func deltaSpec(srv *httptest.Server, d *domain.RESTDelta) domain.SourceSpec {
	return domain.SourceSpec{SourceID: "api", Adapter: "rest-v1", Location: srv.URL + "/orders", Scope: domain.SourceScope{EntityType: "order"},
		Keys: map[string][]string{"order": {"id"}}, Completeness: "declared-complete", Delta: d}
}

func readOnce(t *testing.T, spec domain.SourceSpec, srv *httptest.Server, cursor map[string]string) Page {
	t.Helper()
	c, err := Open(spec, httpEnv(srv))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pg, err := c.ReadPage(context.Background(), cursor, 10)
	if err != nil {
		t.Fatal(err)
	}
	return pg
}

// SF-FR-05, SF-T-05: an opaque REST delta token is sent back on the next pull as the declared
// query parameter; each response rotates the token; an expired token (410) re-reads the
// collection in full; a refused token is a gap, never an empty delta, and the next read is a
// full read that closes it. The token never appears in gaps.
func TestRESTSendsOpaqueDeltaTokenAsQueryParam(t *testing.T) {
	srv, seen := deltaTokenServer(t, func(r *http.Request) string { return r.URL.Query().Get("since_token") })
	defer srv.Close()
	spec := deltaSpec(srv, &domain.RESTDelta{QueryParam: "since_token"})

	full := readOnce(t, spec, srv, map[string]string{})
	if !full.Fresh || full.Method != "api-pagination" || len(full.Records) != 2 || full.Next["set:"] != "done:token:t1" || full.Boundary["delta:"] != "t1" {
		t.Fatalf("full read: fresh=%v method=%q records=%d next=%v boundary=%v", full.Fresh, full.Method, len(full.Records), full.Next, full.Boundary)
	}

	// The next pull sends t1 and gets the changes since, with the rotated token t2.
	delta := readOnce(t, spec, srv, full.Next)
	if delta.Fresh || delta.Method != "api-delta" || len(delta.Records) != 2 || *delta.Records[0].Fields["amount"] != "21.00" || *delta.Records[1].Op != "DELETE" {
		t.Fatalf("delta read: fresh=%v method=%q records=%+v", delta.Fresh, delta.Method, delta.Records)
	}
	if delta.Next["set:"] != "done:token:t2" || delta.Completeness != "declared-complete" || len(delta.Gaps) != 0 {
		t.Fatalf("rotated token not kept: next=%v completeness=%q gaps=%v", delta.Next, delta.Completeness, delta.Gaps)
	}

	// t2 has expired: the collection is read again in full in the same read (a new snapshot).
	reset := readOnce(t, spec, srv, delta.Next)
	if !reset.Fresh || reset.Method != "api-pagination" || len(reset.Records) != 2 || len(reset.Gaps) != 0 || reset.Next["set:"] != "done:token:t1" {
		t.Fatalf("expired token must reset to a full read: %+v", reset)
	}
	if !strings.Contains(reset.Boundary["delta-reset:"], "410") {
		t.Fatalf("reset not recorded in the boundary: %v", reset.Boundary)
	}

	// A refused token is a gap: nothing is read, completeness is partial, no read error.
	refused := readOnce(t, spec, srv, map[string]string{"set:": "done:token:forged-zz9"})
	if len(refused.Records) != 0 || len(refused.Gaps) != 1 || refused.Completeness != "partial" || refused.Fresh {
		t.Fatalf("refused token must be a gap: %+v", refused)
	}
	g := refused.Gaps[0]
	if !strings.Contains(g.Reason, "status 400") || strings.Contains(g.Reason+g.From+refused.Next["set:"], "forged-zz9") {
		t.Fatalf("gap must name the refusal without the token: %+v next=%v", g, refused.Next)
	}
	// The next read starts from the beginning and closes the gap.
	after := readOnce(t, spec, srv, refused.Next)
	if !after.Fresh || len(after.Records) != 2 || len(after.Gaps) != 0 || after.Next["set:"] != "done:token:t1" {
		t.Fatalf("read after a refused token must be a full read: %+v", after)
	}

	want := []string{"", "t1", "t2", "", "forged-zz9", ""}
	if fmt.Sprint(*seen) != fmt.Sprint(want) {
		t.Fatalf("tokens sent %q, want %q", *seen, want)
	}
}

// The token can be sent as a declared header instead; it is then absent from the URL, and a
// legacy checkpoint that stored the token without the "token:" prefix is still followed.
func TestRESTSendsOpaqueDeltaTokenAsHeader(t *testing.T) {
	var queries []string
	srv, seen := deltaTokenServer(t, func(r *http.Request) string {
		queries = append(queries, r.URL.RawQuery)
		return r.Header.Get("X-Delta-Token")
	})
	defer srv.Close()
	spec := deltaSpec(srv, &domain.RESTDelta{Header: "X-Delta-Token"})
	pg := readOnce(t, spec, srv, map[string]string{"set:": "done:t1"})
	if pg.Method != "api-delta" || len(pg.Records) != 2 || pg.Next["set:"] != "done:token:t2" {
		t.Fatalf("header delta read: %+v", pg)
	}
	if fmt.Sprint(*seen) != "[t1]" || strings.Join(queries, "") != "" {
		t.Fatalf("token sent %q, queries %q", *seen, queries)
	}
}

// Without spec.delta the token is recorded but not sent (the source is re-read in full), and
// a token field other than delta_token can be declared.
func TestRESTDeltaTokenNeedsDeclaration(t *testing.T) {
	srv, seen := deltaTokenServer(t, func(r *http.Request) string { return r.URL.Query().Get("since_token") })
	defer srv.Close()
	pg := readOnce(t, deltaSpec(srv, nil), srv, map[string]string{"set:": "done:token:t1"})
	if !pg.Fresh || pg.Method != "api-pagination" || fmt.Sprint(*seen) != "[]" {
		t.Fatalf("undeclared token must not be sent: fresh=%v method=%q sent=%q", pg.Fresh, pg.Method, *seen)
	}
	custom := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"items":[{"id":"1"}],"sync":{"cursor":"x"},"nextSyncToken":"n1"}`)
	}))
	defer custom.Close()
	pg = readOnce(t, deltaSpec(custom, &domain.RESTDelta{TokenField: "nextSyncToken", QueryParam: "syncToken"}), custom, map[string]string{})
	if pg.Next["set:"] != "done:token:n1" {
		t.Fatalf("declared token field not read: %v", pg.Next)
	}
}

// spec.delta is validated before any request: exactly one of queryParam or header, no
// credential or protocol header, rest-v1 only.
func TestRESTDeltaDeclarationValidated(t *testing.T) {
	srv, seen := deltaTokenServer(t, func(r *http.Request) string { return "" })
	defer srv.Close()
	for _, d := range []domain.RESTDelta{
		{},
		{QueryParam: "since", Header: "X-Delta"},
		{Header: "Authorization"},
		{Header: "cookie"},
		{Header: "X Bad"},
		{QueryParam: "a&b"},
		{QueryParam: "since", TokenField: "bad field"},
	} {
		if _, err := Open(deltaSpec(srv, &d), httpEnv(srv)); err == nil {
			t.Errorf("delta %+v accepted", d)
		}
	}
	od := deltaSpec(srv, &domain.RESTDelta{QueryParam: "since"})
	od.Adapter = "odata-v4"
	if DeltaProblem(od) == "" {
		t.Error("delta accepted for odata-v4")
	}
	if len(*seen) != 0 {
		t.Fatalf("a request was sent before validation: %q", *seen)
	}
}
