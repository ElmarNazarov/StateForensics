// Command sfbench runs the labelled benchmark suite (spec §12) through the real service
// layer, engine and fixture lab, compares against ground truth and a naive baseline, and
// writes a measured result artifact. It never contacts a network or a real system.
//
//	go run ./benchmarks/sfbench [-split public|holdout|all] [-out benchmarks/results] [-write-scenarios dir]
//	go run ./benchmarks/sfbench [-suite labelled|labelled-v1|labelled-v2] ...   # labelled = labelled-v2 (default)
//	go run ./benchmarks/sfbench -suite labelled-vN -lock   # write the holdout lock of a NEW version (never re-locks)
//	go run ./benchmarks/sfbench -suite fuzzy [-split ...] [-lock]   # fuzzy candidate suite (SF-NFR-07)
//	go run ./benchmarks/sfbench -suite unseen [-check|-lock]        # hand-authored unseen-failure holdout (SF-NFR-08)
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
	Unexpected    map[string]string `json:"unexpected,omitempty"` // findings on entities outside the truth set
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
	lock := flag.Bool("lock", false, "write the suite's holdout lock and exit")
	replay := flag.Bool("replay", false, "also export every exportable finding and replay it fresh (SF-NFR-11); writes a replay-<split>-<time> artifact")
	suiteName := flag.String("suite", "labelled", "labelled (= labelled-v2) | labelled-v1 | labelled-v2 | fuzzy | unseen | unseen-v2")
	check := flag.Bool("check", false, "unseen suite: validate the fixtures (sources, ingest, rules) without reconciling")
	label := flag.String("label", "", "unseen suite: label of a run that is not the first, blind one (goes into the artifact name)")
	note := flag.String("note", "", "unseen suite: note stored with a labelled run")
	fuzzyThreshold := flag.Float64("fuzzy-threshold", 0, "fuzzy suite: override the policy threshold (sensitivity run)")
	flag.Parse()

	if *suiteName == "unseen" || *suiteName == "unseen-v2" {
		corpus := unseenV1
		if *suiteName == "unseen-v2" {
			corpus = unseenV2
		}
		runUnseenSuite(corpus, *outDir, *lock, *check, *label, *note)
		return
	}
	if *suiteName == "fuzzy" {
		runFuzzySuite(*split, *outDir, *lock, *fuzzyThreshold)
		return
	}

	ls, ok := labelledSuiteByName(*suiteName)
	if !ok {
		fmt.Fprintln(os.Stderr, "unknown suite:", *suiteName)
		os.Exit(2)
	}
	all := ls.Scenarios()
	if *lock {
		if _, err := os.Stat(ls.Lock); err == nil {
			fmt.Fprintln(os.Stderr, ls.Lock+" exists: a locked suite is never re-locked; add a new version instead")
			os.Exit(2)
		}
		must(os.WriteFile(ls.Lock, []byte(holdoutDigest(all)+"\n"), 0o644))
		fmt.Println(ls.Version, "holdout locked:", holdoutDigest(all))
		return
	}
	if b, err := os.ReadFile(ls.Lock); err != nil || strings.TrimSpace(string(b)) != holdoutDigest(all) {
		fmt.Fprintln(os.Stderr, ls.Version+": holdout digest mismatch or missing "+ls.Lock+": the holdout is locked (a changed label set is a new suite version)")
		os.Exit(2)
	}
	runner, stop, err := lab.StartInProcess()
	must(err)
	defer stop()
	var results []caseResult
	var replays []replayResult
	start := time.Now()
	for _, s := range all {
		if *split != "all" && s.Split != *split {
			continue
		}
		if *writeDir != "" {
			writeScenario(*writeDir, s)
		}
		var hook func(ctx context.Context, svc *service.Service, project string, findings map[string]domain.FindingRecord)
		if *replay {
			hook = func(ctx context.Context, svc *service.Service, project string, findings map[string]domain.FindingRecord) {
				replays = append(replays, replayCase(ctx, svc, s, project, findings)...)
			}
		}
		r := runCase(s, runner, hook)
		results = append(results, r)
		mark := "ok"
		if !r.ExactCategory || r.Error != "" {
			mark = "MISS"
		}
		fmt.Printf("%-6s %-26s %-20s %-4s %4dms %s\n", r.ID, r.Category, r.Variant, mark, r.Millis, r.Error)
	}
	report := summarize(results, time.Since(start))
	must(os.MkdirAll(*outDir, 0o755))
	name := fmt.Sprintf("%s-%s-%s", ls.Artifact, *split, time.Now().UTC().Format("20060102T150405Z"))
	b, _ := json.MarshalIndent(map[string]any{"status": "MEASURED", "generated_at": time.Now().UTC().Format(time.RFC3339), "split": *split,
		"suite": ls.Version, "lock": ls.Lock, "environment": benchEnvironment(),
		"holdout_digest": holdoutDigest(all), "summary": report, "cases": results}, "", "  ")
	must(os.WriteFile(filepath.Join(*outDir, name+".json"), b, 0o644))
	must(os.WriteFile(filepath.Join(*outDir, name+".md"), []byte(markdown(report, *split, ls.Version)), 0o644))
	fmt.Println("\n" + markdown(report, *split, ls.Version))
	fmt.Println("artifact:", filepath.Join(*outDir, name+".json"))
	if *replay {
		rs := summarizeReplay(replays)
		rname := fmt.Sprintf("replay-%s-%s", *split, time.Now().UTC().Format("20060102T150405Z"))
		b, _ := json.MarshalIndent(map[string]any{"status": "MEASURED", "requirement": "SF-NFR-11", "generated_at": time.Now().UTC().Format(time.RFC3339), "split": *split,
			"suite": ls.Version, "environment": benchEnvironment(),
			"holdout_digest": holdoutDigest(all), "scenarios": len(results), "summary": rs, "replays": replays}, "", "  ")
		must(os.WriteFile(filepath.Join(*outDir, rname+".json"), b, 0o644))
		md := replayMarkdown(rs, *split, len(results))
		must(os.WriteFile(filepath.Join(*outDir, rname+".md"), []byte(md), 0o644))
		fmt.Println("\n" + md)
		fmt.Println("artifact:", filepath.Join(*outDir, rname+".json"))
	}
}

