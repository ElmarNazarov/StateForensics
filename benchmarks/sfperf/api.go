package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/stateforensics/stateforensics/internal/api"
	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/service"
)

// runAPI measures SF-NFR-16: metadata API latency with N concurrent clients. The real REST
// handler (authentication, routing, middleware, service, file store) serves on a loopback
// listener; N client goroutines with their own keep-alive connections issue GET requests over
// a fixed mix of metadata endpoints in closed loop for the duration, after a warm-up.
func runAPI(args []string) error {
	fs := flag.NewFlagSet("api", flag.ExitOnError)
	clients := fs.Int("clients", 50, "concurrent clients")
	duration := fs.Duration("duration", 60*time.Second, "measured duration")
	warmup := fs.Duration("warmup", 5*time.Second, "warm-up (not measured)")
	rows := fs.Int("rows", 20_000, "lines per side in the seeded reconciliation")
	every := fs.Int("mismatch-every", 50, "every n-th line differs (stored findings)")
	projects := fs.Int("projects", 10, "additional projects visible to the client")
	out := fs.String("out", "benchmarks/results", "result directory")
	target := fs.Duration("target", 500*time.Millisecond, "SF-NFR-16 p95 target")
	_ = fs.Parse(args)

	env := environment()
	b, err := newBench()
	if err != nil {
		return err
	}
	defer b.Close()
	ctx := as("perf")
	if err := writeJSONL(filepath.Join(b.dir, "erp.jsonl"), 0, *rows, false, func(i int) any { return erpRow(i, tsOf(i)) }); err != nil {
		return err
	}
	if err := writeJSONL(filepath.Join(b.dir, "wms.jsonl"), 0, *rows, false, func(i int) any { return wmsRow(i, tsOf(i), i%*every == *every-1) }); err != nil {
		return err
	}
	project, srcs, rs, err := b.setup(ctx, "api", []map[string]any{erpSpec("jsonl-v1", "erp.jsonl", "declared-complete"), wmsSpec("jsonl-v1", "wms.jsonl", "declared-complete")}, ruleDoc(0))
	if err != nil {
		return err
	}
	for _, id := range srcs {
		if _, err := b.svc.Ingest(ctx, project, id, 0); err != nil {
			return err
		}
	}
	recID, err := b.reconcile(ctx, project, rs, baseDay+"T12:00:00Z")
	if err != nil {
		return err
	}
	for i := 0; i < *projects; i++ {
		if _, err := b.svc.CreateProject(ctx, service.CreateProject{Name: fmt.Sprintf("extra-%02d", i)}); err != nil {
			return err
		}
	}
	findings, _, err := b.svc.ListFindings(ctx, project, service.FindingFilter{Limit: 50})
	if err != nil || len(findings) == 0 {
		return fmt.Errorf("seeded findings: %v (%d)", err, len(findings))
	}
	tok, _, err := auth.IssueToken(context.Background(), b.st, "perf", nil, nil, 2*time.Hour)
	if err != nil {
		return err
	}

	srv := api.New(b.svc)
	srv.Log = slog.New(slog.NewJSONHandler(io.Discard, nil)) // request log formatted as in production, not printed
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	hs := &http.Server{Handler: srv.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = hs.Serve(ln) }()
	defer hs.Close()
	base := "http://" + ln.Addr().String()

	p := "/v1/projects/" + project
	endpoints := []string{
		"/v1/capabilities", "/v1/whoami", "/v1/projects", p, p + "/members", p + "/sources", p + "/sources/" + srcs[0], p + "/sources/" + srcs[1] + "/batches",
		p + "/rulesets", p + "/rulesets/" + rs, p + "/reconciliations", p + "/reconciliations/" + recID, p + "/findings?limit=50",
		p + "/findings?limit=50&category=CONFIRMED_MISMATCH", p + "/gaps", p + "/match-candidates", p + "/recovery-plans", p + "/schedules",
	}
	// One finding endpoint in the mix; the finding id rotates over the seeded findings.
	findingEP := len(endpoints)
	endpoints = append(endpoints, p+"/findings/{finding}")
	urlOf := func(ep, k int) string {
		if ep == findingEP {
			return base + p + "/findings/" + findings[k%len(findings)].ID
		}
		return base + endpoints[ep]
	}
	tr := &http.Transport{MaxIdleConns: *clients * 2, MaxIdleConnsPerHost: *clients * 2, IdleConnTimeout: time.Minute}
	hc := &http.Client{Transport: tr, Timeout: 30 * time.Second}
	// Sanity: every endpoint answers 200 before measuring.
	for ep := range endpoints {
		code, _, err := get(hc, urlOf(ep, 0), tok)
		if err != nil || code != 200 {
			return fmt.Errorf("GET %s: %d %v", endpoints[ep], code, err)
		}
	}

	type sample struct {
		ep   int
		d    time.Duration
		code int
	}
	var mu sync.Mutex
	var samples []sample
	transportErrors := 0
	measureFrom := time.Now().Add(*warmup)
	stopAt := measureFrom.Add(*duration)
	var wg sync.WaitGroup
	for c := 0; c < *clients; c++ {
		wg.Add(1)
		go func(c int) {
			defer wg.Done()
			var local []sample
			errs := 0
			for k := c; ; k++ {
				now := time.Now()
				if now.After(stopAt) {
					break
				}
				ep := k % len(endpoints)
				code, d, err := get(hc, urlOf(ep, k/len(endpoints)), tok)
				if now.Before(measureFrom) {
					continue
				}
				if err != nil {
					errs++
					continue
				}
				local = append(local, sample{ep, d, code})
			}
			mu.Lock()
			samples = append(samples, local...)
			transportErrors += errs
			mu.Unlock()
		}(c)
	}
	wg.Wait()

	var all []time.Duration
	per := map[string][]time.Duration{}
	non200 := 0
	for _, s := range samples {
		if s.code != 200 {
			non200++
		}
		all = append(all, s.d)
		key := endpointKey(endpoints[s.ep], project, srcs, rs, recID)
		per[key] = append(per[key], s.d)
	}
	st := percentiles(all)
	perStats := map[string]stats{}
	keys := make([]string, 0, len(per))
	for k, v := range per {
		perStats[k] = percentiles(v)
		keys = append(keys, k)
	}
	sort.Strings(keys)
	met := st.P95 <= float64(target.Milliseconds()) && non200 == 0 && transportErrors == 0
	selfRSS, _ := peakRSS()
	result := map[string]any{
		"clients": *clients, "duration_s": duration.Seconds(), "warmup_s": warmup.Seconds(), "requests": len(samples), "throughput_rps": float64(len(samples)) / duration.Seconds(),
		"non_200": non200, "transport_errors": transportErrors, "latency": st, "by_endpoint": perStats,
		"dataset":        map[string]any{"lines_per_side": *rows, "mismatch_every": *every, "projects": *projects + 1, "endpoints": len(endpoints)},
		"peak_rss_bytes": selfRSS,
	}
	gates := map[string]any{"SF-NFR-16": map[string]any{"target": fmt.Sprintf("metadata API p95 <= %s with %d concurrent clients", *target, *clients), "measured_p95_ms": st.P95, "verdict": verdict(met)}}
	doc := map[string]any{"benchmark": "sfperf api", "requirement": "SF-NFR-16", "environment": env, "result": result, "gates": gates,
		"method": "Real REST handler (bearer token auth, chi router, metrics/logging middleware, service, local file store) on a loopback listener in the same container as the load generator (clients and server share the CPUs). Closed loop: each client issues the next GET as soon as the previous one returns; endpoints rotate over a fixed metadata mix. Analytic queries (reconciliation, investigation) are excluded: SF-NFR-16 gives them a separate 30 s budget."}
	var md strings.Builder
	fmt.Fprintf(&md, "## sfperf api (SF-NFR-16) — MEASURED\n\n")
	fmt.Fprintf(&md, "%d concurrent clients, %s measured after %s warm-up, %d requests (%.0f req/s), non-200: %d, transport errors: %d.\n\n", *clients, *duration, *warmup, len(samples), float64(len(samples))/duration.Seconds(), non200, transportErrors)
	fmt.Fprintf(&md, "| Endpoint | n | p50 | p95 | p99 | max |\n|---|---|---|---|---|---|\n")
	fmt.Fprintf(&md, "| **all** | %d | %.1f ms | **%.1f ms** | %.1f ms | %.1f ms |\n", st.N, st.P50, st.P95, st.P99, st.Max)
	for _, k := range keys {
		s := perStats[k]
		fmt.Fprintf(&md, "| %s | %d | %.1f ms | %.1f ms | %.1f ms | %.1f ms |\n", k, s.N, s.P50, s.P95, s.P99, s.Max)
	}
	fmt.Fprintf(&md, "\nTarget: p95 ≤ %.0f ms at %d clients — %s.\n\n", float64(target.Milliseconds()), *clients, verdict(met))
	md.WriteString(envMarkdown(env))
	md.WriteString("\nLocal single node, file metadata store; the load generator runs on the same machine.\n")
	_, err = writeArtifact(*out, fmt.Sprintf("nfr16-api-%dc", *clients), doc, md.String())
	return err
}

func get(hc *http.Client, url, tok string) (int, time.Duration, error) {
	req, _ := http.NewRequest("GET", url, nil)
	req.Header.Set("Authorization", "Bearer "+tok)
	t := time.Now()
	resp, err := hc.Do(req)
	if err != nil {
		return 0, 0, err
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	resp.Body.Close()
	return resp.StatusCode, time.Since(t), nil
}

// endpointKey replaces generated ids with their route parameter names.
func endpointKey(e, project string, srcs []string, rs, rec string) string {
	r := strings.NewReplacer(project, "{project}", srcs[0], "{source}", srcs[1], "{source}", rs, "{ruleset}", rec, "{rec}")
	return r.Replace(e)
}
