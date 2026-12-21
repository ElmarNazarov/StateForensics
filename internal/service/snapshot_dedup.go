package service

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// SQL snapshot dedup (sql-snapshot-ledger-growth). Every SQL snapshot read observes every row,
// but the ledger grows only by rows that are new or changed against the source's current
// ledger state:
//
//   - the baseline is, per entity key, the row digest of the source's newest ledger event;
//   - a row whose digest equals its baseline is counted as unchanged and not appended (the
//     newest event already carries the same state, so the engine's projection is identical);
//   - a row that comes back after it was missing from the previous complete snapshot is
//     appended even when unchanged, so its re-appearance is a ledger observation;
//   - each read keeps a membership manifest (entity key reference and row digest of every row
//     it saw, and the keys of the previous complete snapshot it no longer contains, as
//     explicit deletions) as a sanitized artifact referenced from the batch boundary.
//
// Absence semantics are unchanged: the read's snapshot membership (every row seen, unchanged
// rows included) still defines which entities the source has. No DELETE event is appended for
// a missing row (decisions.md D-03): the engine orders a source's events by event time, and a
// row restored with its old event time would sort before such a delete and stay absent.

// snapshotDedup is the state of one SQL snapshot ingest run.
type snapshotDedup struct {
	baseline map[string]string // entity key → row digest of the newest ledger event
	refs     map[string]string // entity key → entity type + source key reference (no raw key)
	prev     map[string]bool   // keys of the previous complete snapshot (nil: none)
	seen     map[string]string // entity key → row digest observed by this read
}

// isSQLSnapshot reports whether a source reads SQL snapshots (dedup applies).
func isSQLSnapshot(spec domain.SourceSpec) bool {
	return spec.Adapter == "postgres-snapshot-v1" || spec.Adapter == "mysql-snapshot-v1"
}

// snapshotRowHead is the part of a canonical event that is the row's state. Delivery
// metadata (partition, offset, observed time, the read-scoped event id) is left out.
type snapshotRowHead struct {
	EventID        string          `json:"event_id"`
	Op             json.RawMessage `json:"op"`
	EntityType     string          `json:"entity_type"`
	SourceKeyRef   string          `json:"source_key_ref"`
	SourceKey      *string         `json:"source_key"`
	SchemaVersion  string          `json:"schema_version"`
	EventTime      json.RawMessage `json:"event_time"`
	AfterRef       json.RawMessage `json:"after_ref"`
	Fields         json.RawMessage `json:"fields"`
	Classification json.RawMessage `json:"classification"`
	Causation      json.RawMessage `json:"causation_ref"`
	Correlation    json.RawMessage `json:"correlation_ref"`
	Trace          json.RawMessage `json:"trace_ref"`
	Span           json.RawMessage `json:"span_ref"`
	ParentSpan     json.RawMessage `json:"parent_span_ref"`
	Transaction    json.RawMessage `json:"transaction_ref"`
}

// snapshotRowDigest returns the entity key, its reference and the row digest of a canonical
// event. The event id counts only when it is data (a declared eventId.field); otherwise it is
// the read-scoped "snap:<read>:<n>" and differs on every read.
func snapshotRowDigest(raw json.RawMessage, eventIDIsData bool) (key, ref, digest string, err error) {
	var h snapshotRowHead
	if err = json.Unmarshal(raw, &h); err != nil {
		return "", "", "", err
	}
	key = entityKey(h.EntityType, h.SourceKey, h.SourceKeyRef)
	ref = h.EntityType + "\x1f" + h.SourceKeyRef
	id := ""
	if eventIDIsData {
		id = h.EventID
	}
	sum := sha256.New()
	for _, part := range [][]byte{[]byte(id), h.Op, []byte(h.EntityType), []byte(h.SourceKeyRef), []byte(h.SchemaVersion), h.EventTime, h.AfterRef, h.Fields,
		h.Classification, h.Causation, h.Correlation, h.Trace, h.Span, h.ParentSpan, h.Transaction} {
		var c bytes.Buffer
		if len(part) > 0 && (part[0] == '{' || part[0] == '[' || part[0] == '"') && json.Compact(&c, part) == nil {
			part = c.Bytes()
		}
		fmt.Fprintf(sum, "%d:", len(part))
		sum.Write(part)
	}
	return key, ref, "sha256:" + hex.EncodeToString(sum.Sum(nil)), nil
}

// newSnapshotDedup loads the baseline of a SQL snapshot source from its ledger (the newest
// event per entity key, by ledger sequence) and the previous complete snapshot membership.
func (s *Service) newSnapshotDedup(ctx context.Context, project string, src domain.Source) (*snapshotDedup, error) {
	dd := &snapshotDedup{baseline: map[string]string{}, refs: map[string]string{}, seen: map[string]string{}}
	eventIDIsData := src.Spec.EventID.Field != ""
	err := s.eachEvent(ctx, project, []string{src.Spec.SourceID}, func(e domain.LedgerEvent) error {
		k, ref, d, err := snapshotRowDigest(e.Event, eventIDIsData)
		if err != nil {
			return err
		}
		dd.baseline[k], dd.refs[k] = d, ref
		return nil
	})
	if err != nil {
		return nil, err
	}
	var sm snapshotMembers
	if s.Store.Get(ctx, storage.KSnapshotMembers, project, src.ID, &sm) == nil {
		dd.prev = make(map[string]bool, len(sm.Keys))
		for _, k := range sm.Keys {
			dd.prev[k] = true
		}
	}
	return dd, nil
}

// observe records a row of this read and reports whether it must be appended to the ledger.
func (dd *snapshotDedup) observe(raw json.RawMessage, eventIDIsData bool) (bool, error) {
	k, ref, d, err := snapshotRowDigest(raw, eventIDIsData)
	if err != nil {
		return false, err
	}
	dd.seen[k], dd.refs[k] = d, ref
	base, known := dd.baseline[k]
	if !known || base != d {
		dd.baseline[k] = d
		return true, nil
	}
	// Unchanged, but absent from the previous complete snapshot: record its return.
	return dd.prev != nil && !dd.prev[k], nil
}

// finishSnapshotDedup stores the read's membership manifest and records it on the batch. The
// keys of the previous complete snapshot this read no longer contains are listed as explicit
// deletions only when the read itself was a complete snapshot read in full.
func (s *Service) finishSnapshotDedup(ctx context.Context, project string, dd *snapshotDedup, batch *domain.IngestBatch, complete bool) error {
	lines := make([]string, 0, len(dd.seen))
	for k, d := range dd.seen {
		lines = append(lines, "row\t"+dd.refs[k]+"\t"+d)
	}
	deleted := 0
	if complete && dd.prev != nil {
		for k := range dd.prev {
			if _, ok := dd.seen[k]; !ok {
				ref := dd.refs[k]
				if ref == "" {
					// A key without a ledger event (purged): reference it by its digest only.
					h := sha256.Sum256([]byte(k))
					ref = "key:sha256:" + hex.EncodeToString(h[:])
				}
				lines = append(lines, "deleted\t"+ref)
				deleted++
			}
		}
	}
	sort.Strings(lines)
	body := []byte("# stateforensics snapshot membership v1\n" + strings.Join(lines, "\n") + "\n")
	art, err := s.putArtifact(ctx, project, "snapshot_membership", "sanitized", body, s.retention(ctx, project))
	if err != nil {
		return err
	}
	batch.Deleted = deleted
	batch.Boundary["membership_digest"] = art.Digest
	batch.Boundary["membership_artifact"] = art.ID
	batch.Boundary["membership_rows"] = strconv.Itoa(len(dd.seen))
	return nil
}
