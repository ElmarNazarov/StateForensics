package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Fuzzy candidate suite (SF-NFR-07, SF-NFR-02). A legacy payment system has no shared key
// with the ERP (its source binding uses the crosswalk and no crosswalk entry is approved), so
// every legacy record is unmatched and gets bounded fuzzy review candidates: blocked by
// document day, scored by payer name (Jaro-Winkler) and amount (within 0.01). The generator
// labels each legacy record with its true ERP order (or none), so the candidates the engine
// proposes can be scored. Data is synthetic; the holdout split is pinned by
// benchmarks/fuzzy-holdout.lock.

// Fuzzy truth labels besides an ERP logical id.
const (
	fuzzyNone      = "none"      // no ERP counterpart: any proposal is a false positive
	fuzzyAmbiguous = "ambiguous" // two equally good ERP orders: a single clear winner is wrong
)

type FuzzyCase struct {
	ID     string           `json:"id"`
	Split  string           `json:"split"`
	Seed   uint64           `json:"seed"`
	ERP    []map[string]any `json:"erp"`
	Legacy []map[string]any `json:"legacy"`
	// Truth per legacy doc_id: ERP logical id, "none" or "ambiguous".
	Truth map[string]string `json:"truth"`
	// Kind per legacy doc_id (generator variant, for the per-variant breakdown).
	Kind map[string]string `json:"kind"`
	// Acceptable ERP logical ids of an ambiguous record.
	AmbiguousWith map[string][]string `json:"ambiguous_with,omitempty"`
	Rules         map[string]any      `json:"rules"`
}

var (
	namePrefix = []string{"Arden", "Bellmont", "Corvin", "Dalston", "Elmridge", "Fairhaven", "Glenmoor", "Harlow", "Ivybridge", "Juniper", "Kestrel", "Larkspur",
		"Marlow", "Northgate", "Oakhurst", "Pembrook", "Quarry", "Redfern", "Stanmore", "Thornbury", "Upland", "Valemont", "Westcliff", "Yarrow"}
	nameCore = []string{"Foods", "Logistics", "Systems", "Textiles", "Metals", "Pharma", "Retail", "Freight", "Paper", "Plastics", "Electric", "Dairy",
		"Timber", "Optics", "Marine", "Seeds"}
	nameForm = []string{"LLC", "Ltd", "GmbH", "Inc", "SA", "BV"}
)

func fuzzyRules() map[string]any {
	stmt := map[string]any{"op": "eq", "args": []any{map[string]any{"field": "amount", "source": "legacy"}, map[string]any{"authority": "amount"}}}
	return map[string]any{
		"name": "bench-erp-legacy-payments",
		"entityTypes": map[string]any{"payment": map[string]any{"key": []string{"order_no"},
			"sources": map[string]any{
				"erp":    map[string]any{"entityType": "order"},
				"legacy": map[string]any{"entityType": "payment_doc", "useCrosswalk": true, "fieldMap": map[string]any{"customer": "payer", "amount": "sum", "day": "doc_date"}},
			}}},
		"authorities": []any{map[string]any{"entityType": "payment", "field": "amount", "source": "erp", "version": 1}},
		"invariants": []any{map[string]any{"id": "legacy-amount-eq-erp-amount", "version": 1, "entityType": "payment", "status": "approved", "statement": stmt,
			"requires": []string{"erp", "legacy"}, "severity": "medium"}},
		"matching": map[string]any{"fuzzy": map[string]any{"enabled": true, "blockingKeys": []string{"day"},
			"features":  []any{map[string]any{"field": "customer", "kind": "jaro_winkler", "weight": 2}, map[string]any{"field": "amount", "kind": "decimal_close", "weight": 1, "param": "0.01"}},
			"threshold": 0.9, "margin": 0.05, "maxCandidates": 5, "maxBlockSize": 1000}},
	}
}

