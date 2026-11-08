use crate::build::{Graph, NodeKind};
use serde::{Deserialize, Serialize};
use std::collections::{BTreeMap, BTreeSet};

/// Timeline entry. `layer` is a partial-order depth computed only from strong ordering
/// edges (explicit causation, trace parent, contiguous offsets). Entries on different
/// branches with no strong path between them are incomparable even if their timestamps differ.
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
}

pub fn timeline(g: &Graph) -> Vec<TimelineEntry> {
    let event_like: BTreeSet<&str> = g.nodes.iter().filter(|n| matches!(n.kind, NodeKind::Event | NodeKind::MissingEvent | NodeKind::SnapshotGap)).map(|n| n.id.as_str()).collect();
    let mut preds: BTreeMap<&str, BTreeSet<&str>> = BTreeMap::new();
    for e in g.edges.iter().filter(|e| e.edge_kind.is_order_strong() && !e.is_ambiguous() && !e.conflict_flags.iter().any(|f| f == "cycle")) {
        if event_like.contains(e.src.as_str()) && event_like.contains(e.dst.as_str()) {
            preds.entry(e.dst.as_str()).or_default().insert(e.src.as_str());
        }
    }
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
        })
        .collect();
    out.sort_by(|a, b| (a.layer, &a.source, &a.time, &a.node).cmp(&(b.layer, &b.source, &b.time, &b.node)));
    out
}
