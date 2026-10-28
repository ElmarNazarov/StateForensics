// Command sfbench runs the labelled benchmark suite (spec §12) through the real service
// layer, engine and fixture lab, compares against ground truth and a naive baseline, and
// writes a measured result artifact. It never contacts a network or a real system.
//
//	go run ./benchmarks/sfbench [-split public|holdout|all] [-out benchmarks/results] [-write-scenarios dir]
//	go run ./benchmarks/sfbench -lock      # (re)write benchmarks/holdout.lock
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/lab"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

type caseResult struct {
	ID            string            `json:"id"`
	Split         string            `json:"split"`
	Category      string            `json:"category"`
	Variant       string            `json:"variant"`
	Got           map[string]string `json:"got"`
	Want          map[string]string `json:"want"`
	Baseline      map[string]string `json:"baseline"`
	CauseWant     string            `json:"cause_want,omitempty"`
	CauseGot      string            `json:"cause_got,omitempty"`
	CauseClass    string            `json:"cause_class,omitempty"`
	RecoveryWant  string            `json:"recovery_want,omitempty"`
	RecoveryGot   string            `json:"recovery_got,omitempty"`
	LiveEffects   int               `json:"live_side_effects"`
	Millis        int64             `json:"ms"`
	Error         string            `json:"error,omitempty"`
	ExactCategory bool              `json:"exact_category"`
}

func main() {
	split := flag.String("split", "all", "public | holdout | all")
	outDir := flag.String("out", "benchmarks/results", "result directory")
	writeDir := flag.String("write-scenarios", "", "also write scenario files here for inspection")
	lock := flag.Bool("lock", false, "write benchmarks/holdout.lock and exit")
	flag.Parse()

	all := Suite()
	if *lock {
		must(os.WriteFile("benchmarks/holdout.lock", []byte(holdoutDigest(all)+"\n"), 0o644))
		fmt.Println("holdout locked:", holdoutDigest(all))
		return
	}
	if b, err := os.ReadFile("benchmarks/holdout.lock"); err == nil {
		if strings.TrimSpace(string(b)) != holdoutDigest(all) {
			fmt.Fprintln(os.Stderr, "holdout digest mismatch: generator changed; holdout is locked (re-lock only with owner approval)")
			os.Exit(2)
		}
	}
	runner, stop, err := lab.StartInProcess()
	must(err)
	defer stop()
	var results []caseResult
	start := time.Now()
	for _, s := range all {
		if *split != "all" && s.Split != *split {
			continue
		}
		if *writeDir != "" {
			writeScenario(*writeDir, s)
		}
		r := runCase(s, runner)
		results = append(results, r)
		mark := "ok"
		if !r.ExactCategory || r.Error != "" {
			mark = "MISS"
		}
		fmt.Printf("%-6s %-26s %-20s %-4s %4dms %s\n", r.ID, r.Category, r.Variant, mark, r.Millis, r.Error)
	}
	report := summarize(results, time.Since(start))
	must(os.MkdirAll(*outDir, 0o755))
	name := fmt.Sprintf("sfbench-%s-%s", *split, time.Now().UTC().Format("20060102T150405Z"))
	b, _ := json.MarshalIndent(map[string]any{"status": "MEASURED", "generated_at": time.Now().UTC().Format(time.RFC3339), "split": *split,
		"environment":    map[string]any{"goos": runtime.GOOS, "goarch": runtime.GOARCH, "cpus": runtime.NumCPU(), "go": runtime.Version(), "engine_bin": os.Getenv("SF_ENGINE_BIN")},
		"holdout_digest": holdoutDigest(all), "summary": report, "cases": results}, "", "  ")
	must(os.WriteFile(filepath.Join(*outDir, name+".json"), b, 0o644))
	must(os.WriteFile(filepath.Join(*outDir, name+".md"), []byte(markdown(report, *split)), 0o644))
	fmt.Println("\n" + markdown(report, *split))
	fmt.Println("artifact:", filepath.Join(*outDir, name+".json"))
}

func must(err error) {
	if err != nil {
		fmt.Fprintln(os.Stderr, "sfbench:", err)
		os.Exit(5)
	}
}

