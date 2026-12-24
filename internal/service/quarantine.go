package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"sort"
	"time"

	"github.com/stateforensics/stateforensics/internal/auth"
	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/sources"
	"github.com/stateforensics/stateforensics/internal/storage"
	"github.com/stateforensics/stateforensics/internal/telemetry"
)

// Quarantine raw buffer (quarantine-dead-letter-not-reprocessable, SF-FR-10/SF-NFR-12).
//
// A quarantined input keeps, besides its digest, the raw input in the restricted CAS
// namespace when the project retains raw data (retention raw_days > 0): the connector's raw
// record (re-normalizable) or the rejected row (inspection only), at most maxQuarantineRaw
// bytes, expiring with the quarantine record after raw_days. Reading it needs the raw-read
// permission (owner only) and is audited. After an approved schema or mapping revision the
// raw records can be reprocessed into the ledger.

// maxQuarantineRaw bounds one buffered raw input.
const maxQuarantineRaw = 64 << 10

// keepQuarantineRaw stores raw input in the restricted buffer and returns the artifact id and
// kind ("" when the project keeps no raw data, the input is empty or too large).
func (s *Service) keepQuarantineRaw(ctx context.Context, project string, pr domain.Project, raw []byte, kind string, ttl time.Duration) (string, string) {
	if pr.Retention.RawDays <= 0 || len(raw) == 0 {
		return "", ""
	}
	if len(raw) > maxQuarantineRaw {
		return "", kind + "-too-large"
	}
	art, err := s.putArtifact(ctx, project, "quarantine_raw", "restricted", raw, ttl)
	if err != nil {
		return "", ""
	}
	return art.ID, kind
}

// describeQuarantined fills the provenance of a quarantined connector record (entity type,
// schema version, position) and keeps its raw record in the restricted buffer.
func (s *Service) describeQuarantined(ctx context.Context, project string, pr domain.Project, q *domain.QuarantineRecord, r sources.RawRecord, ttl time.Duration) {
	q.EntityType, q.SchemaVersion, q.Partition = r.EntityType, r.SchemaVersion, r.Partition
	if r.Offset != nil {
		q.Offset = *r.Offset
	}
	b, err := json.Marshal(r)
	if err != nil {
		return
	}
	q.RawRef, q.RawKind = s.keepQuarantineRaw(ctx, project, pr, b, "record", ttl)
}

// QuarantineRaw is the raw input of a quarantined record (restricted).
type QuarantineRaw struct {
	RecordID       string          `json:"record_id"`
	Kind           string          `json:"kind"`
	Classification string          `json:"classification"`
	Digest         string          `json:"digest"`
	ExpiresAt      time.Time       `json:"expires_at"`
	Record         json.RawMessage `json:"record,omitempty"`
	Row            string          `json:"row,omitempty"`
}

// GetQuarantineRaw returns the buffered raw input of a quarantined record. It needs the
// raw-read permission and is audited; expired raw input is gone (404).
func (s *Service) GetQuarantineRaw(ctx context.Context, project, sourceID, recordID string) (QuarantineRaw, error) {
	if _, err := s.authorize(ctx, project, auth.RawRead); err != nil {
		return QuarantineRaw{}, err
	}
	var q domain.QuarantineRecord
	if err := s.Store.Get(ctx, storage.KQuarantine, project, recordID, &q); err != nil || q.SourceID != sourceID {
		return QuarantineRaw{}, NotFound()
	}
	if q.RawRef == "" {
		return QuarantineRaw{}, NotFound()
	}
	var art domain.Artifact
	if err := s.Store.Get(ctx, storage.KArtifact, project, q.RawRef, &art); err != nil || art.Kind != "quarantine_raw" || art.ExpiresAt.Before(s.Now()) {
		return QuarantineRaw{}, NotFound()
	}
	b, err := s.CAS.Get(ctx, art.Classification, art.Digest)
	if err != nil {
		return QuarantineRaw{}, NotFound()
	}
	s.audit(ctx, project, "quarantine.raw.read", recordID, map[string]any{"source": sourceID, "digest": art.Digest, "kind": q.RawKind})
	out := QuarantineRaw{RecordID: q.ID, Kind: q.RawKind, Classification: art.Classification, Digest: art.Digest, ExpiresAt: art.ExpiresAt}
	if q.RawKind == "record" && json.Valid(b) {
		out.Record = b
	} else {
		out.Row = string(b)
	}
	return out, nil
}

