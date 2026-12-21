package sources

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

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
	d := Discovery{Capabilities: SupportedAdapters[c.spec.Adapter], EntityTypes: []string{entityTypeOf(c.spec)}}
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

// startOffsets resolves every partition of the approved topics and starts each at its
// checkpoint (the next offset to read), or at the beginning when the partition has none. A
// read therefore resumes where the last committed one stopped instead of re-fetching the topic
// from offset zero on every run.
func (c *streamConnector) startOffsets(ctx context.Context, cursor map[string]string) (map[string]map[int32]kgo.Offset, error) {
	meta, err := kgo.NewClient(kgo.SeedBrokers(c.brokers...), kgo.Dialer(egressDialer(c.env.AllowHosts)))
	if err != nil {
		return nil, err
	}
	defer meta.Close()
	req := kmsg.NewPtrMetadataRequest()
	for _, t := range c.spec.Scope.Topics {
		rt := kmsg.NewMetadataRequestTopic()
		rt.Topic = kmsg.StringPtr(t)
		req.Topics = append(req.Topics, rt)
	}
	mctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	resp, err := req.RequestWith(mctx, meta)
	if err != nil {
		return nil, fmt.Errorf("kafka metadata: %w", err)
	}
	out := map[string]map[int32]kgo.Offset{}
	for _, t := range resp.Topics {
		name := ""
		if t.Topic != nil {
			name = *t.Topic
		}
		if err := kerr.ErrorForCode(t.ErrorCode); err != nil {
			return nil, fmt.Errorf("kafka topic %s: %w", name, err)
		}
		parts := map[int32]kgo.Offset{}
		for _, p := range t.Partitions {
			off := kgo.NewOffset().AtStart()
			if cur, ok := cursor[partKey(name, p.Partition)]; ok {
				if next, err := strconv.ParseInt(cur, 10, 64); err == nil && next >= 0 {
					off = kgo.NewOffset().At(next)
				}
			}
			parts[p.Partition] = off
		}
		out[name] = parts
	}
	return out, nil
}

func (c *streamConnector) kafka(ctx context.Context, cursor map[string]string, limit int) ([]stream, error) {
	if c.client == nil {
		offs, err := c.startOffsets(ctx, cursor)
		if err != nil {
			return nil, err
		}
		// Direct partition consumption: no consumer group is joined and no offset is ever
		// committed to the cluster; positions live only in StateForensics checkpoints. An
		// offset below the log start (retention) resets to the earliest record and the jump is
		// reported as a gap by ReadPage.
		cl, err := kgo.NewClient(kgo.SeedBrokers(c.brokers...), kgo.ConsumePartitions(offs),
			kgo.ConsumeResetOffset(kgo.NewOffset().AtStart()),
			// Short broker long-poll: a fetch parked on a caught-up partition must not hold
			// back partitions that join the session once their start offset is resolved.
			kgo.FetchMaxWait(200*time.Millisecond),
			kgo.Dialer(egressDialer(c.env.AllowHosts)))
		if err != nil {
			return nil, err
		}
		c.client = cl
	}
	// Up to 3 s for the first records, then keep reading while more arrive within the idle
	// window. A poll can come back empty while some partitions are still resolving their start
	// offsets, so an empty poll alone does not end the page.
	pctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	const idle = 250 * time.Millisecond
	var out []stream
	got := false
	for len(out) < limit {
		wctx, wcancel := pctx, context.CancelFunc(func() {})
		if got {
			wctx, wcancel = context.WithTimeout(pctx, idle)
		}
		fs := c.client.PollRecords(wctx, limit-len(out))
		wcancel()
		for _, e := range fs.Errors() {
			if !errors.Is(e.Err, context.DeadlineExceeded) && !errors.Is(e.Err, context.Canceled) {
				return out, fmt.Errorf("kafka %s/%d: %v", e.Topic, e.Partition, e.Err)
			}
		}
		if fs.NumRecords() == 0 {
			if got || pctx.Err() != nil {
				break
			}
			if wctx.Err() == nil {
				time.Sleep(10 * time.Millisecond) // empty fetch without waiting: avoid spinning
			}
			continue
		}
		got = true
		fs.EachRecord(func(r *kgo.Record) {
			if cur, ok := cursor[partKey(r.Topic, r.Partition)]; ok {
				if next, _ := strconv.ParseInt(cur, 10, 64); r.Offset < next {
					return
				}
			}
			out = append(out, stream{topic: r.Topic, partition: r.Partition, offset: r.Offset, key: r.Key, value: r.Value})
		})
	}
	return out, nil
}

