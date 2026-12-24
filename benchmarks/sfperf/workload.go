package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/cas"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/service"
)

// The workload is the reference ERP ↔ warehouse reconciliation of the benchmark suite:
// order lines keyed by (order_no, line) on one side and reservations keyed by
// (external_order_id, line_no) on the other, one approved equality invariant on quantity.

const baseDay = "2026-12-19"

func orderOf(i int) (string, int) { return fmt.Sprintf("SO%07d", i/4), i%4 + 1 }

func lidOf(i int) string {
	o, l := orderOf(i)
	return fmt.Sprintf("order_line:%s|%d", o, l)
}

func qtyOf(i int) int { return 1 + (i*7919)%97 }

func tsOf(i int) string {
	return fmt.Sprintf("%sT%02d:%02d:%02dZ", baseDay, 6+(i/3600)%4, (i/60)%60, i%60)
}

func erpRow(i int, ts string) map[string]any {
	o, l := orderOf(i)
	return map[string]any{"event_id": fmt.Sprintf("erp-%d", i), "order_no": o, "line": fmt.Sprint(l), "qty": fmt.Sprint(qtyOf(i)), "status": "APPROVED", "ts": ts}
}

// wmsRow is the warehouse reservation for line i; mismatch makes its quantity differ.
func wmsRow(i int, ts string, mismatch bool) map[string]any {
	o, l := orderOf(i)
	q := qtyOf(i)
	if mismatch {
		q += 3
	}
	return map[string]any{"event_id": fmt.Sprintf("wms-%d", i), "external_order_id": o, "line_no": fmt.Sprint(l), "reserved_qty": fmt.Sprint(q), "status": "RESERVED",
		"causation_id": fmt.Sprintf("erp-%d", i), "ts": ts}
}

func erpSpec(adapter, location, completeness string) map[string]any {
	return map[string]any{"sourceId": "erp", "adapter": adapter, "location": location, "schemaVersion": "erp-v1",
		"scope": map[string]any{"entityType": "order_line"}, "keys": map[string]any{"order_line": []string{"order_no", "line"}},
		"fields": map[string]any{"order_no": map[string]any{"type": "id"}, "line": map[string]any{"type": "id"}, "qty": map[string]any{"type": "integer"},
			"status": map[string]any{"type": "string"}},
		"eventId": map[string]any{"field": "event_id"}, "time": map[string]any{"observedZone": "UTC", "eventTimeField": "ts"}, "completeness": completeness}
}

func wmsSpec(adapter, location, completeness string) map[string]any {
	return map[string]any{"sourceId": "warehouse", "adapter": adapter, "location": location, "schemaVersion": "wms-v1",
		"scope": map[string]any{"entityType": "reservation"}, "keys": map[string]any{"reservation": []string{"external_order_id", "line_no"}},
		"fields": map[string]any{"external_order_id": map[string]any{"type": "id"}, "line_no": map[string]any{"type": "id"}, "reserved_qty": map[string]any{"type": "integer"},
			"status": map[string]any{"type": "string"}},
		"eventId": map[string]any{"field": "event_id", "causationField": "causation_id"}, "time": map[string]any{"observedZone": "UTC", "eventTimeField": "ts"},
		"completeness": completeness}
}

func ruleDoc(lagSeconds int) map[string]any {
	stmt := map[string]any{"op": "eq", "args": []any{map[string]any{"field": "reserved", "source": "warehouse"}, map[string]any{"authority": "quantity"}}}
	return map[string]any{
		"name": "perf-erp-warehouse",
		"entityTypes": map[string]any{"order_line": map[string]any{"key": []string{"order_no", "line"},
			"sources": map[string]any{
				"erp":       map[string]any{"entityType": "order_line", "fieldMap": map[string]any{"quantity": "qty"}},
				"warehouse": map[string]any{"entityType": "reservation", "fieldMap": map[string]any{"order_no": "external_order_id", "line": "line_no", "reserved": "reserved_qty"}},
			}}},
		"authorities": []any{map[string]any{"entityType": "order_line", "field": "quantity", "source": "erp", "version": 1,
			"lifecycle": map[string]any{"field": "status", "in": []string{"APPROVED"}}}},
		"invariants": []any{map[string]any{"id": "warehouse-reserved-eq-erp-qty", "version": 1, "entityType": "order_line", "status": "approved", "statement": stmt,
			"lagSeconds": lagSeconds, "requires": []string{"erp", "warehouse"}, "severity": "high"}},
	}
}

