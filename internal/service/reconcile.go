package service

import (
	"bufio"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// listAll pages through a kind (the store caps a page at 1000).
func listAll(ctx context.Context, st storage.Store, kind, project string, where map[string]any, out any) error {
	rv := reflect.ValueOf(out).Elem()
	rv.SetLen(0)
	after := ""
	for {
		page := reflect.New(rv.Type())
		next, err := st.List(ctx, kind, project, storage.ListQuery{Where: where, After: after, Limit: 1000}, page.Interface())
		if err != nil {
			return err
		}
		rv.Set(reflect.AppendSlice(rv, page.Elem()))
		if next == "" {
			return nil
		}
		after = next
	}
}

type ReconcileRequest struct {
	RuleSetID string `json:"ruleset_id"`
	// Cutoff is the explicit evaluation instant (RFC 3339); default: now.
	Cutoff     string            `json:"cutoff,omitempty"`
	ScheduleID string            `json:"schedule_id,omitempty"`
	Parameters map[string]string `json:"parameters,omitempty"`
}

type finding struct {
	FindingID   string          `json:"finding_id"`
	Signature   string          `json:"signature"`
	Category    string          `json:"category"`
	Status      string          `json:"status"`
	LogicalID   string          `json:"logical_id"`
	EntityType  string          `json:"entity_type"`
	RuleID      string          `json:"rule_id"`
	RuleVersion int             `json:"rule_version"`
	Severity    string          `json:"severity"`
	Revision    int             `json:"revision"`
	Supersedes  *string         `json:"supersedes"`
	Cutoff      string          `json:"cutoff"`
	Evidence    json.RawMessage `json:"evidence"`
}

type pipelineOut struct {
	Matching []struct {
		EntityType  string          `json:"entity_type"`
		Stats       json.RawMessage `json:"stats"`
		Conflicts   json.RawMessage `json:"conflicts"`
		ReviewQueue []struct {
			RecordRef  string             `json:"record_ref"`
			LogicalID  string             `json:"logical_id"`
			Score      float64            `json:"score"`
			Components map[string]float64 `json:"components"`
		} `json:"review_queue"`
		Unresolved [][2]json.RawMessage `json:"unresolved"`
		Digest     string               `json:"digest"`
	} `json:"matching"`
	Reconcile struct {
		Findings       []json.RawMessage `json:"findings"`
		Superseded     []string          `json:"superseded"`
		Summary        json.RawMessage   `json:"summary"`
		Digest         string            `json:"digest"`
		LineageDigest  string            `json:"lineage_digest"`
		PreviousDigest string            `json:"previous_digest"`
	} `json:"reconcile"`
	Parents     map[string]string `json:"parents"`
	EntityCount int               `json:"entity_count"`
	EventCount  int               `json:"event_count"`
	Views       json.RawMessage   `json:"views"`
	Digest      string            `json:"digest"`
}

// completenessFor maps source state and open gaps to the engine's completeness model. Absence
// is never inferred from a source that is not complete (§8.3). A cutoff before the time up to
// which retention purged superseded history of the source cannot be evaluated from the ledger:
// the source is reported as having a gap for it.
func (s *Service) completenessFor(ctx context.Context, project string, names []string, cutoff string) (map[string]any, []string, error) {
	var all []domain.Source
	if err := listAll(ctx, s.Store, storage.KSource, project, nil, &all); err != nil {
		return nil, nil, err
	}
	var gaps []domain.Gap
	if err := listAll(ctx, s.Store, storage.KGap, project, map[string]any{"resolved": false}, &gaps); err != nil {
		return nil, nil, err
	}
	open := map[string]int{}
	for _, g := range gaps {
		open[g.SourceID]++
	}
	out := map[string]any{}
	var missing []string
	for _, n := range names {
		var src *domain.Source
		for i := range all {
			if all[i].Spec.SourceID == n {
				src = &all[i]
			}
		}
		if src == nil || src.Revoked {
			out[n] = map[string]any{"status": "unavailable", "note": "source not onboarded"}
			missing = append(missing, n)
			continue
		}
		c := map[string]any{"clock_uncertainty_ms": src.Spec.Time.ClockUncertaintyMs}
		switch {
		case src.State == domain.SrcFailed:
			c["status"], c["note"] = "unknown", "last read or validation failed"
		case open[src.ID] > 0:
			c["status"], c["note"] = "gap", fmt.Sprintf("%d unresolved gap(s)", open[src.ID])
		case laterTime(src.HistoryPurgedUntil, cutoff):
			c["status"], c["note"] = "gap", "retention purged superseded history up to "+src.HistoryPurgedUntil+"; the cutoff predates it"
		case src.Completeness == "declared-complete" || src.Completeness == "snapshot-boundary":
			c["status"] = "complete"
		case src.Completeness == "offset-watermark" || src.Completeness == "watermark":
			c["status"], c["watermark"] = "watermark", src.Watermark
		case src.Completeness == "partial":
			c["status"] = "partial"
		case src.Completeness == "heuristic":
			c["status"], c["watermark"] = "heuristic", src.Watermark
		default:
			c["status"] = "unknown"
		}
		if src.Spec.Completeness != "" && c["status"] == "complete" && src.Spec.Completeness != "declared-complete" {
			c["status"] = "unknown"
		}
		// A complete snapshot shows the source as of the time it was taken, not as of the
		// cutoff: it is comparable only up to min(cutoff, snapshot time). A snapshot taken
		// before the cutoff bounds the comparable cutoff like a watermark; one taken at or
		// after the cutoff covers it.
		if c["status"] == "complete" {
			if at := s.snapshotTime(ctx, project, src.ID); at != "" && laterTime(cutoff, at) {
				c["status"], c["watermark"] = "watermark", at
				c["note"] = "complete snapshot taken at " + at + "; comparable up to min(cutoff, snapshot time)"
			}
		}
		out[n] = c
	}
	return out, missing, nil
}

// snapshotTime is when the source's latest complete snapshot was taken (RFC 3339): the start
// of the ingest run that read it in full, which precedes the read itself. Empty when the
// source has no recorded complete snapshot.
func (s *Service) snapshotTime(ctx context.Context, project, sourceID string) string {
	var sm snapshotMembers
	if s.Store.Get(ctx, storage.KSnapshotMembers, project, sourceID, &sm) != nil || sm.BatchID == "" {
		return ""
	}
	var b domain.IngestBatch
	if s.Store.Get(ctx, storage.KBatch, project, sm.BatchID, &b) != nil || b.CreatedAt.IsZero() {
		return ""
	}
	return b.CreatedAt.UTC().Format(time.RFC3339Nano)
}

func sourcesOf(doc RuleDoc) ([]string, error) {
	var ets map[string]struct {
		Sources map[string]json.RawMessage `json:"sources"`
	}
	if err := json.Unmarshal(doc.EntityTypes, &ets); err != nil {
		return nil, err
	}
	set := map[string]bool{}
	for _, et := range ets {
		for s := range et.Sources {
			set[s] = true
		}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out, nil
}

// eachEvent streams the ledger for the given sources in sequence order.
func (s *Service) eachEvent(ctx context.Context, project string, srcs []string, fn func(domain.LedgerEvent) error) error {
	var after int64
	for {
		evs, err := s.Store.ListEvents(ctx, project, storage.EventFilter{Sources: srcs, AfterSeq: after, Limit: 10000})
		if err != nil {
			return err
		}
		for _, e := range evs {
			if err := fn(e); err != nil {
				return err
			}
			after = e.Seq
		}
		if len(evs) < 10000 {
			return nil
		}
	}
}

// snapshotAbsentKey is a record missing from its source's latest complete snapshot. The
// engine treats it as absent at cutoffs from AsOf (when that snapshot was taken) on, and as
// unknown at earlier cutoffs: it was deleted at some time before AsOf.
type snapshotAbsentKey struct {
	Source     string `json:"source"`
	EntityType string `json:"entity_type"`
	Key        string `json:"key"`
	AsOf       string `json:"as_of"`
}

// snapshotAbsent returns the entity keys that are absent from each source's latest complete
// snapshot: keys not in that snapshot whose events all come from that batch or earlier ones.
// Keys first seen in a later (partial) batch are kept.
func (s *Service) snapshotAbsent(ctx context.Context, project string, srcs []string) ([]snapshotAbsentKey, error) {
	type member struct {
		keys map[string]bool
		rev  int
		asOf string
		revs map[string]int // batch id → revision
	}
	members := map[string]*member{}
	for _, name := range srcs {
		src, err := s.sourceByName(ctx, project, name)
		if err != nil {
			continue
		}
		var sm snapshotMembers
		if s.Store.Get(ctx, storage.KSnapshotMembers, project, src.ID, &sm) != nil {
			continue
		}
		var batches []domain.IngestBatch
		if err := listAll(ctx, s.Store, storage.KBatch, project, map[string]any{"source_id": src.ID}, &batches); err != nil {
			return nil, err
		}
		m := &member{keys: make(map[string]bool, len(sm.Keys)), rev: sm.BatchRevision, revs: map[string]int{}}
		for _, k := range sm.Keys {
			m.keys[k] = true
		}
		for _, b := range batches {
			m.revs[b.ID] = b.Revision
			if b.ID == sm.BatchID {
				m.asOf = b.CreatedAt.UTC().Format(time.RFC3339Nano)
			}
		}
		if m.asOf == "" {
			// Unknown snapshot time: never let its membership make a record absent.
			continue
		}
		members[name] = m
	}
	if len(members) == 0 {
		return nil, nil
	}
	latest := map[string]map[string]int{} // source → key → latest batch revision of its events
	err := s.eachEvent(ctx, project, srcs, func(e domain.LedgerEvent) error {
		m := members[e.Source]
		if m == nil {
			return nil
		}
		var h eventHead
		if err := json.Unmarshal(e.Event, &h); err != nil {
			return err
		}
		k := entityKey(h.EntityType, h.SourceKey, h.SourceKeyRef)
		rev, ok := m.revs[e.BatchID]
		if !ok {
			rev = int(^uint(0) >> 1) // unknown batch: treat as newer than the snapshot
		}
		if latest[e.Source] == nil {
			latest[e.Source] = map[string]int{}
		}
		if cur, seen := latest[e.Source][k]; !seen || rev > cur {
			latest[e.Source][k] = rev
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	var out []snapshotAbsentKey
	for src, keys := range latest {
		m := members[src]
		for k, rev := range keys {
			if !m.keys[k] && rev <= m.rev {
				et, key, _ := strings.Cut(k, "\x1f")
				out = append(out, snapshotAbsentKey{Source: src, EntityType: et, Key: key, AsOf: m.asOf})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		a, b := out[i], out[j]
		return a.Source+"\x00"+a.EntityType+"\x00"+a.Key < b.Source+"\x00"+b.EntityType+"\x00"+b.Key
	})
	return out, nil
}

// writeEvents streams the ledger for the given sources into a JSONL file for the engine and
// returns the records absent from their source's latest complete snapshot. Those are passed
// to the engine (not dropped here), which applies the absence only at cutoffs from the
// snapshot on.
func (s *Service) writeEvents(ctx context.Context, project string, srcs []string, path string) (int, []snapshotAbsentKey, error) {
	absent, err := s.snapshotAbsent(ctx, project, srcs)
	if err != nil {
		return 0, nil, err
	}
	in, err := s.streamEvents(ctx, project, srcs, path, 0)
	if err != nil {
		return in.N, nil, err
	}
	if absent == nil {
		absent = []snapshotAbsentKey{}
	}
	return in.N, absent, nil
}

// ledgerInput identifies the events streamed to the engine: how many, the highest ledger
// sequence among them and the digest of the streamed bytes (SF-NFR-05: the run's input
// set can be re-identified and rebuilt).
type ledgerInput struct {
	N      int
	MaxSeq int64
	Digest string
}

// streamEvents writes the ledger events of the given sources with sequence <= upTo (all
// when upTo is 0) to a JSONL file and returns what was streamed.
func (s *Service) streamEvents(ctx context.Context, project string, srcs []string, path string, upTo int64) (ledgerInput, error) {
	var in ledgerInput
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return in, err
	}
	defer f.Close()
	h := sha256.New()
	w := bufio.NewWriterSize(io.MultiWriter(f, h), 1<<20)
	per := map[string]int{}
	budget := s.eventBudget(ctx, project)
	errStop := fmt.Errorf("stop")
	err = s.eachEvent(ctx, project, srcs, func(e domain.LedgerEvent) error {
		if upTo > 0 && e.Seq > upTo {
			return errStop
		}
		w.Write(e.Event)
		w.WriteByte('\n')
		in.N++
		in.MaxSeq = e.Seq
		per[e.Source]++
		if in.N > budget {
			return budgetError(budget, per)
		}
		return nil
	})
	if err != nil && err != errStop {
		return in, err
	}
	if err := w.Flush(); err != nil {
		return in, err
	}
	in.Digest = "sha256:" + hex.EncodeToString(h.Sum(nil))
	return in, nil
}

// budgetError explains an exceeded event budget: the ledger of the run's sources, superseded
// history included, holds more events than one run may stream to the engine. SQL snapshot
// sources add one event per row per read (each read is a new set of observations), and
// retention removes superseded reads only after the project's sanitized_days.
func budgetError(limit int, per map[string]int) error {
	names := make([]string, 0, len(per))
	for k := range per {
		names = append(names, k)
	}
	sort.Slice(names, func(i, j int) bool { return per[names[i]] > per[names[j]] || per[names[i]] == per[names[j]] && names[i] < names[j] })
	parts := make([]string, 0, len(names))
	for _, k := range names {
		parts = append(parts, fmt.Sprintf("%s=%d", k, per[k]))
	}
	return errf(CodeResourceLimit, 413, "event budget %d exceeded: the ledger of this rule set's sources holds more events, superseded history included (counted before stopping: %s). "+
		"Each SQL snapshot read adds one event per new or changed row and retention removes superseded events only after the project's sanitized_days: "+
		"raise the project's reconcile_event_budget (PUT /v1/projects/{project}/limits, up to the deployment maximum SF_MAX_EVENTS), "+
		"read large SQL sources less often, or lower sanitized_days; nothing was concluded from a partial ledger", limit, strings.Join(parts, ", "))
}

func crosswalkForEngine(rev domain.CrosswalkRevision) []map[string]any {
	out := []map[string]any{}
	for _, e := range rev.Entries {
		m := map[string]any{"source": e.Source, "namespace": e.Namespace, "externalId": e.ExternalID, "logicalId": e.LogicalID, "status": e.Status}
		if e.ValidFrom != "" {
			m["validFrom"] = e.ValidFrom
		}
		if e.ValidTo != "" {
			m["validTo"] = e.ValidTo
		}
		out = append(out, m)
	}
	return out
}

// StartReconciliation creates a campaign and enqueues it as a job (idempotent by key).
func (s *Service) StartReconciliation(ctx context.Context, project string, req ReconcileRequest, idemKey string) (domain.Job, error) {
	if _, err := s.authorize(ctx, project, auth.ReconcileRun); err != nil {
		return domain.Job{}, err
	}
	var rs domain.RuleSet
	if err := s.Store.Get(ctx, storage.KRuleSet, project, req.RuleSetID, &rs); err != nil {
		return domain.Job{}, err
	}
	if rs.Status != "approved" {
		return domain.Job{}, &Error{Code: CodeApprovalRequired, Status: 403, Message: "rule set must be approved before reconciliation"}
	}
	// An omitted cutoff stays omitted in the job input, so the idempotency hash covers the
	// request as sent: a retry of the same request is the same job. The job resolves it.
	if req.Cutoff != "" {
		if _, err := time.Parse(time.RFC3339Nano, req.Cutoff); err != nil {
			return domain.Job{}, Invalid("cutoff must be RFC 3339")
		}
	}
	return s.Jobs.Submit(ctx, project, "reconcile", req, idemKey)
}

// runReconciliation is the job body.
func (s *Service) runReconciliation(ctx context.Context, job *domain.Job, req ReconcileRequest) (any, error) {
	project := job.ProjectID
	var rs domain.RuleSet
	if err := s.Store.Get(ctx, storage.KRuleSet, project, req.RuleSetID, &rs); err != nil {
		return nil, err
	}
	doc, err := ruleDoc(rs)
	if err != nil {
		return nil, err
	}
	srcNames, err := sourcesOf(doc)
	if err != nil {
		return nil, Invalid("entityTypes: %v", err)
	}
	if req.Cutoff == "" {
		req.Cutoff = s.Now().Format(time.RFC3339)
	}
	s.finalizeEarlierAttempts(ctx, project, job.ID)
	rec := domain.Reconciliation{ID: domain.NewID("rec"), ProjectID: project, State: domain.RecAligning, RuleSetID: rs.ID, RuleVersion: rs.Version, RuleHash: rs.Hash,
		Cutoff: req.Cutoff, Sources: srcNames, ScheduleID: req.ScheduleID, JobID: job.ID, CreatedBy: job.CreatedBy, CreatedAt: s.Now(), Parameters: req.Parameters}
	if err := s.Store.Create(ctx, storage.KReconciliation, project, rec.ID, rec); err != nil {
		return nil, err
	}
	s.Jobs.Event(ctx, job, "state", "ALIGNING "+rec.ID)
	fail := func(err error) (any, error) {
		now := s.Now()
		_ = s.Store.Update(ctx, storage.KReconciliation, project, rec.ID, &rec, func() error {
			rec.State, rec.Error, rec.FinishedAt = domain.RecFailed, AsError(err).Message, &now
			if ctx.Err() != nil {
				rec.State = domain.RecCancelled
			}
			return nil
		})
		return nil, err
	}
	completeness, _, err := s.completenessFor(ctx, project, srcNames, req.Cutoff)
	if err != nil {
		return fail(err)
	}
	dir, err := s.tempDir()
	if err != nil {
		return fail(err)
	}
	defer os.RemoveAll(dir)
	evPath := filepath.Join(dir, "events.jsonl")
	absent, err := s.snapshotAbsent(ctx, project, srcNames)
	if err != nil {
		return fail(err)
	}
	if absent == nil {
		absent = []snapshotAbsentKey{}
	}
	ledger, err := s.streamEvents(ctx, project, srcNames, evPath, 0)
	if err != nil {
		return fail(err)
	}
	nEvents := ledger.N
	absentJSON, _ := json.Marshal(absent)
	absentArt, err := s.putArtifact(ctx, project, "snapshot_absent.json", "sanitized", absentJSON, s.retention(ctx, project))
	if err != nil {
		return fail(err)
	}
	xw, err := s.latestCrosswalk(ctx, project)
	if err != nil {
		return fail(err)
	}
	ruleSources := ruleSourcesOf(doc)
	scope, err := s.findingScope(ctx, project, rs.Name, req.Cutoff)
	if err != nil {
		return fail(err)
	}
	previous, err := s.previousFindings(ctx, project, scope, rs.Name, ruleSources)
	if err != nil {
		return fail(err)
	}
	s.updateRecState(ctx, project, &rec, domain.RecMatching)
	s.Jobs.Event(ctx, job, "state", "MATCHING")
	var matching any
	if len(doc.Matching) > 0 {
		matching = doc.Matching
	}
	outPath := filepath.Join(dir, "findings.jsonl")
	var out pipelineOut
	err = s.Engine.Call(ctx, "pipeline", map[string]any{"rules": doc.engineRules(), "matching": matching, "events_path": evPath, "crosswalk": crosswalkForEngine(xw),
		"cutoff": req.Cutoff, "completeness": completeness, "previous": previous, "finding_scope": scope, "include_matched": true, "output_path": outPath, "snapshot_absent": absent}, &out)
	if err != nil {
		return fail(err)
	}
	s.updateRecState(ctx, project, &rec, domain.RecReconciling)
	s.Jobs.Event(ctx, job, "state", "RECONCILING")
	findingsRaw, err := os.ReadFile(outPath)
	if err != nil {
		return fail(err)
	}
	art, err := s.putArtifact(ctx, project, "findings.jsonl", "sanitized", findingsRaw, s.retention(ctx, project))
	if err != nil {
		return fail(err)
	}
	superseded := map[string]string{}
	stored := 0
	counts := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(string(findingsRaw)), "\n") {
		if line == "" {
			continue
		}
		var f finding
		if err := json.Unmarshal([]byte(line), &f); err != nil {
			return fail(err)
		}
		counts[f.Category]++
		if f.Supersedes != nil {
			superseded[*f.Supersedes] = f.FindingID
		}
		if f.Category == "MATCHED" && f.Supersedes == nil {
			continue
		}
		srcs := findingSources(ruleSources[f.RuleID], f.Evidence)
		body := json.RawMessage(line)
		// What this run reported: written once, never rewritten (SF-FR-18).
		occ := domain.FindingOccurrence{ID: rec.ID + ":" + f.FindingID, ProjectID: project, ReconciliationID: rec.ID, FindingID: f.FindingID, Scope: scope, Category: f.Category,
			Status: f.Status, LogicalID: f.LogicalID, EntityType: f.EntityType, RuleID: f.RuleID, RuleVersion: f.RuleVersion, Revision: f.Revision, Signature: f.Signature,
			Severity: f.Severity, Cutoff: f.Cutoff, Sources: srcs, Finding: body, CreatedAt: s.Now()}
		if err := s.Store.Create(ctx, storage.KFindingOccurrence, project, occ.ID, occ); err != nil {
			return fail(err)
		}
		// The revision record is created once; a later report of the same revision only
		// moves the chain's latest body forward (its occurrences), never the first report.
		fr := domain.FindingRecord{ID: f.FindingID, ProjectID: project, ReconciliationID: rec.ID, Category: f.Category, Status: f.Status, LogicalID: f.LogicalID, EntityType: f.EntityType,
			RuleID: f.RuleID, RuleVersion: f.RuleVersion, Revision: f.Revision, Signature: f.Signature, Severity: f.Severity, Finding: body, CreatedAt: s.Now(),
			Scope: scope, Cutoff: f.Cutoff, Sources: srcs, Latest: body, LastReconciliationID: rec.ID}
		if err := s.Store.Create(ctx, storage.KFinding, project, fr.ID, fr); err != nil {
			// First stored by an attempt that never completed (a retried job): this run is
			// the first complete report; the chain state and review stay. (Looked up before
			// Update: the store must not be read inside an Update callback.)
			var existing domain.FindingRecord
			takeOver := s.Store.Get(ctx, storage.KFinding, project, fr.ID, &existing) == nil && !s.completedRun(ctx, project, existing.ReconciliationID)
			var cur domain.FindingRecord
			if uerr := s.Store.Update(ctx, storage.KFinding, project, fr.ID, &cur, func() error {
				if takeOver {
					keep := cur
					cur = fr
					cur.Review, cur.ReviewedBy, cur.Superseded, cur.SupersededBy = keep.Review, keep.ReviewedBy, keep.Superseded, keep.SupersededBy
					return nil
				}
				cur.Latest, cur.LastReconciliationID = body, rec.ID
				return nil
			}); uerr != nil {
				return fail(uerr)
			}
		}
		stored++
	}
	for old, by := range superseded {
		var fr domain.FindingRecord
		_ = s.Store.Update(ctx, storage.KFinding, project, old, &fr, func() error { fr.Superseded, fr.SupersededBy = true, by; return nil })
	}
	// Match candidates for human review (fuzzy is never decisive).
	nCand := 0
	for _, m := range out.Matching {
		for _, c := range m.ReviewQueue {
			src, ext, _ := strings.Cut(c.RecordRef, "\x1f")
			id := "mc-" + hashJSON([]string{project, m.EntityType, c.RecordRef, c.LogicalID})[7:27]
			mc := domain.MatchCandidate{ID: id, ProjectID: project, ReconciliationID: rec.ID, EntityType: m.EntityType, RecordRef: c.RecordRef, Source: src, ExternalID: ext,
				LogicalID: c.LogicalID, Score: c.Score, Components: c.Components, Reason: "fuzzy candidate below decisive policy; requires review", Decision: "pending", CreatedAt: s.Now()}
			var existing domain.MatchCandidate
			if s.Store.Get(ctx, storage.KCandidate, project, id, &existing) == nil {
				continue
			}
			_ = s.Store.Create(ctx, storage.KCandidate, project, id, mc)
			nCand++
		}
	}
	matchingJSON, _ := json.Marshal(out.Matching)
	now := s.Now()
	err = s.Store.Update(ctx, storage.KReconciliation, project, rec.ID, &rec, func() error {
		rec.State, rec.Summary, rec.Matching, rec.Digest, rec.EventCount, rec.EntityCount, rec.FinishedAt = domain.RecCompleted, out.Reconcile.Summary, matchingJSON, out.Digest, nEvents, out.EntityCount, &now
		rec.Completeness = completeness
		rec.CrosswalkRevision = xw.Revision
		rec.FindingScope, rec.LedgerSeq, rec.EventsDigest, rec.SnapshotAbsentArtifact = scope, ledger.MaxSeq, ledger.Digest, absentArt.Digest
		rec.ResultDigest, rec.LineageDigest, rec.PreviousDigest = out.Reconcile.Digest, out.Reconcile.LineageDigest, out.Reconcile.PreviousDigest
		if rec.Parameters == nil {
			rec.Parameters = map[string]string{}
		}
		rec.Parameters["findings_artifact"] = art.Digest
		return nil
	})
	if err != nil {
		return fail(err)
	}
	s.audit(ctx, project, "reconcile.complete", rec.ID, map[string]any{"digest": rec.Digest, "events": nEvents, "findings": counts, "candidates": nCand})
	return map[string]any{"reconciliation_id": rec.ID, "digest": rec.Digest, "by_category": counts, "stored_findings": stored, "match_candidates": nCand}, nil
}

// completedRun reports whether the reconciliation exists and completed.
func (s *Service) completedRun(ctx context.Context, project, id string) bool {
	var r domain.Reconciliation
	return id != "" && s.Store.Get(ctx, storage.KReconciliation, project, id, &r) == nil && r.State == domain.RecCompleted
}

// ruleSourcesOf maps each invariant id to the sources it declares (requires).
func ruleSourcesOf(doc RuleDoc) map[string][]string {
	var invs []struct {
		ID       string   `json:"id"`
		Requires []string `json:"requires"`
	}
	_ = json.Unmarshal(doc.Invariants, &invs)
	out := map[string][]string{}
	for _, i := range invs {
		out[i.ID] = append(out[i.ID], i.Requires...)
	}
	return out
}

// findingSources is the sorted union of the rule's sources and the evidence sources.
func findingSources(rule []string, evidence json.RawMessage) []string {
	set := map[string]bool{}
	for _, s := range rule {
		set[s] = true
	}
	var ev []struct {
		Source string `json:"source"`
	}
	_ = json.Unmarshal(evidence, &ev)
	for _, e := range ev {
		if e.Source != "" {
			set[e.Source] = true
		}
	}
	out := make([]string, 0, len(set))
	for s := range set {
		out = append(out, s)
	}
	sort.Strings(out)
	return out
}

// findingScope is the finding chain scope of a run of rule set `name` at `cutoff`: the name
// itself for a live run, "<name>@<cutoff>" when a completed live run of the same rule set
// has a later cutoff (a historical run, which must not revise the newer chain).
func (s *Service) findingScope(ctx context.Context, project, name, cutoff string) (string, error) {
	var recs []domain.Reconciliation
	if err := listAll(ctx, s.Store, storage.KReconciliation, project, map[string]any{"finding_scope": name, "state": domain.RecCompleted}, &recs); err != nil {
		return "", err
	}
	for _, r := range recs {
		if laterTime(r.Cutoff, cutoff) {
			return name + "@" + normInstant(cutoff), nil
		}
	}
	return name, nil
}

// normInstant formats an RFC 3339 instant in UTC with millisecond precision (the engine's
// form); unparsable input is returned unchanged.
func normInstant(v string) string {
	t, err := time.Parse(time.RFC3339Nano, v)
	if err != nil {
		return v
	}
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

// previousFindings are the chain heads (latest, not superseded) of the scope, as last
// reported. Heads created before scopes existed (no scope) whose rule belongs to the live
// rule set are passed too, so the engine continues them under the scoped key.
func (s *Service) previousFindings(ctx context.Context, project, scope, name string, ruleSources map[string][]string) ([]json.RawMessage, error) {
	var heads []domain.FindingRecord
	if err := listAll(ctx, s.Store, storage.KFinding, project, map[string]any{"scope": scope, "superseded": false}, &heads); err != nil {
		return nil, err
	}
	if scope == name {
		var all []domain.FindingRecord
		if err := listAll(ctx, s.Store, storage.KFinding, project, map[string]any{"superseded": false}, &all); err != nil {
			return nil, err
		}
		for _, f := range all {
			if _, ok := ruleSources[f.RuleID]; ok && f.Scope == "" {
				heads = append(heads, f)
			}
		}
	}
	out := make([]json.RawMessage, 0, len(heads))
	for _, f := range heads {
		if len(f.Latest) > 0 {
			out = append(out, f.Latest)
		} else {
			out = append(out, f.Finding)
		}
	}
	return out, nil
}

// finalizeEarlierAttempts marks reconciliations left non-terminal by an earlier attempt of
// the same job (worker crash, lease expiry → re-queue) as FAILED, so no record stays in
// ALIGNING/MATCHING forever next to the retry.
func (s *Service) finalizeEarlierAttempts(ctx context.Context, project, jobID string) {
	var prev []domain.Reconciliation
	if err := listAll(ctx, s.Store, storage.KReconciliation, project, map[string]any{"job_id": jobID}, &prev); err != nil {
		return
	}
	for _, p := range prev {
		switch p.State {
		case domain.RecCompleted, domain.RecFailed, domain.RecCancelled:
			continue
		}
		var r domain.Reconciliation
		_ = s.Store.Update(ctx, storage.KReconciliation, project, p.ID, &r, func() error {
			switch r.State {
			case domain.RecCompleted, domain.RecFailed, domain.RecCancelled:
				return nil
			}
			now := s.Now()
			r.State, r.Error, r.FinishedAt = domain.RecFailed, "superseded by a retry of job "+jobID, &now
			return nil
		})
	}
}

func (s *Service) retention(ctx context.Context, project string) time.Duration {
	var pr domain.Project
	if s.Store.Get(ctx, storage.KProject, project, project, &pr) == nil && pr.Retention.SanitizedDays > 0 {
		return time.Duration(pr.Retention.SanitizedDays) * 24 * time.Hour
	}
	return 30 * 24 * time.Hour
}

func (s *Service) updateRecState(ctx context.Context, project string, rec *domain.Reconciliation, state string) {
	_ = s.Store.Update(ctx, storage.KReconciliation, project, rec.ID, rec, func() error { rec.State = state; return nil })
}

func (s *Service) GetReconciliation(ctx context.Context, project, id string) (domain.Reconciliation, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return domain.Reconciliation{}, err
	}
	var r domain.Reconciliation
	return r, s.Store.Get(ctx, storage.KReconciliation, project, id, &r)
}

func (s *Service) ListReconciliations(ctx context.Context, project string) ([]domain.Reconciliation, error) {
	if _, err := s.authorize(ctx, project, auth.ProjectRead); err != nil {
		return nil, err
	}
	out := []domain.Reconciliation{}
	err := listAll(ctx, s.Store, storage.KReconciliation, project, nil, &out)
	return out, err
}

// FindingFilter selects findings (SF-FR-18). With ReconciliationID or Cutoff the listing
// reads what those reconciliations reported (immutable occurrences, one row per
// reconciliation, IncludeSuperseded does not apply); otherwise it lists finding revisions
// (by default only the chain heads).
type FindingFilter struct {
	ReconciliationID  string `json:"reconciliation_id,omitempty"`
	Category          string `json:"category,omitempty"`
	RuleID            string `json:"rule_id,omitempty"`
	Status            string `json:"status,omitempty"`
	Source            string `json:"source,omitempty"`
	Cutoff            string `json:"cutoff,omitempty"`
	IncludeSuperseded bool   `json:"include_superseded,omitempty"`
	After             string `json:"after,omitempty"`
	Limit             int    `json:"limit,omitempty"`
}

func (s *Service) ListFindings(ctx context.Context, project string, f FindingFilter) ([]domain.FindingRecord, string, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return nil, "", err
	}
	where := map[string]any{}
	if f.Category != "" {
		where["category"] = strings.ToUpper(f.Category)
	}
	if f.RuleID != "" {
		where["rule_id"] = f.RuleID
	}
	if f.Status != "" {
		where["status"] = strings.ToLower(f.Status)
	}
	if f.Cutoff != "" {
		if _, err := time.Parse(time.RFC3339Nano, f.Cutoff); err != nil {
			return nil, "", Invalid("cutoff must be RFC 3339")
		}
		where["cutoff"] = normInstant(f.Cutoff)
	}
	limit := f.Limit
	if limit <= 0 || limit > 1000 {
		limit = 1000
	}
	hasSource := func(srcs []string) bool {
		if f.Source == "" {
			return true
		}
		for _, x := range srcs {
			if x == f.Source {
				return true
			}
		}
		return false
	}
	if f.ReconciliationID != "" || f.Cutoff != "" {
		if f.ReconciliationID != "" {
			where["reconciliation_id"] = f.ReconciliationID
		}
		occs, next, err := listMatching(ctx, s.Store, storage.KFindingOccurrence, project, where, f.After, limit,
			func(o domain.FindingOccurrence) string { return o.ID }, func(o domain.FindingOccurrence) bool { return hasSource(o.Sources) })
		if err != nil {
			return nil, "", err
		}
		out := make([]domain.FindingRecord, 0, len(occs))
		for _, o := range occs {
			fr := domain.FindingRecord{ID: o.FindingID, ProjectID: project, ReconciliationID: o.ReconciliationID, Category: o.Category, Status: o.Status, LogicalID: o.LogicalID,
				EntityType: o.EntityType, RuleID: o.RuleID, RuleVersion: o.RuleVersion, Revision: o.Revision, Signature: o.Signature, Severity: o.Severity, Finding: o.Finding,
				CreatedAt: o.CreatedAt, Scope: o.Scope, Cutoff: o.Cutoff, Sources: o.Sources}
			// Chain state (later history) from the revision record; the reported content
			// above is the occurrence's own.
			var chain domain.FindingRecord
			if s.Store.Get(ctx, storage.KFinding, project, o.FindingID, &chain) == nil {
				fr.Superseded, fr.SupersededBy, fr.Review, fr.ReviewedBy, fr.LastReconciliationID = chain.Superseded, chain.SupersededBy, chain.Review, chain.ReviewedBy, chain.LastReconciliationID
			}
			out = append(out, fr)
		}
		return out, next, nil
	}
	if !f.IncludeSuperseded {
		where["superseded"] = false
	}
	return listMatching(ctx, s.Store, storage.KFinding, project, where, f.After, limit,
		func(r domain.FindingRecord) string { return r.ID }, func(r domain.FindingRecord) bool { return hasSource(r.Sources) })
}

// listMatching pages through a kind with equality filters and keeps the objects that also
// satisfy keep, until limit objects are collected. The cursor is the id of the last
// returned object when more matching objects remain, else empty.
func listMatching[T any](ctx context.Context, st storage.Store, kind, project string, where map[string]any, after string, limit int, id func(T) string, keep func(T) bool) ([]T, string, error) {
	out := []T{}
	cursor, last := after, ""
	for {
		var page []T
		next, err := st.List(ctx, kind, project, storage.ListQuery{Where: where, After: cursor, Limit: 1000}, &page)
		if err != nil {
			return nil, "", err
		}
		for _, v := range page {
			if !keep(v) {
				continue
			}
			if len(out) == limit {
				return out, last, nil
			}
			out = append(out, v)
			last = id(v)
		}
		if next == "" {
			return out, "", nil
		}
		cursor = next
	}
}

func (s *Service) GetFinding(ctx context.Context, project, id string) (domain.FindingRecord, error) {
	if _, err := s.authorize(ctx, project, auth.EvidenceRead); err != nil {
		return domain.FindingRecord{}, err
	}
	var f domain.FindingRecord
	return f, s.Store.Get(ctx, storage.KFinding, project, id, &f)
}

// ReviewFinding records a human disposition (e.g. accepted, false_positive, expected).
func (s *Service) ReviewFinding(ctx context.Context, project, id, disposition string) (domain.FindingRecord, error) {
	p, err := s.authorize(ctx, project, auth.MatchReview)
	if err != nil {
		return domain.FindingRecord{}, err
	}
	switch disposition {
	case "confirmed", "false_positive", "expected_difference", "needs_rule_change", "acknowledged":
	default:
		return domain.FindingRecord{}, Invalid("unknown disposition")
	}
	var f domain.FindingRecord
	err = s.Store.Update(ctx, storage.KFinding, project, id, &f, func() error { f.Review, f.ReviewedBy = disposition, p.Subject; return nil })
	if err == nil {
		s.audit(ctx, project, "finding.review", id, map[string]string{"disposition": disposition})
	}
	return f, err
}

// Coverage summarizes per-source completeness and category counts for a reconciliation.
func (s *Service) Coverage(ctx context.Context, project, recID string) (map[string]any, error) {
	r, err := s.GetReconciliation(ctx, project, recID)
	if err != nil {
		return nil, err
	}
	return map[string]any{"reconciliation_id": r.ID, "state": r.State, "cutoff": r.Cutoff, "completeness": r.Completeness, "summary": r.Summary,
		"events": r.EventCount, "entities": r.EntityCount, "rule_hash": r.RuleHash, "crosswalk_revision": r.CrosswalkRevision, "digest": r.Digest}, nil
}
