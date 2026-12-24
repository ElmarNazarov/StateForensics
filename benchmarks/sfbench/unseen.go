package main

// Unseen-failure holdout (spec §12, SF-NFR-08). The cases live as static, hand-authored
// fixture files under benchmarks/unseen/cases/; nothing here generates data, and none of the
// failure families is produced by the generator in scenarios.go. The corpus is pinned by
// benchmarks/unseen-holdout.lock, which was written before the engine was first run on it.
//
// Ground truth is the real state each fixture describes. A label is either a category or
// NON_DEFINITIVE: the correct outcome is to not decide (any of the non-verdict categories).
// Each case says whether the declared inputs carry enough information to reach the truth
// (knowable); metrics are reported for all cases and for the knowable subset.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/lab"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

const (
	nonDefinitive = "NON_DEFINITIVE"
	causeAbstain  = "abstain"
)

// unseenCorpus is one locked version of the hand-authored holdout. A corrected or extended
// corpus is a new version with its own directory and lock; a locked version is never edited.
type unseenCorpus struct {
	Dir     string
	Lock    string
	Version string
	// Artifact is the result file name prefix.
	Artifact string
	// StrictInputs: -check refuses a case whose ingest quarantines records or records gaps
	// unless the case declares that anomaly in intendedInputAnomalies.
	StrictInputs bool
}

var (
	unseenV1 = unseenCorpus{Dir: "benchmarks/unseen/cases", Lock: "benchmarks/unseen-holdout.lock", Version: "unseen-holdout/v1", Artifact: "sfbench-unseen"}
	unseenV2 = unseenCorpus{Dir: "benchmarks/unseen-v2/cases", Lock: "benchmarks/unseen-v2-holdout.lock", Version: "unseen-holdout/v2", Artifact: "sfbench-unseen-v2", StrictInputs: true}
)

// Input anomalies a case may declare as its intended mechanic.
const (
	anomalyQuarantine = "quarantine"
	anomalyGap        = "gap"
)

// CrosswalkRevisionInput is one crosswalk revision a case applies after its rule set is
// approved (entries merged into the previous revision, as the API does).
type CrosswalkRevisionInput struct {
	Reason  string                  `json:"reason"`
	Entries []domain.CrosswalkEntry `json:"entries"`
}

// UnseenCase is one hand-authored case file.
type UnseenCase struct {
	ID          string         `json:"id"`
	Family      string         `json:"family"`
	Title       string         `json:"title"`
	Description string         `json:"description"`
	Cutoff      string         `json:"cutoff"`
	Left        UnseenSource   `json:"left"`
	Right       UnseenSource   `json:"right"`
	Rules       map[string]any `json:"rules"`
	Truth       UnseenTruth    `json:"truth"`
	Baseline    UnseenBaseline `json:"baseline"`
	// Crosswalk revisions applied in order before the reconciliation (optional).
	Crosswalk []CrosswalkRevisionInput `json:"crosswalk,omitempty"`
	// IntendedInputAnomalies lists the ingest anomalies (quarantine, gap) that are the case's
	// mechanic; any other anomaly makes the fixture invalid under a strict corpus.
	IntendedInputAnomalies []string `json:"intendedInputAnomalies,omitempty"`
	// unwrapRows: the baseline reads stream and CDC fixture rows from their message value
	// (v2 onwards; v1 keeps the baseline it was first scored with).
	unwrapRows bool
}

type UnseenSource struct {
	Spec    map[string]any   `json:"spec"`
	Records []map[string]any `json:"records"`
}

type UnseenTruth struct {
	// Categories: logical id -> category, or NON_DEFINITIVE.
	Categories map[string]string `json:"categories"`
	// Cause of the focus entity: "abstain" when no known mechanism is supported by the evidence.
	Cause string `json:"cause,omitempty"`
	Focus string `json:"focus,omitempty"`
	// Knowable: the declared specs, rules and records carry enough to reach the truth.
	Knowable  bool   `json:"knowable"`
	Rationale string `json:"rationale"`
}

