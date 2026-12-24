package service

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Knowledge-time completeness (ADR-0004). A reconciliation has an event-time cutoff C and a
// knowledge time K (default: when the job starts). Completeness, watermarks, gaps, closures
// and attestations are taken from their history as recorded at or before K; ledger events
// observed after K are not used. A complete read is complete only as of its boundary (its
// start): the engine lowers the comparable cutoff to that boundary.

// Gap kinds. Every kind keeps the source incomplete until a later read of the source in full
// closes it with a boundary (cutoffs before the boundary keep the gap), or a four-eyes
// accepted-loss attestation bounds it to an interval.
const (
	GapOffsetDiscontinuity = "offset_discontinuity"
	GapRetention           = "retention"
	GapUnreadablePage      = "unreadable_page"
	GapCheckpointSkip      = "checkpoint_skip"
	GapLegacyRetention     = "legacy_retention"
	GapQuarantine          = "quarantine"
	GapLedgerConflict      = "ledger_conflict"
)

// gapKind returns a gap's kind, derived from its reason for gaps recorded before kinds.
func gapKind(g domain.Gap) string {
	switch {
	case g.Kind != "":
		return g.Kind
	case g.Partition == "quarantine":
		return GapQuarantine
	case g.Reason == legacyRetentionGapReason:
		return GapLegacyRetention
	case strings.Contains(g.Reason, "conflicting content"):
		return GapLedgerConflict
	case strings.Contains(g.Reason, "retention"):
		return GapRetention
	case strings.HasPrefix(g.Partition, "set:"):
		return GapUnreadablePage
	}
	return GapOffsetDiscontinuity
}

func parseRFC(s string) (time.Time, bool) {
	t, err := time.Parse(time.RFC3339Nano, s)
	return t, err == nil
}

// gapEffect is how a gap affects cutoff c as known at k: "" (not at all), "gap", or
// "accepted_loss" (inside an approved accepted-loss interval).
func gapEffect(g domain.Gap, c, k time.Time) string {
	if g.DetectedAt.After(k) {
		return "" // not known yet at the knowledge time
	}
	if g.ClosedAt != nil && !g.ClosedAt.After(k) {
		if b, ok := parseRFC(g.ClosedBoundary); ok && !c.Before(b) {
			return "" // the closing read covers this cutoff
		}
	}
	if a := g.Attestation; a != nil && a.ApprovedAt != nil && !a.ApprovedAt.After(k) {
		from, okF := parseRFC(a.LossFrom)
		if okF && c.Before(from) {
			return ""
		}
		if to, ok := parseRFC(a.LossTo); ok && c.After(to) {
			return ""
		}
		return "accepted_loss"
	}
	if g.Resolved && g.ClosedAt == nil && g.Attestation == nil {
		// Resolved by an earlier release (no closing read or attestation recorded).
		if g.ResolvedAt == nil || !g.ResolvedAt.After(k) {
			return ""
		}
	}
	return "gap"
}

// completenessFor is completenessAt with the knowledge time "now".
func (s *Service) completenessFor(ctx context.Context, project string, names []string, cutoff string) (map[string]any, []string, error) {
	return s.completenessAt(ctx, project, names, cutoff, s.Now())
}

// completenessAt maps each source's completeness history, gaps and retention horizon, as
// known at k, to the engine's completeness model for cutoff. Absence is never inferred from a
// source that is not complete (§8.3).
func (s *Service) completenessAt(ctx context.Context, project string, names []string, cutoff string, k time.Time) (map[string]any, []string, error) {
	var all []domain.Source
	if err := listAll(ctx, s.Store, storage.KSource, project, nil, &all); err != nil {
		return nil, nil, err
	}
	c, ok := parseRFC(cutoff)
	if !ok {
		return nil, nil, Invalid("cutoff must be RFC 3339")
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
		var hist []domain.CompletenessState
		if err := listAll(ctx, s.Store, storage.KCompletenessState, project, map[string]any{"source_id": src.ID}, &hist); err != nil {
			return nil, nil, err
		}
		var gaps []domain.Gap
		if err := listAll(ctx, s.Store, storage.KGap, project, map[string]any{"source_id": src.ID}, &gaps); err != nil {
			return nil, nil, err
		}
		out[n] = s.sourceCompleteness(*src, hist, gaps, c, k)
	}
	return out, missing, nil
}

