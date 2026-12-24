package service

import (
	"context"
	"encoding/json"
	"sort"
	"strconv"
	"time"

	"github.com/stateforensics/stateforensics/internal/domain"
	"github.com/stateforensics/stateforensics/internal/storage"
)

// retainedEvent is the part of a ledger event that decides whether retention may remove it.
type retainedEvent struct {
	seq       int64
	observed  time.Time
	eff       string // event time, or observed time when the event has none (engine order)
	partition string
	offset    *uint64
	eventID   string
	size      int // bytes of the ledger record (counted against the storage quota)
}

// engineBefore orders two events of one entity the way the engine's projection does when it
// orders by time: (event time or observed time, partition, numeric offset, event id).
func engineBefore(a, b retainedEvent) bool {
	if a.eff != b.eff {
		return a.eff < b.eff
	}
	if a.partition != b.partition {
		return a.partition < b.partition
	}
	switch {
	case a.offset == nil && b.offset != nil:
		return true
	case a.offset != nil && b.offset == nil:
		return false
	case a.offset != nil && b.offset != nil && *a.offset != *b.offset:
		return *a.offset < *b.offset
	}
	return a.eventID < b.eventID
}

// byOffset reports whether the engine orders these events by partition offset: one
// partition and a numeric offset on every event.
func byOffset(evs []retainedEvent) bool {
	for _, e := range evs {
		if e.offset == nil || e.partition != evs[0].partition {
			return false
		}
	}
	return len(evs) > 0
}

// purgeSupersededEvents applies ledger retention to one source. Only superseded history is
// removed: for each entity (entity type + source key), the events that come before the
// entity's remaining events in the engine's order and were observed before cut. The event that
// defines the entity's current state, its newest ledger event (snapshot absence) and every
// event observed after cut are kept, so a purge never changes the current state the engine
// projects, never makes a present entity absent, and needs no gap.
//
// History before an entity's remaining events is gone: its state at a cutoff before its
// earliest remaining event is unknown, while at any later cutoff the state the engine projects
// rests on a remaining event that every purged event precedes. The source therefore records as
// history_purged_until the latest, over the purged entities, of that earliest remaining event
// time (compared as times, not strings), and the same horizon per source entity type
// (history_purged_until_by_entity_type): a reconciliation with an earlier cutoff treats the
// entity type as not complete for the rules that read it (sourceCompleteness), and later
// cutoffs are unaffected.
func (s *Service) purgeSupersededEvents(ctx context.Context, project string, src domain.Source, cut time.Time) (int, error) {
	groups := map[string][]retainedEvent{}
	groupType := map[string]string{} // entity key -> source entity type
	err := s.eachEvent(ctx, project, []string{src.Spec.SourceID}, func(e domain.LedgerEvent) error {
		var h eventHead
		if err := json.Unmarshal(e.Event, &h); err != nil {
			return err
		}
		if h.SourceKey == nil && h.SourceKeyRef == "" {
			return nil // no entity key: never purged
		}
		re := retainedEvent{seq: e.Seq, eff: h.ObservedTime, partition: h.Partition, eventID: h.EventID, size: len(e.Event)}
		if h.EventTime != nil && *h.EventTime != "" {
			re.eff = *h.EventTime
		}
		t, err := time.Parse(time.RFC3339Nano, h.ObservedTime)
		if err != nil {
			return nil //nolint:nilerr // unreadable observed time: keep the event
		}
		re.observed = t
		if h.Offset != nil {
			if n, err := strconv.ParseUint(*h.Offset, 10, 64); err == nil {
				re.offset = &n
			}
		}
		k := entityKey(h.EntityType, h.SourceKey, h.SourceKeyRef)
		groups[k] = append(groups[k], re)
		groupType[k] = h.EntityType
		return nil
	})
	if err != nil {
		return 0, err
	}
	var purge []int64
	purgeSize := map[int64]int{}
	horizon := ""
	byType := map[string]string{}
	for k, evs := range groups {
		p := supersededPrefix(evs, cut)
		if len(p) == 0 {
			continue
		}
		purge = append(purge, p...)
		for _, e := range evs {
			purgeSize[e.seq] = e.size
		}
		h := keptFrom(evs, p)
		if laterTime(h, horizon) {
			horizon = h
		}
		if et := groupType[k]; laterTime(h, byType[et]) {
			byType[et] = h
		}
	}
	if len(purge) == 0 {
		return 0, nil
	}
	// Record the horizon before deleting, so an interrupted purge errs on the safe side.
	var cur domain.Source
	if err := s.Store.Update(ctx, storage.KSource, project, src.ID, &cur, func() error {
		if cur.HistoryPurgedUntilByEntityType == nil {
			cur.HistoryPurgedUntilByEntityType = map[string]string{}
			// A horizon recorded before horizons were kept per entity type covers the whole
			// source; keep it so this purge never narrows what an earlier purge removed.
			if cur.HistoryPurgedUntil != "" {
				cur.HistoryPurgedUntilByEntityType[""] = cur.HistoryPurgedUntil
			}
		}
		for et, h := range byType {
			if laterTime(h, cur.HistoryPurgedUntilByEntityType[et]) {
				cur.HistoryPurgedUntilByEntityType[et] = h
			}
		}
		if laterTime(horizon, cur.HistoryPurgedUntil) {
			cur.HistoryPurgedUntil = horizon
		}
		return nil
	}); err != nil {
		return 0, err
	}
	sort.Slice(purge, func(i, j int) bool { return purge[i] < purge[j] })
	n := 0
	for len(purge) > 0 {
		chunk := purge[:min(len(purge), 10000)]
		purge = purge[len(chunk):]
		k, err := s.Store.PurgeEvents(ctx, project, src.Spec.SourceID, chunk)
		n += k
		if k > 0 {
			// Purged record bytes no longer count towards the project's storage quota (a chunk
			// purged in full counts exactly; a partial chunk is prorated).
			var b int64
			for _, seq := range chunk {
				b += int64(purgeSize[seq])
			}
			if k < len(chunk) {
				b = b * int64(k) / int64(len(chunk))
			}
			var cur domain.Source
			if uerr := s.Store.Update(ctx, storage.KSource, project, src.ID, &cur, func() error { cur.LedgerBytesPurged += b; return nil }); uerr != nil && err == nil {
				err = uerr
			}
		}
		if err != nil {
			return n, err
		}
	}
	if n > 0 {
		s.audit(ctx, project, "retention.purge", src.ID, map[string]any{"source": src.Spec.SourceID, "events": n, "history_purged_until": horizon})
	}
	return n, nil
}

