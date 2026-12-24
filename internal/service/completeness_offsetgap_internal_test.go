package service

import (
	"testing"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
)

// SF-FR-09 / SF-FR-16: a source gapped only by offset gaps tells the engine where the gaps
// are and how complete the source is apart from them, so an entity whose last change
// follows every gap keeps a decisive result while the others are SOURCE_GAP.
func TestOffsetGapsArePassedWithTheCompletenessBeyondThem(t *testing.T) {
	s := &Service{}
	k := time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC)
	c := k.Add(-time.Hour)
	src := domain.Source{ID: "src_1", Spec: domain.SourceSpec{SourceID: "core"}, CreatedAt: k.Add(-48 * time.Hour)}
	hist := []domain.CompletenessState{{ID: "cs1", RecordedAt: k.Add(-time.Minute), Completeness: "offset-watermark", Watermark: "2026-12-20T11:58:00Z"}}
	offGap := domain.Gap{ID: "g1", Partition: "core:0", From: "4", To: "5", Reason: "offset discontinuity (retention, compaction or lost records)", DetectedAt: k.Add(-time.Minute)}
	m := s.sourceCompleteness(src, hist, []domain.Gap{offGap}, c, k)
	if m["status"] != "gap" {
		t.Fatalf("status %v", m["status"])
	}
	gaps, _ := m["offset_gaps"].([]map[string]string)
	if len(gaps) != 1 || gaps[0]["partition"] != "core:0" || gaps[0]["from"] != "4" || gaps[0]["to"] != "5" {
		t.Fatalf("offset_gaps %#v", m["offset_gaps"])
	}
	beyond, _ := m["beyond_gaps"].(map[string]any)
	if beyond["status"] != "watermark" || beyond["watermark"] != "2026-12-20T11:58:00Z" {
		t.Fatalf("beyond_gaps %#v", m["beyond_gaps"])
	}
	// Any other kind of whole-source gap (an unreadable page) keeps the whole source gapped.
	page := domain.Gap{ID: "g2", Partition: "set:orders", From: "https://example.invalid/p2", Reason: "page failed", DetectedAt: k.Add(-time.Minute)}
	m = s.sourceCompleteness(src, hist, []domain.Gap{offGap, page}, c, k)
	if m["status"] != "gap" || m["beyond_gaps"] != nil || m["offset_gaps"] != nil {
		t.Fatalf("mixed gaps: %#v", m)
	}
}
