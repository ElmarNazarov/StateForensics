package sources

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// rabbitConnector consumes ONLY from a dedicated mirror queue (bound by the operator to copy
// production traffic) that no other consumer reads. It never declares, binds or purges, never
// publishes, and acknowledges deliveries only after the ledger append and checkpoint are
// durable (AfterCommit); deliveries not committed are requeued on Close.
type rabbitConnector struct {
	spec    domain.SourceSpec
	env     Env
	conn    *amqp.Connection
	ch      *amqp.Channel
	pending uint64
	seq     int64
}

func newRabbitConnector(spec domain.SourceSpec, env Env) (*rabbitConnector, error) {
	if p := RabbitScopeProblem(spec); p != "" {
		return nil, errors.New(p)
	}
	q := spec.Scope.Queue
	url, err := env.Secrets.Resolve(spec.SecretRef)
	if err != nil {
		return nil, err
	}
	if url == "" {
		url = spec.Location
	}
	if strings.Contains(url, "@") && spec.SecretRef == "" {
		return nil, errors.New("credentials must come from secretRef, not location")
	}
	if err := checkURLHost(url, env.AllowHosts); err != nil {
		return nil, redact(err, url)
	}
	conn, err := amqp.DialConfig(url, amqp.Config{Dial: amqp.DefaultDial(10 * time.Second)})
	if err != nil {
		return nil, redact(err, url)
	}
	ch, err := conn.Channel()
	if err != nil {
		conn.Close()
		return nil, err
	}
	info, err := ch.QueueDeclarePassive(q, true, false, false, false, nil)
	if err != nil {
		conn.Close()
		return nil, fmt.Errorf("mirror queue %q not found (it is never created by StateForensics): %w", q, err)
	}
	if info.Consumers > 0 {
		// A queue another consumer reads is not a dedicated mirror: pulling from it would take
		// messages away from that consumer.
		conn.Close()
		return nil, fmt.Errorf("mirror queue %q has %d consumer(s): a dedicated mirror queue is read by StateForensics only", q, info.Consumers)
	}
	return &rabbitConnector{spec: spec, env: env, conn: conn, ch: ch}, nil
}

// RabbitScopeProblem returns why a rabbitmq-mirror-v1 scope does not declare a dedicated
// mirror queue, or "". The declaration is explicit (scope.mirrorOf names the business queue
// that scope.queue copies); a queue name never makes a queue a mirror.
func RabbitScopeProblem(spec domain.SourceSpec) string {
	q, of := strings.TrimSpace(spec.Scope.Queue), strings.TrimSpace(spec.Scope.MirrorOf)
	switch {
	case q == "":
		return "scope.queue must name the dedicated mirror queue"
	case of == "":
		return "scope.mirrorOf must name the business queue that scope.queue mirrors: only a declared mirror queue is read, never a business queue"
	case q == of:
		return "scope.queue is the business queue named in scope.mirrorOf: a business queue is never read, only its mirror"
	}
	return ""
}

func (c *rabbitConnector) Discover(ctx context.Context) (Discovery, error) {
	q, err := c.ch.QueueDeclarePassive(c.spec.Scope.Queue, true, false, false, false, nil)
	if err != nil {
		return Discovery{}, err
	}
	return Discovery{Capabilities: SupportedAdapters[c.spec.Adapter], EntityTypes: EntityTypes(c.spec),
		Partitions: []string{"queue:" + q.Name}, Sample: q.Messages, ReadScopes: []string{"basic.get:" + q.Name + " (manual ack after commit)"}}, nil
}

func (c *rabbitConnector) ReadPage(ctx context.Context, cursor map[string]string, limit int) (Page, error) {
	if c.pending != 0 {
		return Page{}, errors.New("previous page not committed; AfterCommit must run before the next read")
	}
	if limit <= 0 {
		limit = 500
	}
	part := "queue:" + c.spec.Scope.Queue
	c.seq, _ = strconv.ParseInt(cursor[part], 10, 64)
	pg := Page{Next: map[string]string{}, Completeness: "unknown", Method: "mirror-queue"}
	now := c.env.Now()
	for i := 0; i < limit; i++ {
		d, ok, err := c.ch.Get(c.spec.Scope.Queue, false)
		if err != nil {
			return pg, err
		}
		if !ok {
			pg.Done = true
			break
		}
		c.pending = d.DeliveryTag
		c.seq++
		off := strconv.FormatInt(c.seq, 10)
		// A message that is not one JSON object is quarantined with its bytes: the delivery is
		// acknowledged after commit, so the reject is the only copy left.
		doc, err := decodeStrictObject(d.Body)
		var f map[string]*string
		if err == nil {
			f, err = flattenStrict(doc)
		}
		if err != nil {
			pg.Rejects = append(pg.Rejects, Reject{Index: i, Reason: "malformed JSON message: " + err.Error(), RawDigest: digest(d.Body), Partition: part, Offset: off, Raw: append([]byte(nil), d.Body...)})
			continue
		}
		rec := buildRecord(c.spec, part, off, f, now)
		if rec.EventID == nil && d.MessageId != "" {
			rec.EventID = sp(d.MessageId)
		}
		if rec.EventID == nil {
			// No stable id: content digest lets duplicates be recognised rather than invented away.
			rec.EventID = sp("amqp:" + digest(d.Body)[7:31])
		}
		if rec.CorrelationRef == nil && d.CorrelationId != "" {
			rec.CorrelationRef = sp(d.CorrelationId)
		}
		pg.Records = append(pg.Records, rec)
	}
	pg.Next[part] = strconv.FormatInt(c.seq, 10)
	return pg, nil
}

// AfterCommit acknowledges everything up to the last delivered message.
func (c *rabbitConnector) AfterCommit(context.Context) error {
	if c.pending == 0 {
		return nil
	}
	err := c.ch.Ack(c.pending, true)
	c.pending = 0
	return err
}

// Close requeues anything not yet committed so no message is lost.
func (c *rabbitConnector) Close() error {
	if c.pending != 0 {
		_ = c.ch.Nack(c.pending, true, true)
	}
	return c.conn.Close()
}
