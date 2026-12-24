package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// Live test of the Debezium adapter (SF-FR-06, SF-T-06) against a real change pipeline started
// by `just go-test-debezium`: PostgreSQL 17 (logical replication), Debezium 3.3 on Kafka
// Connect and a single-node Redpanda broker, all throwaway containers. Only the test fixture
// writes: it changes rows in the throwaway database and registers the CDC connector, as an
// operator would; the adapter only reads the topics, without a consumer group. The test skips
// when SF_TEST_DEBEZIUM_BROKERS is absent and fails instead when SF_REQUIRE_LIVE_TESTS=1.

func requireDebeziumEnv(t *testing.T) (brokers []string, connect, dsn, pgHost string) {
	t.Helper()
	raw := os.Getenv("SF_TEST_DEBEZIUM_BROKERS")
	if raw == "" {
		if os.Getenv("SF_REQUIRE_LIVE_TESTS") == "1" {
			t.Fatal("SF_TEST_DEBEZIUM_BROKERS is not set and SF_REQUIRE_LIVE_TESTS=1: the live Debezium test must run (just go-test-debezium)")
		}
		t.Skip("SF_TEST_DEBEZIUM_BROKERS not set (run: just go-test-debezium)")
	}
	return strings.Split(raw, ","), os.Getenv("SF_TEST_DEBEZIUM_CONNECT"), os.Getenv("SF_TEST_DEBEZIUM_PG"), os.Getenv("SF_TEST_DEBEZIUM_PG_HOST")
}

// registerConnector registers a Debezium PostgreSQL connector for one table and waits until
// its task runs.
func registerConnector(t *testing.T, connect, name string, cfg map[string]string) {
	t.Helper()
	body, _ := json.Marshal(map[string]any{"name": name, "config": cfg})
	resp, err := http.Post(connect+"/connectors", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("register connector: status %d", resp.StatusCode)
	}
	t.Cleanup(func() {
		req, _ := http.NewRequest(http.MethodDelete, connect+"/connectors/"+name, nil)
		if r, err := http.DefaultClient.Do(req); err == nil {
			r.Body.Close()
		}
	})
	for i := 0; i < 120; i++ {
		r, err := http.Get(connect + "/connectors/" + name + "/status")
		if err == nil {
			var st struct {
				Tasks []struct{ State, Trace string } `json:"tasks"`
			}
			_ = json.NewDecoder(r.Body).Decode(&st)
			r.Body.Close()
			if len(st.Tasks) > 0 && st.Tasks[0].State == "RUNNING" {
				return
			}
			if len(st.Tasks) > 0 && st.Tasks[0].State == "FAILED" {
				t.Fatalf("connector task failed: %.600s", st.Tasks[0].Trace)
			}
		}
		time.Sleep(time.Second)
	}
	t.Fatal("connector task did not start")
}

// topicEnd is the end offset of partition 0 of topic, or -1 while the topic does not exist.
func topicEnd(brokers []string, topic string) int64 {
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		return -1
	}
	defer cl.Close()
	req := kmsg.NewPtrListOffsetsRequest()
	rt := kmsg.NewListOffsetsRequestTopic()
	rt.Topic = topic
	rp := kmsg.NewListOffsetsRequestTopicPartition()
	rp.Partition, rp.Timestamp = 0, -1
	rt.Partitions = append(rt.Partitions, rp)
	req.Topics = append(req.Topics, rt)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	resp, err := req.RequestWith(ctx, cl)
	if err != nil || len(resp.Topics) == 0 || len(resp.Topics[0].Partitions) == 0 || resp.Topics[0].Partitions[0].ErrorCode != 0 {
		return -1
	}
	return resp.Topics[0].Partitions[0].Offset
}

func waitForOffsets(t *testing.T, brokers []string, topic string, want int64) {
	t.Helper()
	for i := 0; i < 180; i++ {
		if topicEnd(brokers, topic) >= want {
			return
		}
		time.Sleep(time.Second)
	}
	t.Fatalf("topic %s did not reach %d messages (have %d)", topic, want, topicEnd(brokers, topic))
}