// UnseenBaseline describes the naive key join for this case: latest row per raw key (file
// order), value equality, no units, windows, completeness, deletes or identity review.
type UnseenBaseline struct {
	EntityType string       `json:"entityType"`
	Left       baselineSide `json:"left"`
	Right      baselineSide `json:"right"`
}

type baselineSide struct {
	Key   []string `json:"key"`
	Value string   `json:"value"`
}

// LoadUnseen reads every case file in dir, sorted by file name.
func LoadUnseen(dir string) ([]*UnseenCase, error) {
	names, err := unseenFiles(dir)
	if err != nil {
		return nil, err
	}
	var out []*UnseenCase
	ids := map[string]bool{}
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return nil, err
		}
		dec := json.NewDecoder(strings.NewReader(string(b)))
		dec.DisallowUnknownFields()
		var c UnseenCase
		if err := dec.Decode(&c); err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		if err := c.validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", n, err)
		}
		if ids[c.ID] {
			return nil, fmt.Errorf("%s: duplicate case id %s", n, c.ID)
		}
		ids[c.ID] = true
		out = append(out, &c)
	}
	return out, nil
}

func unseenFiles(dir string) ([]string, error) {
	ents, err := os.ReadDir(dir)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range ents {
		if !e.IsDir() && strings.HasSuffix(e.Name(), ".json") {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, fmt.Errorf("no case files in %s", dir)
	}
	return names, nil
}

var knownLabels = map[string]bool{nonDefinitive: true, "MATCHED": true, "CONFIRMED_MISMATCH": true, "AMBIGUOUS_IDENTITY": true,
	"SOURCE_GAP": true, "UNKNOWN_RULE": true, "PENDING_WINDOW": true, "POSSIBLE_MISMATCH": true, "EXPECTED_DIFFERENCE": true}

func (c *UnseenCase) validate() error {
	switch {
	case c.ID == "" || c.Family == "" || c.Cutoff == "":
		return fmt.Errorf("id, family and cutoff are required")
	case len(c.Truth.Categories) == 0:
		return fmt.Errorf("truth.categories is empty")
	case c.Truth.Rationale == "":
		return fmt.Errorf("truth.rationale is required")
	case c.Truth.Cause != "" && c.Truth.Focus == "":
		return fmt.Errorf("truth.cause needs truth.focus")
	case len(c.Left.Records) == 0 || c.Left.Spec == nil || c.Right.Spec == nil || c.Rules == nil:
		return fmt.Errorf("left/right spec, records and rules are required")
	}
	if c.Truth.Focus != "" {
		if _, ok := c.Truth.Categories[c.Truth.Focus]; !ok {
			return fmt.Errorf("focus %s is not in truth.categories", c.Truth.Focus)
		}
	}
	for k, v := range c.Truth.Categories {
		if !knownLabels[v] {
			return fmt.Errorf("truth %s: unknown label %q", k, v)
		}
	}
	for _, a := range c.IntendedInputAnomalies {
		if a != anomalyQuarantine && a != anomalyGap {
			return fmt.Errorf("intendedInputAnomalies: unknown anomaly %q (quarantine|gap)", a)
		}
	}
	for i, r := range c.Crosswalk {
		if r.Reason == "" || len(r.Entries) == 0 {
			return fmt.Errorf("crosswalk revision %d: reason and entries are required", i)
		}
	}
	return nil
}

// unseenDigest hashes the case files byte for byte (name and content), so any edit to a
// fixture, label or rationale breaks the lock.
func unseenDigest(dir string) (string, error) {
	names, err := unseenFiles(dir)
	if err != nil {
		return "", err
	}
	h := sha256.New()
	for _, n := range names {
		b, err := os.ReadFile(filepath.Join(dir, n))
		if err != nil {
			return "", err
		}
		// Line endings are normalised so a Windows checkout hashes like a Linux one.
		b = []byte(strings.ReplaceAll(string(b), "\n", "\n"))
		fmt.Fprintf(h, "%s\n%d\n", n, len(b))
		h.Write(b)
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil)), nil
}

