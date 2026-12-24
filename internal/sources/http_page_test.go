package sources

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// SF-FR-05, SF-T-05: a 200 response without the collection array (an error document from a
// proxy, an empty object, a non-array value) is a gap, never an empty finished collection; a
// collection element that is not an object is a reject, never silently dropped.
func TestHTTPPageWithoutCollectionIsGap(t *testing.T) {
	for _, tc := range []struct{ adapter, body string }{
		{"odata-v4", `{"error":{"code":"502","message":"upstream unavailable"}}`},
		{"odata-v4", `{"value":{"id":"1"}}`},
		{"odata-v4", `{}`},
		{"odata-v3", `{"d":{"error":"x"}}`},
		{"rest-v1", `{"error":"maintenance"}`},
		{"rest-v1", `{"items":"none"}`},
		{"rest-v1", `{"items":[{"id":"1"}]}{"items":[{"id":"2"}]}`},
	} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, tc.body) }))
		spec := domain.SourceSpec{SourceID: "api", Adapter: tc.adapter, Location: srv.URL + "/orders", Scope: domain.SourceScope{EntityType: "order"},
			Keys: map[string][]string{"order": {"id"}}, Completeness: "declared-complete"}
		pg := readOnce(t, spec, srv, map[string]string{})
		srv.Close()
		if len(pg.Records) != 0 || len(pg.Gaps) != 1 || pg.Completeness != "partial" || !strings.HasPrefix(pg.Next["set:"], "gap:") {
			t.Errorf("%s %s: want one gap and no records, got records=%d gaps=%v completeness=%q next=%v", tc.adapter, tc.body, len(pg.Records), pg.Gaps, pg.Completeness, pg.Next)
		}
	}
	// An empty array is a genuinely empty collection.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { fmt.Fprint(w, `{"value":[]}`) }))
	defer srv.Close()
	spec := domain.SourceSpec{SourceID: "api", Adapter: "odata-v4", Location: srv.URL + "/orders", Scope: domain.SourceScope{EntityType: "order"}, Keys: map[string][]string{"order": {"id"}}, Completeness: "declared-complete"}
	if pg := readOnce(t, spec, srv, map[string]string{}); len(pg.Gaps) != 0 || pg.Completeness != "declared-complete" {
		t.Fatalf("empty collection: %+v", pg)
	}
}

func TestHTTPNonObjectElementIsReject(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprint(w, `{"items":[{"id":"1"},"oops",42,{"a.b":"1","a":{"b":"2"}},{"id":"2"}]}`)
	}))
	defer srv.Close()
	spec := domain.SourceSpec{SourceID: "api", Adapter: "rest-v1", Location: srv.URL + "/orders", Scope: domain.SourceScope{EntityType: "order"}, Keys: map[string][]string{"order": {"id"}}}
	pg := readOnce(t, spec, srv, map[string]string{})
	if len(pg.Records) != 2 || len(pg.Rejects) != 3 || len(pg.Gaps) != 0 {
		t.Fatalf("records=%d rejects=%+v gaps=%v", len(pg.Records), pg.Rejects, pg.Gaps)
	}
	if string(pg.Rejects[0].Raw) != `"oops"` || pg.Rejects[0].Index != 1 || !strings.Contains(pg.Rejects[2].Reason, "collision") {
		t.Fatalf("rejects: %+v", pg.Rejects)
	}
}
