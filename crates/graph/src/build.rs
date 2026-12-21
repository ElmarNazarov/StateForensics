use crate::timeline::{SourceCoverage, coverage};
use chrono::{DateTime, Duration, Utc};
use petgraph::algo::tarjan_scc;
use petgraph::graph::DiGraph;
use serde::{Deserialize, Serialize};
use sf_canonical::{CanonicalEvent, Op, parse_instant, sha256_ref};
use sf_diff::Finding;
use sf_diff::reconcile::Completeness;
use std::collections::{BTreeMap, BTreeSet, VecDeque};

/// Node types of §8.4: source record/state/event/transaction, request/span, queue message,
/// handler, logical entity version, rule outcome, snapshot gap, plus the explicit placeholders
/// for referenced-but-unobserved events and correlation groups.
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
    /// A row read from a source snapshot (op SNAPSHOT).
    SourceRecord,
    /// An observed current state without change semantics (op OBSERVE, e.g. a file row).
    State,
    /// A message staged for publication (an outbox row).
    QueueMessage,
    /// A processing handler named by the event (`handler` field).
    Handler,
    /// A correlation id shared by events (a group, not an ordering).
    Correlation,
}

impl NodeKind {
    /// Nodes placed on the timeline: observations and the explicit gaps between them.
    pub fn is_event_like(self) -> bool {
        matches!(self, NodeKind::Event | NodeKind::SourceRecord | NodeKind::State | NodeKind::QueueMessage | NodeKind::MissingEvent | NodeKind::SnapshotGap)
    }
    /// An observed record of a source (not a declared gap or a missing reference).
    pub fn is_observation(self) -> bool {
        matches!(self, NodeKind::Event | NodeKind::SourceRecord | NodeKind::State | NodeKind::QueueMessage)
    }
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
    /// Event → correlation group (membership; no order, no causation).
    Correlation,
    /// Event → request/span or trace (membership; no order, no causation).
    TraceMember,
    /// Producer → consumer: the consumer's correlation ref names the producing event.
    ProducerConsumer,
    /// Business change → outbox row committed in the same transaction.
    Outbox,
    /// Event → handler that processed it (membership).
    HandledBy,
}

impl EdgeKind {
    /// Explicit cause → effect links (spec §8.4 strong edges that carry direction).
    pub fn is_causal_strong(self) -> bool {
        matches!(self, EdgeKind::ExplicitCausation | EdgeKind::TraceParent | EdgeKind::ProducerConsumer | EdgeKind::Outbox)
    }
    /// Edges that order events: explicit causation plus contiguous offsets within a partition.
    pub fn is_order_strong(self) -> bool {
        self.is_causal_strong() || self == EdgeKind::OffsetContiguous
    }
    /// Weak edges: timing or context only, always labelled `inferred` (hypotheses).
    pub fn is_weak(self) -> bool {
        matches!(self, EdgeKind::ObservedPrecedes | EdgeKind::DependencyHypothesis)
    }
    pub fn default_direction(self) -> Direction {
        match self {
            EdgeKind::ExplicitCausation | EdgeKind::TraceParent | EdgeKind::ProducerConsumer | EdgeKind::Outbox | EdgeKind::DependencyHypothesis => Direction::CauseToEffect,
            EdgeKind::ObservedPrecedes | EdgeKind::OffsetContiguous => Direction::EarlierToLater,
            EdgeKind::Identity => Direction::ObservationToEntity,
            EdgeKind::Transaction => Direction::GroupToMember,
            EdgeKind::EntityFk => Direction::ChildToParent,
            EdgeKind::Correlation | EdgeKind::TraceMember | EdgeKind::HandledBy => Direction::MemberToGroup,
        }
    }
}

/// What the edge direction means (§8.4: direction reflects semantics; identity is not
/// causality, observed precedence is not cause).
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum Direction {
    CauseToEffect,
    EarlierToLater,
    ObservationToEntity,
    SubjectToOutcome,
    GroupToMember,
    MemberToGroup,
    ChildToParent,
}