// hasWhole reports a gap of the whole source (not scoped to an entity type).
func hasWhole(gaps []domain.Gap) bool {
	return slices.ContainsFunc(gaps, func(g domain.Gap) bool { return g.EntityType == "" })
}

func (s *Service) sourceCompleteness(src domain.Source, hist []domain.CompletenessState, gaps []domain.Gap, c, k time.Time) map[string]any {
	m := map[string]any{"clock_uncertainty_ms": src.Spec.Time.ClockUncertaintyMs}
	if src.Spec.Time.AllowedLateSeconds > 0 {
		m["allowed_late_ms"] = src.Spec.Time.AllowedLateSeconds * 1000
	}
	sort.Slice(hist, func(i, j int) bool {
		if !hist[i].RecordedAt.Equal(hist[j].RecordedAt) {
			return hist[i].RecordedAt.Before(hist[j].RecordedAt)
		}
		return hist[i].ID < hist[j].ID
	})
	var latest *domain.CompletenessState
	for i := range hist {
		if !hist[i].RecordedAt.After(k) {
			latest = &hist[i]
		}
	}
	read := ""
	var asOf, watermark, errCode string
	switch {
	case latest != nil:
		read, asOf, watermark, errCode = latest.Completeness, latest.AsOf, latest.Watermark, latest.ErrorCode
	case len(hist) > 0 || src.CreatedAt.After(k):
		read = "none"
	default:
		// No history (sources read before histories were recorded): the current state.
		read, asOf, watermark, errCode = src.Completeness, src.Watermark, src.Watermark, src.LastErrorCode
		if src.State == domain.SrcFailed || src.LastError != "" {
			read = "unknown"
			if errCode != "" {
				read = "infra_error"
			}
		}
	}
	// Gaps known at k that affect the cutoff: the whole source, or one entity type.
	whole := map[string]int{}
	byType := map[string]map[string]int{}
	// Whole-source gaps that are offset ranges of one partition (lost offsets, retention, a
	// change missing inside a CDC transaction), and the remaining gaps.
	var offsetGaps []map[string]string
	var rest []domain.Gap
	for _, g := range gaps {
		e := gapEffect(g, c, k)
		if e == "" {
			continue
		}
		if g.EntityType == "" {
			whole[e]++
			if kind := gapKind(g); e == "gap" && g.Partition != "" && (kind == GapOffsetDiscontinuity || kind == GapRetention) {
				if _, err := strconv.ParseInt(g.To, 10, 64); err == nil {
					offsetGaps = append(offsetGaps, map[string]string{"partition": g.Partition, "from": g.From, "to": g.To})
					continue
				}
			}
			rest = append(rest, g)
			continue
		}
		rest = append(rest, g)
		if byType[g.EntityType] == nil {
			byType[g.EntityType] = map[string]int{}
		}
		byType[g.EntityType][e]++
	}
	// Retention horizons: per entity type when recorded so, else the source-level horizon of
	// an older purge (which covers the whole source).
	cs := c.UTC().Format(time.RFC3339Nano)
	purgedWhole, purgedByType := "", map[string]string{}
	if len(src.HistoryPurgedUntilByEntityType) == 0 {
		if laterTime(src.HistoryPurgedUntil, cs) {
			purgedWhole = src.HistoryPurgedUntil
		}
	}
	for et, h := range src.HistoryPurgedUntilByEntityType {
		switch {
		case !laterTime(h, cs):
		case et == "":
			purgedWhole = h
		default:
			purgedByType[et] = h
		}
	}
	gapStatus := func(counts map[string]int) (string, string) {
		if counts["gap"] > 0 {
			return "gap", fmt.Sprintf("%d unresolved gap(s)", counts["gap"]+counts["accepted_loss"])
		}
		return "partial", fmt.Sprintf("%d gap(s) with an approved accepted-loss interval covering the cutoff", counts["accepted_loss"])
	}
	switch {
	case read == "infra_error":
		m["status"], m["note"] = "infra_error", "latest read failed (infrastructure: "+errCode+")"
	case read == "unknown":
		m["status"], m["note"] = "unknown", "last read or validation failed"
	case read == "none":
		m["status"], m["note"] = "unknown", "no read of the source was recorded by the knowledge time"
	case len(whole) > 0:
		m["status"], m["note"] = gapStatus(whole)
		// Only offset gaps: the engine may read an entity whose last change follows every
		// gap of its partition with the completeness the source has apart from them.
		if len(offsetGaps) > 0 && whole["accepted_loss"] == 0 && !hasWhole(rest) {
			beyond := s.sourceCompleteness(src, hist, rest, c, k)
			b := map[string]any{"status": beyond["status"]}
			for _, f := range []string{"watermark", "as_of"} {
				if v, ok := beyond[f]; ok {
					b[f] = v
				}
			}
			m["offset_gaps"], m["beyond_gaps"] = offsetGaps, b
		}
	case purgedWhole != "":
		m["status"], m["note"] = "gap", "retention purged superseded history up to "+purgedWhole+"; the cutoff predates it"
	case read == "declared-complete" || read == "snapshot-boundary":
		m["status"] = "complete"
		if asOf != "" {
			m["as_of"] = asOf
		}
	case read == "offset-watermark" || read == "watermark":
		if watermark == "" {
			m["status"], m["note"] = "partial", "no partition has caught up with its end offset yet"
		} else {
			m["status"], m["watermark"] = "watermark", watermark
		}
	case read == "snapshot-in-progress":
		m["status"], m["note"] = "partial", "CDC snapshot in progress: rows not yet emitted are unknown"
	case read == "partial":
		m["status"] = "partial"
	case read == "heuristic":
		m["status"], m["watermark"] = "heuristic", watermark
	default:
		m["status"] = "unknown"
	}
	if src.Spec.Completeness != "" && m["status"] == "complete" && src.Spec.Completeness != "declared-complete" {
		m["status"] = "unknown"
	}
	if len(byType) > 0 || len(purgedByType) > 0 {
		bt := map[string]any{}
		for et, counts := range byType {
			st, note := gapStatus(counts)
			bt[et] = map[string]any{"status": st, "note": note + " of entity type " + et}
		}
		for et, h := range purgedByType {
			note := "retention purged superseded history of entity type " + et + " up to " + h + "; the cutoff predates it"
			if prev, ok := bt[et].(map[string]any); ok {
				note = prev["note"].(string) + "; " + note
			}
			bt[et] = map[string]any{"status": "gap", "note": note}
		}
		m["by_entity_type"] = bt
	}
	return m
}