// writeJSONL writes rows produced by gen(i) for i in [from, to) to path (append when add).
func writeJSONL(path string, from, to int, add bool, gen func(i int) any) error {
	flag := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if add {
		flag = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	f, err := os.OpenFile(path, flag, 0o644)
	if err != nil {
		return err
	}
	w := bufio.NewWriterSize(f, 1<<20)
	enc := json.NewEncoder(w)
	for i := from; i < to; i++ {
		if err := enc.Encode(gen(i)); err != nil {
			f.Close()
			return err
		}
	}
	if err := w.Flush(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// setup creates a project with the two sources (approved) and the approved rule set.
func (b *bench) setup(ctx context.Context, name string, specs []map[string]any, rules map[string]any) (project string, srcIDs []string, ruleSet string, err error) {
	prj, err := b.svc.CreateProject(ctx, service.CreateProject{Name: name})
	if err != nil {
		return "", nil, "", err
	}
	for _, raw := range specs {
		var spec domain.SourceSpec
		bs, _ := json.Marshal(raw)
		if err := json.Unmarshal(bs, &spec); err != nil {
			return "", nil, "", err
		}
		src, err := b.svc.CreateSource(ctx, prj.ID, spec)
		if err != nil {
			return "", nil, "", fmt.Errorf("source: %w", err)
		}
		if _, err := b.svc.ApproveSource(ctx, prj.ID, src.ID); err != nil {
			return "", nil, "", fmt.Errorf("approve source: %w", err)
		}
		srcIDs = append(srcIDs, src.ID)
	}
	var doc service.RuleDoc
	bs, _ := json.Marshal(rules)
	if err := json.Unmarshal(bs, &doc); err != nil {
		return "", nil, "", err
	}
	rs, err := b.svc.CreateRuleSet(ctx, prj.ID, doc)
	if err != nil {
		return "", nil, "", fmt.Errorf("rules: %w", err)
	}
	if _, err := b.svc.ApproveRuleSet(ctx, prj.ID, rs.ID); err != nil {
		return "", nil, "", fmt.Errorf("approve rules: %w", err)
	}
	return prj.ID, srcIDs, rs.ID, nil
}

// reconcile runs one reconciliation and returns its id.
func (b *bench) reconcile(ctx context.Context, project, ruleSet, cutoff string) (string, error) {
	id, _, err := b.reconcilePhases(ctx, project, ruleSet, cutoff)
	return id, err
}

// reconcilePhases also returns the job's phase durations in seconds, from its state events:
// align (ledger streamed to the engine input), engine (sf-engine pipeline: identity, match,
// projection, compare), store (findings and candidates persisted).
func (b *bench) reconcilePhases(ctx context.Context, project, ruleSet, cutoff string) (string, map[string]float64, error) {
	id, bounds, err := b.reconcileBounds(ctx, project, ruleSet, cutoff)
	if err != nil {
		return "", nil, err
	}
	phases := map[string]float64{}
	if len(bounds) == 5 {
		for i, name := range []string{"setup", "align", "engine", "store"} {
			phases[name] = bounds[i+1].Sub(bounds[i]).Seconds()
		}
	}
	return id, phases, nil
}

// reconcileBounds runs one reconciliation and returns the boundaries of its phases: start,
// ALIGNING, MATCHING, RECONCILING and end (empty when the job did not report every state).
func (b *bench) reconcileBounds(ctx context.Context, project, ruleSet, cutoff string) (string, []time.Time, error) {
	start := time.Now()
	job, err := b.svc.StartReconciliation(ctx, project, service.ReconcileRequest{RuleSetID: ruleSet, Cutoff: cutoff}, "")
	end := time.Now()
	if err != nil {
		return "", nil, err
	}
	at := map[string]time.Time{}
	for _, e := range job.Events {
		if e.Type == "state" {
			at[strings.Fields(e.Message)[0]] = e.Time
		}
	}
	var bounds []time.Time
	if a, m, r := at["ALIGNING"], at["MATCHING"], at["RECONCILING"]; !a.IsZero() && !m.IsZero() && !r.IsZero() {
		bounds = []time.Time{start, a, m, r, end}
	}
	id, err := b.finishReconcile(job)
	return id, bounds, err
}

func (b *bench) finishReconcile(job domain.Job) (string, error) {
	if job.State != domain.JobSucceeded {
		return "", fmt.Errorf("reconcile job %s: %s", job.State, job.Error)
	}
	var jr struct {
		ReconciliationID string `json:"reconciliation_id"`
	}
	_ = json.Unmarshal(job.Result, &jr)
	return jr.ReconciliationID, nil
}

// categories reads the complete findings artifact of a reconciliation (MATCHED included)
// and returns the category per logical id (most severe first, as in sfbench).
func (b *bench) categories(ctx context.Context, project, recID string) (map[string]string, error) {
	rec, err := b.svc.GetReconciliation(ctx, project, recID)
	if err != nil {
		return nil, err
	}
	// Streamed from the CAS: the artifact holds every evaluated entity of the run.
	rc, err := cas.FS{Root: filepath.Join(b.dir, "cas")}.Open(ctx, "sanitized", rec.Parameters["findings_artifact"])
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	out := map[string]string{}
	sc := bufio.NewScanner(rc)
	sc.Buffer(make([]byte, 0, 1<<20), 64<<20)
	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var f struct {
			LogicalID string `json:"logical_id"`
			Category  string `json:"category"`
		}
		if err := json.Unmarshal(line, &f); err != nil {
			return nil, err
		}
		if cur, ok := out[f.LogicalID]; !ok || cur == "MATCHED" {
			out[f.LogicalID] = f.Category
		}
	}
	return out, sc.Err()
}

func fileSize(p string) int64 {
	fi, err := os.Stat(p)
	if err != nil {
		return 0
	}
	return fi.Size()
}