func benchEnvironment() map[string]any {
	return map[string]any{"goos": runtime.GOOS, "goarch": runtime.GOARCH, "cpus": runtime.NumCPU(), "go": runtime.Version(), "engine_bin": os.Getenv("SF_ENGINE_BIN")}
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

func runCase(s *Scenario, runner *lab.Runner, replay func(ctx context.Context, svc *service.Service, project string, findings map[string]domain.FindingRecord)) (res caseResult) {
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
	if err := applyCrosswalk(ctx, svc, prj.ID, s.Crosswalk); err != nil {
		return fail("crosswalk", err)
	}
	job, err := svc.StartReconciliation(ctx, prj.ID, service.ReconcileRequest{RuleSetID: rs.ID, Cutoff: s.Cutoff}, "")
	if err != nil || job.State != domain.JobSucceeded {
		if err == nil {
			err = fmt.Errorf("%s", job.Error)
		}
		return fail("reconcile", err)
	}
	// Score from the complete findings artifact (include_matched): MATCHED only where the
	// engine evaluated the entity and said so, never by default.
	var jr struct {
		ReconciliationID string `json:"reconciliation_id"`
	}
	_ = json.Unmarshal(job.Result, &jr)
	rec, err := svc.GetReconciliation(ctx, prj.ID, jr.ReconciliationID)
	if err != nil {
		return fail("reconciliation", err)
	}
	raw, err := svc.CAS.Get(ctx, "sanitized", rec.Parameters["findings_artifact"])
	if err != nil {
		return fail("findings artifact", err)
	}
	var all []engineFinding
	for _, line := range strings.Split(strings.TrimSpace(string(raw)), "\n") {
		if line == "" {
			continue
		}
		var f engineFinding
		if err := json.Unmarshal([]byte(line), &f); err != nil {
			return fail("findings artifact", err)
		}
		all = append(all, f)
	}
	res.Got, res.Unexpected, res.ExactCategory = scoreCase(s.Truth.Categories, all)
	// Stored (non-matching) finding records, for investigation and recovery of the focus line.
	byLid := map[string]domain.FindingRecord{}
	for cursor := ""; ; {
		fs, next, err := svc.ListFindings(ctx, prj.ID, service.FindingFilter{Limit: 1000, After: cursor})
		if err != nil {
			return fail("findings", err)
		}
		for _, f := range fs {
			if cur, ok := byLid[f.LogicalID]; !ok || rank(f.Category) < rank(cur.Category) {
				byLid[f.LogicalID] = f
			}
		}
		if next == "" {
			break
		}
		cursor = next
	}
	if replay != nil {
		replay(ctx, svc, prj.ID, byLid)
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

// engineFinding is one line of the reconciliation's findings artifact.
type engineFinding struct {
	LogicalID string `json:"logical_id"`
	RuleID    string `json:"rule_id"`
	Category  string `json:"category"`
}

// notEvaluated marks a truth entity for which the engine produced no finding at all.
const notEvaluated = "NOT_EVALUATED"

// precedence orders categories when several rules evaluate one entity: any non-MATCHED
// outcome wins over MATCHED, and a confirmed mismatch over everything else.
var precedence = []string{"CONFIRMED_MISMATCH", "INFRA_ERROR", "AMBIGUOUS_IDENTITY", "SOURCE_GAP", "UNKNOWN_RULE", "PENDING_WINDOW",
	"POSSIBLE_MISMATCH", "EXPECTED_DIFFERENCE", "MATCHED"}

func rank(c string) int {
	for i, x := range precedence {
		if x == c {
			return i
		}
	}
	return len(precedence) - 1 // unknown categories rank just above MATCHED-only
}

func isVerdict(c string) bool { return c == "CONFIRMED_MISMATCH" || c == "MATCHED" }

// scoreCase compares the engine's findings (all of them, MATCHED included) with the truth.
// A truth entity without any finding is NOT_EVALUATED (an error, never MATCHED). Findings on
// entities outside the truth set are returned as unexpected; an unexpected verdict
// (CONFIRMED_MISMATCH or MATCHED) makes the case inexact.
func scoreCase(truth map[string]string, fs []engineFinding) (got, unexpected map[string]string, exact bool) {
	per := map[string]string{}
	for _, f := range fs {
		if cur, ok := per[f.LogicalID]; !ok || rank(f.Category) < rank(cur) {
			per[f.LogicalID] = f.Category
		}
	}
	got, unexpected, exact = map[string]string{}, map[string]string{}, true
	for k, want := range truth {
		g, ok := per[k]
		if !ok {
			g = notEvaluated
		}
		got[k] = g
		if g != want {
			exact = false
		}
	}
	for k, c := range per {
		if _, ok := truth[k]; !ok {
			unexpected[k] = c
			if isVerdict(c) {
				exact = false
			}
		}
	}
	return got, unexpected, exact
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
	if _, err := fmt.Sscan(fmt.Sprint(v), &n); err != nil {
		return 0
	}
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
	NotEvaluated               int                `json:"not_evaluated"`
	UnexpectedFindings         int                `json:"unexpected_findings"`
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
		for _, got := range r.Got {
			if got == notEvaluated {
				s.NotEvaluated++
			}
		}
		// Findings on entities outside the truth set: every verdict there is a false positive.
		for _, got := range r.Unexpected {
			s.UnexpectedFindings++
			switch got {
			case "CONFIRMED_MISMATCH":
				conf.FP++
			case "MATCHED":
				match.FP++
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

func markdown(s Summary, split, version string) string {
	gate := func(ok bool) string {
		if ok {
			return "pass"
		}
		return "FAIL"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## sfbench %s (%s) — MEASURED\n\n", version, split)
	fmt.Fprintf(&b, "| Metric | StateForensics | Naive key-join baseline | Target |\n|---|---|---|---|\n")
	fmt.Fprintf(&b, "| Cases / errors | %d / %d | | |\n", s.Cases, s.Errors)
	fmt.Fprintf(&b, "| Truth entities not evaluated / findings outside truth (verdicts there count as FP) | %d / %d | | 0 / n/a |\n", s.NotEvaluated, s.UnexpectedFindings)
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