// scenario adapts a case to the shared runner: left is written as erp.jsonl, right as
// wms.jsonl (the file names are a runner detail; source ids and schemas are the case's own).
func (c *UnseenCase) scenario() *Scenario {
	ls, rs := cloneMap(c.Left.Spec), cloneMap(c.Right.Spec)
	ls["location"], rs["location"] = "erp.jsonl", "wms.jsonl"
	truth := Truth{Categories: c.Truth.Categories, Cause: c.Truth.Cause}
	return &Scenario{ID: c.ID, Split: "unseen", Category: c.Family, Variant: c.Family, ERP: c.Left.Records, WMS: c.Right.Records,
		ERPSpec: ls, WMSSpec: rs, Rules: c.Rules, Cutoff: c.Cutoff, Truth: truth, FocusLine: c.Truth.Focus, Crosswalk: c.Crosswalk}
}

func cloneMap(m map[string]any) map[string]any {
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}

func (c *UnseenCase) baseline() map[string]string {
	side := func(rows []map[string]any, s baselineSide) map[string]string {
		out := map[string]string{}
		for _, r := range rows {
			if c.unwrapRows {
				r = baselineRow(r)
			}
			parts := make([]string, len(s.Key))
			for i, k := range s.Key {
				parts[i] = fmt.Sprint(r[k])
			}
			v, ok := r[s.Value]
			if !ok {
				v = "<absent>"
			}
			out[c.Baseline.EntityType+":"+strings.Join(parts, "|")] = fmt.Sprint(v)
		}
		return out
	}
	l, r := side(c.Left.Records, c.Baseline.Left), side(c.Right.Records, c.Baseline.Right)
	out := map[string]string{}
	for k, v := range l {
		if w, ok := r[k]; ok && w == v {
			out[k] = "MATCHED"
		} else {
			out[k] = "CONFIRMED_MISMATCH"
		}
	}
	for k := range r {
		if _, ok := l[k]; !ok {
			out[k] = "CONFIRMED_MISMATCH"
		}
	}
	return out
}

// baselineRow is the business row of a fixture record: the record itself for file sources,
// the message value for stream fixtures, and the after (or, for a delete, before) state of a
// Debezium envelope.
func baselineRow(r map[string]any) map[string]any {
	v, ok := r["value"].(map[string]any)
	if !ok {
		return r
	}
	if p, ok := v["payload"].(map[string]any); ok {
		v = p
	}
	if after, ok := v["after"].(map[string]any); ok {
		return after
	}
	if before, ok := v["before"].(map[string]any); ok {
		return before
	}
	return v
}

var nonVerdicts = map[string]bool{"AMBIGUOUS_IDENTITY": true, "SOURCE_GAP": true, "UNKNOWN_RULE": true, "PENDING_WINDOW": true, "POSSIBLE_MISMATCH": true}

// entityOK: the outcome matches the label (NON_DEFINITIVE accepts any non-verdict category).
func entityOK(want, got string) bool {
	if want == nonDefinitive {
		return nonVerdicts[got]
	}
	return got == want
}

// wantsAbstention: the label asks the system not to decide.
func wantsAbstention(want string) bool { return want == nonDefinitive || nonVerdicts[want] }

type UnseenEntity struct {
	Case     string `json:"case"`
	Family   string `json:"family"`
	Entity   string `json:"entity"`
	Want     string `json:"want"`
	Got      string `json:"got"`
	Baseline string `json:"baseline"`
	Knowable bool   `json:"knowable"`
	OK       bool   `json:"ok"`
}