/// Clock validity of an edge between two observed events, from their event times and clock
/// uncertainties.
#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum ClockValidity {
    /// The source is stamped before the destination by more than both uncertainties.
    Consistent,
    /// The stamps are closer than both uncertainties: the clocks cannot order them.
    WithinUncertainty,
    /// The destination is stamped before the source by more than both uncertainties.
    Conflict,
    /// An endpoint has no event time.
    Unknown,
}

#[derive(Debug, Clone, Copy, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
#[serde(rename_all = "snake_case")]
pub enum CrosswalkValidity {
    /// The event time lies within the crosswalk entry's validity.
    Valid,
    /// The event time lies outside the entry's validity beyond the clock uncertainty.
    OutsideValidity,
    /// Identity came from keys, not from a crosswalk entry.
    NotApplicable,
    /// A validity bound or the event time cannot be read.
    Unknown,
}

/// Crosswalk provenance of an identity edge.
#[derive(Debug, Clone, PartialEq, Eq, PartialOrd, Ord, Serialize, Deserialize)]
pub struct CrosswalkCheck {
    pub validity: CrosswalkValidity,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub revision: Option<u64>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub valid_from: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub valid_to: Option<String>,
}

/// EvidenceEdge (§7): endpoints, kind, supporting refs, method, direction, confidence class,
/// clock and crosswalk validity, conflict flags.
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
    pub direction: Direction,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub clock: Option<ClockValidity>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub crosswalk: Option<CrosswalkCheck>,
}