// ReprocessRequest selects quarantined records to reprocess (all open re-normalizable ones of
// the source when empty).
type ReprocessRequest struct {
	IDs []string `json:"ids,omitempty"`
}

// ReprocessResult reports a quarantine reprocess run.
type ReprocessResult struct {
	Batch       domain.IngestBatch `json:"batch"`
	Reprocessed int                `json:"reprocessed"`
	Skipped     map[string]string  `json:"skipped,omitempty"`
	Gaps        []domain.Gap       `json:"gaps"`
	ResolvedGap []string           `json:"resolved_gaps,omitempty"`
}

// ReprocessQuarantine re-normalizes buffered raw records of a source with its current
// approved spec (after an approved schema or mapping revision) and appends them to the ledger
// in a new batch (method "quarantine-reprocess"). A record keeps its own schema version when
// the source declares schemaVersionField; otherwise it is re-tagged with the current approved
// version. Records that fail again are quarantined anew in the reprocess batch. A batch's
// quarantine gap is resolved once all its quarantined records are reprocessed.
func (s *Service) ReprocessQuarantine(ctx context.Context, project, sourceID string, req ReprocessRequest) (ReprocessResult, error) {
	p, err := s.authorize(ctx, project, auth.SourceIngest)
	if err != nil {
		return ReprocessResult{}, err
	}
	var src domain.Source
	if err := s.Store.Get(ctx, storage.KSource, project, sourceID, &src); err != nil {
		return ReprocessResult{}, err
	}
	if !src.Approved || src.Revoked {
		return ReprocessResult{}, &Error{Code: CodeApprovalRequired, Status: 403, Message: "source owner approval required before reprocessing"}
	}
	// Reprocessing appends records to the ledger: it is refused while the storage or
	// ingest-bytes quota is reached (the records stay quarantined, their gaps stay open).
	quota, err := s.loadQuotaState(ctx, project)
	if err != nil {
		return ReprocessResult{}, err
	}
	if q := quota.reached(0, 0, QuotaStorageBytes, QuotaIngestBytes); q != "" {
		s.Metrics.Inc(telemetry.MIngestQuotaRefused, project, q, "reprocess")
		s.audit(ctx, project, "quarantine.reprocess.refused", sourceID, map[string]any{"quota": q, "used": quota.usage.of(q), "limit": quota.limits[q]})
		return ReprocessResult{}, quotaRefusal(project, q, quota.describe(q), "nothing was reprocessed; the records stay quarantined and their gaps stay open")
	}
	var all []domain.QuarantineRecord
	if err := listAll(ctx, s.Store, storage.KQuarantine, project, map[string]any{"source_id": sourceID}, &all); err != nil {
		return ReprocessResult{}, err
	}
	want := map[string]bool{}
	for _, id := range req.IDs {
		want[id] = true
	}
	// missing tracks the requested ids not found yet; want stays intact, so the selection
	// still applies after every requested id has been seen.
	missing := maps.Clone(want)
	res := ReprocessResult{Skipped: map[string]string{}, Gaps: []domain.Gap{}}
	var picked []domain.QuarantineRecord
	var recs []sources.RawRecord
	for _, q := range all {
		if len(want) > 0 && !want[q.ID] {
			continue
		}
		delete(missing, q.ID)
		switch {
		case q.Status == "reprocessed":
			res.Skipped[q.ID] = "already reprocessed"
			continue
		case q.RawKind != "record" || q.RawRef == "":
			res.Skipped[q.ID] = "no re-normalizable raw record buffered (connector reject, raw retention off, or too large)"
			continue
		}
		var art domain.Artifact
		if err := s.Store.Get(ctx, storage.KArtifact, project, q.RawRef, &art); err != nil || art.ExpiresAt.Before(s.Now()) {
			res.Skipped[q.ID] = "raw record expired"
			continue
		}
		b, err := s.CAS.Get(ctx, art.Classification, art.Digest)
		if err != nil {
			res.Skipped[q.ID] = "raw record unavailable"
			continue
		}
		var r sources.RawRecord
		if err := json.Unmarshal(b, &r); err != nil {
			res.Skipped[q.ID] = "raw record unreadable"
			continue
		}
		if src.Spec.SchemaVersionField == "" {
			r.SchemaVersion = src.Spec.SchemaVersion
		}
		if r.EntityType == "" {
			r.EntityType = sources.DefaultEntityType(src.Spec)
		}
		picked = append(picked, q)
		recs = append(recs, r)
	}
	for id := range missing {
		res.Skipped[id] = "not a quarantined record of this source"
	}
	if len(recs) == 0 {
		return res, Invalid("nothing to reprocess: %d record(s) skipped", len(res.Skipped))
	}
	salt, err := s.projectSalt(ctx, project)
	if err != nil {
		return res, err
	}
	batch := domain.IngestBatch{ID: domain.NewID("bat"), SourceID: sourceID, Method: "quarantine-reprocess", CreatedAt: s.Now(), Completeness: "partial",
		Boundary: map[string]string{"reprocess_of": fmt.Sprint(len(picked)), "spec_revision": fmt.Sprint(src.SpecRevision), "schema_version": src.Spec.SchemaVersion}}
	digests := []string{}
	if err := s.ingestPage(ctx, project, src, salt, &batch, sources.Page{Records: recs}, &digests, nil, nil); err != nil {
		return res, err
	}
	sort.Strings(digests)
	batch.InputDigest = hashJSON(digests)
	if batch.Quarantined > 0 {
		for _, g := range quarantineGaps(src, batch, s.Now()) {
			if err := s.Store.Create(ctx, storage.KGap, project, g.ID, g); err != nil {
				return res, err
			}
			res.Gaps = append(res.Gaps, g)
		}
	}
	if batch.Revision, err = s.nextBatchRevision(ctx, project, sourceID); err != nil {
		return res, err
	}
	if err := s.Store.Create(ctx, storage.KBatch, project, batch.ID, batch); err != nil {
		return res, err
	}
	now := s.Now()
	batches := map[string]bool{}
	for _, q := range picked {
		var x domain.QuarantineRecord
		if err := s.Store.Update(ctx, storage.KQuarantine, project, q.ID, &x, func() error {
			x.Status, x.ReprocessedBy, x.ReprocessedAt, x.ReprocessBatch, x.ReprocessedAs = "reprocessed", p.Subject, &now, batch.ID, src.Spec.SchemaVersion
			return nil
		}); err != nil && !errors.Is(err, storage.ErrNotFound) {
			return res, err
		}
		batches[q.BatchID] = true
		res.Reprocessed++
	}
	res.ResolvedGap = s.resolveReprocessedQuarantineGaps(ctx, project, sourceID, batches, batch.ID)
	s.refreshSourceState(ctx, project, sourceID)
	res.Batch = batch
	s.audit(ctx, project, "quarantine.reprocess", sourceID, map[string]any{"batch": batch.ID, "reprocessed": res.Reprocessed, "accepted": batch.Accepted,
		"quarantined": batch.Quarantined, "skipped": len(res.Skipped), "spec_revision": src.SpecRevision, "schema_version": src.Spec.SchemaVersion, "resolved_gaps": res.ResolvedGap})
	return res, nil
}

