package main

import (
	"flag"
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"time"
)

// runScale measures SF-NFR-01: a local batch of N synthetic rows per side, parsed,
// normalised, exactly matched and compared, end to end through the service (file import →
// ledger → engine pipeline → stored findings). Every mismatchEvery-th line differs, so the
// compare step produces real findings; the rest must be MATCHED (exact-match coverage on a
// deterministic key, SF-NFR-07 first clause).
func runScale(args []string) error {
	fs := flag.NewFlagSet("scale", flag.ExitOnError)
	rows := fs.Int("rows", 1_000_000, "rows per side")
	every := fs.Int("mismatch-every", 1000, "every n-th warehouse line differs in quantity")
	out := fs.String("out", "benchmarks/results", "result directory")
	target := fs.Duration("target", 10*time.Minute, "SF-NFR-01 target for parse+match+compare")
	_ = fs.Parse(args)

	env := environment()
	b, err := newBench()
	if err != nil {
		return err
	}
	defer b.Close()
	ctx := as("perf")

	t0 := time.Now()
	erpPath, wmsPath := filepath.Join(b.dir, "erp.jsonl"), filepath.Join(b.dir, "wms.jsonl")
	if err := writeJSONL(erpPath, 0, *rows, false, func(i int) any { return erpRow(i, tsOf(i)) }); err != nil {
		return err
	}
	if err := writeJSONL(wmsPath, 0, *rows, false, func(i int) any { return wmsRow(i, tsOf(i), i%*every == *every-1) }); err != nil {
		return err
	}
	genTime := time.Since(t0)
	// Resident memory sampled through the run: peak per phase (service vs engine).
	mem := startMemSampler(50 * time.Millisecond)
	defer mem.Stop()
	marks := []phaseMark{{"setup", time.Now()}}
	fmt.Printf("generated %d rows per side in %s (%d + %d bytes)\n", *rows, genTime.Round(time.Millisecond), fileSize(erpPath), fileSize(wmsPath))

	project, srcs, rs, err := b.setup(ctx, "scale", []map[string]any{erpSpec("jsonl-v1", "erp.jsonl", "declared-complete"), wmsSpec("jsonl-v1", "wms.jsonl", "declared-complete")}, ruleDoc(0))
	if err != nil {
		return err
	}
	stage := map[string]float64{}
	var ingested [2]int
	// A run that does not finish (for example the engine killed for lack of memory) still
	// leaves an artifact: what completed, the error and the peak memory reached.
	failed := func(where string, err error) error {
		selfRSS, _ := peakRSS()
		_, childRSS, _ := mem.peakBetween(t0, time.Now().Add(time.Second))
		doc := map[string]any{"benchmark": "sfperf scale", "requirement": "SF-NFR-01", "environment": env, "outcome": "FAILED", "failed_at": where, "error": err.Error(),
			"result": map[string]any{"rows_per_side": *rows, "stages_completed": stage, "events_ingested": ingested,
				"peak_rss_bytes": map[string]int64{"benchmark_process": selfRSS, "largest_engine_call": childRSS}},
			"gates": map[string]any{"SF-NFR-01": map[string]any{"verdict": "MEASURED_MISSED", "reason": "run did not complete: " + where}}}
		md := fmt.Sprintf("## sfperf scale (SF-NFR-01) — MEASURED: run did not complete\n\n%d rows per side; failed at %s: %v\n\nCompleted stages (s): %v. Peak RSS benchmark process / largest engine call: %.0f / %.0f MiB.\n\n%s",
			*rows, where, err, stage, float64(selfRSS)/(1<<20), float64(childRSS)/(1<<20), envMarkdown(env))
		_, werr := writeArtifact(*out, fmt.Sprintf("nfr01-scale-%d-failed", *rows), doc, md)
		if werr != nil {
			return werr
		}
		return fmt.Errorf("%s: %w", where, err)
	}
	for i, id := range srcs {
		ts := time.Now()
		marks = append(marks, phaseMark{[]string{"ingest_erp", "ingest_warehouse"}[i], ts})
		res, err := b.svc.Ingest(ctx, project, id, 0)
		if err != nil {
			return failed("ingest", err)
		}
		ingested[i] = res.Batch.Accepted
		stage[[]string{"ingest_erp_s", "ingest_warehouse_s"}[i]] = time.Since(ts).Seconds()
		fmt.Printf("ingested %d (%d pages) in %s\n", res.Batch.Accepted, res.Pages, time.Since(ts).Round(time.Millisecond))
	}
	tr := time.Now()
	marks = append(marks, phaseMark{"reconcile", tr})
	recID, bounds, err := b.reconcileBounds(ctx, project, rs, baseDay+"T12:00:00Z")
	if err != nil {
		return failed("reconcile", err)
	}
	phases := map[string]float64{}
	if len(bounds) == 5 {
		marks = marks[:len(marks)-1]
		for i, name := range []string{"setup", "align", "engine", "store"} {
			phases[name] = bounds[i+1].Sub(bounds[i]).Seconds()
			marks = append(marks, phaseMark{"reconcile_" + name, bounds[i]})
		}
	}
	stage["reconcile_s"] = time.Since(tr).Seconds()
	total := stage["ingest_erp_s"] + stage["ingest_warehouse_s"] + stage["reconcile_s"]
	fmt.Printf("reconciled in %s\n", time.Since(tr).Round(time.Millisecond))

	marks = append(marks, phaseMark{"verify", time.Now()})
	cats, err := b.categories(ctx, project, recID)
	if err != nil {
		return err
	}
	mem.Stop()
	byPhase := peaksByPhase(mem, marks, time.Now().Add(time.Second))
	counts := map[string]int{}
	wantMatched, gotMatched, wantMis, gotMis, wrong := 0, 0, 0, 0, 0
	for i := 0; i < *rows; i++ {
		c := cats[lidOf(i)]
		counts[c]++
		if i%*every == *every-1 {
			wantMis++
			if c == "CONFIRMED_MISMATCH" {
				gotMis++
			} else {
				wrong++
			}
		} else {
			wantMatched++
			if c == "MATCHED" {
				gotMatched++
			} else {
				wrong++
			}
		}
	}
	coverage := float64(gotMatched) / float64(max(wantMatched, 1))
	// The engine peak is sampled: a forked child that has not exec'd the engine yet reports
	// this process' memory, so the children maximum of getrusage is not the engine's.
	selfRSS, _ := peakRSS()
	_, childRSS, combinedPeak := mem.peakBetween(t0, time.Now().Add(time.Second))
	var ms runtime.MemStats
	runtime.ReadMemStats(&ms)
	met := total <= target.Seconds()
	// The target is defined at 1M rows per side: a smaller run is a scaling point, not a verdict.
	nfr01 := verdict(met)
	if *rows < 1_000_000 {
		nfr01 = "NOT_JUDGED (scaling point below 1,000,000 rows per side)"
	}
	result := map[string]any{
		"rows_per_side": *rows, "events_ingested": ingested, "mismatch_every": *every,
		"generate_s_excluded": genTime.Seconds(), "stages": stage, "parse_match_compare_s": total,
		"rows_per_second_per_side": float64(*rows) / total, "reconcile_phases_s": phases,
		"categories": counts, "expected_matched": wantMatched, "matched": gotMatched, "expected_confirmed": wantMis, "confirmed": gotMis, "wrong_category": wrong,
		"exact_match_coverage": coverage,
		"peak_rss_bytes":       map[string]int64{"benchmark_process": selfRSS, "largest_engine_call": childRSS, "combined_sampled": combinedPeak},
		"peak_rss_by_phase":    byPhase,
		"input_bytes":          map[string]int64{"erp": fileSize(erpPath), "warehouse": fileSize(wmsPath)},
	}
	gates := map[string]any{
		"SF-NFR-01": map[string]any{"target": fmt.Sprintf("parse+exact match+compare of %d rows per side <= %s on 8 vCPU / 32 GiB", *rows, *target), "measured_s": total, "verdict": nfr01},
		"SF-NFR-07": map[string]any{"target": "exact-match ground-truth positive coverage >= 95% on declared deterministic keys", "measured": coverage, "verdict": verdict(coverage >= 0.95)},
	}
	doc := map[string]any{"benchmark": "sfperf scale", "requirement": "SF-NFR-01", "environment": env, "result": result, "gates": gates,
		"method": "File import (jsonl-v1, pages of 5000 through sf-engine normalize) into the local file ledger, then one reconciliation (ledger stream → sf-engine pipeline: identity, exact composite-key match, projection, invariant compare → findings stored). Wall-clock per stage; data generation excluded. Resident memory of the benchmark process (service + harness) and of its sf-engine child processes sampled every 50 ms, peak per phase; benchmark_process is the getrusage maximum."}
	var md strings.Builder
	fmt.Fprintf(&md, "## sfperf scale (SF-NFR-01) — MEASURED\n\n")
	fmt.Fprintf(&md, "| Metric | Value | Target |\n|---|---|---|\n")
	fmt.Fprintf(&md, "| Rows per side | %d | 1,000,000 |\n", *rows)
	fmt.Fprintf(&md, "| Ingest ERP / warehouse (parse + normalise + ledger) | %.1f s / %.1f s | |\n", stage["ingest_erp_s"], stage["ingest_warehouse_s"])
	fmt.Fprintf(&md, "| Reconcile (match + compare + store findings) | %.1f s | |\n", stage["reconcile_s"])
	fmt.Fprintf(&md, "| … ledger stream / engine pipeline / store findings | %.1f s / %.1f s / %.1f s | |\n", phases["align"], phases["engine"], phases["store"])
	fmt.Fprintf(&md, "| **Parse + exact match + compare** | **%.1f s** | ≤ %.0f s at 1M rows (%s) |\n", total, target.Seconds(), nfr01)
	fmt.Fprintf(&md, "| Exact-match coverage (MATCHED / expected matched) | %d / %d (%.4f) | ≥ 0.95 (%s) |\n", gotMatched, wantMatched, coverage, verdict(coverage >= 0.95))
	fmt.Fprintf(&md, "| Confirmed mismatches found / planted | %d / %d | all |\n", gotMis, wantMis)
	fmt.Fprintf(&md, "| Lines in another category | %d | 0 |\n", wrong)
	fmt.Fprintf(&md, "| Peak RSS benchmark process (service + harness) / largest engine call (sampled) | %.0f MiB / %.0f MiB | |\n", float64(selfRSS)/(1<<20), float64(childRSS)/(1<<20))
	fmt.Fprintf(&md, "| Peak RSS service + engine together (sampled every 50 ms) | %.0f MiB | |\n\n", float64(combinedPeak)/(1<<20))
	md.WriteString(phaseTable(byPhase))
	md.WriteString(envMarkdown(env))
	md.WriteString("\nSynthetic data, single local node, file metadata store. Generation time is excluded.\n")
	_, err = writeArtifact(*out, fmt.Sprintf("nfr01-scale-%d", *rows), doc, md.String())
	return err
}
