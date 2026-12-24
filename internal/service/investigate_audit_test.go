package service_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/stateforensics/stateforensics/internal/domain"

	"github.com/stateforensics/stateforensics/internal/service"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// listFailingStore fails List for one kind.
type listFailingStore struct {
	storage.Store
	kind string
}

func (f *listFailingStore) List(ctx context.Context, kind, project string, q storage.ListQuery, out any) (string, error) {
	if kind == f.kind {
		return "", errors.New("storage unavailable")
	}
	return f.Store.List(ctx, kind, project, q, out)
}

// SF-FR-24 / SF-T-23: a failed lookup of the open gaps or of the sibling findings is an error
// of the investigation, never an empty list that makes the impact scope look complete.
func TestInvestigateFailsWhenGapOrSiblingLookupFails(t *testing.T) {
	w := setup(t, s1ERP, `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}`+"\n")
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	w.reconcile(t, "2026-12-19T10:30:00Z")
	fs := s1Mismatch(t, w)
	orig := w.svc.Store
	for _, kind := range []string{storage.KGap, storage.KFindingOccurrence} {
		w.svc.Store = &listFailingStore{Store: orig, kind: kind}
		_, err := w.svc.Investigate(w.alice, w.project, fs[0].ID, service.InvestigateRequest{})
		w.svc.Store = orig
		if err == nil || !strings.Contains(err.Error(), "storage unavailable") {
			t.Fatalf("%s lookup failure must fail the investigation, got %v", kind, err)
		}
	}
	m(w.svc.Investigate(w.alice, w.project, fs[0].ID, service.InvestigateRequest{}))
}

// s1Mismatch returns the S1 confirmed mismatch of order line 10482|1.
func s1Mismatch(t *testing.T, w *world) []domain.FindingRecord {
	t.Helper()
	fs, _ := must2(w.svc.ListFindings(w.alice, w.project, service.FindingFilter{Category: "CONFIRMED_MISMATCH"}))
	for _, f := range fs {
		if f.LogicalID == "order_line:10482|1" {
			return []domain.FindingRecord{f}
		}
	}
	t.Fatalf("no confirmed mismatch for order_line:10482|1 among %d findings", len(fs))
	return nil
}

// rejectingAI returns one usable proposal and one the provider-side layer already rejected.
type rejectingAI struct{}

func (rejectingAI) Name() string           { return "rejecting" }
func (rejectingAI) Supports(p string) bool { return p == "local" }
func (rejectingAI) Propose(ctx context.Context, req service.AIRequest) ([]json.RawMessage, error) {
	h, _, err := rejectingAI{}.ProposeWithRejections(ctx, req)
	return h, err
}
func (rejectingAI) ProposeWithRejections(context.Context, service.AIRequest) ([]json.RawMessage, []json.RawMessage, error) {
	return []json.RawMessage{json.RawMessage(`{"id":"ai-1","kind":"ai","statement":"s","evidence_class":"CORRELATED","supporting_refs":["ev:nope:X"],"origin":"ai"}`)},
		[]json.RawMessage{json.RawMessage(`{"id":"ai-2","reason":"over the hypothesis limit"}`)}, nil
}

// SF-FR-21 / SF-FR-22: proposals the AI layer rejected before the engine saw them are kept
// with the investigation next to the engine's own rejections (audit trail), not dropped.
func TestInvestigationKeepsAIRejectionsFromEveryLayer(t *testing.T) {
	w := setup(t, s1ERP, `{"event_id":"W-1","external_order_id":"10482","line_no":"1","reserved_qty":"8","ts":"2026-12-19T10:00:05Z"}`+"\n")
	w.ingest(t, w.erp)
	w.ingest(t, w.wms)
	w.reconcile(t, "2026-12-19T10:30:00Z")
	fs := s1Mismatch(t, w)
	w.svc.AI = rejectingAI{}
	m(w.svc.SetAI(w.alice, w.project, true, "local"))
	inv := m(w.svc.Investigate(w.alice, w.project, fs[0].ID, service.InvestigateRequest{UseAI: true}))
	var rej [][]string
	if err := json.Unmarshal(inv.RejectedAI, &rej); err != nil {
		t.Fatalf("rejected_ai: %v: %s", err, inv.RejectedAI)
	}
	got := map[string]string{}
	for _, r := range rej {
		if len(r) != 2 {
			t.Fatalf("rejection entry %v", r)
		}
		got[r[0]] = r[1]
	}
	if !strings.Contains(got["ai-1"], "unknown evidence reference") {
		t.Fatalf("engine rejection missing: %s", inv.RejectedAI)
	}
	if got["ai-2"] != "over the hypothesis limit" {
		t.Fatalf("AI-layer rejection missing: %s", inv.RejectedAI)
	}
}
