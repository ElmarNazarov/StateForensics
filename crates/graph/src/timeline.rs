use crate::build::{EdgeKind, Graph, GraphInput, NodeKind, gap_node_id};
use chrono::{DateTime, Utc};
use serde::{Deserialize, Serialize};
use sf_diff::reconcile::CompletenessStatus;
use std::collections::{BTreeMap, BTreeSet};

/// Timeline entry. `layer` is a partial-order depth computed only from strong ordering
/// edges (explicit causation, trace parent, producer/consumer, outbox, contiguous offsets).
/// Entries on different branches with no strong path between them are incomparable even if
/// their timestamps differ.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct TimelineEntry {
    pub node: String,
    pub label: String,
    pub source: Option<String>,
    pub time: Option<String>,
    pub uncertainty_ms: u64,
    pub layer: usize,
    pub strong_predecessors: Vec<String>,
    pub kind: NodeKind,
    /// Conflict flags of the ordering and identity edges incident to this entry
    /// (`clock_conflict`, `cycle`, `ambiguous_*`, `crosswalk_invalid`).
    #[serde(default)]
    pub conflict_flags: Vec<String>,
    /// False for members of a strong cycle: their layer is not a position in a partial order.
    #[serde(default = "yes")]
    pub ordered: bool,
    /// Source links: digests of the canonical events behind this entry.
    #[serde(default)]
    pub evidence_refs: Vec<String>,
    /// Source links: `partition/offset` of every delivery of this entry.
    #[serde(default)]
    pub positions: Vec<String>,
}

fn yes() -> bool {
    true
}

/// Coverage of one source in the evidence the timeline is built from. Absence of an event
/// from a source is evidence only where that source is complete for the window and has no
/// declared gap.
#[derive(Debug, Clone, Serialize, Deserialize, PartialEq)]
pub struct SourceCoverage {
    pub source: String,
    /// complete | watermark | heuristic | partial | gap | unavailable | unknown | not_declared
    pub status: String,
    #[serde(default)]
    pub watermark: Option<String>,
    /// Reliable completion bound: the cutoff for a complete source, the watermark for a
    /// provider watermark; none otherwise (heuristic watermarks are not proof).
    #[serde(default)]
    pub covered_until: Option<String>,
    pub clock_uncertainty_ms: u64,
    /// Observed records of this source in the graph.
    pub events: usize,
    #[serde(default)]
    pub first_time: Option<String>,
    #[serde(default)]
    pub last_time: Option<String>,
    /// Declared gaps of this source (gap node ids).
    #[serde(default)]
    pub gaps: Vec<String>,
    pub absence_is_evidence: bool,
    pub note: String,
}

pub fn timeline(g: &Graph) -> Vec<TimelineEntry> {
    let event_like: BTreeSet<&str> = g.nodes.iter().filter(|n| n.kind.is_event_like()).map(|n| n.id.as_str()).collect();
    let mut preds: BTreeMap<&str, BTreeSet<&str>> = BTreeMap::new();
    let mut flags: BTreeMap<&str, BTreeSet<&str>> = BTreeMap::new();
    for e in &g.edges {
        if e.edge_kind.is_order_strong() || e.edge_kind == EdgeKind::Identity {
            for end in [e.src.as_str(), e.dst.as_str()].into_iter().filter(|n| event_like.contains(n)) {
                flags.entry(end).or_default().extend(e.conflict_flags.iter().map(String::as_str));
            }
        }
        if e.edge_kind.is_order_strong() && !e.is_ambiguous() && !e.conflict_flags.iter().any(|f| f == "cycle") && event_like.contains(e.src.as_str()) && event_like.contains(e.dst.as_str()) {
            preds.entry(e.dst.as_str()).or_default().insert(e.src.as_str());
        }
    }
    let in_cycle: BTreeSet<&str> = g.cycles.iter().flatten().map(String::as_str).collect();
    let mut layer: BTreeMap<&str, usize> = BTreeMap::new();
    fn depth<'a>(n: &'a str, preds: &BTreeMap<&'a str, BTreeSet<&'a str>>, memo: &mut BTreeMap<&'a str, usize>, guard: &mut BTreeSet<&'a str>) -> usize {
        if let Some(d) = memo.get(n) {
            return *d;
        }
        if !guard.insert(n) {
            return 0;
        }
        let d = preds.get(n).map(|ps| ps.iter().map(|p| depth(p, preds, memo, guard) + 1).max().unwrap_or(0)).unwrap_or(0);
        guard.remove(n);
        memo.insert(n, d);
        d
    }
    let mut guard = BTreeSet::new();
    for n in &event_like {
        depth(n, &preds, &mut layer, &mut guard);
    }
    let mut out: Vec<TimelineEntry> = g
        .nodes
        .iter()
        .filter(|n| event_like.contains(n.id.as_str()))
        .map(|n| TimelineEntry {
            node: n.id.clone(),
            label: n.label.clone(),
            source: n.source.clone(),
            time: n.time.clone(),
            uncertainty_ms: n.uncertainty_ms,
            layer: layer.get(n.id.as_str()).copied().unwrap_or(0),
            strong_predecessors: preds.get(n.id.as_str()).map(|p| p.iter().map(|s| s.to_string()).collect()).unwrap_or_default(),
            kind: n.kind,
            conflict_flags: flags.get(n.id.as_str()).map(|f| f.iter().map(|s| s.to_string()).collect()).unwrap_or_default(),
            ordered: !in_cycle.contains(n.id.as_str()),
            evidence_refs: n.refs.clone(),
            positions: n.attrs.get("positions").map(|p| p.split(',').filter(|s| !s.is_empty()).map(String::from).collect()).unwrap_or_default(),
        })
        .collect();
    out.sort_by(|a, b| (a.layer, &a.source, &a.time, &a.node).cmp(&(b.layer, &b.source, &b.time, &b.node)));
    out
}