func fuzzyERPSpec() map[string]any {
	return map[string]any{"sourceId": "erp", "adapter": "jsonl-v1", "location": "erp.jsonl", "schemaVersion": "erp-orders-v1",
		"scope": map[string]any{"entityType": "order"}, "keys": map[string]any{"order": []string{"order_no"}},
		"fields": map[string]any{"order_no": map[string]any{"type": "id"}, "customer": map[string]any{"type": "string"}, "amount": map[string]any{"type": "decimal"},
			"day": map[string]any{"type": "string"}},
		"eventId": map[string]any{"field": "event_id"}, "time": map[string]any{"observedZone": "UTC", "eventTimeField": "ts"}, "completeness": "declared-complete"}
}

func fuzzyLegacySpec() map[string]any {
	return map[string]any{"sourceId": "legacy", "adapter": "jsonl-v1", "location": "legacy.jsonl", "schemaVersion": "legacy-payments-v1",
		"scope": map[string]any{"entityType": "payment_doc"}, "keys": map[string]any{"payment_doc": []string{"doc_id"}},
		"fields": map[string]any{"doc_id": map[string]any{"type": "id"}, "payer": map[string]any{"type": "string"}, "sum": map[string]any{"type": "decimal"},
			"doc_date": map[string]any{"type": "string"}},
		"eventId": map[string]any{"field": "event_id"}, "time": map[string]any{"observedZone": "UTC", "eventTimeField": "ts"}, "completeness": "declared-complete"}
}

// perturb returns a plausible spelling variant of a name as a clerk would type it.
func perturb(r *rand.Rand, name string) (string, string) {
	switch r.IntN(7) {
	case 0:
		return name, "exact"
	case 1:
		return strings.ToUpper(name), "case"
	case 2: // drop the legal form
		if i := strings.LastIndex(name, " "); i > 0 {
			return name[:i], "no_legal_form"
		}
		return name, "exact"
	case 3: // one character substituted
		b := []rune(name)
		i := 1 + r.IntN(len(b)-2)
		if b[i] != ' ' {
			b[i] = rune('a' + r.IntN(26))
		}
		return string(b), "typo"
	case 4: // two adjacent characters transposed
		b := []rune(name)
		i := 1 + r.IntN(len(b)-3)
		if b[i] != ' ' && b[i+1] != ' ' {
			b[i], b[i+1] = b[i+1], b[i]
		}
		return string(b), "transposition"
	case 5: // doubled space and trailing dot
		return strings.Replace(name, " ", "  ", 1) + ".", "punctuation"
	default: // one character dropped
		b := []rune(name)
		i := 1 + r.IntN(len(b)-2)
		if b[i] == ' ' {
			return name, "exact"
		}
		return string(append(b[:i:i], b[i+1:]...)), "deletion"
	}
}

