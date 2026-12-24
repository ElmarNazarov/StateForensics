package sources

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// streamConnector reads Debezium change events (or plain JSON events) from Kafka topics
// without a consumer group: offsets are tracked by StateForensics checkpoints only, so the
// source's consumer state is never modified. A JSONL fixture path is accepted for tests/labs.
type streamConnector struct {
	spec     domain.SourceSpec
	env      Env
	debezium bool
	brokers  []string
	fixture  []stream
	client   *kgo.Client
	// Read state, captured by the first ReadPage of a read (connector instance): the read
	// start time and, per partition, the earliest retained offset and the end offset (last
	// stable offset for Kafka). The read is caught up when every cursor reaches its end.
	started   bool
	readStart time.Time
	low, high map[string]int64
}

type stream struct {
	topic     string
	partition int32
	offset    int64
	key       []byte
	value     []byte
}

func newStreamConnector(spec domain.SourceSpec, env Env) (*streamConnector, error) {
	c := &streamConnector{spec: spec, env: env, debezium: strings.HasPrefix(spec.Adapter, "debezium-")}
	switch {
	case strings.HasPrefix(spec.Location, "kafka://"):
		for _, b := range strings.Split(strings.TrimPrefix(spec.Location, "kafka://"), ",") {
			host := b
			if i := strings.LastIndex(b, ":"); i > 0 {
				host = b[:i]
			}
			if !hostAllowed(b, env.AllowHosts) && !hostAllowed(host, env.AllowHosts) {
				return nil, fmt.Errorf("broker %q is not in the approved egress allowlist", b)
			}
			c.brokers = append(c.brokers, b)
		}
		if len(spec.Scope.Topics) == 0 {
			return nil, errors.New("scope.topics must list approved topics")
		}
	default:
		p, err := env.importPath(spec.Location)
		if err != nil {
			return nil, fmt.Errorf("location %q: %w", spec.Location, err)
		}
		f, err := os.Open(p)
		if err != nil {
			return nil, errors.New("location not readable")
		}
		defer f.Close()
		sc := bufio.NewScanner(f)
		sc.Buffer(make([]byte, 1<<20), 16<<20)
		offs := map[string]int64{}
		for sc.Scan() {
			line := bytes.TrimSpace(sc.Bytes())
			if len(line) == 0 {
				continue
			}
			// Fixture line: {"topic":..,"partition":..,"offset":..,"key":..,"value":..} or a bare value.
			var env struct {
				Topic     string          `json:"topic"`
				Partition int32           `json:"partition"`
				Offset    *int64          `json:"offset"`
				Key       json.RawMessage `json:"key"`
				Value     json.RawMessage `json:"value"`
			}
			s := stream{topic: "fixture", value: append([]byte(nil), line...)}
			if json.Unmarshal(line, &env) == nil && env.Value != nil {
				s = stream{topic: env.Topic, partition: env.Partition, key: env.Key, value: env.Value}
				if s.topic == "" {
					s.topic = "fixture"
				}
				if env.Offset != nil {
					s.offset = *env.Offset
				} else {
					s.offset = offs[s.topic+":"+strconv.Itoa(int(s.partition))]
				}
			} else {
				s.offset = offs["fixture:0"]
			}
			offs[s.topic+":"+strconv.Itoa(int(s.partition))] = s.offset + 1
			c.fixture = append(c.fixture, s)
		}
		if err := sc.Err(); err != nil {
			return nil, fmt.Errorf("fixture: %w", err)
		}
	}
	return c, nil
}

func partKey(topic string, p int32) string { return topic + ":" + strconv.Itoa(int(p)) }

func (c *streamConnector) Discover(ctx context.Context) (Discovery, error) {
	d := Discovery{Capabilities: SupportedAdapters[c.spec.Adapter], EntityTypes: EntityTypes(c.spec)}
	pg, err := c.ReadPage(ctx, map[string]string{}, 50)
	if err != nil {
		return d, err
	}
	seen := map[string]bool{}
	for _, r := range pg.Records {
		if !seen[r.Partition] {
			seen[r.Partition] = true
			d.Partitions = append(d.Partitions, r.Partition)
		}
		for k := range r.Fields {
			if !seen["f:"+k] {
				seen["f:"+k] = true
				d.Fields = append(d.Fields, k)
			}
		}
	}
	d.Sample = len(pg.Records)
	d.PIIPreview = piiPreview(c.spec, d.Fields)
	for _, t := range c.spec.Scope.Topics {
		d.ReadScopes = append(d.ReadScopes, "consume:"+t+" (no group commit)")
	}
	if len(c.spec.Scope.Topics) > 0 && c.spec.Scope.ConsumerGroup != "" {
		d.Warnings = append(d.Warnings, "consumerGroup is ignored: StateForensics never joins or commits a production consumer group")
	}
	return d, nil
}