fn parse_t(s: &str) -> Option<DateTime<Utc>> {
    DateTime::parse_from_rfc3339(s).ok().map(|d| d.with_timezone(&Utc))
}

/// Per-source coverage of a built graph, from the input's completeness map and gaps. The
/// window ends at `input.cutoff`, else at the first finding's comparable cutoff.
pub fn coverage(g: &Graph, input: &GraphInput) -> Vec<SourceCoverage> {
    let cutoff = input.cutoff.clone().or_else(|| input.findings.first().map(|f| f.comparable_cutoff.clone().unwrap_or_else(|| f.cutoff.clone())));
    let cut = cutoff.as_deref().and_then(parse_t);
    let mut sources: BTreeSet<String> = input.completeness.keys().cloned().collect();
    sources.extend(g.nodes.iter().filter(|n| n.kind.is_observation()).filter_map(|n| n.source.clone()));
    sources.extend(input.gaps.iter().map(|x| x.source.clone()));
    sources
        .into_iter()
        .map(|s| {
            let obs: Vec<&crate::build::Node> = g.nodes.iter().filter(|n| n.kind.is_observation() && n.source.as_deref() == Some(s.as_str())).collect();
            let times: Vec<(DateTime<Utc>, &String)> = obs.iter().filter_map(|n| n.time.as_ref().and_then(|t| parse_t(t).map(|p| (p, t)))).collect();
            let first_time = times.iter().min_by_key(|(p, _)| *p).map(|(_, t)| (*t).clone());
            let last_time = times.iter().max_by_key(|(p, _)| *p).map(|(_, t)| (*t).clone());
            let mut gaps: Vec<String> = input.gaps.iter().filter(|x| x.source == s).map(gap_node_id).collect();
            gaps.sort();
            gaps.dedup();
            let c = input.completeness.get(&s);
            let status = c.map_or_else(|| "not_declared".to_string(), |c| serde_json::to_value(&c.status).ok().and_then(|v| v.as_str().map(String::from)).unwrap_or_default());
            let (covered_until, reliable, what) = match c.map(|c| &c.status) {
                Some(CompletenessStatus::Complete) => match c.and_then(|c| c.as_of.clone()) {
                    // Knowledge time (ADR-0004): a complete read covers the state only up to its
                    // boundary; before the cutoff, later changes may be unknown.
                    Some(a) if parse_t(a.as_str()).zip(cut).is_some_and(|(a, cut)| a < cut) => (Some(a), false, "complete read whose boundary precedes the cutoff"),
                    _ => (cutoff.clone(), true, "declared complete at the snapshot boundary"),
                },
                Some(CompletenessStatus::Watermark) => {
                    let w = c.and_then(|c| c.watermark.clone());
                    let covers = w.as_deref().and_then(parse_t).zip(cut).is_some_and(|(w, cut)| w >= cut);
                    (w, covers, if covers { "provider watermark at or after the cutoff" } else { "provider watermark before the cutoff: later events may still arrive" })
                }
                Some(CompletenessStatus::Heuristic) => (None, false, "heuristic event-time watermark: not proof of absence"),
                Some(CompletenessStatus::Partial) => (None, false, "partial feed"),
                Some(CompletenessStatus::Gap) => (None, false, "feed has a gap"),
                Some(CompletenessStatus::Unavailable) => (None, false, "source unavailable"),
                Some(CompletenessStatus::Unknown) => (None, false, "completeness unknown"),
                Some(CompletenessStatus::InfraError) => (None, false, "latest read failed (infrastructure error): not a data gap"),
                None => (None, false, "completeness not declared for this source"),
            };
            let mut note = what.to_string();
            if !gaps.is_empty() {
                note.push_str(&format!("; {} declared gap(s)", gaps.len()));
            }
            if let Some(n) = c.and_then(|c| c.note.as_ref()) {
                note.push_str(&format!("; {n}"));
            }
            SourceCoverage {
                status,
                watermark: c.and_then(|c| c.watermark.clone()),
                covered_until,
                clock_uncertainty_ms: c.map(|c| c.clock_uncertainty_ms).filter(|u| *u > 0).unwrap_or_else(|| obs.iter().map(|n| n.uncertainty_ms).max().unwrap_or(0)),
                events: obs.len(),
                first_time,
                last_time,
                absence_is_evidence: reliable && gaps.is_empty(),
                gaps,
                note,
                source: s,
            }
        })
        .collect()
}