// recordCompleteness appends a completeness history entry for a finished (or failed) read.
func (s *Service) recordCompleteness(ctx context.Context, project string, src domain.Source, st domain.CompletenessState) error {
	st.ID, st.SourceID, st.Source = domain.NewID("cs"), src.ID, src.Spec.SourceID
	if st.RecordedAt.IsZero() {
		st.RecordedAt = s.Now()
	}
	return s.Store.Create(ctx, storage.KCompletenessState, project, st.ID, st)
}

// closingRead returns the earliest read that closes a gap detected at t: a read of the
// source in full from its start (or its latest complete snapshot) started after t, or a
// complete Debezium re-snapshot read entirely after t.
func (s *Service) closingRead(ctx context.Context, project, sourceID string, batches []domain.IngestBatch, t time.Time) (domain.IngestBatch, bool) {
	var best domain.IngestBatch
	found := false
	take := func(b domain.IngestBatch) {
		if !found || b.CreatedAt.Before(best.CreatedAt) {
			best, found = b, true
		}
	}
	for _, b := range batches {
		if b.FullRead && b.CreatedAt.After(t) {
			take(b)
		}
	}
	var sm snapshotMembers
	if s.Store.Get(ctx, storage.KSnapshotMembers, project, sourceID, &sm) == nil {
		for _, b := range batches {
			if b.ID == sm.BatchID && b.CreatedAt.After(t) {
				take(b)
			}
		}
	}
	if b, ok := streamResnapshot(batches, t); ok {
		take(b)
	}
	return best, found
}