// kafkaOffsets returns the earliest retained and the end offset (read committed: the last
// stable offset) of every partition of the approved topics, from a client that consumes
// nothing (metadata and ListOffsets requests only).
func (c *streamConnector) kafkaOffsets(ctx context.Context) (low, high map[string]int64, err error) {
	admin, err := kgo.NewClient(kgo.SeedBrokers(c.brokers...), kgo.Dialer(egressDialer(c.env.AllowHosts)))
	if err != nil {
		return nil, nil, err
	}
	defer admin.Close()
	meta := kmsg.NewPtrMetadataRequest()
	for _, t := range c.spec.Scope.Topics {
		mt := kmsg.NewMetadataRequestTopic()
		mt.Topic = kmsg.StringPtr(t)
		meta.Topics = append(meta.Topics, mt)
	}
	mresp, err := meta.RequestWith(ctx, admin)
	if err != nil {
		return nil, nil, fmt.Errorf("kafka metadata: %w", err)
	}
	parts := map[string][]int32{}
	for _, t := range mresp.Topics {
		name := ""
		if t.Topic != nil {
			name = *t.Topic
		}
		if err := kerr.ErrorForCode(t.ErrorCode); err != nil {
			return nil, nil, fmt.Errorf("kafka topic %s: %w", name, err)
		}
		for _, p := range t.Partitions {
			parts[name] = append(parts[name], p.Partition)
		}
	}
	list := func(ts int64) (map[string]int64, error) {
		req := kmsg.NewPtrListOffsetsRequest()
		req.ReplicaID = -1
		req.IsolationLevel = 1
		for topic, ps := range parts {
			rt := kmsg.NewListOffsetsRequestTopic()
			rt.Topic = topic
			for _, p := range ps {
				rp := kmsg.NewListOffsetsRequestTopicPartition()
				rp.Partition, rp.Timestamp, rp.CurrentLeaderEpoch = p, ts, -1
				rt.Partitions = append(rt.Partitions, rp)
			}
			req.Topics = append(req.Topics, rt)
		}
		resp, err := req.RequestWith(ctx, admin)
		if err != nil {
			return nil, fmt.Errorf("kafka list offsets: %w", err)
		}
		out := map[string]int64{}
		for _, t := range resp.Topics {
			for _, p := range t.Partitions {
				if err := kerr.ErrorForCode(p.ErrorCode); err != nil {
					return nil, fmt.Errorf("kafka %s/%d offsets: %w", t.Topic, p.Partition, err)
				}
				out[partKey(t.Topic, p.Partition)] = p.Offset
			}
		}
		return out, nil
	}
	if low, err = list(-2); err != nil {
		return nil, nil, err
	}
	if high, err = list(-1); err != nil {
		return nil, nil, err
	}
	return low, high, nil
}

// kafka polls the next records of every partition that is not caught up, consuming each
// partition from its exact cursor (no consumer group, no rescan from the start) with
// read-committed isolation, so records of aborted transactions are never ingested.
func (c *streamConnector) kafka(ctx context.Context, pos map[string]int64, limit int) ([]stream, error) {
	if c.client == nil {
		assign := map[string]map[int32]kgo.Offset{}
		for pk, hi := range c.high {
			i := strings.LastIndex(pk, ":")
			t := pk[:i]
			p, _ := strconv.Atoi(pk[i+1:])
			if pos[pk] >= hi {
				continue
			}
			if assign[t] == nil {
				assign[t] = map[int32]kgo.Offset{}
			}
			assign[t][int32(p)] = kgo.NewOffset().At(pos[pk])
		}
		if len(assign) == 0 {
			return nil, nil
		}
		cl, err := kgo.NewClient(kgo.SeedBrokers(c.brokers...), kgo.ConsumePartitions(assign),
			kgo.FetchIsolationLevel(kgo.ReadCommitted()), // no consumer group: nothing is ever committed
			kgo.Dialer(egressDialer(c.env.AllowHosts)))
		if err != nil {
			return nil, err
		}
		c.client = cl
	}
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	var out []stream
	for len(out) < limit {
		fs := c.client.PollRecords(pctx, limit-len(out))
		if pctx.Err() != nil && fs.NumRecords() == 0 {
			break
		}
		for _, e := range fs.Errors() {
			if !errors.Is(e.Err, context.DeadlineExceeded) && !errors.Is(e.Err, context.Canceled) {
				return out, fmt.Errorf("kafka %s/%d: %v", e.Topic, e.Partition, e.Err)
			}
		}
		n := 0
		fs.EachRecord(func(r *kgo.Record) {
			n++
			if r.Offset < pos[partKey(r.Topic, r.Partition)] {
				return
			}
			out = append(out, stream{topic: r.Topic, partition: r.Partition, offset: r.Offset, key: r.Key, value: r.Value})
		})
		if n == 0 || c.caughtUp(pos, out) {
			break
		}
	}
	return out, nil
}