// ReadPage returns the next records after each partition cursor. Offsets that jump forward
// (retention/compaction) are reported as gaps, never filled.
func (c *streamConnector) ReadPage(ctx context.Context, cursor map[string]string, limit int) (Page, error) {
	if limit <= 0 {
		limit = 1000
	}
	var msgs []stream
	if c.brokers != nil {
		var err error
		if msgs, err = c.kafka(ctx, cursor, limit); err != nil {
			return Page{}, err
		}
	} else {
		for _, m := range c.fixture {
			if cur, ok := cursor[partKey(m.topic, m.partition)]; ok {
				if next, _ := strconv.ParseInt(cur, 10, 64); m.offset < next {
					continue
				}
			}
			if len(msgs) >= limit {
				break
			}
			msgs = append(msgs, m)
		}
	}
	now := c.env.Now()
	pg := Page{Next: map[string]string{}, Boundary: map[string]string{}, Completeness: "offset-watermark", Method: "partition-offsets"}
	for k, v := range cursor {
		pg.Next[k] = v
	}
	for i, m := range msgs {
		pk := partKey(m.topic, m.partition)
		if cur, ok := pg.Next[pk]; ok {
			if exp, _ := strconv.ParseInt(cur, 10, 64); m.offset > exp {
				pg.Gaps = append(pg.Gaps, domain.Gap{Source: c.spec.SourceID, Partition: pk, From: cur, To: strconv.FormatInt(m.offset, 10), Reason: "offset discontinuity (retention, compaction or lost records)", DetectedAt: now})
			}
		}
		pg.Next[pk] = strconv.FormatInt(m.offset+1, 10)
		pg.Watermark = now.UTC().Format(time.RFC3339Nano)
		off := strconv.FormatInt(m.offset, 10)
		if len(bytes.TrimSpace(m.value)) == 0 || string(bytes.TrimSpace(m.value)) == "null" {
			continue // Kafka tombstone: compaction marker, not a business event
		}
		rec, boundary, err := c.decode(m, pk, off, now)
		if err != nil {
			pg.Rejects = append(pg.Rejects, Reject{Index: i, Reason: err.Error(), RawDigest: digest(m.value), Partition: pk, Offset: off})
			continue
		}
		if boundary != "" {
			pg.Boundary[pk] = boundary
		}
		pg.Records = append(pg.Records, rec)
	}
	pg.Done = len(msgs) < limit
	return pg, nil
}

var debeziumOps = map[string]string{"c": "CREATE", "u": "UPDATE", "d": "DELETE", "r": "SNAPSHOT", "t": "TRUNCATE", "m": "MESSAGE"}

// decode maps a Debezium envelope (with or without the schema/payload wrapper) to a RawRecord.
func (c *streamConnector) decode(m stream, pk, off string, now time.Time) (RawRecord, string, error) {
	dec := json.NewDecoder(bytes.NewReader(m.value))
	dec.UseNumber()
	var doc map[string]any
	if err := dec.Decode(&doc); err != nil {
		return RawRecord{}, "", errors.New("malformed JSON message")
	}
	if !c.debezium {
		f := map[string]*string{}
		flatten("", doc, f)
		rec := buildRecord(c.spec, pk, off, f, now)
		if rec.EventID == nil {
			rec.EventID = sp(pk + ":" + off)
		}
		return rec, "", nil
	}
	if p, ok := doc["payload"].(map[string]any); ok {
		doc = p
	}
	opc, _ := doc["op"].(string)
	op, ok := debeziumOps[opc]
	if !ok {
		return RawRecord{}, "", fmt.Errorf("unknown debezium op %q", opc)
	}
	state, _ := doc["after"].(map[string]any)
	if op == "DELETE" || state == nil {
		state, _ = doc["before"].(map[string]any)
	}
	if state == nil && op != "TRUNCATE" && op != "MESSAGE" {
		return RawRecord{}, "", errors.New("debezium event without before/after state")
	}
	f := map[string]*string{}
	flatten("", state, f)
	src, _ := doc["source"].(map[string]any)
	rec := buildRecord(c.spec, pk, off, f, now)
	rec.Op = sp(op)
	boundary := ""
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
		pos := ""
		for _, k := range []string{"lsn", "pos", "file"} {
			if v, ok := src[k]; ok && v != nil {
				pos += k + "=" + fmt.Sprint(v) + ";"
			}
		}
		if rec.EventID == nil && pos != "" {
			rec.EventID = sp(fmt.Sprintf("dbz:%s%s", pos, digest(m.value)[7:19]))
		}
	}
	if rec.EventID == nil {
		rec.EventID = sp(pk + ":" + off)
	}
	return rec, boundary, nil
}

func (c *streamConnector) Close() error {
	if c.client != nil {
		c.client.Close()
	}
	return nil
}