func buildFuzzy(id, split string, seed uint64) *FuzzyCase {
	r := rand.New(rand.NewPCG(seed, seed^0x9e3779b97f4a7c15))
	c := &FuzzyCase{ID: id, Split: split, Seed: seed, Truth: map[string]string{}, Kind: map[string]string{}, AmbiguousWith: map[string][]string{}, Rules: fuzzyRules()}
	order, doc := 0, 0
	newOrder := func(day, customer string, cents int) string {
		order++
		o := fmt.Sprintf("PO-%d-%05d", seed%1000, order)
		c.ERP = append(c.ERP, map[string]any{"event_id": "erp-" + o, "order_no": o, "customer": customer, "amount": fmt.Sprintf("%d.%02d", cents/100, cents%100), "day": day, "ts": day + "T09:00:00Z"})
		return "payment:" + o
	}
	newDoc := func(day, payer string, cents int, truth, kind string) string {
		doc++
		d := fmt.Sprintf("LG-%d-%05d", seed%1000, doc)
		c.Legacy = append(c.Legacy, map[string]any{"event_id": "lg-" + d, "doc_id": d, "payer": payer, "sum": fmt.Sprintf("%d.%02d", cents/100, cents%100), "doc_date": day, "ts": day + "T10:00:00Z"})
		c.Truth[d], c.Kind[d] = truth, kind
		return d
	}
	name := func() string {
		return namePrefix[r.IntN(len(namePrefix))] + " " + nameCore[r.IntN(len(nameCore))] + " " + nameForm[r.IntN(len(nameForm))]
	}
	for d := 0; d < 4; d++ {
		day := fmt.Sprintf("2026-11-%02d", 2+d)
		used := map[string]bool{}
		fresh := func() string {
			for {
				if n := name(); !used[n] {
					used[n] = true
					return n
				}
			}
		}
		for k := 0; k < 25; k++ {
			cust, cents := fresh(), 1000+r.IntN(500000)
			lid := newOrder(day, cust, cents)
			parts := strings.SplitN(cust, " ", 3)
			// sister: the same trading name with another legal form (a different company).
			sister := func() string {
				return parts[0] + " " + parts[1] + " " + nameForm[(indexOf(nameForm, parts[2])+1+r.IntN(len(nameForm)-1))%len(nameForm)]
			}
			switch x := r.IntN(100); {
			case x < 55: // the same payment in the legacy system, typed by hand
				p, kind := perturb(r, cust)
				if r.IntN(4) == 0 {
					cents += []int{-1, 1}[r.IntN(2)] // rounding difference within the tolerance
				}
				newDoc(day, p, cents, lid, kind)
			case x < 63: // another customer, different line of business, same amount same day
				p, kind := perturb(r, cust)
				newDoc(day, p, cents, lid, "distractor_other_business_"+kind)
				other := parts[0] + " " + nameCore[(indexOf(nameCore, parts[1])+1+r.IntN(len(nameCore)-1))%len(nameCore)] + " " + parts[2]
				used[other] = true
				newOrder(day, other, cents)
			case x < 68: // a sister company (other legal form), same amount same day
				p, kind := perturb(r, cust)
				newDoc(day, p, cents, lid, "distractor_sister_company_"+kind)
				other := sister()
				used[other] = true
				newOrder(day, other, cents)
			case x < 76: // same customer, a different amount: not this order
				newDoc(day, cust, cents+500+r.IntN(20000), fuzzyNone, "hard_negative_amount")
			case x < 80: // a sister company paid the same amount; it has no ERP order
				other := sister()
				used[other] = true
				newDoc(day, other, cents, fuzzyNone, "hard_negative_sister_company")
			case x < 84: // the payment arrived net of a bank fee (outside the amount tolerance)
				p, _ := perturb(r, cust)
				newDoc(day, p, cents-50-r.IntN(200), lid, "fee_deducted")
			case x < 89: // a duplicated order: two equally good candidates
				lid2 := newOrder(day, cust, cents)
				p, _ := perturb(r, cust)
				d := newDoc(day, p, cents, fuzzyAmbiguous, "duplicate_order")
				c.AmbiguousWith[d] = []string{lid, lid2}
			default: // nothing in the legacy system
			}
		}
		for k := 0; k < 6; k++ { // legacy payments with no ERP order (other customers)
			newDoc(day, fresh(), 1000+r.IntN(500000), fuzzyNone, "negative_unrelated")
		}
	}
	return c
}

func indexOf(xs []string, x string) int {
	for i, v := range xs {
		if v == x {
			return i
		}
	}
	return 0
}

var fuzzyPlan = struct{ pub, hold int }{6, 4}

func FuzzySuite() []*FuzzyCase {
	var out []*FuzzyCase
	for i := 0; i < fuzzyPlan.pub+fuzzyPlan.hold; i++ {
		split, seed, id := "public", uint64(5100+i), fmt.Sprintf("FP-%02d", i+1)
		if i >= fuzzyPlan.pub {
			split, seed, id = "holdout", uint64(970000+i), fmt.Sprintf("FH-%02d", i-fuzzyPlan.pub+1)
		}
		out = append(out, buildFuzzy(id, split, seed))
	}
	return out
}

func fuzzyHoldoutDigest(all []*FuzzyCase) string {
	h := sha256.New()
	for _, c := range all {
		if c.Split == "holdout" {
			b, _ := json.Marshal(c)
			h.Write(b)
		}
	}
	return "sha256:" + hex.EncodeToString(h.Sum(nil))
}