impl Edge {
    /// The edge's endpoints are not uniquely identified (e.g. a causation or correlation ref
    /// that matches events of several sources); it neither orders events nor supports a mechanism.
    pub fn is_ambiguous(&self) -> bool {
        self.conflict_flags.iter().any(|f| f.starts_with("ambiguous_"))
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

/// How the pipeline attached one event to its logical entity (identity provenance).
#[derive(Debug, Clone, PartialEq, Eq, Serialize, Deserialize)]
pub struct IdentityLink {
    pub source: String,
    pub event_id: String,
    pub logical_id: String,
    /// exact | composite | crosswalk | ...
    pub method: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub valid_from: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub valid_to: Option<String>,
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
    /// Identity provenance per event (from the pipeline); without it identity edges claim no
    /// crosswalk validity.
    #[serde(default)]
    pub identity: Vec<IdentityLink>,
    /// Crosswalk revision the identity links were resolved with.
    #[serde(default)]
    pub crosswalk_revision: Option<u64>,
    /// Per-source completeness (as given to reconciliation), for timeline coverage.
    #[serde(default)]
    pub completeness: BTreeMap<String, Completeness>,
    /// Evaluation cutoff (RFC 3339); defaults to the first finding's comparable cutoff.
    #[serde(default)]
    pub cutoff: Option<String>,
    /// Entity types whose rows are outbox messages.
    #[serde(default = "outbox_types")]
    pub outbox_entity_types: Vec<String>,
    /// Largest correlation/trace group for which pairwise dependency hypotheses are emitted.
    #[serde(default = "context_cap")]
    pub max_context_members: usize,
    /// The caller already bounded the evidence (e.g. a capped investigation focus).
    #[serde(default)]
    pub input_truncated: bool,
}

fn depth() -> usize {
    6
}
fn max_nodes() -> usize {
    2000
}
fn outbox_types() -> Vec<String> {
    vec!["outbox".into()]
}
fn context_cap() -> usize {
    50
}

impl Default for GraphInput {
    fn default() -> Self {
        GraphInput {
            events: vec![],
            findings: vec![],
            gaps: vec![],
            parents: BTreeMap::new(),
            focus: vec![],
            max_depth: depth(),
            max_nodes: max_nodes(),
            identity: vec![],
            crosswalk_revision: None,
            completeness: BTreeMap::new(),
            cutoff: None,
            outbox_entity_types: outbox_types(),
            max_context_members: context_cap(),
            input_truncated: false,
        }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct Graph {
    pub nodes: Vec<Node>,
    pub edges: Vec<Edge>,
    pub truncated: bool,
    pub cycles: Vec<Vec<String>>,
    /// sha256 over nodes and edges.
    pub digest: String,
    /// Per-source coverage of the evidence (not part of the digest; derived from the
    /// completeness map and the declared gaps).
    #[serde(default)]
    pub coverage: Vec<SourceCoverage>,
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

fn mk(src: &str, dst: &str, kind: EdgeKind, conf: &str, method: &str, refs: Vec<String>) -> Edge {
    Edge {
        src: src.into(),
        dst: dst.into(),
        edge_kind: kind,
        confidence: conf.into(),
        method: method.into(),
        evidence_refs: refs,
        conflict_flags: vec![],
        direction: kind.default_direction(),
        clock: None,
        crosswalk: None,
    }
}

fn plain_node(id: &str, kind: NodeKind, source: Option<&str>, label: String, attrs: BTreeMap<String, String>) -> Node {
    Node { id: id.into(), kind, source: source.map(Into::into), label, time: None, uncertainty_ms: 0, refs: vec![], attrs }
}

/// Validity of a crosswalk entry at the event's time, with the event clock's uncertainty.
fn crosswalk_validity(e: &CanonicalEvent, from: Option<&str>, to: Option<&str>) -> CrosswalkValidity {
    let bound = |b: Option<&str>| b.map(parse_instant);
    let (from, to) = (bound(from), bound(to));
    if matches!(from, Some(None)) || matches!(to, Some(None)) {
        return CrosswalkValidity::Unknown;
    }
    let Some(t) = e.event_time.as_deref().or(Some(e.observed_time.as_str())).and_then(parse_t) else {
        return CrosswalkValidity::Unknown;
    };
    let unc = Duration::milliseconds(e.clock_uncertainty_ms as i64);
    let before = from.flatten().is_some_and(|f| t + unc < f);
    let after = to.flatten().is_some_and(|to| t - unc >= to);
    if before || after { CrosswalkValidity::OutsideValidity } else { CrosswalkValidity::Valid }
}

pub fn build(input: &GraphInput) -> Graph {
    let mut nodes: BTreeMap<String, Node> = BTreeMap::new();
    let mut edges: BTreeSet<Edge> = BTreeSet::new();
    let is_outbox = |e: &CanonicalEvent| {
        let t = e.entity_type.to_ascii_lowercase();
        input.outbox_entity_types.iter().map(|o| o.to_ascii_lowercase()).any(|o| t == o || t.ends_with(&format!("_{o}")) || t.ends_with(&format!(".{o}")))
    };

    // Event nodes (redeliveries of the same source event id collapse into one node).
    let mut deliveries: BTreeMap<String, BTreeSet<String>> = BTreeMap::new();
    // First observation of each event node: event time (for clock checks) and uncertainty.
    let mut stamp: BTreeMap<String, (Option<DateTime<Utc>>, u64)> = BTreeMap::new();
    for e in &input.events {
        let id = event_node_id(&e.source, &e.event_id);
        deliveries.entry(id.clone()).or_default().insert(format!("{}/{}", e.partition, e.offset.clone().unwrap_or_default()));
        stamp.entry(id.clone()).or_insert((e.event_time.as_deref().and_then(parse_t), e.clock_uncertainty_ms));
        nodes.entry(id.clone()).or_insert_with(|| {
            let outbox = is_outbox(e);
            let mut attrs = BTreeMap::new();
            attrs.insert("op".into(), format!("{:?}", e.op).to_uppercase());
            attrs.insert("entity_type".into(), e.entity_type.clone());
            if let Some(s) = e.fields.get("status").and_then(|v| v.as_text()) {
                attrs.insert("status".into(), s.into());
            }
            if let Some(l) = &e.logical_entity_id {
                attrs.insert("logical_id".into(), l.clone());
            }
            if outbox {
                attrs.insert("role".into(), "outbox".into());
            }
            let kind = if outbox {
                NodeKind::QueueMessage
            } else {
                match e.op {
                    Op::Snapshot => NodeKind::SourceRecord,
                    Op::Observe => NodeKind::State,
                    _ => NodeKind::Event,
                }
            };
            Node {
                id: id.clone(),
                kind,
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
        if let Some(n) = nodes.get_mut(id) {
            if d.len() > 1 {
                n.attrs.insert("redelivered".into(), d.iter().cloned().collect::<Vec<_>>().join(","));
            }
            n.attrs.insert("positions".into(), d.iter().map(|p| p.trim_end_matches('/').to_string()).collect::<Vec<_>>().join(","));
        }
    }

    // Logical entity nodes + identity edges (with crosswalk provenance when the pipeline gave it).
    let links: BTreeMap<(&str, &str), &IdentityLink> = input.identity.iter().map(|l| ((l.source.as_str(), l.event_id.as_str()), l)).collect();
    for e in &input.events {
        if let Some(lid) = &e.logical_entity_id {
            let ent = format!("ent:{lid}");
            nodes.entry(ent.clone()).or_insert_with(|| plain_node(&ent, NodeKind::EntityVersion, None, lid.clone(), BTreeMap::new()));
            let link = links.get(&(e.source.as_str(), e.event_id.as_str())).filter(|l| &l.logical_id == lid);
            let method = link.map_or_else(|| "logical_entity_id".to_string(), |l| format!("logical_entity_id via {}", l.method));
            let mut ed = mk(&event_node_id(&e.source, &e.event_id), &ent, EdgeKind::Identity, "observed", &method, vec![e.digest.clone()]);
            if let Some(l) = link {
                ed.crosswalk = Some(if l.method == "crosswalk" {
                    let validity = crosswalk_validity(e, l.valid_from.as_deref(), l.valid_to.as_deref());
                    if validity == CrosswalkValidity::OutsideValidity {
                        ed.conflict_flags.push("crosswalk_invalid".into());
                    }
                    CrosswalkCheck { validity, revision: input.crosswalk_revision, valid_from: l.valid_from.clone(), valid_to: l.valid_to.clone() }
                } else {
                    CrosswalkCheck { validity: CrosswalkValidity::NotApplicable, revision: None, valid_from: None, valid_to: None }
                });
            }
            edges.insert(ed);
        }
    }
    // Entity versions: the position of each event along its partition's offsets, per source.
    let mut versions: BTreeMap<(&str, &str, &str), BTreeMap<u128, String>> = BTreeMap::new();
    let mut per_source: BTreeMap<(&str, &str), BTreeSet<String>> = BTreeMap::new();
    for e in &input.events {
        if let Some(lid) = &e.logical_entity_id {
            let id = event_node_id(&e.source, &e.event_id);
            per_source.entry((lid.as_str(), e.source.as_str())).or_default().insert(id.clone());
            if let Some(o) = e.offset.as_deref().and_then(|o| o.parse::<u128>().ok()) {
                versions.entry((lid.as_str(), e.source.as_str(), e.partition.as_str())).or_default().entry(o).or_insert(id);
            }
        }
    }
    for seq in versions.values() {
        let mut seen = BTreeSet::new();
        for id in seq.values() {
            if !seen.insert(id.as_str()) {
                continue;
            }
            let version = seen.len().to_string();
            if let Some(n) = nodes.get_mut(id) {
                n.attrs.entry("entity_version".into()).or_insert(version);
            }
        }
    }
    for ((lid, src), ids) in &per_source {
        if let Some(n) = nodes.get_mut(&format!("ent:{lid}")) {
            n.attrs.insert(format!("versions:{src}"), ids.len().to_string());
        }
    }
    for (child, parent) in &input.parents {
        let (c, p) = (format!("ent:{child}"), format!("ent:{parent}"));
        if nodes.contains_key(&c) {
            nodes.entry(p.clone()).or_insert_with(|| plain_node(&p, NodeKind::EntityVersion, None, parent.clone(), BTreeMap::new()));
            edges.insert(mk(&c, &p, EdgeKind::EntityFk, "observed", "declared parent key", vec![]));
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
                        let ed = if resolved.ambiguous {
                            let mut ed = mk(&cid, &me, EdgeKind::ExplicitCausation, "unknown", "causation_ref matches event ids in several sources", vec![e.digest.clone()]);
                            ed.conflict_flags.push("ambiguous_causation_ref".into());
                            ed
                        } else {
                            mk(&cid, &me, EdgeKind::ExplicitCausation, "observed", "causation_ref", vec![e.digest.clone()])
                        };
                        edges.insert(ed);
                    }
                }
                [] => {
                    let mid = format!("missing:{c}");
                    nodes.entry(mid.clone()).or_insert_with(|| plain_node(&mid, NodeKind::MissingEvent, None, format!("referenced cause {c} not observed"), BTreeMap::new()));
                    edges.insert(mk(&mid, &me, EdgeKind::ExplicitCausation, "unknown", "causation_ref to unobserved event", vec![e.digest.clone()]));
                }
            }
        }
        if let Some(p) = &e.parent_span_ref {
            match span_index.get(p.as_str()) {
                Some(pid) => {
                    edges.insert(mk(pid, &me, EdgeKind::TraceParent, "observed", "parent_span_ref", vec![]));
                }
                None => {
                    let mid = format!("missing-span:{p}");
                    nodes.entry(mid.clone()).or_insert_with(|| plain_node(&mid, NodeKind::MissingEvent, None, format!("parent span {p} not observed"), BTreeMap::new()));
                    edges.insert(mk(&mid, &me, EdgeKind::TraceParent, "unknown", "parent span not observed", vec![]));
                }
            }
        }
    }

    // Correlation groups (membership) and producer → consumer links: a correlation ref that
    // names an observed event is an explicit reference to the producer; a correlation id
    // shared by events is context only.
    let mut groups: BTreeMap<String, BTreeSet<String>> = BTreeMap::new();
    for e in &input.events {
        let me = event_node_id(&e.source, &e.event_id);
        let Some(c) = &e.correlation_ref else { continue };
        let hub = format!("corr:{c}");
        nodes.entry(hub.clone()).or_insert_with(|| plain_node(&hub, NodeKind::Correlation, None, format!("correlation {c}"), BTreeMap::new()));
        edges.insert(mk(&me, &hub, EdgeKind::Correlation, "observed", "correlation_ref", vec![e.digest.clone()]));
        groups.entry(hub).or_default().insert(me.clone());
        if e.causation_ref.as_deref() == Some(c.as_str()) {
            continue; // already an explicit causation edge
        }
        let resolved = causes.resolve(c);
        let producers: BTreeMap<String, &CanonicalEvent> = resolved.events.iter().map(|p| (event_node_id(&p.source, &p.event_id), *p)).filter(|(id, _)| id != &me).collect();
        for (pid, p) in &producers {
            let ed = if resolved.ambiguous {
                let mut ed = mk(pid, &me, EdgeKind::ProducerConsumer, "unknown", "correlation_ref matches event ids in several sources", vec![e.digest.clone()]);
                ed.conflict_flags.push("ambiguous_correlation_ref".into());
                ed
            } else if is_outbox(p) {
                mk(pid, &me, EdgeKind::ProducerConsumer, "observed", "correlation_ref names the outbox message (producer → consumer)", vec![e.digest.clone()])
            } else {
                mk(pid, &me, EdgeKind::ProducerConsumer, "observed", "correlation_ref names the producer event (producer → consumer)", vec![e.digest.clone()])
            };
            edges.insert(ed);
        }
    }

    // Requests/spans: span nodes and trace groups (membership; only parent spans order).
    for e in &input.events {
        let me = event_node_id(&e.source, &e.event_id);
        if let Some(s) = &e.span_ref {
            let sid = format!("span:{s}");
            nodes.entry(sid.clone()).or_insert_with(|| {
                let mut attrs = BTreeMap::from([("role".to_string(), "span".to_string())]);
                if let Some(t) = &e.trace_ref {
                    attrs.insert("trace".into(), t.clone());
                }
                if let Some(p) = &e.parent_span_ref {
                    attrs.insert("parent_span".into(), p.clone());
                }
                plain_node(&sid, NodeKind::Span, None, format!("span {s}"), attrs)
            });
            edges.insert(mk(&me, &sid, EdgeKind::TraceMember, "observed", "span_ref", vec![e.digest.clone()]));
        }
        if let Some(t) = &e.trace_ref {
            let tid = format!("trace:{t}");
            nodes.entry(tid.clone()).or_insert_with(|| plain_node(&tid, NodeKind::Span, None, format!("trace {t}"), BTreeMap::from([("role".to_string(), "trace".to_string())])));
            edges.insert(mk(&me, &tid, EdgeKind::TraceMember, "observed", "trace_ref", vec![e.digest.clone()]));
            groups.entry(tid).or_default().insert(me.clone());
        }
        if let Some(h) = e.fields.get("handler").and_then(|v| v.as_text()).filter(|h| !h.is_empty()) {
            let hid = format!("handler:{}:{h}", e.source);
            nodes.entry(hid.clone()).or_insert_with(|| plain_node(&hid, NodeKind::Handler, Some(e.source.as_str()), format!("handler {h}"), BTreeMap::new()));
            edges.insert(mk(&me, &hid, EdgeKind::HandledBy, "observed", "handler field", vec![e.digest.clone()]));
        }
    }

    // Same transaction (within a source); an outbox row in it is the message the business
    // change produced.
    let mut tx: BTreeMap<(String, String), Vec<&CanonicalEvent>> = BTreeMap::new();
    for e in &input.events {
        if let Some(t) = &e.transaction_ref {
            tx.entry((e.source.clone(), t.clone())).or_default().push(e);
        }
    }
    for ((src, t), members) in &tx {
        let tid = format!("tx:{src}:{t}");
        nodes.entry(tid.clone()).or_insert_with(|| plain_node(&tid, NodeKind::Transaction, Some(src.as_str()), format!("transaction {t}"), BTreeMap::new()));
        for m in members {
            edges.insert(mk(&tid, &event_node_id(&m.source, &m.event_id), EdgeKind::Transaction, "observed", "transaction_ref", vec![]));
        }
        for o in members.iter().filter(|m| is_outbox(m)) {
            let oid = event_node_id(&o.source, &o.event_id);
            for b in members.iter().filter(|m| !is_outbox(m)) {
                edges.insert(mk(&event_node_id(&b.source, &b.event_id), &oid, EdgeKind::Outbox, "observed", "outbox row committed in the business change's transaction", vec![o.digest.clone()]));
            }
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
                edges.insert(mk(w[0].1, w[1].1, EdgeKind::OffsetContiguous, "observed", "contiguous partition offset", vec![]));
            }
        }
    }

    // Declared gaps from ingestion.
    for g in &input.gaps {
        let gid = gap_node_id(g);
        let attrs = BTreeMap::from([("reason".to_string(), g.reason.clone()), ("partition".to_string(), g.partition.clone()), ("from".to_string(), g.from.clone()), ("to".to_string(), g.to.clone())]);
        nodes.entry(gid.clone()).or_insert_with(|| plain_node(&gid, NodeKind::SnapshotGap, Some(g.source.as_str()), format!("gap {}/{} {}..{}", g.source, g.partition, g.from, g.to), attrs));
        if let (Ok(f), Some(offs)) = (g.from.parse::<u128>(), parts.get(&(g.source.clone(), g.partition.clone())))
            && let Some((_, before)) = offs.range(..f).next_back()
        {
            edges.insert(mk(before, &gid, EdgeKind::OffsetContiguous, "unknown", "events missing after this offset", vec![]));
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
                    edges.insert(mk(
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

    // Dependency hypotheses: events sharing only a correlation/trace context, in different
    // sources, with no explicit causal link, ordered by time beyond both uncertainties. These
    // are labelled hypotheses (inferred), never causal evidence. Groups above the cap emit none.
    let strong_pairs: BTreeSet<(String, String)> = edges.iter().filter(|e| e.edge_kind.is_causal_strong()).flat_map(|e| [(e.src.clone(), e.dst.clone()), (e.dst.clone(), e.src.clone())]).collect();
    let mut first: BTreeMap<String, &CanonicalEvent> = BTreeMap::new();
    for e in &input.events {
        first.entry(event_node_id(&e.source, &e.event_id)).or_insert(e);
    }
    let mut hypothesised: BTreeSet<(String, String)> = BTreeSet::new();
    for (hub, members) in &groups {
        if members.len() > input.max_context_members {
            if let Some(n) = nodes.get_mut(hub) {
                n.attrs.insert("context_hypotheses".into(), "capped".into());
            }
            continue;
        }
        for a in members {
            for b in members {
                let (ea, eb) = (first[a], first[b]);
                if ea.source == eb.source || strong_pairs.contains(&(a.clone(), b.clone())) || hypothesised.contains(&(a.clone(), b.clone())) {
                    continue;
                }
                let (Some(ta), Some(tb)) = (ea.event_time.as_deref().or(Some(&ea.observed_time)).and_then(parse_t), eb.event_time.as_deref().or(Some(&eb.observed_time)).and_then(parse_t)) else {
                    continue;
                };
                let slack = Duration::milliseconds((ea.clock_uncertainty_ms + eb.clock_uncertainty_ms) as i64);
                if ta + slack < tb {
                    let ctx = if hub.starts_with("corr:") { "correlation" } else { "trace" };
                    edges.insert(mk(a, b, EdgeKind::DependencyHypothesis, "inferred", &format!("shared {ctx} context and time order (hypothesis, not causation)"), vec![]));
                    hypothesised.insert((a.clone(), b.clone()));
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
        nodes.entry(ent.clone()).or_insert_with(|| plain_node(&ent, NodeKind::EntityVersion, None, f.logical_id.clone(), BTreeMap::new()));
        let mut ed = mk(&ent, &fid, EdgeKind::Identity, "observed", "rule evaluated on entity", vec![f.signature.clone()]);
        ed.direction = Direction::SubjectToOutcome;
        edges.insert(ed);
    }

    let mut g = Graph { nodes: nodes.into_values().collect(), edges: edges.into_iter().collect(), ..Default::default() };
    annotate_clocks(&mut g, &stamp);
    mark_cycles(&mut g);
    if !input.focus.is_empty() {
        g = subgraph(&g, &input.focus.iter().map(|l| format!("ent:{l}")).collect::<Vec<_>>(), input.max_depth, input.max_nodes);
    } else if g.nodes.len() > input.max_nodes {
        g.truncated = true;
        let keep: BTreeSet<String> = g.nodes.iter().take(input.max_nodes).map(|n| n.id.clone()).collect();
        g.nodes.retain(|n| keep.contains(&n.id));
        g.edges.retain(|e| keep.contains(&e.src) && keep.contains(&e.dst));
    }
    g.truncated |= input.input_truncated;
    g.digest = sha256_ref(&(&g.nodes, &g.edges));
    g.coverage = coverage(&g, input);
    g
}

pub(crate) fn gap_node_id(g: &GapMarker) -> String {
    format!("gap:{}:{}:{}-{}", g.source, g.partition, g.from, g.to)
}

/// Clock validity of ordering and weak edges between observed events. A causal or sequence
/// edge whose destination is stamped before its source beyond both uncertainties is flagged
/// `clock_conflict` (the edge stays; the clocks are unreliable).
fn annotate_clocks(g: &mut Graph, stamp: &BTreeMap<String, (Option<DateTime<Utc>>, u64)>) {
    for e in g.edges.iter_mut().filter(|e| e.edge_kind.is_order_strong() || e.edge_kind.is_weak()) {
        let (Some((ta, ua)), Some((tb, ub))) = (stamp.get(&e.src), stamp.get(&e.dst)) else { continue };
        let validity = match (ta, tb) {
            (Some(ta), Some(tb)) => {
                let slack = Duration::milliseconds((ua + ub) as i64);
                if *tb + slack < *ta {
                    ClockValidity::Conflict
                } else if *ta + slack < *tb {
                    ClockValidity::Consistent
                } else {
                    ClockValidity::WithinUncertainty
                }
            }
            _ => ClockValidity::Unknown,
        };
        e.clock = Some(validity);
        if validity == ClockValidity::Conflict && e.edge_kind.is_order_strong() && !e.conflict_flags.iter().any(|f| f == "clock_conflict") {
            e.conflict_flags.push("clock_conflict".into());
        }
    }
}

/// Strongly connected components of the ordering relation (explicit causation and partition
/// sequence, unambiguous edges): such evidence contradicts itself, so every ordering edge
/// inside a component is flagged `cycle` (never dropped) and the component is reported.
fn mark_cycles(g: &mut Graph) {
    let mut pg: DiGraph<&str, ()> = DiGraph::new();
    let idx: BTreeMap<&str, _> = g.nodes.iter().map(|n| (n.id.as_str(), pg.add_node(n.id.as_str()))).collect();
    let ordering = |e: &Edge| e.edge_kind.is_order_strong() && !e.is_ambiguous();
    let mut self_loops: BTreeSet<&str> = BTreeSet::new();
    for e in g.edges.iter().filter(|e| ordering(e)) {
        if let (Some(a), Some(b)) = (idx.get(e.src.as_str()), idx.get(e.dst.as_str())) {
            pg.add_edge(*a, *b, ());
            if a == b {
                self_loops.insert(e.src.as_str());
            }
        }
    }
    let mut cycles = Vec::new();
    for scc in tarjan_scc(&pg) {
        if scc.len() > 1 || self_loops.contains(pg[scc[0]]) {
            let mut ids: Vec<String> = scc.iter().map(|i| pg[*i].to_string()).collect();
            ids.sort();
            cycles.push(ids);
        }
    }
    let component: BTreeMap<String, usize> = cycles.iter().enumerate().flat_map(|(i, c)| c.iter().map(move |id| (id.clone(), i))).collect();
    for e in g.edges.iter_mut().filter(|e| ordering(e)) {
        if let (Some(a), Some(b)) = (component.get(&e.src), component.get(&e.dst))
            && a == b
            && !e.conflict_flags.iter().any(|f| f == "cycle")
        {
            e.conflict_flags.push("cycle".into());
        }
    }
    cycles.sort();
    g.cycles = cycles;
}

/// Bounded BFS (undirected) from focus nodes. Handler nodes are kept but never expanded:
/// being processed by the same handler is no linkage between events.
pub fn subgraph(g: &Graph, focus: &[String], max_depth: usize, max_nodes: usize) -> Graph {
    let leaves: BTreeSet<&str> = g.nodes.iter().filter(|n| n.kind == NodeKind::Handler).map(|n| n.id.as_str()).collect();
    let mut adj: BTreeMap<&str, Vec<&str>> = BTreeMap::new();
    for e in &g.edges {
        if !leaves.contains(e.src.as_str()) {
            adj.entry(e.src.as_str()).or_default().push(e.dst.as_str());
        }
        if !leaves.contains(e.dst.as_str()) {
            adj.entry(e.dst.as_str()).or_default().push(e.src.as_str());
        }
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
    Graph { nodes, edges, truncated, cycles, digest: String::new(), coverage: vec![] }
}