// closeGapsByReRead closes every open gap of the source that a later full read covers. The
// boundary of the closure is the start of that read: earlier cutoffs keep the gap.
func (s *Service) closeGapsByReRead(ctx context.Context, project, sourceID string) error {
	var gaps []domain.Gap
	if err := listAll(ctx, s.Store, storage.KGap, project, map[string]any{"source_id": sourceID}, &gaps); err != nil {
		return err
	}
	var batches []domain.IngestBatch
	for _, g := range gaps {
		if g.ClosedAt != nil || (g.Resolved && g.Attestation == nil) {
			continue
		}
		if batches == nil {
			if err := listAll(ctx, s.Store, storage.KBatch, project, map[string]any{"source_id": sourceID}, &batches); err != nil {
				return err
			}
		}
		b, ok := s.closingRead(ctx, project, sourceID, batches, g.DetectedAt)
		if !ok {
			continue
		}
		if err := s.closeGap(ctx, project, g.ID, b, ""); err != nil {
			return err
		}
	}
	return nil
}

func (s *Service) closeGap(ctx context.Context, project, gapID string, b domain.IngestBatch, by string) error {
	now := s.Now()
	var g domain.Gap
	err := s.Store.Update(ctx, storage.KGap, project, gapID, &g, func() error {
		if g.ClosedAt != nil {
			return nil
		}
		g.ClosedByBatch, g.ClosedBoundary, g.ClosedAt = b.ID, b.CreatedAt.UTC().Format(time.RFC3339Nano), &now
		g.Resolved, g.ResolvedAt = true, &now
		if by != "" {
			g.ResolvedBy = by
		}
		return nil
	})
	if err == nil {
		s.audit(ctx, project, "gap.close", gapID, map[string]string{"batch": b.ID, "boundary": g.ClosedBoundary, "kind": gapKind(g)})
		s.refreshSourceState(ctx, project, g.SourceID)
	}
	return err
}

// ResolveGap closes a gap by the read that covers it: a read of the source in full (re-read,
// re-snapshot, or a stream re-read from its start after a checkpoint reset) that started after
// the gap was detected. Without such a read the gap stays open (CONFLICT): a gap is never
// closed by a note alone. A loss that cannot be re-read can be bounded by a four-eyes
// attestation (AttestGap, ApproveGapAttestation).
func (s *Service) ResolveGap(ctx context.Context, project, gapID, note string) (domain.Gap, error) {
	p, err := s.authorize(ctx, project, auth.SourceApprove)
	if err != nil {
		return domain.Gap{}, err
	}
	var g domain.Gap
	if err := s.Store.Get(ctx, storage.KGap, project, gapID, &g); err != nil {
		return domain.Gap{}, err
	}
	if g.ClosedAt != nil {
		return g, nil
	}
	var batches []domain.IngestBatch
	if err := listAll(ctx, s.Store, storage.KBatch, project, map[string]any{"source_id": g.SourceID}, &batches); err != nil {
		return domain.Gap{}, err
	}
	b, ok := s.closingRead(ctx, project, g.SourceID, batches, g.DetectedAt)
	if !ok {
		return domain.Gap{}, Conflict("gap %s (%s) can be closed only by a read of the source in full started after %s: re-run the snapshot or file read "+
			"(a collection with a failed page is re-read by the next ingest), reset the stream checkpoint to the start and re-read it, or for a Debezium stream "+
			"read a complete re-snapshot without offset gaps; plain Kafka and RabbitMQ streams cannot re-read history deleted by retention. "+
			"A loss that cannot be re-read can only be bounded by a four-eyes accepted-loss attestation with evidence", g.ID, gapKind(g), g.DetectedAt.UTC().Format(time.RFC3339))
	}
	if err := s.closeGap(ctx, project, gapID, b, p.Subject); err != nil {
		return domain.Gap{}, err
	}
	s.audit(ctx, project, "gap.resolve", gapID, map[string]string{"note": note, "batch": b.ID})
	err = s.Store.Get(ctx, storage.KGap, project, gapID, &g)
	return g, err
}