type UnseenCaseResult struct {
	caseResult
	Family    string         `json:"family"`
	Knowable  bool           `json:"knowable"`
	Entities  []UnseenEntity `json:"entities"`
	CaseOK    bool           `json:"case_ok"`
	CauseOK   *bool          `json:"cause_ok,omitempty"`
	Rationale string         `json:"rationale"`
	focus     string
}

type defect struct {
	Case     string `json:"case"`
	Entity   string `json:"entity,omitempty"`
	Kind     string `json:"kind"`
	Want     string `json:"want"`
	Got      string `json:"got"`
	Knowable bool   `json:"knowable"`
}

type counts struct {
	Entities               int     `json:"entities"`
	Correct                int     `json:"correct"`
	Accuracy               float64 `json:"accuracy"`
	DefinitiveVerdicts     int     `json:"definitive_verdicts"`
	FalseDefinitive        int     `json:"false_definitive"`
	FalseDefinitiveRate    float64 `json:"false_definitive_rate"`
	AbstainTruth           int     `json:"abstention_truth"`
	CommittedOnAbstain     int     `json:"committed_on_abstention_truth"`
	CommittedOnAbstainRate float64 `json:"committed_on_abstention_truth_rate"`
	ConfirmedPrecision     float64 `json:"confirmed_mismatch_precision"`
	ConfirmedRecall        float64 `json:"confirmed_mismatch_recall"`
	MatchedPrecision       float64 `json:"matched_precision"`
	MatchedRecall          float64 `json:"matched_recall"`
	AbstentionRecall       float64 `json:"abstention_recall"`
	conf, match            pr
	abstained              int
}

func (c *counts) add(want, got string) {
	c.Entities++
	if entityOK(want, got) {
		c.Correct++
	}
	if isVerdict(got) {
		c.DefinitiveVerdicts++
		if !entityOK(want, got) {
			c.FalseDefinitive++
		}
	}
	if wantsAbstention(want) {
		c.AbstainTruth++
		if isVerdict(got) {
			c.CommittedOnAbstain++
		}
		if nonVerdicts[got] {
			c.abstained++
		}
	}
	for _, x := range []struct {
		p     *pr
		label string
	}{{&c.conf, "CONFIRMED_MISMATCH"}, {&c.match, "MATCHED"}} {
		switch {
		case got == x.label && want == x.label:
			x.p.TP++
		case got == x.label:
			x.p.FP++
		case want == x.label:
			x.p.FN++
		}
	}
}

func (c *counts) finish() {
	ratio := func(a, b int) float64 {
		if b == 0 {
			return 0
		}
		return float64(a) / float64(b)
	}
	c.Accuracy = ratio(c.Correct, c.Entities)
	c.FalseDefinitiveRate = ratio(c.FalseDefinitive, c.DefinitiveVerdicts)
	c.CommittedOnAbstainRate = ratio(c.CommittedOnAbstain, c.AbstainTruth)
	c.ConfirmedPrecision, c.ConfirmedRecall = c.conf.Precision(), c.conf.Recall()
	c.MatchedPrecision, c.MatchedRecall = c.match.Precision(), c.match.Recall()
	c.AbstentionRecall = ratio(c.abstained, c.AbstainTruth)
}

type familySummary struct {
	Family  string `json:"family"`
	Cases   int    `json:"cases"`
	CasesOK int    `json:"cases_ok"`
	counts
}

type UnseenSummary struct {
	Cases                int             `json:"cases"`
	Errors               int             `json:"errors"`
	CasesOK              int             `json:"cases_ok"`
	All                  counts          `json:"all"`
	Knowable             counts          `json:"knowable"`
	Baseline             counts          `json:"baseline"`
	Families             []familySummary `json:"families"`
	CauseAbstainCases    int             `json:"cause_abstain_cases"`
	CauseAbstained       int             `json:"cause_abstained"`
	CauseNotInvestigated int             `json:"cause_not_investigated"`
	Defects              []defect        `json:"defects"`
	TotalSeconds         float64         `json:"total_seconds"`
}

