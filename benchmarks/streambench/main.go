// Command streambench measures team-profile stream ingest (SF-NFR-03): a synthetic producer
// writes events of about 1 KiB with 10 logical fields to a throwaway local Kafka-compatible
// broker at a fixed rate; the platform's connector and its core workers ingest them through
// the real kafka-v1 connector, engine normalisation and PostgreSQL ledger; this driver samples
// accepted events (durably appended to the ledger) and backlog (produced minus accepted).
//
// It runs inside the benchmark Compose stack (benchmarks/stream/run.sh). Nothing here talks
// to a real system: the broker, database and workers are local containers, data is synthetic,
// and producing happens only in this driver, never in the platform.
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/twmb/franz-go/pkg/kerr"
	"github.com/twmb/franz-go/pkg/kgo"
	"github.com/twmb/franz-go/pkg/kmsg"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	sfrt "github.com/stateforensics/stateforensics/internal/runtime"
	"github.com/stateforensics/stateforensics/internal/service"
)

type sample struct {
	T        float64        `json:"t_s"`
	Produced int64          `json:"produced"`
	Accepted int64          `json:"accepted"`
	Backlog  int64          `json:"backlog"`
	RateWin  float64        `json:"accepted_per_s_window"`
	Jobs     map[string]int `json:"jobs"`
}

type result struct {
	Requirement string            `json:"requirement"`
	Status      string            `json:"status"`
	Measured    bool              `json:"measured"`
	Date        string            `json:"date"`
	Topology    map[string]any    `json:"topology"`
	Workload    map[string]any    `json:"workload"`
	Summary     map[string]any    `json:"summary"`
	Gates       map[string]bool   `json:"gates"`
	Environment map[string]string `json:"environment"`
	Notes       []string          `json:"notes"`
	Samples     []sample          `json:"samples"`
}