// caughtUp reports whether, after msgs, every partition reached its end offset.
func (c *streamConnector) caughtUp(pos map[string]int64, msgs []stream) bool {
	next := maps.Clone(pos)
	for _, m := range msgs {
		next[partKey(m.topic, m.partition)] = m.offset + 1
	}
	for pk, hi := range c.high {
		if next[pk] < hi {
			return false
		}
	}
	return true
}

// begin captures the read state on the first page of a read.
func (c *streamConnector) begin(ctx context.Context) error {
	c.started, c.readStart = true, c.env.Now()
	if c.brokers != nil {
		low, high, err := c.kafkaOffsets(ctx)
		if err != nil {
			code := InfraCode(err)
			if code == "" {
				code = "network"
			}
			return &ReadError{Code: code, Msg: err.Error()}
		}
		c.low, c.high = low, high
		return nil
	}
	c.low, c.high = map[string]int64{}, map[string]int64{}
	for _, m := range c.fixture {
		pk := partKey(m.topic, m.partition)
		if lo, ok := c.low[pk]; !ok || m.offset < lo {
			c.low[pk] = m.offset
		}
		c.high[pk] = max(c.high[pk], m.offset+1)
	}
	return nil
}

// ReadPage returns the next records after each partition cursor. Offsets that jump forward
// (retention/compaction), and offsets deleted before they were read, are reported as gaps,
// never filled. The read is complete ("offset-watermark", watermark = read start) only when
// every partition caught up with the end offset it had when the read started; until then the
// page is partial and carries no watermark.
func (c *streamConnector) ReadPage(ctx context.Context, cursor map[string]string, limit int) (Page, error) {
	if limit <= 0 {
		limit = 1000
	}
	firstPage := !c.started
	if firstPage {
		if err := c.begin(ctx); err != nil {
			return Page{}, err
		}
	}
	now := c.env.Now()
	pg := Page{Next: map[string]string{}, Boundary: map[string]string{}, Completeness: "partial", Method: "partition-offsets", PartitionWatermarks: map[string]string{}}
	for k, v := range cursor {
		pg.Next[k] = v
	}
	pos := map[string]int64{}
	for pk, lo := range c.low {
		cur, ok := cursor[pk]
		ok = ok && cur != "" // a checkpoint reset to the start
		n, _ := strconv.ParseInt(cur, 10, 64)
		switch {
		case !ok && lo > 0:
			pg.Gaps = append(pg.Gaps, domain.Gap{Source: c.spec.SourceID, Partition: pk, From: "0", To: strconv.FormatInt(lo, 10), Reason: "offsets deleted before the first read (retention)", DetectedAt: now})
			n = lo
		case ok && n < lo:
			pg.Gaps = append(pg.Gaps, domain.Gap{Source: c.spec.SourceID, Partition: pk, From: cur, To: strconv.FormatInt(lo, 10), Reason: "offsets deleted by retention before they were read", DetectedAt: now})
			n = lo
		case !ok:
			n = lo
		}
		pos[pk] = n
		if n != 0 || ok {
			pg.Next[pk] = strconv.FormatInt(n, 10)
		}
	}
	// A read that starts every partition at offset 0 (first read, or after a checkpoint
	// reset to the start) reads the whole stream: a full read if it also ends without gaps.
	pg.Fresh = firstPage
	for _, n := range pos {
		pg.Fresh = pg.Fresh && n == 0
	}
	var msgs []stream
	if c.brokers != nil {
		var err error
		if msgs, err = c.kafka(ctx, pos, limit); err != nil {
			return Page{}, err
		}
	} else {
		for _, m := range c.fixture {
			if m.offset < pos[partKey(m.topic, m.partition)] {
				continue
			}
			if len(msgs) >= limit {
				break
			}
			msgs = append(msgs, m)
		}
	}
	// Offsets seen in this read per partition: an offset delivered out of order (0, 1, 3, 2)
	// fills the discontinuity it seemed to open, so only offsets never seen become gaps.
	seen := map[string]map[int64]bool{}
	// Debezium transaction order per partition and transaction: a jump in total_order while
	// the offsets are contiguous is a change lost inside the transaction.
	txOrder := map[[2]string]int64{}
	for i, m := range msgs {
		pk := partKey(m.topic, m.partition)
		if seen[pk] == nil {
			seen[pk] = map[int64]bool{}
		}
		seen[pk][m.offset] = true
		if cur, ok := pg.Next[pk]; ok {
			if exp, _ := strconv.ParseInt(cur, 10, 64); m.offset > exp {
				pg.Gaps = append(pg.Gaps, domain.Gap{Source: c.spec.SourceID, Partition: pk, From: cur, To: strconv.FormatInt(m.offset, 10), Reason: "offset discontinuity (retention, compaction or lost records)", DetectedAt: now})
			}
			if exp, _ := strconv.ParseInt(cur, 10, 64); m.offset+1 > exp {
				pg.Next[pk] = strconv.FormatInt(m.offset+1, 10)
			}
		} else {
			pg.Next[pk] = strconv.FormatInt(m.offset+1, 10)
		}
		off := strconv.FormatInt(m.offset, 10)
		if c.debezium {
			if tx, order, ok := debeziumTxOrder(m.value); ok {
				key := [2]string{pk, tx}
				if prev, ok := txOrder[key]; ok && order > prev+1 {
					pg.Gaps = append(pg.Gaps, domain.Gap{Source: c.spec.SourceID, Partition: pk, From: off, To: off, DetectedAt: now,
						Reason: fmt.Sprintf("change missing inside transaction %s: total_order jumps from %d to %d at offset %s", tx, prev, order, off)})
				}
				if order > txOrder[key] {
					txOrder[key] = order
				}
			}
		}
		if len(bytes.TrimSpace(m.value)) == 0 || string(bytes.TrimSpace(m.value)) == "null" {
			continue // Kafka tombstone: compaction marker, not a business event
		}
		rec, boundary, skip, err := c.decode(m, pk, off, now)
		if err != nil {
			pg.Rejects = append(pg.Rejects, Reject{Index: i, Reason: err.Error(), RawDigest: digest(m.value), Partition: pk, Offset: off, Raw: append([]byte(nil), m.value...)})
			continue
		}
		if boundary != "" {
			pg.Boundary[pk] = boundary
		}
		if skip {
			continue
		}
		pg.Records = append(pg.Records, rec)
	}
	pg.Gaps = slices.DeleteFunc(pg.Gaps, func(g domain.Gap) bool { return filledLater(g, seen[g.Partition]) })
	all := true
	bound := c.readStart.UTC().Format(time.RFC3339Nano)
	for pk, hi := range c.high {
		n, _ := strconv.ParseInt(pg.Next[pk], 10, 64)
		if n >= hi {
			pg.PartitionWatermarks[pk] = bound
		} else {
			pg.PartitionWatermarks[pk], all = "", false
		}
	}
	if all {
		pg.Completeness, pg.Watermark = "offset-watermark", bound
	}
	// Stop when caught up, or when no further record arrived (the read stays partial).
	pg.Done = all || len(msgs) == 0
	return pg, nil
}