// resolveReprocessedQuarantineGaps resolves the quarantine gap of each batch whose quarantined
// records are all reprocessed (their records are in the ledger now, or quarantined anew in the
// reprocess batch, which has its own gap).
func (s *Service) resolveReprocessedQuarantineGaps(ctx context.Context, project, sourceID string, batches map[string]bool, by string) []string {
	var qs []domain.QuarantineRecord
	_ = listAll(ctx, s.Store, storage.KQuarantine, project, map[string]any{"source_id": sourceID}, &qs)
	open := map[string]bool{}
	for _, q := range qs {
		if batches[q.BatchID] && q.Status != "reprocessed" {
			open[q.BatchID] = true
		}
	}
	var gaps []domain.Gap
	_ = listAll(ctx, s.Store, storage.KGap, project, map[string]any{"source_id": sourceID}, &gaps)
	var resolved []string
	for _, g := range gaps {
		if g.Resolved || g.Partition != "quarantine" || !batches[g.From] || open[g.From] {
			continue
		}
		var x domain.Gap
		// The reprocess batch puts the records into the ledger: it closes the gap with its
		// start as boundary (knowledge-time closure, ADR-0004), like a full re-read.
		now := s.Now()
		if s.Store.Update(ctx, storage.KGap, project, g.ID, &x, func() error {
			x.Resolved, x.ResolvedBy, x.ResolvedAt = true, "quarantine-reprocess:"+by, &now
			x.ClosedByBatch, x.ClosedBoundary, x.ClosedAt = by, now.UTC().Format(time.RFC3339Nano), &now
			return nil
		}) == nil {
			s.audit(ctx, project, "gap.resolve", g.ID, map[string]string{"note": "all quarantined records of batch " + g.From + " reprocessed in " + by})
			resolved = append(resolved, g.ID)
		}
	}
	sort.Strings(resolved)
	return resolved
}