// fuzzyRecord is the scored outcome of one legacy record.
type fuzzyRecord struct {
	Case       string   `json:"case"`
	DocID      string   `json:"doc_id"`
	Kind       string   `json:"kind"`
	Truth      string   `json:"truth"`
	Reason     string   `json:"reason,omitempty"`
	Candidates []string `json:"candidates,omitempty"`
	TopScore   float64  `json:"top_score,omitempty"`
	Outcome    string   `json:"outcome"` // tp | fp_wrong | fp_negative | fn | tn | ambiguous_held | ambiguous_forced
}

type matchingOut struct {
	EntityType  string `json:"entity_type"`
	ReviewQueue []struct {
		RecordRef string  `json:"record_ref"`
		LogicalID string  `json:"logical_id"`
		Score     float64 `json:"score"`
	} `json:"review_queue"`
	Unresolved [][]json.RawMessage `json:"unresolved"`
}

func runFuzzyCase(c *FuzzyCase) ([]fuzzyRecord, error) {
	dir, err := os.MkdirTemp("", "sfbench-fuzzy-")
	if err != nil {
		return nil, err
	}
	defer os.RemoveAll(dir)
	must(os.WriteFile(filepath.Join(dir, "erp.jsonl"), jsonl(c.ERP), 0o644))
	must(os.WriteFile(filepath.Join(dir, "legacy.jsonl"), jsonl(c.Legacy), 0o644))
	st, err := storage.NewFileStore(filepath.Join(dir, "meta"))
	if err != nil {
		return nil, err
	}
	defer st.Close()
	svc := service.New(st, cas.FS{Root: filepath.Join(dir, "cas")}, engine.New(), service.Config{DataDir: dir, ImportRoot: dir, AllowSelfApproval: true})
	svc.Jobs.Inline = true
	ctx := as("bench")
	prj, err := svc.CreateProject(ctx, service.CreateProject{Name: c.ID})
	if err != nil {
		return nil, err
	}
	for _, raw := range []map[string]any{fuzzyERPSpec(), fuzzyLegacySpec()} {
		var spec domain.SourceSpec
		b, _ := json.Marshal(raw)
		must(json.Unmarshal(b, &spec))
		src, err := svc.CreateSource(ctx, prj.ID, spec)
		if err != nil {
			return nil, fmt.Errorf("source: %w", err)
		}
		if _, err := svc.ApproveSource(ctx, prj.ID, src.ID); err != nil {
			return nil, fmt.Errorf("approve source: %w", err)
		}
		if _, err := svc.Ingest(ctx, prj.ID, src.ID, 0); err != nil {
			return nil, fmt.Errorf("ingest: %w", err)
		}
	}
	var doc service.RuleDoc
	b, _ := json.Marshal(c.Rules)
	must(json.Unmarshal(b, &doc))
	rs, err := svc.CreateRuleSet(ctx, prj.ID, doc)
	if err != nil {
		return nil, fmt.Errorf("rules: %w", err)
	}
	if _, err := svc.ApproveRuleSet(ctx, prj.ID, rs.ID); err != nil {
		return nil, fmt.Errorf("approve rules: %w", err)
	}
	job, err := svc.StartReconciliation(ctx, prj.ID, service.ReconcileRequest{RuleSetID: rs.ID, Cutoff: "2026-11-30T00:00:00Z"}, "")
	if err != nil || job.State != domain.JobSucceeded {
		if err == nil {
			err = fmt.Errorf("%s", job.Error)
		}
		return nil, fmt.Errorf("reconcile: %w", err)
	}
	var jr struct {
		ReconciliationID string `json:"reconciliation_id"`
	}
	_ = json.Unmarshal(job.Result, &jr)
	rec, err := svc.GetReconciliation(ctx, prj.ID, jr.ReconciliationID)
	if err != nil {
		return nil, err
	}
	var ms []matchingOut
	if err := json.Unmarshal(rec.Matching, &ms); err != nil {
		return nil, fmt.Errorf("matching: %w", err)
	}
	cands := map[string][]string{}
	top := map[string]float64{}
	reason := map[string]string{}
	docOf := func(rref string) string { _, d, _ := strings.Cut(rref, "\x1f"); return d }
	for _, m := range ms {
		for _, q := range m.ReviewQueue {
			d := docOf(q.RecordRef)
			if len(cands[d]) == 0 {
				top[d] = q.Score
			}
			cands[d] = append(cands[d], q.LogicalID)
		}
		for _, u := range m.Unresolved {
			if len(u) != 2 {
				continue
			}
			var rref string
			var a struct {
				Reason string `json:"reason"`
			}
			_ = json.Unmarshal(u[0], &rref)
			_ = json.Unmarshal(u[1], &a)
			reason[docOf(rref)] = a.Reason
		}
	}
	for d := range cands {
		if _, ok := c.Truth[d]; !ok {
			return nil, fmt.Errorf("candidate for unknown legacy record %q", d)
		}
	}
	var out []fuzzyRecord
	for _, row := range c.Legacy {
		d := row["doc_id"].(string)
		fr := fuzzyRecord{Case: c.ID, DocID: d, Kind: c.Kind[d], Truth: c.Truth[d], Reason: reason[d], Candidates: cands[d], TopScore: top[d]}
		proposed := len(fr.Candidates) > 0
		switch fr.Truth {
		case fuzzyNone:
			fr.Outcome = "tn"
			if proposed {
				fr.Outcome = "fp_negative"
			}
		case fuzzyAmbiguous:
			fr.Outcome = "ambiguous_held"
			if proposed && fr.Reason != "fuzzy_margin_insufficient" {
				fr.Outcome = "ambiguous_forced"
			} else if !proposed {
				fr.Outcome = "fn"
			}
		default:
			switch {
			case !proposed:
				fr.Outcome = "fn"
			case fr.Candidates[0] == fr.Truth:
				fr.Outcome = "tp"
			default:
				fr.Outcome = "fp_wrong"
			}
		}
		out = append(out, fr)
	}
	return out, nil
}