// filledLater reports an offset discontinuity [From, To) whose every offset arrived later in
// the same read (out-of-order delivery): no offset is missing.
func filledLater(g domain.Gap, seen map[int64]bool) bool {
	from, err1 := strconv.ParseInt(g.From, 10, 64)
	to, err2 := strconv.ParseInt(g.To, 10, 64)
	if err1 != nil || err2 != nil || from >= to || seen == nil {
		return false
	}
	for o := from; o < to; o++ {
		if !seen[o] {
			return false
		}
	}
	return true
}

// debeziumTxOrder reads the transaction (source txId, else the transaction id) and its
// total_order from a Debezium envelope, when the connector emits transaction metadata.
func debeziumTxOrder(value []byte) (string, int64, bool) {
	var doc struct {
		Payload *json.RawMessage `json:"payload"`
	}
	body := value
	if json.Unmarshal(value, &doc) == nil && doc.Payload != nil {
		body = *doc.Payload
	}
	var env struct {
		Source *struct {
			TxID json.Number `json:"txId"`
		} `json:"source"`
		Transaction *struct {
			ID         string      `json:"id"`
			TotalOrder json.Number `json:"total_order"`
		} `json:"transaction"`
	}
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.UseNumber()
	if dec.Decode(&env) != nil || env.Transaction == nil {
		return "", 0, false
	}
	order, err := env.Transaction.TotalOrder.Int64()
	if err != nil {
		return "", 0, false
	}
	tx := env.Transaction.ID
	if env.Source != nil && env.Source.TxID != "" {
		tx = env.Source.TxID.String()
	}
	if tx == "" {
		return "", 0, false
	}
	return tx, order, true
}