// supersededPrefix returns the seqs of one entity's events that retention may remove: the
// longest prefix, in the engine's order, of events observed before cut that excludes the last
// event in that order (the current state) and the entity's newest ledger event. Removing a
// prefix keeps every remaining pair of consecutive states (transition rules). When the engine
// orders the entity by time and the remainder would switch it to offset order (one partition
// left, more than one event), the prefix is shortened until the order basis is unchanged.
func supersededPrefix(evs []retainedEvent, cut time.Time) []int64 {
	if len(evs) < 2 {
		return nil
	}
	ord := append([]retainedEvent(nil), evs...)
	offsetBasis := byOffset(ord)
	if offsetBasis {
		sort.Slice(ord, func(i, j int) bool {
			if *ord[i].offset != *ord[j].offset {
				return *ord[i].offset < *ord[j].offset
			}
			return ord[i].eventID < ord[j].eventID
		})
	} else {
		sort.Slice(ord, func(i, j int) bool { return engineBefore(ord[i], ord[j]) })
	}
	var newest int64
	for _, e := range evs {
		newest = max(newest, e.seq)
	}
	n := 0
	for n < len(ord)-1 && ord[n].observed.Before(cut) && ord[n].seq != newest {
		n++
	}
	for !offsetBasis && n > 0 && len(ord)-n > 1 && byOffset(ord[n:]) {
		n--
	}
	out := make([]int64, 0, n)
	for _, e := range ord[:n] {
		out = append(out, e.seq)
	}
	return out
}

// keptFrom returns the time from which one entity's remaining history is complete after the
// purged seqs are removed: the earliest event time (observed time for events without one)
// among its remaining events, as an RFC 3339 UTC time. The engine projects the state at a
// cutoff from the events up to the cutoff; at a cutoff at or after this time a remaining
// event is among them, and every purged event precedes it in the engine's order (time or
// offset order), so the projected state is unchanged. When a time cannot be parsed, the
// latest time of all the entity's events is returned instead (the conservative bound).
func keptFrom(evs []retainedEvent, purged []int64) string {
	gone := make(map[int64]bool, len(purged))
	for _, q := range purged {
		gone[q] = true
	}
	var first time.Time
	for _, e := range evs {
		if gone[e.seq] {
			continue
		}
		t, err := time.Parse(time.RFC3339Nano, e.eff)
		if err != nil {
			latest := ""
			for _, x := range evs {
				if laterTime(x.eff, latest) {
					latest = x.eff
				}
			}
			return latest
		}
		if first.IsZero() || t.Before(first) {
			first = t
		}
	}
	if first.IsZero() {
		return ""
	}
	return first.UTC().Format(time.RFC3339Nano)
}

// laterTime reports whether RFC 3339 time a is after b ("" is the earliest; unparseable
// values compare as strings).
func laterTime(a, b string) bool {
	if b == "" {
		return a != ""
	}
	ta, errA := time.Parse(time.RFC3339Nano, a)
	tb, errB := time.Parse(time.RFC3339Nano, b)
	if errA != nil || errB != nil {
		return a > b
	}
	return ta.After(tb)
}