// scoreUnseen scores one case. Findings on entities outside the truth set are scored as if
// labelled NON_DEFINITIVE: a verdict there is a false definitive.
func scoreUnseen(c *UnseenCase, r caseResult) UnseenCaseResult {
	out := UnseenCaseResult{caseResult: r, Family: c.Family, Knowable: c.Truth.Knowable, CaseOK: r.Error == "", Rationale: c.Truth.Rationale}
	out.Baseline = c.baseline()
	keys := make([]string, 0, len(c.Truth.Categories))
	for k := range c.Truth.Categories {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	add := func(k, want, got string) {
		bl, ok := out.Baseline[k]
		if !ok {
			bl = notEvaluated
		}
		e := UnseenEntity{Case: c.ID, Family: c.Family, Entity: k, Want: want, Got: got, Baseline: bl, Knowable: c.Truth.Knowable, OK: entityOK(want, got)}
		if !e.OK {
			out.CaseOK = false
		}
		out.Entities = append(out.Entities, e)
	}
	for _, k := range keys {
		g, ok := r.Got[k]
		if !ok || g == "" {
			g = notEvaluated
		}
		add(k, c.Truth.Categories[k], g)
	}
	extra := make([]string, 0, len(r.Unexpected))
	for k := range r.Unexpected {
		extra = append(extra, k)
	}
	sort.Strings(extra)
	for _, k := range extra {
		if isVerdict(r.Unexpected[k]) {
			add(k, nonDefinitive, r.Unexpected[k])
		}
	}
	if c.Truth.Cause == causeAbstain {
		ok := (r.CauseGot == "unknown_cause" || r.CauseGot == "timing_only") && (r.CauseClass == "UNKNOWN" || r.CauseClass == "CORRELATED")
		if r.CauseGot != "" {
			out.CauseOK = &ok
			if !ok {
				out.CaseOK = false
			}
		}
	}
	return out
}

func summarizeUnseen(rs []UnseenCaseResult, total time.Duration) UnseenSummary {
	s := UnseenSummary{Cases: len(rs), TotalSeconds: total.Seconds()}
	fam := map[string]*familySummary{}
	for _, r := range rs {
		if r.Error != "" {
			s.Errors++
		}
		if r.CaseOK {
			s.CasesOK++
		}
		f := fam[r.Family]
		if f == nil {
			f = &familySummary{Family: r.Family}
			fam[r.Family] = f
		}
		f.Cases++
		if r.CaseOK {
			f.CasesOK++
		}
		for _, e := range r.Entities {
			s.All.add(e.Want, e.Got)
			f.add(e.Want, e.Got)
			s.Baseline.add(e.Want, e.Baseline)
			if r.Knowable {
				s.Knowable.add(e.Want, e.Got)
			}
			if isVerdict(e.Got) && !e.OK {
				kind := "false_" + strings.ToLower(e.Got)
				s.Defects = append(s.Defects, defect{Case: r.ID, Entity: e.Entity, Kind: kind, Want: e.Want, Got: e.Got, Knowable: r.Knowable})
			}
		}
		if r.CauseWant == causeAbstain {
			s.CauseAbstainCases++
			switch {
			case r.CauseOK == nil:
				s.CauseNotInvestigated++
			case *r.CauseOK:
				s.CauseAbstained++
			default:
				s.Defects = append(s.Defects, defect{Case: r.ID, Entity: r.focus, Kind: "unsupported_cause", Want: causeAbstain, Got: r.CauseGot + "/" + r.CauseClass, Knowable: r.Knowable})
			}
		}
	}
	s.All.finish()
	s.Knowable.finish()
	s.Baseline.finish()
	for _, f := range fam {
		f.finish()
		s.Families = append(s.Families, *f)
	}
	sort.Slice(s.Families, func(i, j int) bool { return s.Families[i].Family < s.Families[j].Family })
	return s
}

func unseenMarkdown(s UnseenSummary, version, digest string) string {
	var b strings.Builder
	fmt.Fprintf(&b, "## sfbench unseen-failure holdout — MEASURED\n\n")
	fmt.Fprintf(&b, "Corpus %s, %s (hand-authored, locked before the first engine run).\n\n", version, digest)
	fmt.Fprintf(&b, "Cases %d, errors %d, cases fully correct %d/%d.\n\n", s.Cases, s.Errors, s.CasesOK, s.Cases)
	fmt.Fprintf(&b, "| Metric | All cases | Knowable subset | Naive key-join baseline |\n|---|---|---|---|\n")
	row := func(name string, f func(c counts) string) {
		fmt.Fprintf(&b, "| %s | %s | %s | %s |\n", name, f(s.All), f(s.Knowable), f(s.Baseline))
	}
	row("Entities / correct", func(c counts) string { return fmt.Sprintf("%d / %d (%.1f%%)", c.Entities, c.Correct, 100*c.Accuracy) })
	row("CONFIRMED_MISMATCH precision / recall", func(c counts) string { return fmt.Sprintf("%.3f / %.3f", c.ConfirmedPrecision, c.ConfirmedRecall) })
	row("MATCHED precision / recall", func(c counts) string { return fmt.Sprintf("%.3f / %.3f", c.MatchedPrecision, c.MatchedRecall) })
	row("False definitive / definitive verdicts", func(c counts) string {
		return fmt.Sprintf("%d / %d (%.1f%%)", c.FalseDefinitive, c.DefinitiveVerdicts, 100*c.FalseDefinitiveRate)
	})
	row("Committed a verdict where truth is abstain", func(c counts) string {
		return fmt.Sprintf("%d / %d (%.1f%%)", c.CommittedOnAbstain, c.AbstainTruth, 100*c.CommittedOnAbstainRate)
	})
	row("Abstention recall", func(c counts) string { return fmt.Sprintf("%.3f", c.AbstentionRecall) })
	fmt.Fprintf(&b, "\nCause on abstain-labelled focus entities: abstained %d/%d, not investigated (no stored finding) %d.\n\n", s.CauseAbstained, s.CauseAbstainCases, s.CauseNotInvestigated)
	fmt.Fprintf(&b, "### Per family\n\n| Family | Cases ok | Entities correct | False definitive | Committed on abstain truth |\n|---|---|---|---|---|\n")
	for _, f := range s.Families {
		fmt.Fprintf(&b, "| %s | %d/%d | %d/%d | %d | %d/%d |\n", f.Family, f.CasesOK, f.Cases, f.Correct, f.Entities, f.FalseDefinitive, f.CommittedOnAbstain, f.AbstainTruth)
	}
	fmt.Fprintf(&b, "\n### False definitive outcomes (found defects)\n\n")
	if len(s.Defects) == 0 {
		b.WriteString("None.\n")
	} else {
		b.WriteString("| Case | Entity | Kind | Truth | Engine | Knowable from inputs |\n|---|---|---|---|---|---|\n")
		for _, d := range s.Defects {
			fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %v |\n", d.Case, d.Entity, d.Kind, d.Want, d.Got, d.Knowable)
		}
	}
	b.WriteString("\nSynthetic, hand-authored fixtures; NON_DEFINITIVE accepts any non-verdict category. Not a universal detection guarantee.\n")
	return b.String()
}

// runUnseenSuite runs the locked unseen holdout. check validates the fixtures (sources,
// ingest, rule sets) without reconciling, so the corpus can be checked before it is locked.
// runUnseenSuite runs (or locks, or checks) the unseen holdout. label and note mark a run that
// is not the first, blind one (for example a re-run after an engine fix, when the corpus and the
// earlier results were already seen): label goes into the artifact name, both into the artifact.
func runUnseenSuite(corpus unseenCorpus, outDir string, lock, check bool, label, note string) {
	if label != "" && !regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,31}$`).MatchString(label) {
		fmt.Fprintln(os.Stderr, "-label: lower-case letters, digits and '-' only (at most 32)")
		os.Exit(2)
	}
	cases, err := LoadUnseen(corpus.Dir)
	must(err)
	for _, c := range cases {
		c.unwrapRows = corpus.StrictInputs
	}
	digest, err := unseenDigest(corpus.Dir)
	must(err)
	if lock {
		if _, err := os.Stat(corpus.Lock); err == nil {
			fmt.Fprintln(os.Stderr, corpus.Lock+" exists: a locked corpus is never re-locked; author a new version instead")
			os.Exit(2)
		}
		must(os.WriteFile(corpus.Lock, []byte(digest+"\n"), 0o644))
		fmt.Println("unseen holdout locked:", digest)
		return
	}
	runner, stop, err := lab.StartInProcess()
	must(err)
	defer stop()
	if check {
		bad := 0
		for _, c := range cases {
			got, err := checkCase(c.scenario())
			if err == nil && corpus.StrictInputs {
				err = compareAnomalies(c.IntendedInputAnomalies, got)
			}
			if err != nil {
				bad++
				fmt.Printf("%-6s %-30s INVALID %v\n", c.ID, c.Family, err)
			} else {
				fmt.Printf("%-6s %-30s valid %v\n", c.ID, c.Family, got)
			}
		}
		if bad > 0 {
			os.Exit(1)
		}
		return
	}
	b, err := os.ReadFile(corpus.Lock)
	if err != nil || strings.TrimSpace(string(b)) != digest {
		fmt.Fprintln(os.Stderr, "unseen holdout digest mismatch or missing lock: the corpus is locked (re-lock only with owner approval)")
		os.Exit(2)
	}
	start := time.Now()
	var results []UnseenCaseResult
	for _, c := range cases {
		r := scoreUnseen(c, runCase(c.scenario(), runner, nil))
		r.focus = c.Truth.Focus
		results = append(results, r)
		mark := "ok"
		if !r.CaseOK {
			mark = "MISS"
		}
		fmt.Printf("%-6s %-30s %-4s %4dms %s\n", r.ID, r.Family, mark, r.Millis, r.Error)
	}
	s := summarizeUnseen(results, time.Since(start))
	must(os.MkdirAll(outDir, 0o755))
	name := fmt.Sprintf("%s-%s", corpus.Artifact, time.Now().UTC().Format("20060102T150405Z"))
	doc := map[string]any{"status": "MEASURED", "requirement": "SF-NFR-08 (unseen failure families)", "suite": corpus.Version,
		"generated_at": time.Now().UTC().Format(time.RFC3339), "environment": benchEnvironment(), "unseen_digest": digest,
		"summary": s, "cases": results}
	if label != "" {
		name = fmt.Sprintf("%s-%s-%s", corpus.Artifact, label, time.Now().UTC().Format("20060102T150405Z"))
		doc["run_label"], doc["run_note"] = label, note
	}
	out, _ := json.MarshalIndent(doc, "", "  ")
	must(os.WriteFile(filepath.Join(outDir, name+".json"), out, 0o644))
	md := unseenMarkdown(s, corpus.Version, digest)
	if label != "" {
		head, rest, _ := strings.Cut(md, "\n\n")
		md = head + "\n\n**Run label: " + label + ".** " + note + "\n\n" + rest
	}
	must(os.WriteFile(filepath.Join(outDir, name+".md"), []byte(md), 0o644))
	fmt.Println("\n" + md)
	fmt.Println("artifact:", filepath.Join(outDir, name+".json"))
}

// compareAnomalies: the ingest anomalies must be exactly the intended ones.
func compareAnomalies(want, got []string) error {
	w := append([]string{}, want...)
	sort.Strings(w)
	if strings.Join(w, ",") != strings.Join(got, ",") {
		return fmt.Errorf("ingest anomalies %v, intended %v", got, w)
	}
	return nil
}

// applyCrosswalk adds each crosswalk revision in order (after the rule set exists, so entries
// are scoped to its entity types).
func applyCrosswalk(ctx context.Context, svc *service.Service, project string, revs []CrosswalkRevisionInput) error {
	for _, r := range revs {
		entries := append([]domain.CrosswalkEntry{}, r.Entries...)
		if _, err := svc.AddCrosswalk(ctx, project, entries, false, r.Reason); err != nil {
			return err
		}
	}
	return nil
}

// checkCase registers, approves and ingests the sources, creates and approves the rule set and
// applies the crosswalk revisions, without reconciling: input validation only, no verdicts. It
// returns the ingest anomalies seen (quarantine, gap), sorted.
func checkCase(s *Scenario) ([]string, error) {
	seen := map[string]bool{}
	anomalies := func() []string {
		var out []string
		for k := range seen {
			out = append(out, k)
		}
		sort.Strings(out)
		return out
	}
	dir, err := os.MkdirTemp("", "sfbench-check-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	must(os.WriteFile(filepath.Join(dir, "erp.jsonl"), jsonl(s.ERP), 0o644))
	must(os.WriteFile(filepath.Join(dir, "wms.jsonl"), jsonl(s.WMS), 0o644))
	st, err := storage.NewFileStore(filepath.Join(dir, "meta"))
	if err != nil {
		return nil, err
	}
	defer st.Close()
	svc := service.New(st, cas.FS{Root: filepath.Join(dir, "cas")}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir, AllowSelfApproval: true})
	svc.Jobs.Inline = true
	ctx := as("bench")
	prj, err := svc.CreateProject(ctx, service.CreateProject{Name: s.ID})
	if err != nil {
		return nil, fmt.Errorf("project: %v", service.AsError(err).Message)
	}
	for _, raw := range []map[string]any{s.ERPSpec, s.WMSSpec} {
		var spec domain.SourceSpec
		b, _ := json.Marshal(raw)
		if err := json.Unmarshal(b, &spec); err != nil {
			return nil, fmt.Errorf("source spec: %v", err)
		}
		src, err := svc.CreateSource(ctx, prj.ID, spec)
		if err != nil {
			e := service.AsError(err)
			return nil, fmt.Errorf("source %s: %s %s %v", spec.SourceID, e.Code, e.Message, e.Fields)
		}
		if _, err := svc.ApproveSource(ctx, prj.ID, src.ID); err != nil {
			return nil, fmt.Errorf("approve source: %v", service.AsError(err).Message)
		}
		res, err := svc.Ingest(ctx, prj.ID, src.ID, 0)
		if err != nil {
			return nil, fmt.Errorf("ingest %s: %v", spec.SourceID, service.AsError(err).Message)
		}
		if res.Batch.Quarantined > 0 || res.Batch.Conflicts > 0 {
			seen[anomalyQuarantine] = true
		}
		for _, g := range res.Gaps {
			if g.Kind == "quarantine" || g.Kind == "ledger_conflict" || strings.Contains(strings.ToLower(g.Reason), "quarantin") {
				seen[anomalyQuarantine] = true
			} else {
				seen[anomalyGap] = true
			}
		}
	}
	var doc service.RuleDoc
	b, _ := json.Marshal(s.Rules)
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("rules: %v", err)
	}
	rs, err := svc.CreateRuleSet(ctx, prj.ID, doc)
	if err != nil {
		e := service.AsError(err)
		return nil, fmt.Errorf("rules: %s %s %v", e.Code, e.Message, e.Fields)
	}
	if _, err := svc.ApproveRuleSet(ctx, prj.ID, rs.ID); err != nil {
		return nil, fmt.Errorf("approve rules: %v", service.AsError(err).Message)
	}
	if err := applyCrosswalk(ctx, svc, prj.ID, s.Crosswalk); err != nil {
		e := service.AsError(err)
		return nil, fmt.Errorf("crosswalk: %s %s %v", e.Code, e.Message, e.Fields)
	}
	return anomalies(), nil
}