func main() {
	brokers := flag.String("brokers", "redpanda:9092", "broker list (local benchmark broker only)")
	dsn := flag.String("db", os.Getenv("SF_DATABASE_URL"), "metadata database")
	rate := flag.Int("rate", 5000, "target events per second (total)")
	duration := flag.Duration("duration", 15*time.Minute, "measured window")
	warmup := flag.Duration("warmup", time.Minute, "warm-up before the measured window")
	drain := flag.Duration("drain", 10*time.Minute, "maximum time to drain the backlog after producing stops")
	nsrc := flag.Int("sources", 3, "streaming sources (one topic each)")
	parts := flag.Int("partitions", 4, "partitions per topic")
	payload := flag.Int("payload", 1024, "approximate event size in bytes")
	every := flag.Duration("sample", 10*time.Second, "sampling interval")
	nodes := flag.Int("nodes", 3, "worker containers in the stack (reported only)")
	out := flag.String("out", "benchmarks/results", "output directory")
	flag.Parse()
	if *dsn == "" {
		log.Fatal("-db or SF_DATABASE_URL is required")
	}
	ctx := context.Background()
	rt, err := sfrt.Open(ctx, sfrt.Options{DataDir: filepath.Join(os.TempDir(), "streambench"), DatabaseURL: *dsn})
	if err != nil {
		log.Fatal(err)
	}
	defer rt.Close()
	svc := rt.Svc
	owner := auth.With(ctx, &auth.Principal{Subject: "bench-owner", Kind: "user"})
	runID := time.Now().UTC().Format("20060102t150405")
	prj, err := svc.CreateProject(owner, service.CreateProject{Name: "nfr-03 stream benchmark " + runID})
	must(err)

	bl := strings.Split(*brokers, ",")
	cl, err := kgo.NewClient(kgo.SeedBrokers(bl...), kgo.ProducerLinger(5*time.Millisecond), kgo.MaxBufferedRecords(1<<20),
		kgo.RecordPartitioner(kgo.RoundRobinPartitioner()), kgo.ProducerBatchCompression(kgo.NoCompression()))
	must(err)
	defer cl.Close()
	var topics []string
	for i := 0; i < *nsrc; i++ {
		topic := fmt.Sprintf("sf-bench-%s-%d", runID, i)
		createTopic(ctx, cl, topic, int32(*parts))
		topics = append(topics, topic)
		spec := domain.SourceSpec{SourceID: fmt.Sprintf("stream-%d", i), Adapter: "kafka-v1", Location: "kafka://" + *brokers, SchemaVersion: "bench-v1",
			Scope:  domain.SourceScope{EntityType: "bench_event", Topics: []string{topic}},
			Keys:   map[string][]string{"bench_event": {"order_no"}},
			Fields: benchFields(), EventID: domain.EventIDSpec{Field: "event_id"},
			Time: domain.TimeSpec{ObservedZone: "UTC", EventTimeField: "ts"}, Completeness: "offset-watermark"}
		src, err := svc.CreateSource(owner, prj.ID, spec)
		must(err)
		_, err = svc.ApproveSource(owner, prj.ID, src.ID)
		must(err)
		_, err = svc.SetSourceState(owner, prj.ID, src.ID, domain.SrcStreaming)
		must(err)
	}
	pool, err := pgxpool.New(ctx, *dsn)
	must(err)
	defer pool.Close()

	var produced, failed atomic.Int64
	stop := make(chan struct{})
	prodDone := make(chan struct{})
	go func() {
		defer close(prodDone)
		const tick = 20 * time.Millisecond
		t := time.NewTicker(tick)
		defer t.Stop()
		start := time.Now()
		var sent int64
		pad := strings.Repeat("x", max(0, *payload-300))
		for {
			select {
			case <-stop:
				return
			case <-t.C:
			}
			due := int64(time.Since(start).Seconds() * float64(*rate))
			for ; sent < due; sent++ {
				v := event(sent, pad)
				cl.Produce(ctx, &kgo.Record{Topic: topics[sent%int64(len(topics))], Key: []byte(fmt.Sprintf("acct-%d", sent%997)), Value: v}, func(_ *kgo.Record, err error) {
					if err != nil {
						failed.Add(1)
					} else {
						produced.Add(1)
					}
				})
			}
		}
	}()

	var samples []sample
	t0 := time.Now()
	var last sample
	take := func() sample {
		s := sample{T: time.Since(t0).Seconds(), Produced: produced.Load(), Jobs: map[string]int{}}
		must(pool.QueryRow(ctx, `SELECT count(*) FROM events WHERE project_id=$1 AND NOT redelivery`, prj.ID).Scan(&s.Accepted))
		rows, err := pool.Query(ctx, `SELECT doc->>'state', count(*) FROM objects WHERE kind='job' AND doc->>'project_id'=$1 GROUP BY 1`, prj.ID)
		must(err)
		for rows.Next() {
			var st string
			var n int
			must(rows.Scan(&st, &n))
			s.Jobs[st] = n
		}
		rows.Close()
		s.Backlog = s.Produced - s.Accepted
		if last.T > 0 {
			s.RateWin = float64(s.Accepted-last.Accepted) / (s.T - last.T)
		}
		last = s
		samples = append(samples, s)
		log.Printf("t=%5.0fs produced=%d accepted=%d backlog=%d rate=%.0f/s jobs=%v", s.T, s.Produced, s.Accepted, s.Backlog, s.RateWin, s.Jobs)
		return s
	}
	take()
	total := *warmup + *duration
	for time.Since(t0) < total {
		time.Sleep(*every)
		take()
	}
	close(stop)
	<-prodDone
	if err := cl.Flush(ctx); err != nil {
		log.Printf("flush: %v", err)
	}
	stopAt := time.Since(t0).Seconds()
	drained := -1.0
	for time.Since(t0).Seconds()-stopAt < drain.Seconds() {
		time.Sleep(*every)
		s := take()
		if s.Accepted >= s.Produced {
			drained = s.T - stopAt
			break
		}
	}

	// Measured window: after warm-up until producing stopped.
	var win []sample
	for _, s := range samples {
		if s.T >= warmup.Seconds() && s.T <= stopAt+0.001 {
			win = append(win, s)
		}
	}
	first, lastW := win[0], win[len(win)-1]
	sustained := float64(lastW.Accepted-first.Accepted) / (lastW.T - first.T)
	offered := float64(lastW.Produced-first.Produced) / (lastW.T - first.T)
	var rates []float64
	var maxBacklog int64
	xs, ys := []float64{}, []float64{}
	for i, s := range win {
		if i > 0 {
			rates = append(rates, s.RateWin)
		}
		if s.Backlog > maxBacklog {
			maxBacklog = s.Backlog
		}
		xs, ys = append(xs, s.T), append(ys, float64(s.Backlog))
	}
	sort.Float64s(rates)
	slope := linreg(xs, ys)
	end := samples[len(samples)-1]
	gates := map[string]bool{
		"sustained_accepted_ge_target": sustained >= float64(*rate)*0.99,
		"backlog_bounded":              math.Abs(slope) <= float64(*rate)*0.01,
		"backlog_drained_after_stop":   drained >= 0,
		"no_loss_accepted_eq_produced": end.Accepted == end.Produced && failed.Load() == 0,
		"measured_window_ge_15min":     lastW.T-first.T >= 15*60-float64(every.Seconds()),
	}
	status := "met"
	for _, ok := range gates {
		if !ok {
			status = "not met"
		}
	}
	res := result{Requirement: "SF-NFR-03", Status: status, Measured: true, Date: time.Now().UTC().Format(time.RFC3339),
		Topology: map[string]any{"worker_containers": *nodes, "simulation": "single Docker host; worker containers stand in for nodes", "broker": "Redpanda (single node, local container)", "metadata": "PostgreSQL 17 (single local container)", "connector_containers": 1},
		Workload: map[string]any{"target_events_per_s": *rate, "payload_bytes_approx": *payload, "logical_fields": 10, "sources": *nsrc, "partitions_per_topic": *parts, "warmup_s": warmup.Seconds(), "measured_window_s": lastW.T - first.T},
		Summary: map[string]any{"sustained_accepted_per_s": round(sustained), "offered_per_s": round(offered), "window_rate_min": round(pct(rates, 0)), "window_rate_p05": round(pct(rates, 0.05)), "window_rate_p50": round(pct(rates, 0.5)),
			"max_backlog_events": maxBacklog, "backlog_slope_events_per_s": round(slope), "drain_after_stop_s": round(drained), "produced": end.Produced, "accepted": end.Accepted, "produce_failures": failed.Load()},
		Gates: gates,
		Environment: map[string]string{"go": runtime.Version(), "os_arch": runtime.GOOS + "/" + runtime.GOARCH, "cpus_visible": fmt.Sprint(runtime.NumCPU()), "host": os.Getenv("SF_BENCH_HOST_NOTE"),
			"limits": "worker containers: SF_WORKER_CPUS CPUs and 1 GiB each; broker 2 cores/1 GiB; PostgreSQL shared_buffers 256 MB"},
		Notes: []string{
			"Single-host simulation: the 3 worker containers, connector, broker and database share one Docker host, so this is not the 3-node reference cluster of the specification.",
			"Accepted = events durably appended to the PostgreSQL ledger (unique by source/partition/offset), counted by the driver from the database.",
			"Backlog = events acknowledged by the broker minus accepted events; bounded means its linear trend over the measured window stays within 1% of the target rate.",
		},
		Samples: samples}
	must(os.MkdirAll(*out, 0o755))
	base := filepath.Join(*out, "nfr03-stream-"+time.Now().UTC().Format("20060102T150405Z"))
	b, _ := json.MarshalIndent(res, "", "  ")
	must(os.WriteFile(base+".json", b, 0o644))
	log.Printf("status=%s sustained=%.0f/s offered=%.0f/s max_backlog=%d slope=%.1f/s drain=%.0fs -> %s.json", status, sustained, offered, maxBacklog, slope, drained, base)
	log.Printf("gates %v", gates)
}

