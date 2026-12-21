package main

import (
	"flag"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/service"
)

// runLatency measures SF-NFR-04 on the local profile: event-to-classification latency for
// already eligible exact matches (lag window 0, so no business lag is excluded or added).
// Two stream sources (kafka-v1 reading a local JSONL fixture with partition offsets, so each
// read continues at its checkpoint) carry a background of already classified lines; each
// iteration appends a batch of new matching line pairs to both streams and measures the
// time from the append until a reconciliation has classified every new line. Afterwards
// it measures investigation (evidence graph, timeline, hypotheses, impact) latency on
// findings of the same dataset.
func runLatency(args []string) error {
	fs := flag.NewFlagSet("latency", flag.ExitOnError)
	background := fs.Int("background", 100_000, "already ingested lines per side")
	iterations := fs.Int("iterations", 30, "measured iterations")
	batch := fs.Int("batch", 100, "new line pairs per iteration")
	every := fs.Int("mismatch-every", 1000, "every n-th background line differs (findings to investigate)")
	investigations := fs.Int("investigations", 30, "findings investigated")
	out := fs.String("out", "benchmarks/results", "result directory")
	target := fs.Duration("target", 10*time.Second, "SF-NFR-04 p95 target")
	_ = fs.Parse(args)

	env := environment()
	b, err := newBench()
	if err != nil {
		return err
	}
	defer b.Close()
	ctx := as("perf")
	erpPath, wmsPath := filepath.Join(b.dir, "erp-stream.jsonl"), filepath.Join(b.dir, "wms-stream.jsonl")
	if err := writeJSONL(erpPath, 0, *background, false, func(i int) any { return erpRow(i, tsOf(i)) }); err != nil {
		return err
	}
	if err := writeJSONL(wmsPath, 0, *background, false, func(i int) any { return wmsRow(i, tsOf(i), i%*every == *every-1) }); err != nil {
		return err
	}
	project, srcs, rs, err := b.setup(ctx, "latency", []map[string]any{erpSpec("kafka-v1", "erp-stream.jsonl", ""), wmsSpec("kafka-v1", "wms-stream.jsonl", "")}, ruleDoc(0))
	if err != nil {
		return err
	}
	ingestAll := func() error {
		for _, id := range srcs {
			if _, err := b.svc.Ingest(ctx, project, id, 0); err != nil {
				return fmt.Errorf("ingest: %w", err)
			}
		}
		return nil
	}
	tw := time.Now()
	if err := ingestAll(); err != nil {
		return err
	}
	if _, err := b.reconcile(ctx, project, rs, ""); err != nil {
		return err
	}
	fmt.Printf("background %d lines per side ingested and classified in %s\n", *background, time.Since(tw).Round(time.Millisecond))

	var lat, ingestD, recD []time.Duration
	unclassified := 0
	next := *background
	for it := 0; it < *iterations; it++ {
		from, to := next, next+*batch
		next = to
		t0 := time.Now()
		now := t0.UTC().Format(time.RFC3339Nano)
		if err := writeJSONL(erpPath, from, to, true, func(i int) any { return erpRow(i, now) }); err != nil {
			return err
		}
		if err := writeJSONL(wmsPath, from, to, true, func(i int) any { return wmsRow(i, now, false) }); err != nil {
			return err
		}
		if err := ingestAll(); err != nil {
			return err
		}
		t1 := time.Now()
		// Explicit cutoff at the reconciliation start (an omitted cutoff is resolved to whole
		// seconds, which would leave events of the current second for the next run).
		recID, err := b.reconcile(ctx, project, rs, t1.UTC().Format(time.RFC3339Nano))
		if err != nil {
			return err
		}
		t2 := time.Now()
		cats, err := b.categories(ctx, project, recID)
		if err != nil {
			return err
		}
		notMatched := map[string]int{}
		for i := from; i < to; i++ {
			if c := cats[lidOf(i)]; c != "MATCHED" {
				unclassified++
				notMatched[c]++
			}
		}
		if len(notMatched) > 0 {
			fmt.Printf("iteration %2d: new lines not MATCHED: %v\n", it, notMatched)
		}
		lat, ingestD, recD = append(lat, t2.Sub(t0)), append(ingestD, t1.Sub(t0)), append(recD, t2.Sub(t1))
		fmt.Printf("iteration %2d: %s (ingest %s, reconcile %s)\n", it, t2.Sub(t0).Round(time.Millisecond), t1.Sub(t0).Round(time.Millisecond), t2.Sub(t1).Round(time.Millisecond))
	}

	// Investigation latency on findings of the same dataset.
	findings, _, err := b.svc.ListFindings(ctx, project, service.FindingFilter{Limit: *investigations})
	if err != nil {
		return err
	}
	var inv []time.Duration
	for _, f := range findings {
		ti := time.Now()
		if _, err := b.svc.Investigate(ctx, project, f.ID, service.InvestigateRequest{}); err != nil {
			return fmt.Errorf("investigate %s: %w", f.ID, err)
		}
		inv = append(inv, time.Since(ti))
	}
	ls, is := percentiles(lat), percentiles(inv)
	met := ls.P95 <= float64(target.Milliseconds()) && unclassified == 0
	invMet := is.N > 0 && is.P95 <= float64(target.Milliseconds())
	selfRSS, childRSS := peakRSS()
	result := map[string]any{
		"background_lines_per_side": *background, "iterations": *iterations, "batch_pairs": *batch, "lines_per_side_at_end": next,
		"event_to_classification": ls, "ingest_part": percentiles(ingestD), "reconcile_part": percentiles(recD), "new_lines_not_matched": unclassified,
		"investigation": is, "investigated_findings": len(inv),
		"peak_rss_bytes": map[string]int64{"benchmark_process": selfRSS, "largest_engine_call": childRSS},
	}
	gates := map[string]any{
		"SF-NFR-04": map[string]any{"target": "event-to-classification p95 <= 10 s for already eligible exact matches after watermark (local profile; team reference load not measured here)",
			"measured_p95_ms": ls.P95, "verdict": verdict(met)},
		"investigation_p95": map[string]any{"target": "investigation p95 <= 10 s (same budget, reported alongside)", "measured_p95_ms": is.P95, "verdict": verdict(invMet)},
	}
	doc := map[string]any{"benchmark": "sfperf latency", "requirement": "SF-NFR-04", "environment": env, "result": result, "gates": gates,
		"method": "Two kafka-v1 sources over local JSONL fixtures (partition offsets, checkpointed reads). Per iteration: append a batch of new matching ERP/warehouse line pairs with event time = append time, ingest both sources, run one reconciliation (cutoff = now, lagSeconds 0) over the whole ledger, check every new line is MATCHED. Latency = append → reconciliation completed. The connector poll interval of a deployment adds to this and is not included. Investigation: Investigate on stored findings of the same dataset."}
	var md strings.Builder
	fmt.Fprintf(&md, "## sfperf latency (SF-NFR-04) — MEASURED\n\n")
	fmt.Fprintf(&md, "Background %d lines per side (%d at the end), %d iterations of %d new line pairs, lag window 0.\n\n", *background, next, *iterations, *batch)
	fmt.Fprintf(&md, "| Metric | p50 | p95 | p99 | max | Target |\n|---|---|---|---|---|---|\n")
	fmt.Fprintf(&md, "| Event → classification | %.0f ms | %.0f ms | %.0f ms | %.0f ms | p95 ≤ %.0f ms (%s) |\n", ls.P50, ls.P95, ls.P99, ls.Max, float64(target.Milliseconds()), verdict(met))
	ig, rc := percentiles(ingestD), percentiles(recD)
	fmt.Fprintf(&md, "| … of which ingest (2 sources) | %.0f ms | %.0f ms | %.0f ms | %.0f ms | |\n", ig.P50, ig.P95, ig.P99, ig.Max)
	fmt.Fprintf(&md, "| … of which reconciliation | %.0f ms | %.0f ms | %.0f ms | %.0f ms | |\n", rc.P50, rc.P95, rc.P99, rc.Max)
	fmt.Fprintf(&md, "| Investigation (%d findings) | %.0f ms | %.0f ms | %.0f ms | %.0f ms | p95 ≤ %.0f ms (%s) |\n\n", is.N, is.P50, is.P95, is.P99, is.Max, float64(target.Milliseconds()), verdict(invMet))
	fmt.Fprintf(&md, "New lines not classified MATCHED: %d (must be 0).\n\n", unclassified)
	md.WriteString(envMarkdown(env))
	md.WriteString("\nLocal single-node profile. The team reference load of SF-NFR-03/04 (5k events/s on 3 nodes) needs the team topology and is not measured here. The connector poll interval is not included.\n")
	_, err = writeArtifact(*out, fmt.Sprintf("nfr04-latency-%d", *background), doc, md.String())
	return err
}