// quarantinedIdentities returns the identity events of the quarantined records of the given
// sources that are still open as known at knownAt for the cutoff: recorded by knownAt, not
// reprocessed by then, and in a batch whose quarantine gap still affects the cutoff (no
// closing full read covers it). The engine marks each such entity's state in that source as
// unknown, so an older accepted record of it is never decisive. Records without an identity
// (their key did not normalise) are covered by the source-level gap alone.
func (s *Service) quarantinedIdentities(ctx context.Context, project string, srcs []string, cutoff string, knownAt time.Time) ([]json.RawMessage, error) {
	out := []json.RawMessage{}
	c, ok := parseRFC(cutoff)
	if !ok {
		return out, nil
	}
	for _, name := range srcs {
		src, err := s.sourceByName(ctx, project, name)
		if err != nil {
			continue
		}
		var gaps []domain.Gap
		if err := listAll(ctx, s.Store, storage.KGap, project, map[string]any{"source_id": src.ID}, &gaps); err != nil {
			return nil, err
		}
		open := map[string]bool{}
		for _, g := range gaps {
			if g.Partition == "quarantine" && gapEffect(g, c, knownAt) != "" {
				open[g.From] = true
			}
		}
		if len(open) == 0 {
			continue
		}
		var qs []domain.QuarantineRecord
		if err := listAll(ctx, s.Store, storage.KQuarantine, project, map[string]any{"source_id": src.ID}, &qs); err != nil {
			return nil, err
		}
		sort.Slice(qs, func(i, j int) bool { return qs[i].ID < qs[j].ID })
		for _, q := range qs {
			if len(q.Identity) == 0 || !open[q.BatchID] || q.CreatedAt.After(knownAt) {
				continue
			}
			if q.Status == "reprocessed" && q.ReprocessedAt != nil && !q.ReprocessedAt.After(knownAt) {
				continue
			}
			out = append(out, q.Identity)
		}
	}
	return out, nil
}
