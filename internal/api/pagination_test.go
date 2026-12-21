package api_test

import (
	"fmt"
	"net/url"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
)

func csvSpec(id string) domain.SourceSpec {
	return domain.SourceSpec{SourceID: id, Adapter: "csv-v1", Location: id + ".csv", SchemaVersion: "v1", Scope: domain.SourceScope{EntityType: "order"},
		Keys: map[string][]string{"order": {"order_id"}}, Fields: map[string]domain.FieldDef{"order_id": {Type: "id"}}}
}

func ids(t *testing.T, body map[string]any) []string {
	t.Helper()
	items, ok := body["items"].([]any)
	if !ok {
		t.Fatalf("not a page: %v", body)
	}
	out := []string{}
	for _, it := range items {
		out = append(out, it.(map[string]any)["id"].(string))
	}
	return out
}

// TestListPaginationCursorsAreOpaqueStableAndBound: every list resource pages with ?limit
// and an opaque ?cursor; pages are keyset-stable under concurrent inserts, a cursor only works
// on the list (and filters) it came from, and bad paging parameters are INVALID_INPUT.
func TestListPaginationCursorsAreOpaqueStableAndBound(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	_, prj, _ := alice.do("POST", "/v1/projects", map[string]any{"name": "paging"}, nil)
	pid := prj["id"].(string)
	for i := range 5 {
		if code, b, _ := alice.do("POST", "/v1/projects/"+pid+"/sources", csvSpec(fmt.Sprintf("src%d", i)), nil); code != 201 {
			t.Fatalf("create source: %d %v", code, b)
		}
	}
	list := "/v1/projects/" + pid + "/sources"
	_, all, _ := alice.do("GET", list, nil, nil)
	want := ids(t, all)
	if len(want) != 5 || all["next"] != nil {
		t.Fatalf("default page must hold the whole small list without next: %v", all)
	}

	var got []string
	cursor, inserted := "", false
	for pages := 0; ; pages++ {
		if pages > 10 {
			t.Fatal("pagination does not terminate")
		}
		path := list + "?limit=2"
		if cursor != "" {
			path += "&cursor=" + url.QueryEscape(cursor)
		}
		code, pg, _ := alice.do("GET", path, nil, nil)
		if code != 200 {
			t.Fatalf("page: %d %v", code, pg)
		}
		page := ids(t, pg)
		if len(page) > 2 {
			t.Fatalf("limit ignored: %v", page)
		}
		got = append(got, page...)
		next, _ := pg["next"].(string)
		if next == "" {
			break
		}
		for _, id := range page {
			if strings.Contains(next, id) {
				t.Fatalf("cursor %q exposes the raw key %q", next, id)
			}
		}
		if !inserted {
			// An insert between pages neither repeats nor shifts already returned items.
			alice.do("POST", list, csvSpec("late"), nil)
			inserted = true
		}
		cursor = next
	}
	seen := map[string]bool{}
	for _, id := range got {
		if seen[id] {
			t.Fatalf("item %s returned twice: %v", id, got)
		}
		seen[id] = true
	}
	for _, id := range want {
		if !seen[id] {
			t.Fatalf("item %s skipped: got %v want %v", id, got, want)
		}
	}

	_, first, _ := alice.do("GET", list+"?limit=1", nil, nil)
	next := first["next"].(string)
	for name, path := range map[string]string{
		"cursor on another list":   "/v1/projects/" + pid + "/reconciliations?cursor=" + url.QueryEscape(next),
		"cursor with other filter": "/v1/projects/" + pid + "/sources?state=x&cursor=" + url.QueryEscape(next),
		"forged cursor":            list + "?cursor=c1_bm90LWpzb24",
		"raw id as cursor":         list + "?cursor=" + want[0],
		"zero limit":               list + "?limit=0",
		"non-numeric limit":        list + "?limit=ten",
	} {
		if code, b, _ := alice.do("GET", path, nil, nil); code != 400 || b["code"] != "INVALID_INPUT" {
			t.Errorf("%s: %d %v, want 400 INVALID_INPUT", name, code, b)
		}
	}
	// Limits above the cap are capped, not rejected.
	if code, b, _ := alice.do("GET", list+"?limit=100000", nil, nil); code != 200 || len(ids(t, b)) != 6 {
		t.Fatalf("over-cap limit: %d %v", code, b)
	}
	// Another principal gets NOT_FOUND before any cursor is interpreted as data.
	mallory := client{t: t, base: base, token: mint("mallory", false)}
	if code, b, _ := mallory.do("GET", list+"?cursor="+url.QueryEscape(next), nil, nil); code != 404 {
		t.Fatalf("other principal with a valid cursor: %d %v", code, b)
	}
	// The audit chain pages with the same opaque cursors (and still accepts ?after=seq).
	_, a1, _ := alice.do("GET", "/v1/projects/"+pid+"/audit?limit=2", nil, nil)
	an, _ := a1["next"].(string)
	if an == "" || len(a1["items"].([]any)) != 2 {
		t.Fatalf("audit page: %v", a1)
	}
	_, a2, _ := alice.do("GET", "/v1/projects/"+pid+"/audit?limit=2&cursor="+url.QueryEscape(an), nil, nil)
	s1 := a1["items"].([]any)[1].(map[string]any)["seq"].(float64)
	s2 := a2["items"].([]any)[0].(map[string]any)["seq"].(float64)
	if s2 <= s1 {
		t.Fatalf("audit cursor did not advance: %v then %v", s1, s2)
	}
	if code, _, _ := alice.do("GET", "/v1/projects/"+pid+"/audit?after=-1", nil, nil); code != 400 {
		t.Fatal("negative after must be rejected")
	}
}