// TestDebeziumLiveChangeEvents: a snapshot of two rows, then a multi-row transaction, a
// delete (with its tombstone), a schema change and further changes, read through the
// debezium-postgres-v1 adapter in small resumed pages. Every change arrives once, in order,
// with its operation, the snapshot-to-stream boundary, transaction ids that match the BEGIN
// and END markers of the transaction topic, the before-state of the delete and the new
// column after the schema change. A re-read from the start yields the same event ids, and
// the read creates no consumer group and adds nothing to any topic.
func TestDebeziumLiveChangeEvents(t *testing.T) {
	brokers, connect, dsn, pgHost := requireDebeziumEnv(t)
	ctx := context.Background()
	db, err := pgx.Connect(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close(ctx)
	run := time.Now().UnixNano() % 1_000_000_000
	table := fmt.Sprintf("sf_orders_%d", run)
	prefix := fmt.Sprintf("sfdbz%d", run)
	exec := func(sql ...string) {
		t.Helper()
		for _, s := range sql {
			if _, err := db.Exec(ctx, s); err != nil {
				t.Fatalf("%s: %v", s, err)
			}
		}
	}
	exec(
		"CREATE TABLE "+table+" (id text PRIMARY KEY, status text NOT NULL, qty integer NOT NULL)",
		"ALTER TABLE "+table+" REPLICA IDENTITY FULL",
		"INSERT INTO "+table+" VALUES ('O-1','NEW',1), ('O-2','NEW',2)",
	)
	pgURL, err := url.Parse(dsn)
	if err != nil {
		t.Fatal(err)
	}
	pass, _ := pgURL.User.Password()
	registerConnector(t, connect, prefix, map[string]string{
		"connector.class":                "io.debezium.connector.postgresql.PostgresConnector",
		"database.hostname":              pgHost,
		"database.port":                  "5432",
		"database.user":                  pgURL.User.Username(),
		"database.password":              pass,
		"database.dbname":                strings.TrimPrefix(pgURL.Path, "/"),
		"topic.prefix":                   prefix,
		"plugin.name":                    "pgoutput",
		"slot.name":                      "slot_" + prefix,
		"publication.name":               "pub_" + prefix,
		"publication.autocreate.mode":    "filtered",
		"table.include.list":             "public." + table,
		"provide.transaction.metadata":   "true",
		"snapshot.mode":                  "initial",
		"tombstones.on.delete":           "true",
		"key.converter":                  "org.apache.kafka.connect.json.JsonConverter",
		"key.converter.schemas.enable":   "false",
		"value.converter":                "org.apache.kafka.connect.json.JsonConverter",
		"value.converter.schemas.enable": "true",
	})
	t.Cleanup(func() { _, _ = db.Exec(context.Background(), "SELECT pg_drop_replication_slot('slot_"+prefix+"')") })
	topic := prefix + ".public." + table
	txTopic := prefix + ".transaction"
	waitForOffsets(t, brokers, topic, 2) // snapshot
	tx, err := db.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"INSERT INTO " + table + " VALUES ('O-3','NEW',3)", "UPDATE " + table + " SET status='PAID' WHERE id='O-1'"} {
		if _, err := tx.Exec(ctx, s); err != nil {
			t.Fatal(err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	exec(
		"DELETE FROM "+table+" WHERE id='O-2'",
		"ALTER TABLE "+table+" ADD COLUMN note text",
		"INSERT INTO "+table+" VALUES ('O-4','NEW',4,'gift')",
		"UPDATE "+table+" SET qty=5 WHERE id='O-3'",
	)
	// 2 snapshot + 2 (transaction) + delete + tombstone + insert + update.
	const messages = 8
	waitForOffsets(t, brokers, topic, messages)
	waitForOffsets(t, brokers, txTopic, 2)
	time.Sleep(2 * time.Second) // the END marker of the last transaction
	topicEnd := endOffsets(t, brokers, topic, 1)
	txEnd := endOffsets(t, brokers, txTopic, 1)
	groupsBefore := consumerGroups(t, brokers)

	var allow []string
	for _, b := range brokers {
		h, _, _ := net.SplitHostPort(b)
		allow = append(allow, b, h)
	}
	spec := domain.SourceSpec{SourceID: "erp-cdc", Adapter: "debezium-postgres-v1", Location: "kafka://" + strings.Join(brokers, ","), SchemaVersion: "1",
		Scope:   domain.SourceScope{Topics: []string{topic, txTopic}, EntityTypeMap: map[string]string{topic: "order", txTopic: "order"}},
		Keys:    map[string][]string{"order": {"id"}},
		EventID: domain.EventIDSpec{MessageKeyField: "row_key"}}
	env := Env{AllowHosts: allow, Now: time.Now}
	readAllPages := func(limit int) ([]RawRecord, []string, map[string]string) {
		cursor := map[string]string{}
		var recs []RawRecord
		var boundaries []string
		for page := 0; page < 40; page++ {
			c, err := Open(spec, env)
			if err != nil {
				t.Fatal(err)
			}
			pg, err := c.ReadPage(ctx, cursor, limit)
			_ = c.Close()
			if err != nil {
				t.Fatal(err)
			}
			if len(pg.Gaps) > 0 || len(pg.Rejects) > 0 {
				t.Fatalf("unexpected gaps %v / rejects %+v", pg.Gaps, pg.Rejects)
			}
			recs = append(recs, pg.Records...)
			for _, b := range pg.Boundary {
				boundaries = append(boundaries, b)
			}
			cursor = pg.Next
			if pg.Completeness == "offset-watermark" {
				return recs, boundaries, cursor
			}
		}
		t.Fatal("read did not catch up")
		return nil, nil, nil
	}
	recs, boundaries, cursor := readAllPages(3)
	var tableRecs []RawRecord
	for _, r := range recs {
		if strings.HasPrefix(r.Partition, topic+":") {
			tableRecs = append(tableRecs, r)
		}
	}
	var ops []string
	for _, r := range tableRecs {
		ops = append(ops, *r.Op)
	}
	if want := []string{"SNAPSHOT", "SNAPSHOT", "CREATE", "UPDATE", "DELETE", "CREATE", "UPDATE"}; !slices.Equal(ops, want) {
		t.Fatalf("operations %v, want %v (tombstone skipped)", ops, want)
	}
	if len(recs) != len(tableRecs) {
		t.Fatalf("transaction markers became records: %d of %d", len(recs)-len(tableRecs), len(recs))
	}
	if !slices.ContainsFunc(boundaries, func(b string) bool { return strings.HasPrefix(b, "snapshot-complete@") }) {
		t.Fatalf("no snapshot-to-stream boundary in %v", boundaries)
	}
	// The two changes of the explicit transaction share one id, named by the END marker
	// with its event count.
	txRef := tableRecs[2].TransactionRef
	if txRef == nil || tableRecs[3].TransactionRef == nil || *tableRecs[3].TransactionRef != *txRef {
		str := func(s *string) string {
			if s == nil {
				return "<nil>"
			}
			return *s
		}
		t.Fatalf("transaction refs %s / %s", str(tableRecs[2].TransactionRef), str(tableRecs[3].TransactionRef))
	}
	isEnd := func(b string) bool {
		id, _, ok := strings.Cut(strings.TrimPrefix(b, "tx-end:"), "@")
		return strings.HasPrefix(b, "tx-end:") && ok && (id == *txRef || strings.HasPrefix(id, *txRef+":")) && strings.HasSuffix(b, ";events=2")
	}
	seenEnd := slices.ContainsFunc(boundaries, isEnd)
	if !seenEnd {
		// Boundaries keep the latest marker per partition and page; read the markers alone.
		c, _ := Open(domain.SourceSpec{SourceID: "erp-cdc", Adapter: "debezium-postgres-v1", Location: spec.Location, Scope: domain.SourceScope{Topics: []string{txTopic}, EntityType: "order"}}, env)
		cur := map[string]string{}
		for i := int64(0); i < txEnd[0] && !seenEnd; i++ {
			pg, err := c.ReadPage(ctx, cur, 1)
			if err != nil {
				t.Fatal(err)
			}
			for _, b := range pg.Boundary {
				seenEnd = seenEnd || isEnd(b)
			}
			cur = pg.Next
		}
		_ = c.Close()
	}
	if !seenEnd {
		t.Fatalf("no END marker with 2 events for transaction %s", *txRef)
	}
	del := tableRecs[4]
	if *del.Fields["id"] != "O-2" || del.Fields["status"] == nil || *del.Fields["status"] != "NEW" {
		t.Fatalf("delete without its before-state: %v", del.Fields)
	}
	if _, ok := tableRecs[2].Fields["note"]; ok {
		t.Fatal("a change before the schema change carries the new column")
	}
	if n := tableRecs[5].Fields["note"]; n == nil || *n != "gift" {
		t.Fatalf("schema change: new column missing after ALTER TABLE: %v", tableRecs[5].Fields)
	}
	if k := tableRecs[5].Fields["row_key"]; k == nil || *k != `{"id":"O-4"}` {
		t.Fatalf("message key not kept: %v", tableRecs[5].Fields["row_key"])
	}
	if got := cursor[partKey(topic, 0)]; got != fmt.Sprint(topicEnd[0]) {
		t.Fatalf("table checkpoint %s, want end offset %d", got, topicEnd[0])
	}
	// A re-read from the start (a restart without checkpoint) yields the same event ids.
	again, _, _ := readAllPages(100)
	ids := func(rs []RawRecord) []string {
		var out []string
		for _, r := range rs {
			out = append(out, *r.EventID)
		}
		return out
	}
	if !slices.Equal(ids(again), ids(recs)) {
		t.Fatalf("event ids changed on re-read:\n%v\n%v", ids(recs), ids(again))
	}
	if fmt.Sprint(endOffsets(t, brokers, topic, 1)) != fmt.Sprint(topicEnd) || fmt.Sprint(endOffsets(t, brokers, txTopic, 1)) != fmt.Sprint(txEnd) {
		t.Fatal("the adapter changed a topic")
	}
	if g := consumerGroups(t, brokers); len(g) != len(groupsBefore) {
		t.Fatalf("the adapter created a consumer group: %v -> %v", groupsBefore, g)
	}
}
