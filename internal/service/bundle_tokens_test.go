package service

import (
	"encoding/json"
	"strings"
	"testing"
)

// Identifier tokens are deterministic per project key, differ between projects, and turn
// back into the value only with the key of the project that produced them.
func TestIdentifierTokensAreDeterministicAndReversibleOnlyWithProjectKey(t *testing.T) {
	a, err := newIDTokenizer("salt-a", nil)
	if err != nil {
		t.Fatal(err)
	}
	b, _ := newIDTokenizer("salt-b", nil)
	x1, x2, y := a.token("SO-10482"), a.token("SO-10482"), a.token("SO-10483")
	if x1 != x2 || x1 == y || !strings.HasPrefix(x1, idTokenPrefix) || strings.Contains(x1, "10482") {
		t.Fatalf("tokens: %s %s %s", x1, x2, y)
	}
	if b.token("SO-10482") == x1 {
		t.Fatal("two projects produced the same token")
	}
	if v, ok := detokenizeID("salt-a", x1); !ok || v != "SO-10482" {
		t.Fatalf("detokenize with the project key: %q %v", v, ok)
	}
	if _, ok := detokenizeID("salt-b", x1); ok {
		t.Fatal("another project's key reversed the token")
	}
	tampered := x1[:len(x1)-2] + map[bool]string{true: "aa", false: "bb"}[!strings.HasSuffix(x1, "aa")]
	for _, bad := range []string{tampered, "idt_", "idt_zz", "tok:abcd", "SO-10482", ""} {
		if _, ok := detokenizeID("salt-a", bad); ok {
			t.Fatalf("%q was accepted as a token", bad)
		}
	}
	if _, err := newIDTokenizer("", nil); err == nil {
		t.Fatal("a project without a key must not tokenize")
	}
	// Logical ids keep their entity type; joins survive because equal keys get equal tokens.
	lid := a.logicalID("order_line:10482|1")
	if !strings.HasPrefix(lid, "order_line:idt_") || lid != a.logicalID("order_line:10482|1") {
		t.Fatalf("logical id token: %s", lid)
	}
}

// Events and views lose every identifier: event ids, references, logical ids, parents,
// evidence event ids and the identifier fields (by source name and by logical name); other
// fields are untouched. The leak check finds identifiers that survive anywhere else.
func TestIdentifierTokenizationCoversEventsViewsAndLeakCheck(t *testing.T) {
	idt, _ := newIDTokenizer("s", map[string]map[string]bool{"erp": {"order_no": true, "line": true}})
	ev := json.RawMessage(`{"event_id":"ERP-E-77","source":"erp","partition":"p0","offset":"3","correlation_ref":"corr-9911","logical_entity_id":"order_line:10482|1",` +
		`"observed_time":"2026-12-19T10:00:00Z","fields":{"order_no":{"t":"str","v":"10482"},"line":{"t":"int","v":1},"qty":{"t":"int","v":7}}}`)
	view := json.RawMessage(`{"logical_id":"order_line:10482|1","parent":"order:10482","entity_type":"order_line","sources":{"erp":{"present":true,` +
		`"fields":{"order_no":{"t":"str","v":"10482"},"qty":{"t":"int","v":7}},"history":[{"order_no":{"t":"str","v":"10482"}}],"evidence":[{"source":"erp","event_id":"ERP-E-77","digest":"sha256:ab"}]}}}`)
	evs, vs := idt.events([]json.RawMessage{ev}), idt.views([]json.RawMessage{view})
	out := string(evs[0]) + string(vs[0])
	for _, clear := range []string{"ERP-E-77", "corr-9911", "order_line:10482", "order:10482", `"v":"10482"`, `"v":1}`} {
		if strings.Contains(out, clear) {
			t.Errorf("clear identifier %s survived: %s", clear, out)
		}
	}
	if !strings.Contains(string(evs[0]), `"qty":{"t":"int","v":7}`) {
		t.Errorf("a non-identifier field was changed: %s", evs[0])
	}
	if !strings.Contains(out, `"partition":"p0"`) || !strings.Contains(out, `"offset":"3"`) {
		t.Errorf("ledger positions must stay: %s", out)
	}
	st := &tokenizer{clear: map[string]bool{}}
	files := []map[string]string{{"path": "events.jsonl", "content": jsonl(evs)}, {"path": "views.jsonl", "content": jsonl(vs)}}
	if leak := idt.leak(files, st); leak != "" {
		t.Fatalf("tokenized evidence reported as a leak in %s", leak)
	}
	for _, bad := range []map[string]string{
		{"path": "graph.json", "content": `{"nodes":[{"id":"entity:order_line:10482|1"}]}`},
		{"path": "hypotheses.json", "content": `[{"text":"event ERP-E-77 arrived late"}]`},
	} {
		if leak := idt.leak(append(files, bad), st); leak != bad["path"] {
			t.Fatalf("clear identifier in %s not detected (got %q)", bad["path"], leak)
		}
	}
	// Identity provenance links lose their event and logical ids; method and validity stay.
	links := idt.identity([]json.RawMessage{json.RawMessage(`{"source":"erp","event_id":"ERP-E-77","logical_id":"order_line:10482|1","method":"crosswalk","valid_from":"2026-12-01T00:00:00Z"}`)})
	if l := string(links[0]); strings.Contains(l, "ERP-E-77") || strings.Contains(l, "10482") || !strings.Contains(l, idt.logicalID("order_line:10482|1")) ||
		!strings.Contains(l, `"event_id":"`+idt.token("ERP-E-77")+`"`) || !strings.Contains(l, `"method":"crosswalk"`) || !strings.Contains(l, `"valid_from":"2026-12-01T00:00:00Z"`) {
		t.Fatalf("identity link tokenization: %s", l)
	}
	// Plan and trial files are rewritten as text: whole logical ids first, then values.
	plan := idt.text(`{"targets":["order_line:10482|1"],"note":"order 10482 line 1, event ERP-E-77","n":"1104820"}`)
	if leak := idt.leak([]map[string]string{{"path": "plan.json", "content": plan}}, st); leak != "" || !strings.Contains(plan, idt.logicalID("order_line:10482|1")) || !strings.Contains(plan, "1104820") {
		t.Fatalf("plan text tokenization: %s (leak %q)", plan, leak)
	}
	// Numeric identifiers match as whole tokens only: a timestamp or a longer number is not a hit.
	if leak := idt.leak([]map[string]string{{"path": "x.json", "content": `{"at":"2026-12-19T10:00:00Z","n":"1104820"}`}}, st); leak != "" {
		t.Fatalf("numeric identifier matched inside another number: %s", leak)
	}
}