func holdoutDigest(all []*Scenario) string {
	h := sha256.New()
	for _, s := range all {
		if s.Split == "holdout" {
			h.Write(digest(s))
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

func jsonl(rows []map[string]any) []byte {
	var sb strings.Builder
	for _, r := range rows {
		b, _ := json.Marshal(r)
		sb.Write(b)
		sb.WriteByte('\n')
	}
	return []byte(sb.String())
}

func writeScenario(dir string, s *Scenario) {
	d := filepath.Join(dir, s.Split, s.ID)
	must(os.MkdirAll(d, 0o755))
	must(os.WriteFile(filepath.Join(d, "erp.jsonl"), jsonl(s.ERP), 0o644))
	must(os.WriteFile(filepath.Join(d, "wms.jsonl"), jsonl(s.WMS), 0o644))
	for name, v := range map[string]any{"erp.source.json": s.ERPSpec, "warehouse.source.json": s.WMSSpec, "rules.json": s.Rules, "truth.json": s.Truth} {
		b, _ := json.MarshalIndent(v, "", "  ")
		must(os.WriteFile(filepath.Join(d, name), b, 0o644))
	}
}

func as(sub string) context.Context {
	return auth.With(context.Background(), &auth.Principal{Subject: sub, Kind: "user"})
}

func runCase(s *Scenario, runner *lab.Runner) (res caseResult) {
	res = caseResult{ID: s.ID, Split: s.Split, Category: s.Category, Variant: s.Variant, Want: s.Truth.Categories, Got: map[string]string{},
		Baseline: baseline(s), CauseWant: s.Truth.Cause, RecoveryWant: s.Truth.Recovery}
	t0 := time.Now()
	defer func() { res.Millis = time.Since(t0).Milliseconds() }()
	fail := func(stage string, err error) caseResult {
		res.Error = stage + ": " + service.AsError(err).Code + " " + service.AsError(err).Message
		return res
	}
	dir, err := os.MkdirTemp("", "sfbench-")
	must(err)
	defer os.RemoveAll(dir)
	must(os.WriteFile(filepath.Join(dir, "erp.jsonl"), jsonl(s.ERP), 0o644))
	must(os.WriteFile(filepath.Join(dir, "wms.jsonl"), jsonl(s.WMS), 0o644))
	st, err := storage.NewFileStore(filepath.Join(dir, "meta"))
	must(err)
	defer st.Close()
	svc := service.New(st, cas.FS{Root: filepath.Join(dir, "cas")}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir, AllowSelfApproval: true})
	svc.Jobs.Inline = true
	svc.Lab = runner
	ctx := as("bench")
	prj, err := svc.CreateProject(ctx, service.CreateProject{Name: s.ID})
	if err != nil {
		return fail("project", err)
	}
	for _, raw := range []map[string]any{s.ERPSpec, s.WMSSpec} {
		var spec domain.SourceSpec
		b, _ := json.Marshal(raw)
		must(json.Unmarshal(b, &spec))
		src, err := svc.CreateSource(ctx, prj.ID, spec)
		if err != nil {
			return fail("source", err)
		}
		if _, err := svc.ApproveSource(ctx, prj.ID, src.ID); err != nil {
			return fail("approve source", err)
		}
		if _, err := svc.Ingest(ctx, prj.ID, src.ID, 0); err != nil {
			return fail("ingest", err)
		}
	}
	var doc service.RuleDoc
	b, _ := json.Marshal(s.Rules)
	must(json.Unmarshal(b, &doc))
	rs, err := svc.CreateRuleSet(ctx, prj.ID, doc)
	if err != nil {
		return fail("rules", err)
	}
	if _, err := svc.ApproveRuleSet(ctx, prj.ID, rs.ID); err != nil {
		return fail("approve rules", err)
	}
	job, err := svc.StartReconciliation(ctx, prj.ID, service.ReconcileRequest{RuleSetID: rs.ID, Cutoff: s.Cutoff}, "")
	if err != nil || job.State != domain.JobSucceeded {
		if err == nil {
			err = fmt.Errorf("%s", job.Error)
		}
		return fail("reconcile", err)
	}
	fs, _, err := svc.ListFindings(ctx, prj.ID, service.FindingFilter{Limit: 1000})
	if err != nil {
		return fail("findings", err)
	}
	byLid := map[string]domain.FindingRecord{}
	for _, f := range fs {
		res.Got[f.LogicalID] = f.Category
		byLid[f.LogicalID] = f
	}
	// The engine persists only non-matching findings; an evaluated entity without one matched.
	for k := range s.Truth.Categories {
		if _, ok := res.Got[k]; !ok {
			res.Got[k] = "MATCHED"
		}
	}
	res.ExactCategory = true
	for k, v := range s.Truth.Categories {
		if res.Got[k] != v {
			res.ExactCategory = false
		}
	}
	focus, ok := byLid[s.FocusLine]
	if s.Truth.Cause != "" && ok {
		inv, err := svc.Investigate(ctx, prj.ID, focus.ID, service.InvestigateRequest{})
		if err != nil {
			return fail("investigate", err)
		}
		var hyps []struct {
			Kind  string `json:"kind"`
			Class string `json:"evidence_class"`
		}
		_ = json.Unmarshal(inv.Hypotheses, &hyps)
		if len(hyps) > 0 {
			res.CauseGot, res.CauseClass = hyps[0].Kind, hyps[0].Class
		}
	}
	if s.Recovery && ok {
		res.RecoveryGot = "not_verified"
		plan, err := svc.CreatePlan(ctx, prj.ID, focus.ID)
		if err != nil {
			res.RecoveryGot = "not_verified:" + service.AsError(err).Code
			return res
		}
		if _, err := svc.ApprovePlan(ctx, prj.ID, plan.ID, service.ApprovalRequest{Decision: "approve", Comment: "bench"}); err != nil {
			res.RecoveryGot = "not_verified:" + service.AsError(err).Code
			return res
		}
		j, err := svc.StartRehearsal(ctx, prj.ID, service.RehearseRequest{PlanID: plan.ID}, "")
		if err != nil {
			res.RecoveryGot = "not_verified:" + service.AsError(err).Code
			return res
		}
		_ = j
		p, err := svc.GetPlan(ctx, prj.ID, plan.ID)
		if err == nil && p.Verdict == "LAB_VERIFIED" {
			res.RecoveryGot = "verified"
		} else if err == nil {
			res.RecoveryGot = "not_verified:" + p.Verdict
		}
		trials, _ := svc.ListTrials(ctx, prj.ID, plan.ID)
		for _, t := range trials {
			var checks []struct {
				Name   string `json:"name"`
				Passed bool   `json:"passed"`
			}
			_ = json.Unmarshal(t.Checks, &checks)
			for _, c := range checks {
				if c.Name == "no_live_side_effects" && !c.Passed {
					res.LiveEffects++
				}
			}
		}
	}
	return res
}

// baseline is the naive comparison many teams start with: exact key join of the latest
// row per key and value equality; no units, windows, completeness or identity review.
func baseline(s *Scenario) map[string]string {
	erp := map[string]string{}
	for _, r := range s.ERP {
		erp[lid(fmt.Sprint(r["order_no"]), atoi(r["line"]))] = fmt.Sprint(r["qty"])
	}
	wms := map[string]string{}
	for _, r := range s.WMS {
		wms[lid(fmt.Sprint(r["external_order_id"]), atoi(r["line_no"]))] = fmt.Sprint(r["reserved_qty"])
	}
	out := map[string]string{}
	for k, q := range erp {
		if w, ok := wms[k]; !ok || w != q {
			out[k] = "CONFIRMED_MISMATCH"
		} else {
			out[k] = "MATCHED"
		}
	}
	return out
}

func atoi(v any) int {
	var n int
	fmt.Sscan(fmt.Sprint(v), &n)
	return n
}

type pr struct {
	TP, FP, FN int
}

func (p pr) Precision() float64 {
	if p.TP+p.FP == 0 {
		return 1
	}
	return float64(p.TP) / float64(p.TP+p.FP)
}
func (p pr) Recall() float64 {
	if p.TP+p.FN == 0 {
		return 1
	}
	return float64(p.TP) / float64(p.TP+p.FN)
}

type Summary struct {
	Cases                      int                `json:"cases"`
	Errors                     int                `json:"errors"`
	ExactCategoryRate          float64            `json:"exact_category_rate"`
	ByCategory                 map[string]float64 `json:"exact_category_rate_by_category"`
	ConfirmedPrecision         float64            `json:"confirmed_mismatch_precision"`
	ConfirmedRecall            float64            `json:"confirmed_mismatch_recall"`
	MatchedPrecision           float64            `json:"matched_precision"`
	MatchedRecall              float64            `json:"matched_recall"`
	FalseConfirmedOnIncomplete int                `json:"false_confirmed_on_incomplete_or_ambiguous"`
	CauseEligible              int                `json:"cause_eligible"`
	CauseCorrect               int                `json:"cause_correct"`
	CauseAccuracy              float64            `json:"cause_accuracy_on_supported"`
	AbstainCases               int                `json:"abstain_cases"`
	AbstainCorrect             int                `json:"abstain_correct"`
	RecoveryFeasible           int                `json:"recovery_feasible"`
	RecoveryVerified           int                `json:"recovery_verified"`
	RecoveryVerifiedRate       float64            `json:"recovery_verified_rate"`
	FalseLabVerified           int                `json:"false_lab_verified_on_negative"`
	LiveSideEffects            int                `json:"live_side_effects"`
	BaselineConfirmedPrecision float64            `json:"baseline_confirmed_precision"`
	BaselineConfirmedRecall    float64            `json:"baseline_confirmed_recall"`
	BaselineFalseConfirmed     int                `json:"baseline_false_confirmed_on_incomplete_or_ambiguous"`
	P50Millis, P95Millis       int64
	TotalSeconds               float64 `json:"total_seconds"`
}

var supportedCauses = map[string]bool{"downstream_processing_failure": true, "duplicate_processing": true, "unobserved_events": true}

func summarize(rs []caseResult, total time.Duration) Summary {
	s := Summary{Cases: len(rs), ByCategory: map[string]float64{}, TotalSeconds: total.Seconds()}
	var conf, match, bconf pr
	byCat := map[string][2]int{}
	var ms []int64
	for _, r := range rs {
		ms = append(ms, r.Millis)
		if r.Error != "" {
			s.Errors++
		}
		c := byCat[r.Category]
		c[1]++
		if r.ExactCategory && r.Error == "" {
			c[0]++
		}
		byCat[r.Category] = c
		for k, want := range r.Want {
			got, bgot := r.Got[k], r.Baseline[k]
			score := func(p *pr, label, got string) {
				switch {
				case got == label && want == label:
					p.TP++
				case got == label:
					p.FP++
				case want == label:
					p.FN++
				}
			}
			score(&conf, "CONFIRMED_MISMATCH", got)
			score(&match, "MATCHED", got)
			score(&bconf, "CONFIRMED_MISMATCH", bgot)
			if want == "SOURCE_GAP" || want == "AMBIGUOUS_IDENTITY" || want == "PENDING_WINDOW" || want == "UNKNOWN_RULE" {
				if got == "CONFIRMED_MISMATCH" {
					s.FalseConfirmedOnIncomplete++
				}
				if bgot == "CONFIRMED_MISMATCH" {
					s.BaselineFalseConfirmed++
				}
			}
		}
		if supportedCauses[r.CauseWant] {
			s.CauseEligible++
			if r.CauseGot == r.CauseWant {
				s.CauseCorrect++
			}
		}
		if r.CauseWant == "abstain" {
			s.AbstainCases++
			if (r.CauseGot == "unknown_cause" || r.CauseGot == "timing_only") && (r.CauseClass == "UNKNOWN" || r.CauseClass == "CORRELATED") {
				s.AbstainCorrect++
			}
		}
		if r.RecoveryWant == "verified" {
			s.RecoveryFeasible++
			if r.RecoveryGot == "verified" {
				s.RecoveryVerified++
			}
		}
		if r.RecoveryWant == "not_verified" && r.RecoveryGot == "verified" {
			s.FalseLabVerified++
		}
		s.LiveSideEffects += r.LiveEffects
	}
	ok := 0
	for cat, c := range byCat {
		s.ByCategory[cat] = float64(c[0]) / float64(c[1])
		ok += c[0]
	}
	if len(rs) > 0 {
		s.ExactCategoryRate = float64(ok) / float64(len(rs))
	}
	s.ConfirmedPrecision, s.ConfirmedRecall = conf.Precision(), conf.Recall()
	s.MatchedPrecision, s.MatchedRecall = match.Precision(), match.Recall()
	s.BaselineConfirmedPrecision, s.BaselineConfirmedRecall = bconf.Precision(), bconf.Recall()
	if s.CauseEligible > 0 {
		s.CauseAccuracy = float64(s.CauseCorrect) / float64(s.CauseEligible)
	}
	if s.RecoveryFeasible > 0 {
		s.RecoveryVerifiedRate = float64(s.RecoveryVerified) / float64(s.RecoveryFeasible)
	}
	sort.Slice(ms, func(i, j int) bool { return ms[i] < ms[j] })
	if len(ms) > 0 {
		s.P50Millis, s.P95Millis = ms[len(ms)/2], ms[(len(ms)*95)/100]
	}
	return s
}

func markdown(s Summary, split string) string {
	gate := func(ok bool) string {
		if ok {
			return "pass"
		}
		return "FAIL"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## sfbench (%s) — MEASURED\n\n", split)
	fmt.Fprintf(&b, "| Metric | StateForensics | Naive key-join baseline | Target |\n|---|---|---|---|\n")
	fmt.Fprintf(&b, "| Cases / errors | %d / %d | | |\n", s.Cases, s.Errors)
	fmt.Fprintf(&b, "| Exact category agreement | %.1f%% | | |\n", 100*s.ExactCategoryRate)
	fmt.Fprintf(&b, "| Confirmed mismatch precision | %.3f | %.3f | |\n", s.ConfirmedPrecision, s.BaselineConfirmedPrecision)
	fmt.Fprintf(&b, "| Confirmed mismatch recall | %.3f | %.3f | |\n", s.ConfirmedRecall, s.BaselineConfirmedRecall)
	fmt.Fprintf(&b, "| False CONFIRMED on incomplete/ambiguous/pending/unknown | %d | %d | 0 (%s) |\n", s.FalseConfirmedOnIncomplete, s.BaselineFalseConfirmed, gate(s.FalseConfirmedOnIncomplete == 0))
	fmt.Fprintf(&b, "| Cause on supported evidence | %d/%d (%.0f%%) | n/a | ≥70%% (%s) |\n", s.CauseCorrect, s.CauseEligible, 100*s.CauseAccuracy, gate(s.CauseAccuracy >= 0.7))
	fmt.Fprintf(&b, "| Abstained when evidence insufficient | %d/%d | n/a | all |\n", s.AbstainCorrect, s.AbstainCases)
	fmt.Fprintf(&b, "| Feasible recovery LAB_VERIFIED | %d/%d (%.0f%%) | n/a | ≥70%% (%s) |\n", s.RecoveryVerified, s.RecoveryFeasible, 100*s.RecoveryVerifiedRate, gate(s.RecoveryVerifiedRate >= 0.7))
	fmt.Fprintf(&b, "| False LAB_VERIFIED on negatives | %d | n/a | 0 (%s) |\n", s.FalseLabVerified, gate(s.FalseLabVerified == 0))
	fmt.Fprintf(&b, "| Live side effects | %d | n/a | 0 (%s) |\n", s.LiveSideEffects, gate(s.LiveSideEffects == 0))
	fmt.Fprintf(&b, "| Case latency p50 / p95 | %d / %d ms | | |\n\n", s.P50Millis, s.P95Millis)
	cats := make([]string, 0, len(s.ByCategory))
	for c := range s.ByCategory {
		cats = append(cats, c)
	}
	sort.Strings(cats)
	for _, c := range cats {
		fmt.Fprintf(&b, "- %s: %.1f%% exact\n", c, 100*s.ByCategory[c])
	}
	b.WriteString("\nSynthetic fixtures only; this is not a universal detection guarantee. AI hints are not part of this run.\n")
	return b.String()
}
