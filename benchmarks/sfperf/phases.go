package main

import (
	"fmt"
	"strings"
	"time"
)

// phaseMark is the start of a named phase of a run.
type phaseMark struct {
	name  string
	start time.Time
}

// phasePeak is the peak resident memory over one phase, in bytes.
type phasePeak struct {
	Phase    string  `json:"phase"`
	Seconds  float64 `json:"seconds"`
	Service  int64   `json:"service_bytes"`
	Engine   int64   `json:"engine_bytes"`
	Combined int64   `json:"combined_bytes"`
}

// peaksByPhase splits the sampled memory at the phase marks (each phase ends where the next
// begins, the last at end).
func peaksByPhase(m *memSampler, marks []phaseMark, end time.Time) []phasePeak {
	out := make([]phasePeak, 0, len(marks))
	for i, mk := range marks {
		to := end
		if i+1 < len(marks) {
			to = marks[i+1].start
		}
		s, c, both := m.peakBetween(mk.start, to)
		out = append(out, phasePeak{Phase: mk.name, Seconds: to.Sub(mk.start).Seconds(), Service: s, Engine: c, Combined: both})
	}
	return out
}

func phaseTable(ps []phasePeak) string {
	if len(ps) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("| Phase | Duration | Peak RSS service | Peak RSS engine | Peak RSS together |\n|---|---|---|---|---|\n")
	for _, p := range ps {
		fmt.Fprintf(&b, "| %s | %.1f s | %.0f MiB | %.0f MiB | %.0f MiB |\n", p.Phase, p.Seconds, float64(p.Service)/(1<<20), float64(p.Engine)/(1<<20), float64(p.Combined)/(1<<20))
	}
	b.WriteString("\n")
	return b.String()
}