var debeziumOps = map[string]string{"c": "CREATE", "u": "UPDATE", "d": "DELETE", "r": "SNAPSHOT", "t": "TRUNCATE", "m": "MESSAGE"}

// decode maps a Debezium envelope (with or without the schema/payload wrapper), or a plain
// JSON event, to a RawRecord. skip is set for a message that carries no record: a Debezium
// transaction metadata event (BEGIN/END), which becomes a boundary marker instead.
func (c *streamConnector) decode(m stream, pk, off string, now time.Time) (rec RawRecord, boundary string, skip bool, err error) {
	doc, err := decodeStrictObject(m.value)
	if err != nil {
		return RawRecord{}, "", false, fmt.Errorf("malformed JSON message: %v", err)
	}
	if !c.debezium {
		f, err := flattenStrict(doc)
		if err != nil {
			return RawRecord{}, "", false, err
		}
		if err := c.putMessageKey(f, m.key); err != nil {
			return RawRecord{}, "", false, err
		}
		rec := buildRecordFor(c.spec, m.topic, pk, off, f, now)
		if rec.EventID == nil {
			rec.EventID = sp(pk + ":" + off)
		}
		return rec, "", false, nil
	}
	if p, ok := doc["payload"].(map[string]any); ok {
		doc = p
	}
	opc, hasOp := doc["op"].(string)
	if status, ok := doc["status"].(string); ok && !hasOp {
		// Transaction metadata topic (provide.transaction.metadata): BEGIN and END markers
		// of a source transaction, with its id and, on END, its event count.
		id := fmt.Sprint(doc["id"])
		switch status {
		case "BEGIN":
			return RawRecord{}, "tx-begin:" + id + "@" + off, true, nil
		case "END":
			return RawRecord{}, fmt.Sprintf("tx-end:%s@%s;events=%v", id, off, doc["event_count"]), true, nil
		}
		return RawRecord{}, "", false, fmt.Errorf("unknown debezium transaction status %q", status)
	}
	op, ok := debeziumOps[opc]
	if !ok {
		return RawRecord{}, "", false, fmt.Errorf("unknown debezium op %q", opc)
	}
	state, _ := doc["after"].(map[string]any)
	if op == "DELETE" || state == nil {
		state, _ = doc["before"].(map[string]any)
	}
	if state == nil && op != "TRUNCATE" && op != "MESSAGE" {
		return RawRecord{}, "", false, errors.New("debezium event without before/after state")
	}
	f, err := flattenStrict(state)
	if err != nil {
		return RawRecord{}, "", false, err
	}
	if state == nil {
		f = map[string]*string{}
	}
	if err := c.putMessageKey(f, m.key); err != nil {
		return RawRecord{}, "", false, err
	}
	src, _ := doc["source"].(map[string]any)
	rec = buildRecordFor(c.spec, m.topic, pk, off, f, now)
	rec.Op = sp(op)
	if src != nil {
		if s, ok := src["snapshot"]; ok {
			switch fmt.Sprint(s) {
			case "last":
				boundary = "snapshot-complete@" + off
			case "true", "first", "first_in_data_collection", "last_in_data_collection":
				boundary = "snapshot-in-progress@" + off
			}
		}
		for _, k := range []string{"txId", "gtid", "xid"} {
			if v, ok := src[k]; ok && v != nil {
				rec.TransactionRef = sp(fmt.Sprint(v))
				break
			}
		}
		if rec.EventTime == nil {
			if ts, ok := src["ts_ms"].(json.Number); ok {
				if ms, err := ts.Int64(); err == nil {
					rec.EventTime = sp(time.UnixMilli(ms).UTC().Format(time.RFC3339Nano))
				}
			}
		}
	}
	// Without a source transaction id, the transaction block names the transaction as the
	// metadata topic does (BEGIN/END ids; for PostgreSQL "<txId>:<lsn>").
	if tx, ok := doc["transaction"].(map[string]any); ok && tx["id"] != nil && rec.TransactionRef == nil {
		rec.TransactionRef = sp(fmt.Sprint(tx["id"]))
	}
	if rec.EventID == nil {
		rec.EventID = debeziumEventID(src, op, m.key, state)
	}
	if rec.EventID == nil {
		rec.EventID = sp(pk + ":" + off)
	}
	return rec, boundary, false, nil
}