// GapAttestRequest asks for an accepted-loss decision: evidence (what shows the extent of
// the loss) and the interval of cutoffs the loss may affect (LossTo empty: open-ended).
type GapAttestRequest struct {
	Evidence string `json:"evidence"`
	Note     string `json:"note,omitempty"`
	LossFrom string `json:"loss_from"`
	LossTo   string `json:"loss_to,omitempty"`
}

// AttestGap records a request for a four-eyes accepted-loss decision on a gap. It changes no
// completeness until a different subject approves it (ApproveGapAttestation).
func (s *Service) AttestGap(ctx context.Context, project, gapID string, req GapAttestRequest) (domain.Gap, error) {
	p, err := s.authorize(ctx, project, auth.SourceApprove)
	if err != nil {
		return domain.Gap{}, err
	}
	if strings.TrimSpace(req.Evidence) == "" {
		return domain.Gap{}, Invalid("evidence is required: what shows which records the gap can have lost")
	}
	from, ok := parseRFC(req.LossFrom)
	if !ok {
		return domain.Gap{}, Invalid("loss_from must be RFC 3339")
	}
	if req.LossTo != "" {
		to, ok := parseRFC(req.LossTo)
		if !ok || to.Before(from) {
			return domain.Gap{}, Invalid("loss_to must be RFC 3339 and not before loss_from")
		}
	}
	var g domain.Gap
	err = s.Store.Update(ctx, storage.KGap, project, gapID, &g, func() error {
		if g.ClosedAt != nil {
			return Conflict("gap is already closed by read %s", g.ClosedByBatch)
		}
		if g.Attestation != nil && g.Attestation.ApprovedAt != nil {
			return Conflict("gap already has an approved accepted-loss attestation")
		}
		g.Attestation = &domain.GapAttestation{RequestedBy: p.Subject, RequestedAt: s.Now(), Evidence: req.Evidence, Note: req.Note, LossFrom: req.LossFrom, LossTo: req.LossTo}
		return nil
	})
	if err == nil {
		s.audit(ctx, project, "gap.attest.request", gapID, map[string]string{"evidence": req.Evidence, "loss_from": req.LossFrom, "loss_to": req.LossTo})
	}
	return g, err
}

// ApproveGapAttestation approves a pending accepted-loss attestation. The approver must be a
// different subject than the requester (four eyes). Cutoffs inside the accepted-loss interval
// stay incomplete (partial): no confirmed absence rests on an attested gap.
func (s *Service) ApproveGapAttestation(ctx context.Context, project, gapID, note string) (domain.Gap, error) {
	p, err := s.authorize(ctx, project, auth.SourceApprove)
	if err != nil {
		return domain.Gap{}, err
	}
	var g domain.Gap
	err = s.Store.Update(ctx, storage.KGap, project, gapID, &g, func() error {
		a := g.Attestation
		switch {
		case a == nil:
			return Conflict("gap has no attestation request")
		case a.ApprovedAt != nil:
			return Conflict("attestation already approved by %s", a.ApprovedBy)
		case a.RequestedBy == p.Subject:
			return &Error{Code: CodeApprovalRequired, Status: 403, Message: "four eyes: the attestation must be approved by a different subject than its requester"}
		}
		now := s.Now()
		a.ApprovedBy, a.ApprovedAt = p.Subject, &now
		g.Resolved, g.ResolvedBy, g.ResolvedAt = true, p.Subject, &now
		return nil
	})
	if err == nil {
		s.audit(ctx, project, "gap.attest.approve", gapID, map[string]string{"note": note, "requested_by": g.Attestation.RequestedBy})
	}
	return g, err
}

// CheckpointResetRequest moves one partition's checkpoint: to "start" (the partition is read
// again from its beginning) or to "cursor" (an explicit position).
type CheckpointResetRequest struct {
	Partition string `json:"partition"`
	To        string `json:"to"`
	Cursor    string `json:"cursor,omitempty"`
}

