package service

import (
	"context"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// Source lifecycle (§7, SF-FR-02): every state change goes through the transition table
// domain.SourceTransitions and is audited as "source.state" with its from/to states.
//
//   - VALIDATING: a connection test runs (ValidateSource), then the source returns to the
//     state it came from (FAILED when the test fails).
//   - SNAPSHOTTING: a read runs (ingest).
//   - QUARANTINED: a snapshot or file read quarantined records; it stays so until the
//     quarantine gaps are resolved or the records are reprocessed (refreshSourceState).
//   - STOPPING: a stop was requested while a read runs; the read ends after the page in
//     progress (its checkpoint committed) and the source becomes STOPPED.

// nextSourceState decides the state a source moves to when an internal step (a read, a
// validation, a gap resolution) asks for state `to`. A stop requested meanwhile wins: from
// STOPPING the source becomes STOPPED (FAILED if the read failed); a source paused or stopped
// while the step ran keeps that state. Any other change outside the transition table keeps the
// current state (ok=false).
func nextSourceState(from, to string) (string, bool) {
	switch from {
	case domain.SrcStopping:
		if to == domain.SrcFailed {
			return domain.SrcFailed, true
		}
		return domain.SrcStopped, true
	case domain.SrcStopped, domain.SrcPaused:
		if to != domain.SrcStreaming && to != domain.SrcValidating && to != domain.SrcStopped {
			return from, false
		}
	}
	if !domain.CanTransitionSource(from, to) {
		return from, false
	}
	return to, true
}

// auditSourceState records a state change of a source (no event when the state is unchanged).
func (s *Service) auditSourceState(ctx context.Context, project, id, from, to string, detail map[string]any) {
	if from == to {
		return
	}
	d := map[string]any{"from": from, "to": to, "state": to}
	for k, v := range detail {
		d[k] = v
	}
	s.audit(ctx, project, "source.state", id, d)
}

// stopRequested reports whether a stop was requested for a source while it is being read.
func (s *Service) stopRequested(ctx context.Context, project, id string) bool {
	var src domain.Source
	return s.Store.Get(ctx, storage.KSource, project, id, &src) == nil && (src.State == domain.SrcStopping || src.State == domain.SrcStopped)
}

// refreshSourceState re-evaluates a QUARANTINED or GAP_DETECTED snapshot source after a gap
// was resolved or quarantined records were reprocessed: with no open gap left it returns to
// CREATED, with only non-quarantine gaps open it is GAP_DETECTED.
func (s *Service) refreshSourceState(ctx context.Context, project, id string) {
	var gaps []domain.Gap
	if err := listAll(ctx, s.Store, storage.KGap, project, map[string]any{"source_id": id}, &gaps); err != nil {
		return
	}
	openQuarantine, openOther := false, false
	for _, g := range gaps {
		if g.Resolved {
			continue
		}
		if g.Partition == "quarantine" {
			openQuarantine = true
		} else {
			openOther = true
		}
	}
	var src domain.Source
	from, to := "", ""
	_ = s.Store.Update(ctx, storage.KSource, project, id, &src, func() error {
		from, to = src.State, src.State
		if src.State != domain.SrcQuarantined && src.State != domain.SrcGapDetected {
			return nil
		}
		switch {
		case openQuarantine:
			to = domain.SrcQuarantined
		case openOther:
			to = domain.SrcGapDetected
		default:
			to = domain.SrcCreated
		}
		if next, ok := nextSourceState(from, to); ok {
			to = next
		} else {
			to = from
		}
		src.State, src.UpdatedAt = to, s.Now()
		return nil
	})
	s.auditSourceState(ctx, project, id, from, to, map[string]any{"reason": "gaps re-evaluated"})
}

// beginValidation moves a source to VALIDATING for a connection test and returns the state
// to restore afterwards ("" when the source cannot enter VALIDATING now, e.g. while a read
// runs; the test then leaves the state alone).
func (s *Service) beginValidation(ctx context.Context, project, id string) string {
	var src domain.Source
	prev := ""
	_ = s.Store.Update(ctx, storage.KSource, project, id, &src, func() error {
		prev = ""
		if !domain.CanTransitionSource(src.State, domain.SrcValidating) || src.State == domain.SrcValidating {
			return nil
		}
		prev = src.State
		if prev == "" {
			prev = domain.SrcCreated
		}
		src.State, src.UpdatedAt = domain.SrcValidating, s.Now()
		return nil
	})
	if prev != "" {
		s.auditSourceState(ctx, project, id, prev, domain.SrcValidating, nil)
	}
	return prev
}

// endValidation records the outcome of a connection test: FAILED with the error, or the state
// the source had before (a FAILED source that now connects returns to CREATED).
func (s *Service) endValidation(ctx context.Context, project, id, prev string, verr error) {
	var src domain.Source
	from, to := "", ""
	ref := ""
	if verr != nil {
		ref = s.sourceErrorRef(ctx, project, id, verr.Error())
	}
	_ = s.Store.Update(ctx, storage.KSource, project, id, &src, func() error {
		from, to = src.State, src.State
		src.UpdatedAt, src.LastError, src.LastErrorRef = s.Now(), "", ref
		if verr != nil {
			src.LastError = verr.Error()
		}
		if prev == "" {
			// The test did not enter VALIDATING (a read or a stop is in progress): the read
			// owns the state.
			return nil
		}
		want := prev
		switch {
		case verr != nil:
			want = domain.SrcFailed
		case want == domain.SrcFailed:
			want = domain.SrcCreated
		}
		if next, ok := nextSourceState(src.State, want); ok {
			to = next
		}
		src.State = to
		return nil
	})
	s.auditSourceState(ctx, project, id, from, to, nil)
}
