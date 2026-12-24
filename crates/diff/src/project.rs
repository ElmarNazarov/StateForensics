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
    for ((lid, src), mut evs) in grouped {
        let single_partition = evs.iter().map(|e| &e.partition).collect::<BTreeSet<_>>().len() == 1;
        let by_offset = single_partition && evs.iter().all(|e| offset_num(e).is_some());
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
            let t = e.event_time.clone().unwrap_or_else(|| e.observed_time.clone());
            if st.last_change.as_ref().is_none_or(|c| &t > c) {
                st.last_change = Some(t);
            }
            st.evidence.push(EvidenceRef { source: e.source.clone(), event_id: e.event_id.clone(), partition: e.partition.clone(), offset: e.offset.clone(), digest: e.digest.clone() });
        }
        out.entry(lid).or_default().insert(src, st);
    }
    out
}
