package sources

import (
	"context"
	"fmt"
	"net"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// seedTopic creates a synthetic topic on the test broker and writes n JSON events across its
// partitions. Only this test fixture produces, and only to a throwaway local broker
// (SF_TEST_KAFKA_BROKERS, see just go-test-kafka); the connector under test never does.
func seedTopic(t *testing.T, brokers []string, topic string, partitions int32, n int) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...), kgo.DefaultProduceTopic(topic), kgo.RecordPartitioner(kgo.RoundRobinPartitioner()))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	req := kmsg.NewPtrCreateTopicsRequest()
	rt := kmsg.NewCreateTopicsRequestTopic()
	rt.Topic, rt.NumPartitions, rt.ReplicationFactor = topic, partitions, 1
	req.Topics = append(req.Topics, rt)
	resp, err := req.RequestWith(ctx, cl)
	if err != nil {
		t.Fatal(err)
	}
	if err := kerr.ErrorForCode(resp.Topics[0].ErrorCode); err != nil {
		t.Fatalf("create topic: %v", err)
	}
	for i := 0; i < n; i++ {
		v := fmt.Sprintf(`{"order_no":"SO-%05d","status":"open","qty":%d}`, i, i%7)
		if err := cl.ProduceSync(ctx, &kgo.Record{Key: []byte(fmt.Sprintf("SO-%05d", i)), Value: []byte(v)}).FirstErr(); err != nil {
			t.Fatal(err)
		}
	}
}

// endOffsets returns the high watermark of every partition of the topic.
func endOffsets(t *testing.T, brokers []string, topic string, partitions int32) map[int32]int64 {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	req := kmsg.NewPtrListOffsetsRequest()
	rt := kmsg.NewListOffsetsRequestTopic()
	rt.Topic = topic
	for p := int32(0); p < partitions; p++ {
		rp := kmsg.NewListOffsetsRequestTopicPartition()
		rp.Partition, rp.Timestamp = p, -1
		rt.Partitions = append(rt.Partitions, rp)
	}
	req.Topics = append(req.Topics, rt)
	resp, err := req.RequestWith(context.Background(), cl)
	if err != nil {
		t.Fatal(err)
	}
	out := map[int32]int64{}
	for _, p := range resp.Topics[0].Partitions {
		out[p.Partition] = p.Offset
	}
	return out
}

func consumerGroups(t *testing.T, brokers []string) []string {
	t.Helper()
	cl, err := kgo.NewClient(kgo.SeedBrokers(brokers...))
	if err != nil {
		t.Fatal(err)
	}
	defer cl.Close()
	resp, err := kmsg.NewPtrListGroupsRequest().RequestWith(context.Background(), cl)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, g := range resp.Groups {
		out = append(out, g.Group)
	}
	return out
}

// TestKafkaLiveReadOnlyResume reads a synthetic topic through the kafka-v1 connector in small
// pages, resuming from the checkpoint each time with a fresh connector (as successive ingest
// jobs do): every record arrives exactly once, without gaps, and the cluster is left
// untouched: no consumer group is created and no partition grows.
func TestKafkaLiveReadOnlyResume(t *testing.T) {
	raw := os.Getenv("SF_TEST_KAFKA_BROKERS")
	if raw == "" {
		t.Skip("SF_TEST_KAFKA_BROKERS not set")
	}
	brokers := strings.Split(raw, ",")
	topic := fmt.Sprintf("sf-synthetic-%d", time.Now().UnixNano())
	const parts, n = 3, 250
	seedTopic(t, brokers, topic, parts, n)
	before := endOffsets(t, brokers, topic, parts)
	groupsBefore := consumerGroups(t, brokers)

	var allow []string
	for _, b := range brokers {
		h, _, _ := net.SplitHostPort(b)
		allow = append(allow, b, h)
	}
	spec := domain.SourceSpec{SourceID: "orders-stream", Adapter: "kafka-v1", Location: "kafka://" + raw, SchemaVersion: "1",
		Scope: domain.SourceScope{EntityType: "order", Topics: []string{topic}, ConsumerGroup: "business-consumers"}}
	env := Env{AllowHosts: allow, Now: time.Now}
	cursor := map[string]string{}
	seen := map[string]bool{}
	for page := 0; page < 40 && len(seen) < n; page++ {
		c, err := Open(spec, env)
		if err != nil {
			t.Fatal(err)
		}
		pg, err := c.ReadPage(context.Background(), cursor, 40)
		_ = c.Close()
		if err != nil {
			t.Fatal(err)
		}
		if len(pg.Gaps) > 0 || len(pg.Rejects) > 0 {
			t.Fatalf("unexpected gaps %v / rejects %v", pg.Gaps, pg.Rejects)
		}
		for _, r := range pg.Records {
			k := r.Partition + "@" + *r.Offset
			if seen[k] {
				t.Fatalf("record %s delivered twice across resumed reads", k)
			}
			seen[k] = true
		}
		cursor = pg.Next
	}
	if len(seen) != n {
		t.Fatalf("read %d records, want %d", len(seen), n)
	}
	for p, end := range before {
		if got := cursor[partKey(topic, p)]; got != fmt.Sprint(end) {
			t.Fatalf("partition %d checkpoint %s, want end offset %d", p, got, end)
		}
	}
	// A resumed read past the end returns nothing new.
	c, _ := Open(spec, env)
	pg, err := c.ReadPage(context.Background(), cursor, 40)
	_ = c.Close()
	if err != nil || len(pg.Records) != 0 {
		t.Fatalf("read past the end returned %d records (%v)", len(pg.Records), err)
	}
	if after := endOffsets(t, brokers, topic, parts); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Fatalf("the connector changed the topic: %v -> %v", before, after)
	}
	if g := consumerGroups(t, brokers); len(g) != len(groupsBefore) {
		t.Fatalf("the connector created a consumer group: %v", g)
	}
	// A broker outside the allowlist is refused before any connection.
	if _, err := Open(spec, Env{AllowHosts: []string{"other.invalid"}, Now: time.Now}); err == nil {
		t.Fatal("non-allowlisted broker must be refused")
	}
}
