//! Versioned per-source entity projection from canonical events (SF-FR-18).
//! Redelivered events (same source + event_id) are applied once; offsets order events only
//! within one partition — there is no global total order (§8.1).

use serde::{Deserialize, Serialize};
use sf_canonical::{CanonicalEvent, Op, Value};
use std::collections::{BTreeMap, BTreeSet};

#[derive(Debug, Clone, Serialize, Deserialize, PartialEq, Eq, PartialOrd, Ord)]
pub struct EvidenceRef {
    pub source: String,
    pub event_id: String,
    #[serde(default)]
    pub partition: String,
    #[serde(default)]
    pub offset: Option<String>,
    pub digest: String,
}

#[derive(Debug, Clone, Serialize, Deserialize, Default, PartialEq)]
pub struct SourceState {
    pub present: bool,
    #[serde(default)]
    pub fields: BTreeMap<String, Value>,
    /// Latest event time (or observed time when the source has no event time).
    #[serde(default)]
    pub last_change: Option<String>,
    /// Field states in applied order (for transition rules).
    #[serde(default)]
    pub history: Vec<BTreeMap<String, Value>>,
    #[serde(default)]
    pub evidence: Vec<EvidenceRef>,
    /// "offset" when ordered by partition offsets of one change feed, "time" when ordered by
    /// timestamps (weaker), "sampled" when an offset-ordered history contains snapshot re-reads.
    /// Transition rules are decisive only over "offset".
    #[serde(default)]
    pub order_basis: String,
    /// Fields whose latest value is not observable: changes ordered only by time whose clock
    /// uncertainty intervals overlap disagree on them (§8.1: overlapping events are
    /// incomparable). A rule reading such a field is not decisive.
    #[serde(default, skip_serializing_if = "BTreeSet::is_empty")]
    pub unordered: BTreeSet<String>,
}

/// Partitions whose offsets are positions within one read (a file's row numbers, a snapshot
/// read's rows), not a change sequence (§8.1: some sources have no offsets). Rows of one entity
/// there are ordered by event time when every row has one.
fn positional(partition: &str) -> bool {
    partition.starts_with("file:") || partition.starts_with("snapshot:")
}

fn instant(e: &CanonicalEvent) -> Option<chrono::DateTime<chrono::Utc>> {
    e.event_time.as_deref().and_then(|t| chrono::DateTime::parse_from_rfc3339(t).ok()).map(|t| t.with_timezone(&chrono::Utc))
}

/// Fields whose latest value is not observable in a time-ordered history: the changes whose
/// clock-uncertainty intervals overlap the last one's are all candidates for the latest, and
/// the fields they disagree on are unknown.
fn unordered_fields(applied: &[(&CanonicalEvent, BTreeMap<String, Value>, bool)]) -> BTreeSet<String> {
    let mut out = BTreeSet::new();
    let Some((last, ..)) = applied.last() else { return out };
    let Some(tl) = instant(last) else { return out };
    let cands: Vec<&(&CanonicalEvent, BTreeMap<String, Value>, bool)> =
        applied.iter().filter(|(e, ..)| instant(e).is_some_and(|t| (t - tl).num_milliseconds().unsigned_abs() <= e.clock_uncertainty_ms + last.clock_uncertainty_ms)).collect();
    if cands.len() < 2 {
        return out;
    }
    let keys: BTreeSet<&String> = cands.iter().flat_map(|(_, f, _)| f.keys()).collect();
    let presence_differs = cands.iter().any(|c| c.2 != cands[0].2);
    for k in keys {
        let v0 = cands[0].1.get(k);
        if presence_differs || cands.iter().any(|c| c.1.get(k) != v0) {
            out.insert(k.clone());
        }
    }
    out
}

fn offset_num(e: &CanonicalEvent) -> Option<u128> {
    e.offset.as_deref().and_then(|o| o.parse().ok())
}

pub fn project_events(events: &[CanonicalEvent]) -> BTreeMap<String, BTreeMap<String, SourceState>> {
    let mut grouped: BTreeMap<(String, String), Vec<&CanonicalEvent>> = BTreeMap::new();
    for e in events {
        if let Some(lid) = &e.logical_entity_id {
            grouped.entry((lid.clone(), e.source.clone())).or_default().push(e);
        }
    }
    let mut out: BTreeMap<String, BTreeMap<String, SourceState>> = BTreeMap::new();
    for ((lid, src), evs) in grouped {
        out.entry(lid).or_default().insert(src, project_group(evs));
    }
    out
}

/// The state of one entity in one source from its events, in the order they were delivered
/// (ties of offset or time keep that order). [`project_events`] groups by (logical id,
/// source) and applies this to each group.
pub fn project_group(mut evs: Vec<&CanonicalEvent>) -> SourceState {
    let single_partition = evs.iter().map(|e| &e.partition).collect::<BTreeSet<_>>().len() == 1;
    let rows_with_times = evs.iter().all(|e| positional(&e.partition) && e.event_time.is_some());
    let by_offset = single_partition && evs.iter().all(|e| offset_num(e).is_some()) && !rows_with_times;
    if by_offset {
        evs.sort_by_key(|e| (offset_num(e), e.event_id.clone()));
    } else {
        evs.sort_by(|a, b| {
            let ta = a.event_time.as_ref().unwrap_or(&a.observed_time);
            let tb = b.event_time.as_ref().unwrap_or(&b.observed_time);
            (ta, &a.partition, offset_num(a), &a.event_id).cmp(&(tb, &b.partition, offset_num(b), &b.event_id))
        });
    }
    // A snapshot row after the first event of an offset-ordered feed is a re-read: the
    // history between reads is sampled, not a complete change feed.
    let resampled = by_offset && evs.iter().skip(1).any(|e| matches!(e.op, Op::Snapshot) && e.event_id != evs[0].event_id);
    let order_basis = if resampled {
        "sampled"
    } else if by_offset {
        "offset"
    } else {
        "time"
    };
    let mut st = SourceState { order_basis: order_basis.into(), ..Default::default() };
    let mut seen = BTreeSet::new();
    let mut applied = Vec::new();
    for e in evs {
        if !seen.insert(e.event_id.clone()) {
            continue;
        }
        match e.op {
            Op::Delete | Op::Tombstone => {
                st.present = false;
                st.fields.clear();
            }
            _ => {
                st.present = true;
                st.fields = e.fields.clone();
            }
        }
        st.history.push(st.fields.clone());
        if !by_offset {
            applied.push((e, st.fields.clone(), st.present));
        }
        let t = e.event_time.clone().unwrap_or_else(|| e.observed_time.clone());
        if st.last_change.as_ref().is_none_or(|c| &t > c) {
            st.last_change = Some(t);
        }
        st.evidence.push(EvidenceRef { source: e.source.clone(), event_id: e.event_id.clone(), partition: e.partition.clone(), offset: e.offset.clone(), digest: e.digest.clone() });
    }
    st.unordered = unordered_fields(&applied);
    st
}