// TestTokenRevocationIsSelfOrAdminAndEffective: a revoked token is refused on the next
// request; a non-admin can revoke only its own tokens and cannot probe others' token ids.
func TestTokenRevocationIsSelfOrAdminAndEffective(t *testing.T) {
	_, base, mint := setup(t)
	alice := client{t: t, base: base, token: mint("alice", false)}
	code, issued, _ := alice.do("POST", "/v1/tokens", map[string]any{"scopes": []string{"read"}, "ttl_hours": 1}, nil)
	if code != 201 {
		t.Fatalf("issue: %d %v", code, issued)
	}
	child := client{t: t, base: base, token: issued["token"].(string)}
	if code, _, _ := child.do("GET", "/v1/whoami", nil, nil); code != 200 {
		t.Fatal("fresh token refused")
	}
	mallory := client{t: t, base: base, token: mint("mallory", false)}
	if code, b, _ := mallory.do("POST", "/v1/tokens/"+issued["id"].(string)+"/revoke", nil, nil); code != 404 || b["code"] != "NOT_FOUND" {
		t.Fatalf("other subject revoked alice's token: %d %v", code, b)
	}
	if code, b, _ := alice.do("POST", "/v1/tokens/"+issued["id"].(string)+"/revoke", nil, nil); code != 200 || b["revoked"] != true {
		t.Fatalf("self revoke: %d %v", code, b)
	}
	if code, b, _ := child.do("GET", "/v1/whoami", nil, nil); code != 401 || b["code"] != "UNAUTHENTICATED" {
		t.Fatalf("revoked token accepted: %d %v", code, b)
	}
	// Idempotent; admins may revoke any token.
	admin := client{t: t, base: base, token: mint("root", true)}
	if code, b, _ := admin.do("POST", "/v1/tokens/"+issued["id"].(string)+"/revoke", nil, nil); code != 200 || b["revoked"] != true {
		t.Fatalf("admin revoke: %d %v", code, b)
	}
	if code, _, _ := admin.do("POST", "/v1/tokens/tok_missing/revoke", nil, nil); code != 404 {
		t.Fatal("unknown token id must be 404")
	}
}
