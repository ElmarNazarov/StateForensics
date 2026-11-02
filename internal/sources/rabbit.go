package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	amqp "github.com/rabbitmq/amqp091-go"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// rabbitConnector consumes ONLY from a dedicated mirror queue (bound by the operator to copy
// production traffic). It never declares, binds or purges, and acknowledges deliveries only
// after the ledger append and checkpoint are durable (AfterCommit).
type rabbitConnector struct {
	spec    domain.SourceSpec
	env     Env
	conn    *amqp.Connection
	ch      *amqp.Channel
	pending uint64
	seq     int64
}

func newRabbitConnector(spec domain.SourceSpec, env Env) (*rabbitConnector, error) {
	q := spec.Scope.Queue
	if q == "" || !strings.Contains(strings.ToLower(q), "mirror") {
		return nil, errors.New("scope.queue must name a dedicated mirror queue (name containing 'mirror'); production queues are never consumed")
	}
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
	if _, err := ch.QueueDeclarePassive(q, true, false, false, false, nil); err != nil {
		conn.Close()
		return nil, fmt.Errorf("mirror queue %q not found (it is never created by StateForensics): %w", q, err)
	}
	return &rabbitConnector{spec: spec, env: env, conn: conn, ch: ch}, nil
}

func (c *rabbitConnector) Discover(ctx context.Context) (Discovery, error) {
	q, err := c.ch.QueueDeclarePassive(c.spec.Scope.Queue, true, false, false, false, nil)
	if err != nil {
		return Discovery{}, err
	}
	return Discovery{Capabilities: SupportedAdapters[c.spec.Adapter], EntityTypes: []string{entityTypeOf(c.spec)},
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
		dec := json.NewDecoder(bytes.NewReader(d.Body))
		dec.UseNumber()
		var doc any
		if err := dec.Decode(&doc); err != nil {
			pg.Rejects = append(pg.Rejects, Reject{Index: i, Reason: "malformed JSON message", RawDigest: digest(d.Body), Partition: part, Offset: off})
			continue
		}
		f := map[string]*string{}
		flatten("", doc, f)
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
		if d.Redelivered {
			rec.Fields["_amqp_redelivered"] = sp("true")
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
