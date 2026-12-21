package main

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/engine"
	"github.com/stateforensics/stateforensics/internal/service"
)

// Fresh-replay measurement (SF-NFR-11): every exportable finding of every scenario is
// exported as a signed, tokenized bundle and replayed offline by a fresh engine process that
// sees nothing but the zip and the trusted public key.

// replayResult is one exported finding and its fresh replay.
type replayResult struct {
	Case             string   `json:"case"`
	Split            string   `json:"split"`
	Category         string   `json:"category"`
	Exported         bool     `json:"exported"`
	ExportError      string   `json:"export_error,omitempty"`
	Bytes            int      `json:"bytes,omitempty"`
	Valid            bool     `json:"valid"`
	Trusted          bool     `json:"trusted"`
	Reproduced       bool     `json:"finding_reproduced"`
	SameCategory     bool     `json:"same_category"`
	GraphDigestMatch bool     `json:"graph_digest_match"`
	TableDigestMatch bool     `json:"table_digest_match"`
	Certified        bool     `json:"certified"`
	ReplayError      string   `json:"replay_error,omitempty"`
	Notes            []string `json:"notes,omitempty"`
}

// replayCase exports and freshly replays every exportable finding of one scenario.
func replayCase(ctx context.Context, svc *service.Service, s *Scenario, project string, findings map[string]domain.FindingRecord) []replayResult {
	lids := make([]string, 0, len(findings))
	for lid := range findings {
		lids = append(lids, lid)
	}
	sort.Strings(lids)
	pk, err := svc.PublicKey(ctx)
	if err != nil {
		return []replayResult{{Case: s.ID, Split: s.Split, ExportError: "public key: " + err.Error()}}
	}
	fresh := engine.New() // a separate engine invocation path with no service state
	var out []replayResult
	for _, lid := range lids {
		f := findings[lid]
		if !exportable(f.Category) {
			continue
		}
		r := replayResult{Case: s.ID, Split: s.Split, Category: f.Category}
		if _, err := svc.ApproveFindingExport(ctx, project, f.ID, service.ApprovalRequest{Decision: "approve", Comment: "bench"}); err != nil {
			r.ExportError = "approve: " + service.AsError(err).Code + " " + service.AsError(err).Message
			out = append(out, r)
			continue
		}
		b, err := svc.ExportBundle(ctx, project, service.ExportRequest{FindingID: f.ID})
		if err != nil {
			r.ExportError = service.AsError(err).Code + " " + service.AsError(err).Message
			out = append(out, r)
			continue
		}
		z, _, err := svc.DownloadBundle(ctx, project, b.ID)
		if err != nil {
			r.ExportError = "download: " + err.Error()
			out = append(out, r)
			continue
		}
		r.Exported, r.Bytes = true, len(z)
		rep, err := service.ReplayBundle(context.Background(), fresh.Call, z, []string{pk})
		if err != nil {
			r.ReplayError = service.AsError(err).Code + " " + service.AsError(err).Message
		}
		r.Valid, r.Trusted, r.Reproduced, r.GraphDigestMatch = rep.Valid, rep.Trusted, rep.FindingReproduced, rep.GraphDigestMatch
		r.SameCategory = rep.ReproducedCategory == f.Category
		r.TableDigestMatch = rep.TableDigestMatch != nil && *rep.TableDigestMatch && len(rep.TablesRead) == 2
		r.Certified = err == nil && r.Valid && r.Trusted && r.Reproduced && r.SameCategory && r.GraphDigestMatch && r.TableDigestMatch
		r.Notes = rep.Notes
		out = append(out, r)
	}
	return out
}

func exportable(c string) bool {
	switch c {
	case "MATCHED", "INFRA_ERROR":
		return false
	}
	return true
}

type replaySummary struct {
	Findings    int               `json:"exportable_findings"`
	Exported    int               `json:"exported"`
	Refused     map[string]int    `json:"export_refused_by_code"`
	Certified   int               `json:"certified_replays"`
	SuccessRate float64           `json:"fresh_replay_success_rate"`
	ExportRate  float64           `json:"export_rate"`
	Target      float64           `json:"target"`
	MeetsTarget bool              `json:"meets_target"`
	ByCategory  map[string][2]int `json:"by_category"` // category -> [certified, exported]
	Failures    []replayResult    `json:"failures,omitempty"`
}

func summarizeReplay(rs []replayResult) replaySummary {
	s := replaySummary{Refused: map[string]int{}, ByCategory: map[string][2]int{}, Target: 0.95}
	for _, r := range rs {
		s.Findings++
		if !r.Exported {
			code, _, _ := strings.Cut(r.ExportError, " ")
			s.Refused[code]++
			continue
		}
		s.Exported++
		c := s.ByCategory[r.Category]
		c[1]++
		if r.Certified {
			s.Certified++
			c[0]++
		} else {
			s.Failures = append(s.Failures, r)
		}
		s.ByCategory[r.Category] = c
	}
	if s.Exported > 0 {
		s.SuccessRate = float64(s.Certified) / float64(s.Exported)
	}
	if s.Findings > 0 {
		s.ExportRate = float64(s.Exported) / float64(s.Findings)
	}
	s.MeetsTarget = s.Exported > 0 && s.SuccessRate >= s.Target
	return s
}

func replayMarkdown(s replaySummary, split string, cases int) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Fresh bundle replay (SF-NFR-11) — split %s\n\nStatus: MEASURED. %d scenarios; every exportable finding exported as a signed bundle with tokenized identifiers and Parquet tables, then replayed offline by a fresh engine from the zip and the trusted public key only.\n\n", split, cases)
	fmt.Fprintf(&b, "| Metric | Value |\n|---|---|\n| Exportable findings | %d |\n| Exported | %d (%.1f%%) |\n| Certified fresh replays | %d |\n| Fresh replay success rate | %.1f%% |\n| Target | >= %.0f%% |\n| Meets target | %v |\n\n",
		s.Findings, s.Exported, 100*s.ExportRate, s.Certified, 100*s.SuccessRate, 100*s.Target, s.MeetsTarget)
	b.WriteString("A replay is certified when the bundle is valid, signed by the trusted key, the finding is reproduced with the same signature and category, the evidence graph digest matches, and the Parquet tables read back to the JSONL bytes.\n\n| Category | Certified / exported |\n|---|---|\n")
	cats := make([]string, 0, len(s.ByCategory))
	for c := range s.ByCategory {
		cats = append(cats, c)
	}
	sort.Strings(cats)
	for _, c := range cats {
		fmt.Fprintf(&b, "| %s | %d / %d |\n", c, s.ByCategory[c][0], s.ByCategory[c][1])
	}
	if len(s.Refused) > 0 {
		b.WriteString("\nExports refused (fail-closed, not counted as replays):\n\n")
		codes := make([]string, 0, len(s.Refused))
		for c := range s.Refused {
			codes = append(codes, c)
		}
		sort.Strings(codes)
		for _, c := range codes {
			fmt.Fprintf(&b, "- %s: %d\n", c, s.Refused[c])
		}
	}
	return b.String()
}
