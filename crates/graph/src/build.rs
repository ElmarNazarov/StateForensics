use chrono::{DateTime, Duration, Utc};
use petgraph::algo::tarjan_scc;
use petgraph::graph::DiGraph;
use serde::{Deserialize, Serialize};
use sf_canonical::{CanonicalEvent, sha256_ref};
use sf_diff::Finding;
use std::collections::{BTreeMap, BTreeSet, VecDeque};

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum NodeKind {
    Event,
    Transaction,
    Span,
    EntityVersion,
    RuleOutcome,
    SnapshotGap,
    MissingEvent,
}

#[derive(Debug, Clone, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
pub struct Node {
    pub id: String,
    pub kind: NodeKind,
    #[serde(default)]
    pub source: Option<String>,
    pub label: String,
    #[serde(default)]
    pub time: Option<String>,
    #[serde(default)]
    pub uncertainty_ms: u64,
    #[serde(default)]
    pub refs: Vec<String>,
    #[serde(default)]
    pub attrs: BTreeMap<String, String>,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum EdgeKind {
    Identity,
    Transaction,
    ExplicitCausation,
    TraceParent,
    ObservedPrecedes,
    DependencyHypothesis,
    OffsetContiguous,
    EntityFk,
}

impl EdgeKind {
    pub fn is_causal_strong(self) -> bool {
        matches!(self, EdgeKind::ExplicitCausation | EdgeKind::TraceParent)
    }
    pub fn is_order_strong(self) -> bool {
        matches!(self, EdgeKind::ExplicitCausation | EdgeKind::TraceParent | EdgeKind::OffsetContiguous)
    }
}

#[derive(Debug, Clone, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
pub struct Edge {
    pub src: String,
    pub dst: String,
    pub edge_kind: EdgeKind,
    /// observed | inferred | unknown
    pub confidence: String,
    pub method: String,
    #[serde(default)]
    pub evidence_refs: Vec<String>,
    #[serde(default)]
    pub conflict_flags: Vec<String>,
}

impl Edge {
    /// The edge's endpoints are not uniquely identified (e.g. a causation ref that matches
    /// events of several sources); it neither orders events nor supports a mechanism.
    pub fn is_ambiguous(&self) -> bool {
        self.conflict_flags.iter().any(|f| f == "ambiguous_causation_ref")
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct GapMarker {
    pub source: String,
    pub partition: String,
    pub from: String,
    pub to: String,
    pub reason: String,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct GraphInput {
    pub events: Vec<CanonicalEvent>,
    #[serde(default)]
    pub findings: Vec<Finding>,
    #[serde(default)]
    pub gaps: Vec<GapMarker>,
    /// child logical id → parent logical id
    #[serde(default)]
    pub parents: BTreeMap<String, String>,
    /// Focus: build a bounded subgraph around these logical ids (empty = all).
    #[serde(default)]
    pub focus: Vec<String>,
    #[serde(default = "depth")]
    pub max_depth: usize,
    #[serde(default = "max_nodes")]
    pub max_nodes: usize,
}

fn depth() -> usize {
    6
}
fn max_nodes() -> usize {
    2000
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct Graph {
    pub nodes: Vec<Node>,
    pub edges: Vec<Edge>,
    pub truncated: bool,
    pub cycles: Vec<Vec<String>>,
    pub digest: String,
}

pub fn event_node_id(source: &str, event_id: &str) -> String {
    format!("ev:{source}:{event_id}")
}

/// Index for resolving `causation_ref` values to events.
///
/// A ref of the form `<source>:<event id>` that names an observed event resolves to exactly
/// that event. A bare event id resolves to the events with that id; when events of more than
/// one source carry it, the ref is ambiguous (event ids are only unique within a source).
pub struct CauseIndex<'a> {
    by_id: BTreeMap<&'a str, Vec<&'a CanonicalEvent>>,
    by_source_id: BTreeMap<(&'a str, &'a str), Vec<&'a CanonicalEvent>>,
}

/// Result of resolving one causation ref.
pub struct ResolvedCause<'a> {
    /// Candidate cause events (redeliveries of one source event are all listed).
    pub events: Vec<&'a CanonicalEvent>,
    /// True when a bare id matched events of several sources.
    pub ambiguous: bool,
}

impl<'a> CauseIndex<'a> {
    pub fn new(events: impl IntoIterator<Item = &'a CanonicalEvent>) -> Self {
        let mut by_id: BTreeMap<&str, Vec<&CanonicalEvent>> = BTreeMap::new();
        let mut by_source_id: BTreeMap<(&str, &str), Vec<&CanonicalEvent>> = BTreeMap::new();
        for e in events {
            by_id.entry(e.event_id.as_str()).or_default().push(e);
            by_source_id.entry((e.source.as_str(), e.event_id.as_str())).or_default().push(e);
        }
        CauseIndex { by_id, by_source_id }
    }

    /// A ref is read both as a literal event id and as `<source>:<id>`. When the two readings
    /// name different events (an event id may itself contain ':'), the ref is ambiguous.
    pub fn resolve(&self, cref: &str) -> ResolvedCause<'a> {
        let qualified = cref.split_once(':').and_then(|(src, id)| self.by_source_id.get(&(src, id))).cloned().unwrap_or_default();
        let bare = self.by_id.get(cref).cloned().unwrap_or_default();
        let ident = |e: &&CanonicalEvent| (e.source.clone(), e.event_id.clone());
        let named: BTreeSet<(String, String)> = qualified.iter().map(ident).collect();
        // Redeliveries of one source event are one target; distinct targets make it ambiguous
        // (a bare id naming events of several sources, or both readings naming different events).
        let mut targets = named.clone();
        let mut events = qualified;
        for e in bare {
            if !named.contains(&ident(&e)) {
                targets.insert(ident(&e));
                events.push(e);
            }
        }
        ResolvedCause { ambiguous: targets.len() > 1, events }
    }
}

fn parse_t(s: &str) -> Option<DateTime<Utc>> {
    DateTime::parse_from_rfc3339(s).ok().map(|d| d.with_timezone(&Utc))
}

pub fn build(input: &GraphInput) -> Graph {
    let mut nodes: BTreeMap<String, Node> = BTreeMap::new();
    let mut edges: BTreeSet<Edge> = BTreeSet::new();
    let edge = |src: &str, dst: &str, kind: EdgeKind, conf: &str, method: &str, refs: Vec<String>| Edge {
        src: src.into(),
        dst: dst.into(),
        edge_kind: kind,
        confidence: conf.into(),
        method: method.into(),
        evidence_refs: refs,
        conflict_flags: vec![],
    };

    // Event nodes (redeliveries of the same source event id collapse into one node).
    let mut deliveries: BTreeMap<String, BTreeSet<String>> = BTreeMap::new();
    for e in &input.events {
        let id = event_node_id(&e.source, &e.event_id);
        deliveries.entry(id.clone()).or_default().insert(format!("{}/{}", e.partition, e.offset.clone().unwrap_or_default()));
        nodes.entry(id.clone()).or_insert_with(|| {
            let mut attrs = BTreeMap::new();
            attrs.insert("op".into(), format!("{:?}", e.op).to_uppercase());
            attrs.insert("entity_type".into(), e.entity_type.clone());
            if let Some(s) = e.fields.get("status").and_then(|v| v.as_text()) {
                attrs.insert("status".into(), s.into());
            }
            if let Some(l) = &e.logical_entity_id {
                attrs.insert("logical_id".into(), l.clone());
            }
            Node {
                id: id.clone(),
                kind: NodeKind::Event,
                source: Some(e.source.clone()),
                label: format!("{} {} {}", e.source, format!("{:?}", e.op).to_uppercase(), e.event_id),
                time: e.event_time.clone().or_else(|| Some(e.observed_time.clone())),
                uncertainty_ms: e.clock_uncertainty_ms,
                refs: vec![e.digest.clone()],
                attrs,
            }
        });
    }
    for (id, d) in &deliveries {
        if d.len() > 1
            && let Some(n) = nodes.get_mut(id)
        {
            n.attrs.insert("redelivered".into(), d.iter().cloned().collect::<Vec<_>>().join(","));
        }
    }

    // Logical entity nodes + identity edges.
    for e in &input.events {
        if let Some(lid) = &e.logical_entity_id {
            let ent = format!("ent:{lid}");
            nodes.entry(ent.clone()).or_insert_with(|| Node {
                id: ent.clone(),
                kind: NodeKind::EntityVersion,
                source: None,
                label: lid.clone(),
                time: None,
                uncertainty_ms: 0,
                refs: vec![],
                attrs: BTreeMap::new(),
            });
            edges.insert(edge(&event_node_id(&e.source, &e.event_id), &ent, EdgeKind::Identity, "observed", "logical_entity_id", vec![e.digest.clone()]));
        }
    }
    for (child, parent) in &input.parents {
        let (c, p) = (format!("ent:{child}"), format!("ent:{parent}"));
        if nodes.contains_key(&c) {
            nodes.entry(p.clone()).or_insert_with(|| Node {
                id: p.clone(),
                kind: NodeKind::EntityVersion,
                source: None,
                label: parent.clone(),
                time: None,
                uncertainty_ms: 0,
                refs: vec![],
                attrs: BTreeMap::new(),
            });
            edges.insert(edge(&c, &p, EdgeKind::EntityFk, "observed", "declared parent key", vec![]));
        }
    }

    // Explicit causation (resolved per source, see `CauseIndex`) and trace parents.
    let causes = CauseIndex::new(&input.events);
    let mut span_index: BTreeMap<&str, String> = BTreeMap::new();
    for e in &input.events {
        if let Some(s) = &e.span_ref {
            span_index.insert(s.as_str(), event_node_id(&e.source, &e.event_id));
        }
    }
    for e in &input.events {
        let me = event_node_id(&e.source, &e.event_id);
        if let Some(c) = &e.causation_ref {
            let resolved = causes.resolve(c);
            match resolved.events.as_slice() {
                [_, ..] => {
                    for cause in &resolved.events {
                        let cid = event_node_id(&cause.source, &cause.event_id);
                        let mut ed = if resolved.ambiguous {
                            let mut ed = edge(&cid, &me, EdgeKind::ExplicitCausation, "unknown", "causation_ref matches event ids in several sources", vec![e.digest.clone()]);
                            ed.conflict_flags.push("ambiguous_causation_ref".into());
                            ed
                        } else {
                            edge(&cid, &me, EdgeKind::ExplicitCausation, "observed", "causation_ref", vec![e.digest.clone()])
                        };
                        // Clock conflict: effect stamped before its cause beyond both uncertainties.
                        if let (Some(tc), Some(te)) = (cause.event_time.as_deref().and_then(parse_t), e.event_time.as_deref().and_then(parse_t)) {
                            let slack = Duration::milliseconds((cause.clock_uncertainty_ms + e.clock_uncertainty_ms) as i64);
                            if te + slack < tc {
                                ed.conflict_flags.push("clock_conflict".into());
                            }
                        }
                        edges.insert(ed);
                    }
                }
                [] => {
                    let mid = format!("missing:{c}");
                    nodes.entry(mid.clone()).or_insert_with(|| Node {
                        id: mid.clone(),
                        kind: NodeKind::MissingEvent,
                        source: None,
                        label: format!("referenced cause {c} not observed"),
                        time: None,
                        uncertainty_ms: 0,
                        refs: vec![],
                        attrs: BTreeMap::new(),
                    });
                    edges.insert(edge(&mid, &me, EdgeKind::ExplicitCausation, "unknown", "causation_ref to unobserved event", vec![e.digest.clone()]));
                }
            }
        }
        if let Some(p) = &e.parent_span_ref {
            match span_index.get(p.as_str()) {
                Some(pid) => {
                    edges.insert(edge(pid, &me, EdgeKind::TraceParent, "observed", "parent_span_ref", vec![]));
                }
                None => {
                    let mid = format!("missing-span:{p}");
                    nodes.entry(mid.clone()).or_insert_with(|| Node {
                        id: mid.clone(),
                        kind: NodeKind::MissingEvent,
                        source: None,
                        label: format!("parent span {p} not observed"),
                        time: None,
                        uncertainty_ms: 0,
                        refs: vec![],
                        attrs: BTreeMap::new(),
                    });
                    edges.insert(edge(&mid, &me, EdgeKind::TraceParent, "unknown", "parent span not observed", vec![]));
                }
            }
        }
    }

    // Same transaction (within a source).
    let mut tx: BTreeMap<(String, String), Vec<String>> = BTreeMap::new();
    for e in &input.events {
        if let Some(t) = &e.transaction_ref {
            tx.entry((e.source.clone(), t.clone())).or_default().push(event_node_id(&e.source, &e.event_id));
        }
    }
    for ((src, t), members) in &tx {
        let tid = format!("tx:{src}:{t}");
        nodes.entry(tid.clone()).or_insert_with(|| Node {
            id: tid.clone(),
            kind: NodeKind::Transaction,
            source: Some(src.clone()),
            label: format!("transaction {t}"),
            time: None,
            uncertainty_ms: 0,
            refs: vec![],
            attrs: BTreeMap::new(),
        });
        for m in members {
            edges.insert(edge(&tid, m, EdgeKind::Transaction, "observed", "transaction_ref", vec![]));
        }
    }

    // Contiguous offsets within a partition.
    let mut parts: BTreeMap<(String, String), BTreeMap<u128, String>> = BTreeMap::new();
    for e in &input.events {
        if let Some(o) = e.offset.as_deref().and_then(|o| o.parse::<u128>().ok()) {
            parts.entry((e.source.clone(), e.partition.clone())).or_default().insert(o, event_node_id(&e.source, &e.event_id));
        }
    }
    for offs in parts.values() {
        let v: Vec<(&u128, &String)> = offs.iter().collect();
        for w in v.windows(2) {
            if *w[1].0 == *w[0].0 + 1 && w[0].1 != w[1].1 {
                edges.insert(edge(w[0].1, w[1].1, EdgeKind::OffsetContiguous, "observed", "contiguous partition offset", vec![]));
            }
        }
    }

    // Declared gaps from ingestion.
    for g in &input.gaps {
        let gid = format!("gap:{}:{}:{}-{}", g.source, g.partition, g.from, g.to);
        let mut attrs = BTreeMap::new();
        attrs.insert("reason".into(), g.reason.clone());
        nodes.entry(gid.clone()).or_insert_with(|| Node {
            id: gid.clone(),
            kind: NodeKind::SnapshotGap,
            source: Some(g.source.clone()),
            label: format!("gap {}/{} {}..{}", g.source, g.partition, g.from, g.to),
            time: None,
            uncertainty_ms: 0,
            refs: vec![],
            attrs,
        });
        if let (Ok(f), Some(offs)) = (g.from.parse::<u128>(), parts.get(&(g.source.clone(), g.partition.clone())))
            && let Some((_, before)) = offs.range(..f).next_back()
        {
            edges.insert(edge(before, &gid, EdgeKind::OffsetContiguous, "unknown", "events missing after this offset", vec![]));
        }
    }

    // Weak timing edges between events of the same entity in different sources.
    let mut per_entity: BTreeMap<&str, Vec<&CanonicalEvent>> = BTreeMap::new();
    for e in &input.events {
        if let Some(l) = &e.logical_entity_id {
            per_entity.entry(l.as_str()).or_default().push(e);
        }
    }
    for evs in per_entity.values() {
        for a in evs {
            for b in evs {
                if a.source == b.source {
                    continue;
                }
                let (Some(ta), Some(tb)) = (a.event_time.as_deref().or(Some(&a.observed_time)).and_then(parse_t), b.event_time.as_deref().or(Some(&b.observed_time)).and_then(parse_t)) else {
                    continue;
                };
                let slack = Duration::milliseconds((a.clock_uncertainty_ms + b.clock_uncertainty_ms) as i64);
                if ta + slack < tb {
                    edges.insert(edge(
                        &event_node_id(&a.source, &a.event_id),
                        &event_node_id(&b.source, &b.event_id),
                        EdgeKind::ObservedPrecedes,
                        "inferred",
                        "timestamp order beyond clock uncertainty (not causation)",
                        vec![],
                    ));
                }
            }
        }
    }

    // Rule outcomes.
    for f in &input.findings {
        let fid = format!("rule:{}", f.finding_id);
        let mut attrs = BTreeMap::new();
        attrs.insert("category".into(), format!("{:?}", f.category));
        attrs.insert("rule".into(), format!("{}@{}", f.rule_id, f.rule_version));
        nodes.insert(
            fid.clone(),
            Node {
                id: fid.clone(),
                kind: NodeKind::RuleOutcome,
                source: None,
                label: format!("{} {:?}", f.rule_id, f.category),
                time: Some(f.cutoff.clone()),
                uncertainty_ms: 0,
                refs: vec![f.signature.clone()],
                attrs,
            },
        );
        let ent = format!("ent:{}", f.logical_id);
        nodes.entry(ent.clone()).or_insert_with(|| Node {
            id: ent.clone(),
            kind: NodeKind::EntityVersion,
            source: None,
            label: f.logical_id.clone(),
            time: None,
            uncertainty_ms: 0,
            refs: vec![],
            attrs: BTreeMap::new(),
        });
        edges.insert(edge(&ent, &fid, EdgeKind::Identity, "observed", "rule evaluated on entity", vec![f.signature.clone()]));
    }

    let mut g = Graph { nodes: nodes.into_values().collect(), edges: edges.into_iter().collect(), ..Default::default() };
    mark_cycles(&mut g);
    if !input.focus.is_empty() {
        g = subgraph(&g, &input.focus.iter().map(|l| format!("ent:{l}")).collect::<Vec<_>>(), input.max_depth, input.max_nodes);
    } else if g.nodes.len() > input.max_nodes {
        g.truncated = true;
        let keep: BTreeSet<String> = g.nodes.iter().take(input.max_nodes).map(|n| n.id.clone()).collect();
        g.nodes.retain(|n| keep.contains(&n.id));
        g.edges.retain(|e| keep.contains(&e.src) && keep.contains(&e.dst));
    }
    g.digest = sha256_ref(&(&g.nodes, &g.edges));
    g
}

fn mark_cycles(g: &mut Graph) {
    let mut pg: DiGraph<&str, ()> = DiGraph::new();
    let idx: BTreeMap<&str, _> = g.nodes.iter().map(|n| (n.id.as_str(), pg.add_node(n.id.as_str()))).collect();
    for e in g.edges.iter().filter(|e| e.edge_kind.is_causal_strong() && !e.is_ambiguous()) {
        if let (Some(a), Some(b)) = (idx.get(e.src.as_str()), idx.get(e.dst.as_str())) {
            pg.add_edge(*a, *b, ());
        }
    }
    let mut cycles = Vec::new();
    for scc in tarjan_scc(&pg) {
        if scc.len() > 1 {
            let mut ids: Vec<String> = scc.iter().map(|i| pg[*i].to_string()).collect();
            ids.sort();
            cycles.push(ids);
        }
    }
    for c in &cycles {
        let set: BTreeSet<&String> = c.iter().collect();
        for e in g.edges.iter_mut().filter(|e| e.edge_kind.is_causal_strong() && !e.is_ambiguous() && set.contains(&e.src) && set.contains(&e.dst)) {
            if !e.conflict_flags.contains(&"cycle".to_string()) {
                e.conflict_flags.push("cycle".into());
            }
        }
    }
    cycles.sort();
    g.cycles = cycles;
}

/// Bounded BFS (undirected) from focus nodes.
pub fn subgraph(g: &Graph, focus: &[String], max_depth: usize, max_nodes: usize) -> Graph {
    let mut adj: BTreeMap<&str, Vec<&str>> = BTreeMap::new();
    for e in &g.edges {
        adj.entry(e.src.as_str()).or_default().push(e.dst.as_str());
        adj.entry(e.dst.as_str()).or_default().push(e.src.as_str());
    }
    let mut seen: BTreeSet<&str> = BTreeSet::new();
    let mut q: VecDeque<(&str, usize)> = VecDeque::new();
    for f in focus {
        if let Some(n) = g.nodes.iter().find(|n| &n.id == f) {
            seen.insert(n.id.as_str());
            q.push_back((n.id.as_str(), 0));
        }
    }
    let mut truncated = false;
    while let Some((n, d)) = q.pop_front() {
        if d >= max_depth {
            continue;
        }
        for m in adj.get(n).map(Vec::as_slice).unwrap_or(&[]) {
            if seen.len() >= max_nodes {
                truncated = true;
                break;
            }
            if seen.insert(m) {
                q.push_back((m, d + 1));
            }
        }
    }
    let nodes: Vec<Node> = g.nodes.iter().filter(|n| seen.contains(n.id.as_str())).cloned().collect();
    let edges: Vec<Edge> = g.edges.iter().filter(|e| seen.contains(e.src.as_str()) && seen.contains(e.dst.as_str())).cloned().collect();
    let cycles = g.cycles.iter().filter(|c| c.iter().all(|i| seen.contains(i.as_str()))).cloned().collect();
    Graph { nodes, edges, truncated, cycles, digest: String::new() }
}