// debeziumEventID identifies a change by its source coordinates (table, log position,
// transaction, row, operation) and its row key, never by the envelope: a connector restart
// re-emits the same change at a new Kafka offset with a new ts_ms and must deduplicate, and a
// change at the same position with different content must surface as a conflict. Without a
// log position it returns nil (the Kafka position is used).
func debeziumEventID(src map[string]any, op string, key []byte, state map[string]any) *string {
	if src == nil {
		return nil
	}
	var b strings.Builder
	pos := false
	for _, k := range []string{"lsn", "file", "pos", "row", "gtid"} {
		if v, ok := src[k]; ok && v != nil {
			fmt.Fprintf(&b, "%s=%v;", k, v)
			pos = true
		}
	}
	if !pos {
		return nil
	}
	for _, k := range []string{"db", "schema", "table", "txId", "xid", "snapshot"} {
		if v, ok := src[k]; ok && v != nil {
			fmt.Fprintf(&b, "%s=%v;", k, v)
		}
	}
	b.WriteString("op=" + op + ";")
	if k := keyPayload(key); k != "" {
		b.WriteString("key=" + k)
	} else if state != nil {
		// No message key (a keyless table): the row state stands in for it. Snapshot rows
		// share one log position, so the position alone would merge them.
		sb, _ := json.Marshal(state)
		b.WriteString("row=" + string(sb))
	}
	return sp("dbz:" + digest([]byte(b.String()))[7:39])
}

// keyPayload is the canonical text of a message key: the payload of a Debezium JSON key
// (with or without the schema wrapper) re-encoded with sorted keys, or the raw key text.
func keyPayload(key []byte) string {
	if len(bytes.TrimSpace(key)) == 0 || string(bytes.TrimSpace(key)) == "null" {
		return ""
	}
	v, err := decodeStrict(key)
	if err != nil {
		return messageKeyText(key)
	}
	if m, ok := v.(map[string]any); ok {
		if p, ok := m["payload"]; ok && m["schema"] != nil {
			v = p
		}
	}
	if s, ok := v.(string); ok {
		return s
	}
	b, _ := json.Marshal(v) // map keys are sorted
	return string(b)
}

// messageKeyText is a message key as text: UTF-8 as is, other bytes base64-encoded.
func messageKeyText(key []byte) string {
	if utf8.Valid(key) {
		return string(key)
	}
	return "base64:" + base64.StdEncoding.EncodeToString(key)
}

// putMessageKey stores the Kafka record key in the field eventId.messageKeyField names (a
// declared field), so per-key order can be checked from the ledger. A record whose payload
// already has that field is refused rather than overwritten.
func (c *streamConnector) putMessageKey(f map[string]*string, key []byte) error {
	name := c.spec.EventID.MessageKeyField
	if name == "" || key == nil {
		return nil
	}
	if _, dup := f[name]; dup {
		return fmt.Errorf("field name collision %q: the payload already has the message key field", name)
	}
	k := keyPayload(key)
	if k == "" {
		f[name] = nil
		return nil
	}
	f[name] = &k
	return nil
}

func (c *streamConnector) Close() error {
	if c.client != nil {
		c.client.Close()
	}
	return nil
}
