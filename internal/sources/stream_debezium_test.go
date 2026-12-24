package sources

import (
	"context"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"
)

func readFixture(t *testing.T, spec domain.SourceSpec, lines ...string) Page {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, dir, "cdc.jsonl", strings.Join(lines, "\n"))
	spec.Location = "cdc.jsonl"
	c, err := Open(spec, Env{ImportRoot: dir, Now: fixedNow})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	pg, err := c.ReadPage(context.Background(), map[string]string{}, 100)
	if err != nil {
		t.Fatal(err)
	}
	return pg
}

// SF-FR-09, SF-T-06: a connector restart re-emits the same change at a new Kafka offset with
// a new ts_ms (and a schema block); it keeps its event id, so the ledger deduplicates it. The
// same position with different content keeps the id too, so it surfaces as a conflict; a
// different row at the same snapshot position gets a different id.
func TestDebeziumEventIDIgnoresEnvelopeAndOffset(t *testing.T) {
	spec := domain.SourceSpec{SourceID: "erp-cdc", Adapter: "debezium-postgres-v1", Scope: domain.SourceScope{EntityType: "order"}}
	pg := readFixture(t, spec,
		`{"topic":"erp.orders","partition":0,"offset":0,"key":{"id":"O-1"},"value":{"payload":{"op":"u","after":{"id":"O-1","status":"PAID"},"source":{"lsn":11,"txId":77,"schema":"public","table":"orders","ts_ms":1700000001000},"ts_ms":1700000001500}}}`,
		`{"topic":"erp.orders","partition":0,"offset":9,"key":{"schema":{"type":"struct"},"payload":{"id":"O-1"}},"value":{"schema":{"type":"struct","name":"v2"},"payload":{"op":"u","after":{"id":"O-1","status":"PAID"},"source":{"lsn":11,"txId":77,"schema":"public","table":"orders","ts_ms":1700000009000},"ts_ms":1700000009999}}}`,
		`{"topic":"erp.orders","partition":0,"offset":10,"key":{"id":"O-1"},"value":{"payload":{"op":"u","after":{"id":"O-1","status":"SHIPPED"},"source":{"lsn":11,"txId":77,"schema":"public","table":"orders","ts_ms":1700000009000}}}}`,
		`{"topic":"erp.orders","partition":0,"offset":11,"value":{"payload":{"op":"r","after":{"id":"O-2"},"source":{"lsn":5,"snapshot":"true","schema":"public","table":"orders"}}}}`,
		`{"topic":"erp.orders","partition":0,"offset":12,"value":{"payload":{"op":"r","after":{"id":"O-3"},"source":{"lsn":5,"snapshot":"true","schema":"public","table":"orders"}}}}`,
	)
	if len(pg.Records) != 5 {
		t.Fatalf("records %d, rejects %+v", len(pg.Records), pg.Rejects)
	}
	id := func(i int) string { return *pg.Records[i].EventID }
	if id(0) != id(1) {
		t.Fatalf("re-emitted change got a new event id: %s vs %s", id(0), id(1))
	}
	if id(2) != id(0) {
		t.Fatalf("same position, different content must keep the id (conflict): %s vs %s", id(2), id(0))
	}
	if id(3) == id(4) {
		t.Fatal("two snapshot rows at one position share an event id")
	}
}

// SF-FR-06: transaction metadata events (BEGIN/END) become boundary markers, never records or
// rejects. The record's transaction is the source transaction id, which the marker ids
// (PostgreSQL "<txId>:<lsn>") start with; without one, the transaction block names it.
func TestDebeziumTransactionMetadataIsBoundary(t *testing.T) {
	spec := domain.SourceSpec{SourceID: "erp-cdc", Adapter: "debezium-postgres-v1", Scope: domain.SourceScope{EntityType: "order"}}
	pg := readFixture(t, spec,
		`{"topic":"erp.transaction","partition":0,"offset":0,"value":{"status":"BEGIN","id":"571:2342","event_count":null,"ts_ms":1}}`,
		`{"topic":"erp.orders","partition":0,"offset":0,"value":{"op":"c","after":{"id":"O-9"},"source":{"lsn":2342,"txId":571},"transaction":{"id":"571:2342","total_order":1,"data_collection_order":1}}}`,
		`{"topic":"erp.transaction","partition":0,"offset":1,"value":{"status":"END","id":"571:2342","event_count":1,"ts_ms":2}}`,
	)
	if len(pg.Records) != 1 || len(pg.Rejects) != 0 {
		t.Fatalf("records %d rejects %+v", len(pg.Records), pg.Rejects)
	}
	if *pg.Records[0].TransactionRef != "571" {
		t.Fatalf("transaction ref %s", *pg.Records[0].TransactionRef)
	}
	noTx := readFixture(t, spec, `{"topic":"erp.orders","partition":0,"offset":0,"value":{"op":"c","after":{"id":"O-9"},"source":{"lsn":2342},"transaction":{"id":"571:2342"}}}`)
	if *noTx.Records[0].TransactionRef != "571:2342" {
		t.Fatalf("transaction block ref %s", *noTx.Records[0].TransactionRef)
	}
	if b := pg.Boundary["erp.transaction:0"]; b != "tx-end:571:2342@1;events=1" {
		t.Fatalf("transaction boundary %q", b)
	}
}

// SF-FR-07: the Kafka record key is kept in the declared message key field; a payload that
// already carries that field is refused, not overwritten. Trailing data after the JSON value
// is a reject with its bytes, never a silently shortened record.
func TestStreamKeepsMessageKeyAndRejectsTrailingData(t *testing.T) {
	spec := domain.SourceSpec{SourceID: "wms", Adapter: "kafka-v1", EventID: domain.EventIDSpec{MessageKeyField: "kafka_key"}, Scope: domain.SourceScope{EntityType: "reservation"}}
	pg := readFixture(t, spec,
		`{"topic":"wms","partition":0,"offset":0,"key":"R-1","value":{"id":"R-1","qty":2}}`,
		`{"topic":"wms","partition":0,"offset":1,"key":"R-2","value":{"id":"R-2","kafka_key":"forged"}}`,
		`{"topic":"wms","partition":0,"offset":2,"key":"R-3","value":"{\"id\":\"R-3\"}"}`,
	)
	if len(pg.Records) != 1 || *pg.Records[0].Fields["kafka_key"] != "R-1" {
		t.Fatalf("records %+v", pg.Records)
	}
	if len(pg.Rejects) != 2 || !strings.Contains(pg.Rejects[0].Reason, "collision") || len(pg.Rejects[1].Raw) == 0 {
		t.Fatalf("rejects %+v", pg.Rejects)
	}
	dup := readFixture(t, domain.SourceSpec{SourceID: "wms", Adapter: "kafka-v1", Scope: domain.SourceScope{EntityType: "reservation"}},
		`{"topic":"wms","partition":0,"offset":0,"value":{"id":"R-1","id":"R-2"}}`)
	if len(dup.Records) != 0 || len(dup.Rejects) != 1 || !strings.Contains(dup.Rejects[0].Reason, "duplicate") {
		t.Fatalf("duplicate keys: %+v", dup)
	}
}
