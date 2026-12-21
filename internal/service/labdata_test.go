package service

import (
	"encoding/json"
	"regexp"
	"strings"
	"testing"
)

func testTokens() *labTokens {
	return &labTokens{key: []byte("test-key"), restricted: map[string]map[string]bool{"erp": {"email": true}}, ids: map[string]string{}, types: map[string]string{}, needles: map[string]bool{}}
}

// SF-FR-28 / SF-NFR-13: the lab receives synthetic, class-preserving tokenized state only:
// lab ids, tokens for restricted and identifier-class values (equal values stay equal), no
// source evidence, tokenized event references; the canary check finds any real value left.
func TestLabTokensTokenizeIDsRestrictedValuesAndEvidence(t *testing.T) {
	tok := testTokens()
	view := func(lid string) json.RawMessage {
		return json.RawMessage(`{"logical_id":"` + lid + `","entity_type":"order_line","identity":"resolved","parent":"order:10482",
			"sources":{"erp":{"present":true,"fields":{"order_no":{"t":"id","v":"10482"},"qty":{"t":"dec","v":"10"},"email":{"t":"str","v":"jane@example.test"}},
			"last_change":"2026-12-19T10:00:00Z","history":[{"email":{"t":"str","v":"jane@example.test"}}],
			"evidence":[{"event_id":"E-100001","digest":"sha256:abcdef0123456789abcdef"}],"order_basis":"offset"}}}`)
	}
	views, err := tok.views([]json.RawMessage{view("order_line:10482|1"), view("order_line:10482|2")})
	if err != nil {
		t.Fatal(err)
	}
	acts, err := tok.actions([]json.RawMessage{json.RawMessage(`{"kind":"replay_event","adapter":"warehouse.replay-reservation@1","logical_id":"order_line:10482|1","params":{"event_ref":"E-100001"},"idempotency_key":"k1"}`)})
	if err != nil {
		t.Fatal(err)
	}
	labID := regexp.MustCompile(`^order_line:lab-[0-9a-f]{24}$`)
	type src struct {
		Fields   map[string]struct{ T, V string } `json:"fields"`
		History  []map[string]struct{ T, V string }
		Evidence []json.RawMessage `json:"evidence"`
	}
	var got [2]struct {
		LogicalID string         `json:"logical_id"`
		Parent    string         `json:"parent"`
		Sources   map[string]src `json:"sources"`
	}
	for i := range views {
		if err := json.Unmarshal(views[i], &got[i]); err != nil {
			t.Fatal(err)
		}
		g := got[i]
		erp := g.Sources["erp"]
		if !labID.MatchString(g.LogicalID) || !strings.HasPrefix(g.Parent, "entity:lab-") || len(erp.Evidence) != 0 {
			t.Fatalf("view %d not synthetic: %s", i, views[i])
		}
		if f := erp.Fields["email"]; f.T != "str" || !strings.HasPrefix(f.V, "tok:") {
			t.Fatalf("restricted value not tokenized with its class: %+v", f)
		}
		if f := erp.Fields["order_no"]; f.T != "id" || !strings.HasPrefix(f.V, "tok:") {
			t.Fatalf("identifier value not tokenized with its class: %+v", f)
		}
		if f := erp.Fields["qty"]; f.T != "dec" || f.V != "10" {
			t.Fatalf("non-restricted value changed: %+v", f)
		}
		if h := erp.History[0]["email"]; !strings.HasPrefix(h.V, "tok:") {
			t.Fatalf("history not tokenized: %+v", h)
		}
	}
	if got[0].LogicalID == got[1].LogicalID || got[0].Sources["erp"].Fields["order_no"] != got[1].Sources["erp"].Fields["order_no"] {
		t.Fatal("distinct ids must stay distinct and equal values equal")
	}
	var a struct {
		LogicalID string            `json:"logical_id"`
		Params    map[string]string `json:"params"`
	}
	_ = json.Unmarshal(acts[0], &a)
	if a.LogicalID != got[0].LogicalID || !strings.HasPrefix(a.Params["event_ref"], "ev:lab-") {
		t.Fatalf("action not tokenized: %s", acts[0])
	}
	payload, _ := json.Marshal([]any{views, acts})
	if k := tok.leak(payload); k != "" {
		t.Fatalf("tokenized payload leaks %q: %s", k, payload)
	}
	for _, real := range []string{"jane@example.test", "E-100001", "order_line:10482|1", "10482"} {
		if k := tok.leak([]byte(`{"x":"` + real + `"}`)); k == "" {
			t.Fatalf("canary check missed %q", real)
		}
	}
	if k := tok.leak([]byte(`{"line":"1"}`)); k != "" {
		t.Fatalf("short values are not canaries: %q", k)
	}
}

func TestMismatchClassMirrorsEngine(t *testing.T) {
	cases := []struct{ e, a, want string }{
		{`{"t":"dec","v":"10"}`, `{"t":"dec","v":"8"}`, "actual_lt_expected"},
		{`{"t":"dec","v":"10"}`, `{"t":"dec","v":"20"}`, "actual_gt_expected"},
		{`{"t":"dec","v":"10"}`, `{"t":"dec","v":"10.0"}`, "equal"},
		{`{"t":"str","v":"A"}`, `{"t":"str","v":"B"}`, "differs"},
		{`{"t":"dec","v":"10"}`, ``, "one_side_missing"},
		{``, `null`, "undetermined"},
	}
	for _, c := range cases {
		if got := mismatchClass(json.RawMessage(c.e), json.RawMessage(c.a)); got != c.want {
			t.Errorf("mismatchClass(%s, %s) = %s, want %s", c.e, c.a, got, c.want)
		}
	}
}