// wilson is the 95% Wilson score interval of k successes in n trials.
func wilson(k, n int) [2]float64 {
	if n == 0 {
		return [2]float64{0, 1}
	}
	z := 1.959964
	p := float64(k) / float64(n)
	den := 1 + z*z/float64(n)
	centre := (p + z*z/(2*float64(n))) / den
	half := z * math.Sqrt(p*(1-p)/float64(n)+z*z/(4*float64(n)*float64(n))) / den
	r := func(v float64) float64 { return math.Round(v*10000) / 10000 }
	return [2]float64{r(centre - half), r(centre + half)}
}

type FuzzySummary struct {
	Cases               int                       `json:"cases"`
	LegacyRecords       int                       `json:"legacy_records"`
	Positives           int                       `json:"positives"`
	Negatives           int                       `json:"negatives"`
	Ambiguous           int                       `json:"ambiguous"`
	Outcomes            map[string]int            `json:"outcomes"`
	Top1Precision       float64                   `json:"top1_precision"`
	Top1PrecisionCI95   [2]float64                `json:"top1_precision_ci95"`
	ClearWinnerPrec     float64                   `json:"clear_winner_precision"`
	ClearWinnerPrecCI95 [2]float64                `json:"clear_winner_precision_ci95"`
	Top1Recall          float64                   `json:"top1_recall"`
	RecallAtK           float64                   `json:"recall_at_k"`
	AmbiguousHeldRate   float64                   `json:"ambiguous_held_rate"`
	ByKind              map[string]map[string]int `json:"outcomes_by_kind"`
	TotalSeconds        float64                   `json:"total_seconds"`
}

