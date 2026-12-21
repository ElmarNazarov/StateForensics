package sources

import (
	"context"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// SF-FR-02/SF-FR-04/SF-NFR-05: the entity type of a record is decided by the spec, never by
// map iteration order. Several key types without a declared entity type yield no type (the
// service quarantines such records as unknown_entity_type), the same way on every call.
func TestEntityTypeIsDeterministicAndDeclared(t *testing.T) {
	multi := domain.SourceSpec{Keys: map[string][]string{"order": {"id"}, "line": {"id"}, "shipment": {"id"}, "payment": {"id"}}}
	for i := 0; i < 200; i++ {
		if got := entityTypeOf(multi); got != "" {
			t.Fatalf("call %d: undeclared entity type among several keys resolved to %q", i, got)
		}
	}
	multi.Scope.EntityType = "line"
	if got := entityTypeOf(multi); got != "line" {
		t.Fatalf("declared entity type: got %q", got)
	}
	single := domain.SourceSpec{Keys: map[string][]string{"order": {"id"}}}
	if got := entityTypeOf(single); got != "order" {
		t.Fatalf("single key type: got %q", got)
	}
	routed := domain.SourceSpec{Keys: multi.Keys, Scope: domain.SourceScope{EntityTypeMap: map[string]string{"orders": "order", "lines": "line"}}}
	if got := entityTypeFor(routed, "lines"); got != "line" {
		t.Fatalf("mapped table: got %q", got)
	}
	if got := entityTypeFor(routed, "unmapped"); got != "" {
		t.Fatalf("unmapped table without default resolved to %q", got)
	}
	routed.Scope.EntityType = "order"
	if got := entityTypeFor(routed, "unmapped"); got != "order" {
		t.Fatalf("unmapped table falls back to scope.entityType: got %q", got)
	}
}

// SF-FR-04: a multi-table SQL snapshot maps each table to its declared entity type; the
// internal table marker never becomes a record field.
func TestSQLMultiTableRoutesEntityTypes(t *testing.T) {
	orig := takeSnapshot
	defer func() { takeSnapshot = orig }()
	takeSnapshot = func(c *sqlConnector, _ context.Context) error {
		c.rows = append(c.rows,
			row{fields: map[string]*string{SQLTableField: sp("orders"), "id": sp("O-1")}},
			row{fields: map[string]*string{SQLTableField: sp("order_lines"), "id": sp("L-1")}},
			row{fields: map[string]*string{SQLTableField: sp("orders"), "id": sp("O-2")}})
		c.bound, c.loaded = map[string]string{"pg_snapshot": "1:1:"}, true
		return nil
	}
	spec := domain.SourceSpec{SourceID: "erp", Keys: map[string][]string{"order": {"id"}, "order_line": {"id"}},
		Scope: domain.SourceScope{Tables: []string{"orders", "order_lines"}, EntityTypeMap: map[string]string{"orders": "order", "order_lines": "order_line"}}}
	c := &sqlConnector{spec: spec, env: Env{Now: fixedNow}}
	pg, err := c.ReadPage(context.Background(), nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"order", "order_line", "order"}
	for i, r := range pg.Records {
		if r.EntityType != want[i] {
			t.Fatalf("record %d: entity type %q, want %q", i, r.EntityType, want[i])
		}
		if _, ok := r.Fields[SQLTableField]; ok {
			t.Fatalf("record %d carries the internal _table marker", i)
		}
	}
}

// SF-FR-06: Debezium events of two topics map to the entity types declared per topic.
func TestDebeziumTopicsRouteEntityTypes(t *testing.T) {
	dir := t.TempDir()
	lines := []string{
		`{"topic":"erp.orders","partition":0,"offset":0,"value":{"payload":{"op":"c","after":{"id":"O-1"},"source":{"lsn":1}}}}`,
		`{"topic":"erp.lines","partition":0,"offset":0,"value":{"payload":{"op":"c","after":{"id":"L-1"},"source":{"lsn":2}}}}`,
		`{"topic":"erp.orders","partition":0,"offset":1,"value":{"payload":{"op":"u","after":{"id":"O-1"},"source":{"lsn":3}}}}`,
	}
	writeFile(t, dir, "cdc.jsonl", strings.Join(lines, "\n"))
	spec := domain.SourceSpec{SourceID: "erp-cdc", Adapter: "debezium-postgres-v1", Location: "cdc.jsonl", Keys: map[string][]string{"order": {"id"}, "order_line": {"id"}},
		Scope: domain.SourceScope{Topics: []string{"erp.orders", "erp.lines"}, EntityTypeMap: map[string]string{"erp.orders": "order", "erp.lines": "order_line"}}}
	c, err := Open(spec, Env{ImportRoot: dir, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	recs, _, _, _ := readAll(t, c, 10)
	got := map[string]string{}
	for _, r := range recs {
		got[*r.Fields["id"]] = r.EntityType
	}
	if got["O-1"] != "order" || got["L-1"] != "order_line" || len(recs) != 3 {
		t.Fatalf("topic routing: %v (%d records)", got, len(recs))
	}
}