type CheckpointResetResult struct {
	Checkpoint domain.Checkpoint `json:"checkpoint"`
	Gap        *domain.Gap       `json:"gap,omitempty"`
	Changed    bool              `json:"changed"`
}

// ResetCheckpoint lets an operator who may also approve the source re-read or skip part of a
// partition (SF-FR-38). Moving back (to the start, or to a lower stream offset) re-reads data
// and opens no gap; moving forward past unread data opens a checkpoint_skip gap for the
// skipped range. Idempotent: resetting to the current position changes nothing.
func (s *Service) ResetCheckpoint(ctx context.Context, project, sourceID string, req CheckpointResetRequest) (CheckpointResetResult, error) {
	p, err := s.authorize(ctx, project, auth.SourceApprove)
	if err != nil {
		return CheckpointResetResult{}, err
	}
	if _, err := s.authorize(ctx, project, auth.OpsWrite); err != nil {
		return CheckpointResetResult{}, err
	}
	var src domain.Source
	if err := s.Store.Get(ctx, storage.KSource, project, sourceID, &src); err != nil {
		return CheckpointResetResult{}, err
	}
	if req.Partition == "" {
		return CheckpointResetResult{}, Invalid("partition is required")
	}
	target := ""
	switch req.To {
	case "start":
		if req.Cursor != "" {
			return CheckpointResetResult{}, Invalid("cursor is only allowed with to=cursor")
		}
	case "cursor":
		if req.Cursor == "" || strings.HasPrefix(req.Cursor, "gap:") {
			return CheckpointResetResult{}, Invalid("to=cursor needs a cursor (a stream offset or a page URL of the source)")
		}
		target = req.Cursor
	default:
		return CheckpointResetResult{}, Invalid("to must be start or cursor")
	}
	cur, seqs, err := s.loadCursor(ctx, project, sourceID)
	if err != nil {
		return CheckpointResetResult{}, err
	}
	old, exists := cur[req.Partition]
	if exists && old == target || !exists && target == "" {
		var cp domain.Checkpoint
		_ = s.Store.Get(ctx, storage.KCheckpoint, project, sourceID+"|"+req.Partition, &cp)
		return CheckpointResetResult{Checkpoint: cp}, nil
	}
	if src.State == domain.SrcSnapshotting {
		return CheckpointResetResult{}, Conflict("source is being read; reset the checkpoint after the read")
	}
	var gap *domain.Gap
	if target != "" && !rewind(old, target) {
		g := domain.Gap{ID: domain.NewID("gap"), SourceID: sourceID, Source: src.Spec.SourceID, Partition: req.Partition, From: old, To: target, Kind: GapCheckpointSkip,
			Reason: "checkpoint moved forward by an operator: the skipped range was never read", DetectedAt: s.Now()}
		if err := s.Store.Create(ctx, storage.KGap, project, g.ID, g); err != nil {
			return CheckpointResetResult{}, err
		}
		gap = &g
	}
	cp := domain.Checkpoint{ID: sourceID + "|" + req.Partition, SourceID: sourceID, Partition: req.Partition, Cursor: target, Seq: seqs[req.Partition] + 1, CommittedAt: s.Now()}
	if err := s.Store.CommitCheckpoint(ctx, project, cp, seqs[req.Partition]); err != nil {
		return CheckpointResetResult{}, Conflict("checkpoint moved concurrently: %v", err)
	}
	detail := map[string]string{"partition": req.Partition, "from": old, "to": target, "by": p.Subject}
	if gap != nil {
		detail["gap"] = gap.ID
	}
	s.audit(ctx, project, "source.checkpoint.reset", sourceID, detail)
	return CheckpointResetResult{Checkpoint: cp, Gap: gap, Changed: true}, nil
}

// rewind reports whether moving a cursor from old to target re-reads data (a lower or equal
// stream offset): no data is skipped.
func rewind(old, target string) bool {
	o, err1 := strconv.ParseInt(old, 10, 64)
	t, err2 := strconv.ParseInt(target, 10, 64)
	return err1 == nil && err2 == nil && t <= o
}