func summarizeFuzzy(rs []fuzzyRecord, cases int, total time.Duration) FuzzySummary {
	s := FuzzySummary{Cases: cases, LegacyRecords: len(rs), Outcomes: map[string]int{}, ByKind: map[string]map[string]int{}, TotalSeconds: total.Seconds()}
	inK, cwTP, cwN := 0, 0, 0
	for _, r := range rs {
		s.Outcomes[r.Outcome]++
		k := r.Kind
		if s.ByKind[k] == nil {
			s.ByKind[k] = map[string]int{}
		}
		s.ByKind[k][r.Outcome]++
		switch r.Truth {
		case fuzzyNone:
			s.Negatives++
		case fuzzyAmbiguous:
			s.Ambiguous++
		default:
			s.Positives++
			for _, c := range r.Candidates {
				if c == r.Truth {
					inK++
				}
			}
		}
		if len(r.Candidates) > 0 && r.Reason == "fuzzy_requires_review" && r.Truth != fuzzyAmbiguous {
			cwN++
			if r.Outcome == "tp" {
				cwTP++
			}
		}
	}
	tp, fp := s.Outcomes["tp"], s.Outcomes["fp_wrong"]+s.Outcomes["fp_negative"]+s.Outcomes["ambiguous_forced"]
	if tp+fp > 0 {
		s.Top1Precision = float64(tp) / float64(tp+fp)
	}
	s.Top1PrecisionCI95 = wilson(tp, tp+fp)
	if cwN > 0 {
		s.ClearWinnerPrec = float64(cwTP) / float64(cwN)
	}
	s.ClearWinnerPrecCI95 = wilson(cwTP, cwN)
	if s.Positives > 0 {
		s.Top1Recall = float64(tp) / float64(s.Positives)
		s.RecallAtK = float64(inK) / float64(s.Positives)
	}
	if s.Ambiguous > 0 {
		s.AmbiguousHeldRate = float64(s.Outcomes["ambiguous_held"]) / float64(s.Ambiguous)
	}
	return s
}