func benchFields() map[string]domain.FieldDef {
	// event_id and ts are the event id and event time (envelope metadata); the other eight are
	// business fields. Ten logical fields in all.
	return map[string]domain.FieldDef{"account": {Type: "id"}, "order_no": {Type: "id"}, "amount": {Type: "decimal"}, "currency": {Type: "string"},
		"status": {Type: "string"}, "region": {Type: "string"}, "channel": {Type: "string"}, "note": {Type: "string"}}
}

var statuses = []string{"created", "reserved", "shipped", "invoiced", "closed"}

// event builds one synthetic event with 10 logical fields padded to about the payload size.
func event(i int64, pad string) []byte {
	return []byte(fmt.Sprintf(`{"event_id":"ev-%d","account":"acct-%d","order_no":"SO-%d","amount":"%d.%02d","currency":"EUR","status":"%s","region":"r%d","channel":"c%d","ts":"%s","note":"%s"}`,
		i, i%997, i/3, i%10000, i%100, statuses[i%5], i%7, i%3, time.Now().UTC().Format(time.RFC3339Nano), pad))
}

func createTopic(ctx context.Context, cl *kgo.Client, topic string, parts int32) {
	req := kmsg.NewPtrCreateTopicsRequest()
	rt := kmsg.NewCreateTopicsRequestTopic()
	rt.Topic, rt.NumPartitions, rt.ReplicationFactor = topic, parts, 1
	req.Topics = append(req.Topics, rt)
	resp, err := req.RequestWith(ctx, cl)
	must(err)
	if err := kerr.ErrorForCode(resp.Topics[0].ErrorCode); err != nil {
		log.Fatalf("create topic %s: %v", topic, err)
	}
}

func linreg(xs, ys []float64) float64 {
	n := float64(len(xs))
	if n < 2 {
		return 0
	}
	var sx, sy, sxx, sxy float64
	for i := range xs {
		sx, sy, sxx, sxy = sx+xs[i], sy+ys[i], sxx+xs[i]*xs[i], sxy+xs[i]*ys[i]
	}
	d := n*sxx - sx*sx
	if d == 0 {
		return 0
	}
	return (n*sxy - sx*sy) / d
}

func pct(sorted []float64, p float64) float64 {
	if len(sorted) == 0 {
		return 0
	}
	return sorted[int(math.Min(float64(len(sorted)-1), math.Floor(p*float64(len(sorted)))))]
}

func round(f float64) float64 { return math.Round(f*10) / 10 }

func must(err error) {
	if err != nil {
		log.Fatal(err)
	}
}
