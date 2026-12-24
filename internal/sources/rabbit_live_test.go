package sources

import (
	"context"
	"fmt"
	"net/url"
	"os"
	"strings"
	"testing"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// Live read-only test of the RabbitMQ mirror-queue connector (SF-FR-07, SF-T-07) against a
// throwaway broker started by `just go-test-rabbitmq` (rabbitmq:4.0.9-alpine). Only the test
// fixture declares, binds and publishes, and only on that broker; the connector never does.
// The test skips when SF_TEST_RABBIT_URL is absent and fails instead when
// SF_REQUIRE_LIVE_TESTS=1. All messages are synthetic.

func rabbitAdmin(t *testing.T, raw string) *amqp.Channel {
	t.Helper()
	conn, err := amqp.Dial(raw)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close() })
	ch, err := conn.Channel()
	if err != nil {
		t.Fatal(err)
	}
	return ch
}

func queueState(t *testing.T, ch *amqp.Channel, q string) amqp.Queue {
	t.Helper()
	st, err := ch.QueueDeclarePassive(q, true, false, false, false, nil)
	if err != nil {
		t.Fatalf("queue %s: %v", q, err)
	}
	return st
}

// TestRabbitLiveMirrorReadOnly: an operator fans business traffic out to the business queue
// and a dedicated mirror queue. The connector refuses the business queue, a missing queue
// (without creating it) and a mirror queue another consumer reads; it reads the mirror in
// pages, acknowledging only after commit; a read that ends before its commit (a crash) is
// redelivered with the same event ids and offsets, so resuming from the checkpoint yields
// every message exactly once. The business queue keeps every message and never sees a
// consumer.
func TestRabbitLiveMirrorReadOnly(t *testing.T) {
	raw := os.Getenv("SF_TEST_RABBIT_URL")
	if raw == "" {
		if os.Getenv("SF_REQUIRE_LIVE_TESTS") == "1" {
			t.Fatal("SF_TEST_RABBIT_URL is not set and SF_REQUIRE_LIVE_TESTS=1: the live RabbitMQ test must run (just go-test-rabbitmq)")
		}
		t.Skip("SF_TEST_RABBIT_URL not set (run: just go-test-rabbitmq)")
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	admin := rabbitAdmin(t, raw)
	run := time.Now().UnixNano()
	exchange := fmt.Sprintf("sf-synthetic-orders-%d", run)
	business := fmt.Sprintf("orders-%d", run)
	mirror := business + "-mirror"
	if err := admin.ExchangeDeclare(exchange, "fanout", false, true, false, false, nil); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{business, mirror} {
		if _, err := admin.QueueDeclare(q, true, false, false, false, nil); err != nil {
			t.Fatal(err)
		}
		if err := admin.QueueBind(q, "", exchange, false, nil); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() {
		_, _ = admin.QueueDelete(business, false, false, false)
		_, _ = admin.QueueDelete(mirror, false, false, false)
		_ = admin.ExchangeDelete(exchange, false, false)
	})
	const n = 30
	ctx := context.Background()
	for i := 0; i < n; i++ {
		body := fmt.Sprintf(`{"order_no":"SO-%05d","status":"open","qty":%d}`, i, i%7)
		if err := admin.PublishWithContext(ctx, exchange, "", false, false, amqp.Publishing{ContentType: "application/json", MessageId: fmt.Sprintf("M-%05d", i), DeliveryMode: amqp.Persistent, Body: []byte(body)}); err != nil {
			t.Fatal(err)
		}
	}
	// One malformed message: it must be quarantined with its bytes, since the delivery is
	// acknowledged after commit.
	malformed := []byte(`{"order_no":"SO-BAD"}{"order_no":"SO-BAD2"}`)
	if err := admin.PublishWithContext(ctx, exchange, "", false, false, amqp.Publishing{MessageId: "M-BAD", Body: malformed}); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 50 && queueState(t, admin, mirror).Messages < n+1; i++ {
		time.Sleep(100 * time.Millisecond)
	}

	os.Setenv("SF_SECRET_TEST_RABBIT_URL", raw)
	env := Env{AllowHosts: []string{u.Hostname()}, Now: time.Now}
	spec := func(q string) domain.SourceSpec {
		return domain.SourceSpec{SourceID: "orders-mirror", Adapter: "rabbitmq-mirror-v1", SecretRef: "env://SF_SECRET_TEST_RABBIT_URL", SchemaVersion: "1",
			Scope: domain.SourceScope{Queue: q, MirrorOf: business, EntityType: "order"}}
	}

	// Refusals: the business queue (named as itself, or without a mirror declaration), a
	// mirror queue that does not exist (never created), a broker outside the allowlist, and a
	// mirror queue another consumer reads.
	if _, err := Open(spec(business), env); err == nil || !strings.Contains(err.Error(), "mirror") {
		t.Fatalf("business queue must be refused, got %v", err)
	}
	undeclared := spec(mirror)
	undeclared.Scope.MirrorOf = ""
	if _, err := Open(undeclared, env); err == nil || !strings.Contains(err.Error(), "mirrorOf") {
		t.Fatalf("a queue without a mirror declaration must be refused, got %v", err)
	}
	missing := fmt.Sprintf("absent-%d-mirror", run)
	if _, err := Open(spec(missing), env); err == nil {
		t.Fatal("a missing mirror queue must be refused")
	}
	if _, err := admin.QueueDeclarePassive(missing, true, false, false, false, nil); err == nil {
		t.Fatal("the connector created the missing queue")
	}
	admin = rabbitAdmin(t, raw) // a failed passive declare closes the channel
	if _, err := Open(spec(mirror), Env{AllowHosts: []string{"other.invalid"}, Now: time.Now}); err == nil {
		t.Fatal("a broker outside the allowlist must be refused")
	}
	shared := business + "-shared-mirror" // named like a mirror, but another consumer reads it
	if _, err := admin.QueueDeclare(shared, false, true, false, false, nil); err != nil {
		t.Fatal(err)
	}
	other := rabbitAdmin(t, raw)
	if _, err := other.Consume(shared, "business-consumer", false, false, false, false, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(spec(shared), env); err == nil || !strings.Contains(err.Error(), "consumer") {
		t.Fatalf("a mirror queue read by another consumer must be refused, got %v", err)
	}
	other.Close()

	cursor := map[string]string{}
	committed := map[string]string{} // event id -> offset
	crashed := false
	rejected := 0
	for page := 0; page < 20; page++ {
		c, err := Open(spec(mirror), env)
		if err != nil {
			t.Fatal(err)
		}
		pg, err := c.ReadPage(ctx, cursor, 7)
		if err != nil {
			t.Fatal(err)
		}
		if len(pg.Gaps) > 0 {
			t.Fatalf("unexpected gaps %v", pg.Gaps)
		}
		if page == 1 && !crashed {
			// Crash after the read, before the ledger append and checkpoint: Close requeues
			// the deliveries; the next read resumes from the old checkpoint.
			crashed = true
			_ = c.Close()
			replay, err := Open(spec(mirror), env)
			if err != nil {
				t.Fatal(err)
			}
			again, err := replay.ReadPage(ctx, cursor, 7)
			if err != nil {
				t.Fatal(err)
			}
			if len(again.Records) != len(pg.Records) {
				t.Fatalf("redelivery returned %d records, want %d", len(again.Records), len(pg.Records))
			}
			for i, r := range again.Records {
				if *r.EventID != *pg.Records[i].EventID || *r.Offset != *pg.Records[i].Offset {
					t.Fatalf("redelivered record %d: id %s@%s, want %s@%s", i, *r.EventID, *r.Offset, *pg.Records[i].EventID, *pg.Records[i].Offset)
				}
			}
			c, pg = replay, again
		}
		for _, rj := range pg.Rejects {
			if string(rj.Raw) != string(malformed) || rj.Offset == "" {
				t.Fatalf("reject without its raw bytes: %+v", rj)
			}
			rejected++
		}
		for _, r := range pg.Records {
			if off, dup := committed[*r.EventID]; dup {
				t.Fatalf("event %s committed twice (offsets %s and %s)", *r.EventID, off, *r.Offset)
			}
			committed[*r.EventID] = *r.Offset
		}
		cr, ok := c.(Committer)
		if !ok {
			t.Fatal("rabbit connector must acknowledge after commit")
		}
		if err := cr.AfterCommit(ctx); err != nil {
			t.Fatal(err)
		}
		_ = c.Close()
		cursor = pg.Next
		if pg.Done {
			break
		}
	}
	if !crashed || len(committed) != n {
		t.Fatalf("committed %d distinct events, want %d (crash simulated: %v)", len(committed), n, crashed)
	}
	if rejected != 1 {
		t.Fatalf("malformed message rejected %d times, want once", rejected)
	}
	if got := cursor["queue:"+mirror]; got != fmt.Sprint(n+1) {
		t.Fatalf("checkpoint %s, want %d", got, n+1)
	}
	for i := 0; i < n; i++ {
		if _, ok := committed[fmt.Sprintf("M-%05d", i)]; !ok {
			t.Fatalf("message M-%05d never committed", i)
		}
	}
	// The business queue was never consumed; the mirror is drained only by acknowledged reads.
	b := queueState(t, admin, business)
	if b.Messages != n+1 || b.Consumers != 0 {
		t.Fatalf("business queue changed: %d messages, %d consumers (want %d, 0)", b.Messages, b.Consumers, n+1)
	}
	if m := queueState(t, admin, mirror); m.Messages != 0 {
		t.Fatalf("mirror queue still holds %d messages after every page was committed", m.Messages)
	}
	// A resumed read past the end returns nothing new and keeps the checkpoint.
	c, err := Open(spec(mirror), env)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := c.ReadPage(ctx, cursor, 7)
	_ = c.Close()
	if err != nil || len(pg.Records) != 0 || pg.Next["queue:"+mirror] != fmt.Sprint(n+1) {
		t.Fatalf("read past the end: %d records, next %v (%v)", len(pg.Records), pg.Next, err)
	}
}