func fuzzyMarkdown(s FuzzySummary, split string) string {
	gate := func(ok bool) string {
		if ok {
			return "MEASURED_MET"
		}
		return "MEASURED_MISSED"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "## sfbench fuzzy (%s) — MEASURED\n\n", split)
	fmt.Fprintf(&b, "%d cases, %d legacy records (%d with a true ERP order, %d without, %d ambiguous duplicates).\n\n", s.Cases, s.LegacyRecords, s.Positives, s.Negatives, s.Ambiguous)
	fmt.Fprintf(&b, "| Metric | Value | 95%% CI (Wilson) | Target |\n|---|---|---|---|\n")
	fmt.Fprintf(&b, "| Top-1 candidate precision (proposals incl. on negatives) | %.4f | %.4f – %.4f | ≥ 0.95 (%s) |\n", s.Top1Precision, s.Top1PrecisionCI95[0], s.Top1PrecisionCI95[1], gate(s.Top1Precision >= 0.95))
	fmt.Fprintf(&b, "| Clear-winner precision (margin met) | %.4f | %.4f – %.4f | |\n", s.ClearWinnerPrec, s.ClearWinnerPrecCI95[0], s.ClearWinnerPrecCI95[1])
	fmt.Fprintf(&b, "| Top-1 recall on true pairs | %.4f | | |\n", s.Top1Recall)
	fmt.Fprintf(&b, "| Recall within the kept candidates (k ≤ 5) | %.4f | | |\n", s.RecallAtK)
	fmt.Fprintf(&b, "| Ambiguous duplicates held for review (no clear winner) | %.4f | | all |\n\n", s.AmbiguousHeldRate)
	fmt.Fprintf(&b, "Outcomes: tp %d, fp_wrong %d, fp_negative %d, fn %d, tn %d, ambiguous_held %d, ambiguous_forced %d.\n\n", s.Outcomes["tp"], s.Outcomes["fp_wrong"], s.Outcomes["fp_negative"], s.Outcomes["fn"], s.Outcomes["tn"], s.Outcomes["ambiguous_held"], s.Outcomes["ambiguous_forced"])
	kinds := make([]string, 0, len(s.ByKind))
	for k := range s.ByKind {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	b.WriteString("| Variant | Outcomes |\n|---|---|\n")
	for _, k := range kinds {
		var parts []string
		for o, n := range s.ByKind[k] {
			parts = append(parts, fmt.Sprintf("%s %d", o, n))
		}
		sort.Strings(parts)
		fmt.Fprintf(&b, "| %s | %s |\n", k, strings.Join(parts, ", "))
	}
	b.WriteString("\nFuzzy candidates are review proposals only, never decisive. Labels come from the generator (synthetic ground truth), not from a human review of real data.\n")
	return b.String()
}

// runFuzzySuite runs the fuzzy suite and writes the measured artifact.
// threshold > 0 overrides the suite policy's fuzzy threshold (sensitivity runs; recorded in
// the artifact).
func runFuzzySuite(split, outDir string, lock bool, threshold float64) {
	all := FuzzySuite()
	if lock {
		must(os.WriteFile("benchmarks/fuzzy-holdout.lock", []byte(fuzzyHoldoutDigest(all)+"\n"), 0o644))
		fmt.Println("fuzzy holdout locked:", fuzzyHoldoutDigest(all))
		return
	}
	if b, err := os.ReadFile("benchmarks/fuzzy-holdout.lock"); err == nil && strings.TrimSpace(string(b)) != fuzzyHoldoutDigest(all) {
		fmt.Fprintln(os.Stderr, "fuzzy holdout digest mismatch: generator changed; the holdout is locked (re-lock only with owner approval)")
		os.Exit(2)
	}
	policy := fuzzyRules()["matching"].(map[string]any)
	if threshold > 0 {
		for _, c := range all {
			c.Rules["matching"].(map[string]any)["fuzzy"].(map[string]any)["threshold"] = threshold
		}
		policy = all[0].Rules["matching"].(map[string]any)
	}
	start := time.Now()
	var records []fuzzyRecord
	n := 0
	for _, c := range all {
		if split != "all" && c.Split != split {
			continue
		}
		t0 := time.Now()
		rs, err := runFuzzyCase(c)
		must(err)
		n++
		records = append(records, rs...)
		s := summarizeFuzzy(rs, 1, 0)
		fmt.Printf("%-6s %-8s records %3d  tp %3d fp %2d fn %2d tn %2d  %4dms\n", c.ID, c.Split, len(rs), s.Outcomes["tp"], s.Outcomes["fp_wrong"]+s.Outcomes["fp_negative"]+s.Outcomes["ambiguous_forced"], s.Outcomes["fn"], s.Outcomes["tn"], time.Since(t0).Milliseconds())
	}
	sum := summarizeFuzzy(records, n, time.Since(start))
	must(os.MkdirAll(outDir, 0o755))
	name := fmt.Sprintf("sfbench-fuzzy-%s-%s", split, time.Now().UTC().Format("20060102T150405Z"))
	if threshold > 0 {
		name = fmt.Sprintf("sfbench-fuzzy-%s-t%.2f-%s", split, threshold, time.Now().UTC().Format("20060102T150405Z"))
	}
	// Every record outside tp/tn/ambiguous_held is kept for inspection; the rest are counted.
	var misses []fuzzyRecord
	for _, r := range records {
		if r.Outcome != "tp" && r.Outcome != "tn" && r.Outcome != "ambiguous_held" {
			misses = append(misses, r)
		}
	}
	b, _ := json.MarshalIndent(map[string]any{"status": "MEASURED", "generated_at": time.Now().UTC().Format(time.RFC3339), "suite": "fuzzy", "split": split,
		"requirement": "SF-NFR-07 (fuzzy precision on locked labelled candidates)", "environment": benchEnvironment(),
		"holdout_digest": fuzzyHoldoutDigest(all), "policy": policy, "summary": sum, "misses": misses}, "", "  ")
	must(os.WriteFile(filepath.Join(outDir, name+".json"), append(b, '\n'), 0o644))
	md := fuzzyMarkdown(sum, split)
	if threshold > 0 {
		md = strings.Replace(md, "— MEASURED", fmt.Sprintf("— MEASURED (threshold override %.2f, sensitivity run)", threshold), 1)
	}
	must(os.WriteFile(filepath.Join(outDir, name+".md"), []byte(md), 0o644))
	fmt.Println("\n" + md)
	fmt.Println("artifact:", filepath.Join(outDir, name+".json"))
}
