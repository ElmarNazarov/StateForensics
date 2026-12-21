//! Evidence edge contract, correlation/trace/outbox linkage, conflicting explanations, the
//! divergence point, timeline conflicts/coverage and graph-based impact (SF-FR-19..22, 24).

use sf_canonical::{CanonicalEvent, Classification, Op, Value};
use sf_diff::reconcile::{Category, Completeness, CompletenessStatus, Finding};
use sf_diff::{EvidenceRef, dsl::Unknown};
use sf_graph::*;
use std::collections::BTreeMap;

/// Synthetic event builder: `source`, `id`, logical id (empty = none), event time.
struct E(CanonicalEvent);

impl E {
    fn new(source: &str, id: &str, lid: &str, t: &str) -> Self {
        E(CanonicalEvent {
            event_id: id.into(),
            source: source.into(),
            partition: "p0".into(),
            offset: None,
            transaction_ref: None,
            op: Op::Update,
            entity_type: "order_line".into(),
            source_key_ref: format!("tok-{id}"),
            source_key: None,
            logical_entity_id: (!lid.is_empty()).then(|| lid.into()),
            schema_version: "v1".into(),
            event_time: Some(t.into()),
            observed_time: t.into(),
            clock_uncertainty_ms: 1000,
            causation_ref: None,
            correlation_ref: None,
            trace_ref: None,
            span_ref: None,
            parent_span_ref: None,
            before_ref: None,
            after_ref: None,
            fields: BTreeMap::new(),
            classification: Classification::Synthetic,
            digest: format!("sha256:{id}"),
        })
    }
    fn off(mut self, o: &str) -> Self {
        self.0.offset = Some(o.into());
        self
    }
    fn cause(mut self, c: &str) -> Self {
        self.0.causation_ref = Some(c.into());
        self
    }
    fn corr(mut self, c: &str) -> Self {
        self.0.correlation_ref = Some(c.into());
        self
    }
    fn tx(mut self, t: &str) -> Self {
        self.0.transaction_ref = Some(t.into());
        self
    }
    fn trace(mut self, t: &str, span: Option<&str>, parent: Option<&str>) -> Self {
        self.0.trace_ref = Some(t.into());
        self.0.span_ref = span.map(Into::into);
        self.0.parent_span_ref = parent.map(Into::into);
        self
    }
    fn status(mut self, s: &str) -> Self {
        self.0.fields.insert("status".into(), Value::str(s));
        self
    }
    fn field(mut self, k: &str, v: &str) -> Self {
        self.0.fields.insert(k.into(), Value::str(v));
        self
    }
    fn et(mut self, t: &str) -> Self {
        self.0.entity_type = t.into();
        self
    }
    fn op(mut self, op: Op) -> Self {
        self.0.op = op;
        self
    }
    fn unc(mut self, ms: u64) -> Self {
        self.0.clock_uncertainty_ms = ms;
        self
    }
}

fn finding(lid: &str, cat: Category, expected: i64, actual: i64) -> Finding {
    Finding {
        finding_id: format!("f-{lid}-r1"),
        signature: "sha256:x".into(),
        category: cat,
        status: cat.status().into(),
        logical_id: lid.into(),
        entity_type: "order_line".into(),
        rule_id: "r".into(),
        rule_version: 1,
        authority: Some("erp".into()),
        authority_version: Some(1),
        expected: Some(Value::dec(expected.into(), None)),
        actual: Some(Value::dec(actual.into(), None)),
        severity: "high".into(),
        cutoff: "2026-12-20T01:00:00Z".into(),
        comparable_cutoff: None,
        revision: 1,
        supersedes: None,
        reason: String::new(),
        unknowns: vec![],
        occurrences: vec![],
        evidence: vec![
            EvidenceRef { source: "erp".into(), event_id: "E1".into(), partition: "p0".into(), offset: None, digest: "d".into() },
            EvidenceRef { source: "warehouse".into(), event_id: "W1".into(), partition: "p0".into(), offset: None, digest: "d".into() },
        ],
    }
}

fn input(events: Vec<E>) -> GraphInput {
    GraphInput { events: events.into_iter().map(|e| e.0).collect(), ..Default::default() }
}

fn edges<'a>(g: &'a Graph, src: &str, dst: &str) -> Vec<&'a Edge> {
    g.edges.iter().filter(|e| e.src == src && e.dst == dst).collect()
}

fn node<'a>(g: &'a Graph, id: &str) -> &'a Node {
    g.nodes.iter().find(|n| n.id == id).unwrap_or_else(|| panic!("node {id} missing: {:?}", g.nodes.iter().map(|n| &n.id).collect::<Vec<_>>()))
}

/// SF-FR-19 / SF-T-18: a shared correlation id groups events (hub node, membership edges) and
/// keeps correlated events in the focused subgraph, but alone it never orders events, never
/// yields a causal edge and never supports a mechanism.
#[test]
fn correlated_events_stay_in_focus_but_never_support_a_mechanism() {
    let mut inp = input(vec![
        E::new("erp", "E1", "order:1", "2026-12-20T00:00:00Z").corr("c-1").status("APPROVED"),
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:05Z").corr("c-1").status("FAILED"),
        E::new("erp", "E9", "order:9", "2026-12-20T00:00:00Z"),
    ]);
    inp.focus = vec!["ol:1".into()];
    let g = build(&inp);
    assert_eq!(node(&g, "corr:c-1").kind, NodeKind::Correlation);
    for ev in ["ev:erp:E1", "ev:warehouse:W1"] {
        let m = edges(&g, ev, "corr:c-1");
        assert_eq!(m.len(), 1, "{ev}: {m:?}");
        assert_eq!((m[0].edge_kind, m[0].confidence.as_str(), m[0].direction), (EdgeKind::Correlation, "observed", Direction::MemberToGroup));
        assert!(!m[0].edge_kind.is_causal_strong() && !m[0].edge_kind.is_order_strong());
    }
    assert!(g.nodes.iter().any(|n| n.id == "ev:erp:E1"), "correlated upstream event stays in the focused subgraph");
    assert!(g.nodes.iter().all(|n| n.id != "ev:erp:E9"), "unrelated event is not pulled in");
    let causal = |a: &str, b: &str| edges(&g, a, b).iter().any(|e| e.edge_kind.is_causal_strong());
    assert!(!causal("ev:erp:E1", "ev:warehouse:W1") && !causal("ev:warehouse:W1", "ev:erp:E1"));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g, &[]);
    assert!(h.iter().all(|h| h.evidence_class != EvidenceClass::MechanismSupported), "{h:?}");
    let d = h.iter().find(|h| h.kind == "downstream_processing_failure").unwrap();
    assert_eq!(d.evidence_class, EvidenceClass::Correlated);
}

/// SF-FR-19: a correlation ref that names an observed event is an explicit producer → consumer
/// link (strong, directed, supports a mechanism); a bare ref naming events of two sources is
/// ambiguous and supports nothing.
#[test]
fn correlation_ref_naming_the_producer_event_is_a_strong_edge() {
    let g = build(&input(vec![
        E::new("erp", "E1", "ol:1", "2026-12-20T00:00:00Z").off("1").status("APPROVED"),
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:05Z").off("7").corr("erp:E1").status("PARTIAL_FAILURE"),
    ]));
    let pc = edges(&g, "ev:erp:E1", "ev:warehouse:W1").into_iter().find(|e| e.edge_kind == EdgeKind::ProducerConsumer).expect("producer → consumer edge");
    assert_eq!((pc.confidence.as_str(), pc.direction), ("observed", Direction::CauseToEffect));
    assert!(pc.edge_kind.is_causal_strong() && pc.edge_kind.is_order_strong());
    assert_eq!(pc.clock, Some(ClockValidity::Consistent));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g, &[]);
    assert_eq!((h[0].kind.as_str(), h[0].evidence_class), ("downstream_processing_failure", EvidenceClass::MechanismSupported));

    let amb = build(&input(vec![
        E::new("erp", "M1", "order:1", "2026-12-20T00:00:00Z"),
        E::new("crm", "M1", "order:2", "2026-12-20T00:00:00Z"),
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:05Z").corr("M1").status("FAILED"),
    ]));
    let into: Vec<&Edge> = amb.edges.iter().filter(|e| e.dst == "ev:warehouse:W1" && e.edge_kind == EdgeKind::ProducerConsumer).collect();
    assert_eq!(into.len(), 2, "{into:?}");
    assert!(into.iter().all(|e| e.confidence == "unknown" && e.conflict_flags.contains(&"ambiguous_correlation_ref".to_string()) && e.is_ambiguous()));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &amb, &[]);
    assert!(h.iter().all(|h| h.evidence_class != EvidenceClass::MechanismSupported), "{h:?}");
}

/// SF-FR-19: an outbox row committed in the business change's transaction links that change to
/// the consumer that names the outbox message (business change → outbox → consumer), in order.
#[test]
fn outbox_links_business_change_to_its_consumer() {
    let mut inp = input(vec![
        E::new("erp", "B1", "ol:1", "2026-12-20T00:00:00Z").off("1").tx("t-1").status("APPROVED"),
        E::new("erp", "O1", "", "2026-12-20T00:00:00Z").off("2").tx("t-1").et("outbox"),
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:09Z").off("7").cause("erp:O1").status("FAILED"),
    ]);
    inp.focus = vec!["ol:1".into()];
    let g = build(&inp);
    assert_eq!(node(&g, "ev:erp:O1").kind, NodeKind::QueueMessage);
    let ob = edges(&g, "ev:erp:B1", "ev:erp:O1").into_iter().find(|e| e.edge_kind == EdgeKind::Outbox).expect("business change → outbox edge");
    assert_eq!((ob.confidence.as_str(), ob.direction), ("observed", Direction::CauseToEffect));
    assert!(ob.edge_kind.is_causal_strong());
    assert!(edges(&g, "ev:erp:O1", "ev:warehouse:W1").iter().any(|e| e.edge_kind == EdgeKind::ExplicitCausation && e.confidence == "observed"));
    let t = timeline(&g);
    let layer = |n: &str| t.iter().find(|e| e.node == n).unwrap().layer;
    assert!(layer("ev:erp:B1") < layer("ev:erp:O1") && layer("ev:erp:O1") < layer("ev:warehouse:W1"), "{t:?}");
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g, &[]);
    assert_eq!((h[0].kind.as_str(), h[0].evidence_class), ("downstream_processing_failure", EvidenceClass::MechanismSupported));
}

/// SF-FR-19: request/span nodes are typed; a shared trace groups events without ordering them;
/// only an explicit parent span orders them.
#[test]
fn trace_and_span_nodes_are_typed_and_membership_is_not_causal() {
    let g = build(&input(vec![
        E::new("erp", "E1", "ol:1", "2026-12-20T00:00:00Z").trace("tr-1", Some("s1"), None),
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:05Z").trace("tr-1", Some("s2"), Some("s1")),
        E::new("logistics", "L1", "ol:1", "2026-12-20T00:00:30Z").trace("tr-1", None, None),
    ]));
    assert_eq!(node(&g, "span:s1").kind, NodeKind::Span);
    assert_eq!(node(&g, "span:s2").kind, NodeKind::Span);
    let tr = node(&g, "trace:tr-1");
    assert_eq!((tr.kind, tr.attrs.get("role").map(String::as_str)), (NodeKind::Span, Some("trace")));
    for (ev, hub) in [("ev:erp:E1", "span:s1"), ("ev:warehouse:W1", "span:s2"), ("ev:erp:E1", "trace:tr-1"), ("ev:logistics:L1", "trace:tr-1")] {
        let m = edges(&g, ev, hub);
        assert!(m.iter().any(|e| e.edge_kind == EdgeKind::TraceMember && e.direction == Direction::MemberToGroup), "{ev} → {hub}: {m:?}");
    }
    assert!(edges(&g, "ev:erp:E1", "ev:warehouse:W1").iter().any(|e| e.edge_kind == EdgeKind::TraceParent));
    for other in ["ev:erp:E1", "ev:warehouse:W1"] {
        assert!(edges(&g, other, "ev:logistics:L1").iter().all(|e| !e.edge_kind.is_causal_strong()), "shared trace alone is not causation");
    }
    let t = timeline(&g);
    assert_eq!(t.iter().find(|e| e.node == "ev:logistics:L1").unwrap().layer, 0, "trace membership does not order");
}

/// SF-FR-19 (§7 EvidenceEdge): every edge has a direction; edges between timed events carry
/// clock validity; identity edges carry the crosswalk revision and validity, and an event
/// outside the crosswalk entry's validity is flagged `crosswalk_invalid`.
#[test]
fn edges_carry_direction_clock_and_crosswalk_validity() {
    let mut inp = input(vec![
        E::new("erp", "E1", "ol:1", "2026-12-20T00:00:00Z").off("1").tx("t-1"),
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:05Z").off("7").cause("erp:E1"),
        E::new("warehouse", "W2", "ol:1", "2026-12-20T00:00:05.500Z").off("8").cause("erp:E1"),
        E::new("warehouse", "W3", "ol:1", "2026-12-19T23:59:00Z").off("9").cause("erp:E1").unc(0),
        E::new("onec", "C1", "ol:1", "2026-12-01T00:00:00Z"),
        E::new("onec", "C2", "ol:1", "2026-12-20T00:00:00Z"),
        E::new("logistics", "L1", "ol:1", "2026-12-20T00:00:00Z"),
    ]);
    inp.parents.insert("ol:1".into(), "order:1".into());
    inp.crosswalk_revision = Some(3);
    let link = |src: &str, id: &str, method: &str, from: Option<&str>, to: Option<&str>| IdentityLink {
        source: src.into(),
        event_id: id.into(),
        logical_id: "ol:1".into(),
        method: method.into(),
        valid_from: from.map(Into::into),
        valid_to: to.map(Into::into),
    };
    inp.identity =
        vec![link("erp", "E1", "exact", None, None), link("onec", "C1", "crosswalk", Some("2026-12-10T00:00:00Z"), None), link("onec", "C2", "crosswalk", Some("2026-12-10T00:00:00Z"), None)];
    inp.findings = vec![finding("ol:1", Category::ConfirmedMismatch, 10, 8)];
    let g = build(&inp);
    let one = |a: &str, b: &str, k: EdgeKind| *edges(&g, a, b).iter().find(|e| e.edge_kind == k).unwrap_or_else(|| panic!("{a}→{b} {k:?}"));

    assert_eq!(one("ev:erp:E1", "ent:ol:1", EdgeKind::Identity).direction, Direction::ObservationToEntity);
    assert_eq!(one("ent:ol:1", "rule:f-ol:1-r1", EdgeKind::Identity).direction, Direction::SubjectToOutcome);
    assert_eq!(one("tx:erp:t-1", "ev:erp:E1", EdgeKind::Transaction).direction, Direction::GroupToMember);
    assert_eq!(one("ent:ol:1", "ent:order:1", EdgeKind::EntityFk).direction, Direction::ChildToParent);
    assert_eq!(one("ev:warehouse:W1", "ev:warehouse:W2", EdgeKind::OffsetContiguous).direction, Direction::EarlierToLater);

    // Clock validity of causal edges.
    assert_eq!(one("ev:erp:E1", "ev:warehouse:W1", EdgeKind::ExplicitCausation).clock, Some(ClockValidity::Consistent));
    let w3 = one("ev:erp:E1", "ev:warehouse:W3", EdgeKind::ExplicitCausation);
    assert_eq!(w3.clock, Some(ClockValidity::Conflict));
    assert!(w3.conflict_flags.contains(&"clock_conflict".to_string()));
    // Offset order is authoritative; a later offset stamped earlier marks the clock unreliable.
    let seq = one("ev:warehouse:W2", "ev:warehouse:W3", EdgeKind::OffsetContiguous);
    assert_eq!(seq.clock, Some(ClockValidity::Conflict));
    assert!(seq.conflict_flags.contains(&"clock_conflict".to_string()));
    assert_eq!(one("ev:warehouse:W1", "ev:warehouse:W2", EdgeKind::OffsetContiguous).clock, Some(ClockValidity::WithinUncertainty));

    // Identity provenance.
    let key = one("ev:erp:E1", "ent:ol:1", EdgeKind::Identity);
    assert_eq!(key.crosswalk.as_ref().map(|c| (c.validity, c.revision)), Some((CrosswalkValidity::NotApplicable, None)));
    let ok = one("ev:onec:C2", "ent:ol:1", EdgeKind::Identity);
    let c = ok.crosswalk.as_ref().unwrap();
    assert_eq!((c.validity, c.revision, c.valid_from.as_deref()), (CrosswalkValidity::Valid, Some(3), Some("2026-12-10T00:00:00Z")));
    assert!(ok.method.contains("crosswalk") && ok.conflict_flags.is_empty());
    let bad = one("ev:onec:C1", "ent:ol:1", EdgeKind::Identity);
    assert_eq!(bad.crosswalk.as_ref().map(|c| c.validity), Some(CrosswalkValidity::OutsideValidity));
    assert!(bad.conflict_flags.contains(&"crosswalk_invalid".to_string()));
    assert!(one("ev:logistics:L1", "ent:ol:1", EdgeKind::Identity).crosswalk.is_none(), "no provenance → validity not claimed");

    // An identity link outside its validity is conflicting evidence, never support.
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g, &[]);
    assert!(!h.is_empty());
    for x in &h {
        assert!(x.conflicting_refs.contains(&"ev:onec:C1".to_string()), "{x:?}");
        assert!(!x.supporting_refs.contains(&"ev:onec:C1".to_string()), "{x:?}");
    }
}

/// SF-FR-19 / SF-T-19: context alone (a shared correlation id that names no event) yields at
/// most labelled `dependency_hypothesis` edges (inferred, never causal); groups above the cap
/// emit none and say so.
#[test]
fn shared_context_yields_only_labelled_dependency_hypotheses() {
    let g = build(&input(vec![E::new("erp", "E1", "order:1", "2026-12-20T00:00:00Z").corr("conv-7"), E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:10Z").corr("conv-7").status("FAILED")]));
    let dh = edges(&g, "ev:erp:E1", "ev:warehouse:W1");
    assert_eq!(dh.len(), 1, "{dh:?}");
    assert_eq!((dh[0].edge_kind, dh[0].confidence.as_str(), dh[0].direction), (EdgeKind::DependencyHypothesis, "inferred", Direction::CauseToEffect));
    assert!(dh[0].method.contains("hypothesis") && !dh[0].edge_kind.is_causal_strong() && !dh[0].edge_kind.is_order_strong());
    assert!(edges(&g, "ev:warehouse:W1", "ev:erp:E1").is_empty(), "the hypothesis follows time order only once");
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g, &[]);
    assert!(h.iter().all(|h| h.evidence_class != EvidenceClass::MechanismSupported), "{h:?}");

    let mut big = input((0..6).map(|i| E::new(&format!("s{i}"), &format!("X{i}"), &format!("ol:{i}"), &format!("2026-12-20T00:0{i}:00Z")).corr("conv-big")).collect());
    big.max_context_members = 5;
    let g = build(&big);
    assert!(g.edges.iter().all(|e| e.edge_kind != EdgeKind::DependencyHypothesis));
    assert_eq!(node(&g, "corr:conv-big").attrs.get("context_hypotheses").map(String::as_str), Some("capped"));
    assert_eq!(g.edges.iter().filter(|e| e.edge_kind == EdgeKind::Correlation).count(), 6, "membership is never capped");
}

/// SF-FR-19 (§8.4 node types): handler, source record and state nodes are typed; entity
/// versions are numbered along the partition offset order.
#[test]
fn handler_record_state_and_entity_version_nodes() {
    let g = build(&input(vec![
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:05Z").off("7").field("handler", "reserve-batch").status("FAILED"),
        E::new("warehouse", "W2", "ol:1", "2026-12-20T00:00:06Z").off("8"),
        E::new("erp", "S1", "ol:1", "2026-12-20T00:00:00Z").op(Op::Snapshot),
        E::new("files", "F1", "ol:1", "2026-12-20T00:00:00Z").op(Op::Observe),
    ]));
    assert_eq!(node(&g, "handler:warehouse:reserve-batch").kind, NodeKind::Handler);
    let hb = edges(&g, "ev:warehouse:W1", "handler:warehouse:reserve-batch");
    assert!(hb.iter().any(|e| e.edge_kind == EdgeKind::HandledBy && e.direction == Direction::MemberToGroup && !e.edge_kind.is_causal_strong()));
    assert_eq!(node(&g, "ev:erp:S1").kind, NodeKind::SourceRecord);
    assert_eq!(node(&g, "ev:files:F1").kind, NodeKind::State);
    assert_eq!(node(&g, "ev:warehouse:W1").attrs.get("entity_version").map(String::as_str), Some("1"));
    assert_eq!(node(&g, "ev:warehouse:W2").attrs.get("entity_version").map(String::as_str), Some("2"));
    assert_eq!(node(&g, "ent:ol:1").attrs.get("versions:warehouse").map(String::as_str), Some("2"));
    let t = timeline(&g);
    for n in ["ev:erp:S1", "ev:files:F1", "ev:warehouse:W1"] {
        assert!(t.iter().any(|e| e.node == n), "{n} on the timeline");
    }
    assert!(t.iter().all(|e| !e.node.starts_with("handler:")));
}

/// SF-FR-19 (§8.4 bounded subgraph by explicit linkage): being processed by the same handler
/// links nothing. The focused graph keeps the focus event's handler node, but does not reach
/// other entities' events through it.
#[test]
fn shared_handler_does_not_pull_unrelated_events_into_focus() {
    let mut inp = input(vec![
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:05Z").field("handler", "reserve-batch").status("FAILED"),
        E::new("warehouse", "W7", "ol:7", "2026-12-20T00:00:06Z").field("handler", "reserve-batch").status("FAILED"),
    ]);
    inp.focus = vec!["ol:1".into()];
    let g = build(&inp);
    assert_eq!(node(&g, "handler:warehouse:reserve-batch").kind, NodeKind::Handler);
    assert!(!edges(&g, "ev:warehouse:W1", "handler:warehouse:reserve-batch").is_empty());
    for other in ["ev:warehouse:W7", "ent:ol:7"] {
        assert!(g.nodes.iter().all(|n| n.id != other), "{other} reached only through the shared handler: {:?}", g.nodes.iter().map(|n| &n.id).collect::<Vec<_>>());
    }
    assert!(!g.truncated);
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g, &[]);
    assert!(h.iter().all(|h| !h.supporting_refs.iter().any(|r| r.contains("W7"))), "{h:?}");
}

/// SF-FR-21 / SF-T-20: conflicting explanations are reported, not dropped: a later success of
/// the same entity in the failing source, and a flagged (clock-conflicted) causal link.
#[test]
fn conflicting_refs_are_filled() {
    let g = build(&input(vec![
        E::new("erp", "E1", "ol:1", "2026-12-20T00:00:00Z").off("1").status("APPROVED"),
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:05Z").off("7").cause("erp:E1").status("FAILED"),
        E::new("warehouse", "W2", "ol:1", "2026-12-20T00:00:09Z").off("8").status("RESERVED"),
    ]));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g, &[]);
    let d = h.iter().find(|h| h.kind == "downstream_processing_failure").unwrap();
    assert_eq!(d.evidence_class, EvidenceClass::MechanismSupported);
    assert_eq!(d.conflicting_refs, vec!["ev:warehouse:W2".to_string()], "later success of the same entity contradicts a lasting failure");

    let flagged = build(&input(vec![
        E::new("erp", "E1", "ol:1", "2026-12-20T00:00:30Z").off("1").status("APPROVED"),
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:00Z").off("7").cause("erp:E1").status("FAILED"),
    ]));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &flagged, &[]);
    let d = h.iter().find(|h| h.kind == "downstream_processing_failure").unwrap();
    assert_eq!(d.evidence_class, EvidenceClass::Correlated);
    assert!(d.conflicting_refs.contains(&"ev:erp:E1".to_string()), "{d:?}");
    assert!(d.next_observations.iter().any(|o| o.contains("clock_conflict")), "{d:?}");
}

/// SF-FR-21 / SF-T-20: a declared gap contradicted by events observed inside its offset range
/// is reported as conflicting evidence of the unobserved-events hypothesis.
#[test]
fn gap_contradicted_by_observed_offsets_is_conflicting() {
    let mut inp = input(vec![E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:05Z").off("2"), E::new("warehouse", "W4", "ol:1", "2026-12-20T00:00:06Z").off("4")]);
    inp.gaps = vec![GapMarker { source: "warehouse".into(), partition: "p0".into(), from: "3".into(), to: "5".into(), reason: "lag".into() }];
    let g = build(&inp);
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g, &[]);
    let u = h.iter().find(|h| h.kind == "unobserved_events").unwrap();
    assert!(u.conflicting_refs.contains(&"ev:warehouse:W4".to_string()), "{u:?}");
}

/// SF-FR-21 / SF-FR-22 (§8.4): the candidate divergence is the earliest violated invariant or
/// missing expected event in the strong partial order, within the comparable window, with
/// evidence refs and the next observations required.
#[test]
fn divergence_point_is_earliest_in_window() {
    let g = build(&input(vec![
        E::new("erp", "E1", "ol:1", "2026-12-20T00:00:00Z").off("1").status("APPROVED"),
        E::new("warehouse", "W0", "ol:1", "2026-12-20T00:00:03Z").off("6").cause("erp:E-lost"),
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:05Z").off("7").cause("erp:E1").status("FAILED"),
        E::new("warehouse", "W9", "ol:1", "2026-12-20T02:00:00Z").off("20").status("FAILED"),
    ]));
    let mut f = finding("ol:1", Category::ConfirmedMismatch, 10, 8);
    f.comparable_cutoff = Some("2026-12-20T00:30:00Z".into());
    let ex = explain_case(&f, &g, &[]);
    let d = ex.divergence.expect("divergence point");
    assert_eq!(d.node.as_deref(), Some("missing:erp:E-lost"));
    assert_eq!(d.kind, "missing_event");
    assert_eq!(d.order, DivergenceOrder::StrongOrder);
    assert!(d.outside_window.contains(&"ev:warehouse:W9".to_string()), "{d:?}");
    assert!(!d.candidates.contains(&"ev:warehouse:W9".to_string()));
    assert!(d.candidates.contains(&"ev:warehouse:W1".to_string()));
    assert_eq!(d.comparable_cutoff, "2026-12-20T00:30:00Z");
    assert!(!d.next_observations.is_empty() && !d.evidence_refs.is_empty());
    assert!(d.hypotheses.iter().any(|id| id.ends_with("unobserved_events")), "{d:?}");
    // `explain` returns the same ranked hypotheses as `explain_case`.
    assert_eq!(ex.hypotheses, explain(&f, &g, &[]));

    // Two failures with no strong path between them: earliest by layer, flagged incomparable.
    let g2 = build(&input(vec![E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:05Z").status("FAILED"), E::new("logistics", "L1", "ol:1", "2026-12-20T00:00:01Z").status("REJECTED")]));
    let d2 = explain_case(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g2, &[]).divergence.unwrap();
    assert_eq!(d2.order, DivergenceOrder::Incomparable);
    assert_eq!(d2.incomparable_with.len(), 1, "{d2:?}");
    assert!(d2.next_observations.iter().any(|o| o.contains("explicit")), "{d2:?}");

    // No failure, gap or missing event: the mismatched source's evidence for the violated
    // state is the candidate, and a missing record names the authority change not reflected.
    let g3 = build(&input(vec![E::new("erp", "E1", "ol:1", "2026-12-20T00:00:00Z"), E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:00.2Z")]));
    let d3 = explain_case(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g3, &[]).divergence.unwrap();
    assert_eq!((d3.node.as_deref(), d3.kind.as_str()), (Some("ev:warehouse:W1"), "violated_state"));
    let mut missing = finding("ol:1", Category::ConfirmedMismatch, 10, 8);
    missing.actual = None;
    missing.evidence.retain(|e| e.source == "erp");
    missing.unknowns = vec![Unknown::MissingRecord { source: "warehouse".into() }];
    let g4 = build(&input(vec![E::new("erp", "E1", "ol:1", "2026-12-20T00:00:00Z")]));
    let d4 = explain_case(&missing, &g4, &[]).divergence.unwrap();
    assert_eq!((d4.node.as_deref(), d4.kind.as_str(), d4.source.as_deref()), (Some("ev:erp:E1"), "missing_expected_event", Some("warehouse")));
}

/// SF-FR-20 / SF-T-19: timeline entries carry the conflict flags of their strong edges, cycle
/// members are marked unordered, entries link to their source evidence, and coverage is
/// reported per source.
#[test]
fn timeline_shows_conflicts_order_and_coverage() {
    let mut inp = input(vec![
        E::new("erp", "E1", "ol:1", "2026-12-20T00:00:30Z").off("1"),
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:00Z").off("7").cause("erp:E1"),
        E::new("a", "X", "ol:2", "2026-12-20T00:00:00Z").cause("b:Y"),
        E::new("b", "Y", "ol:2", "2026-12-20T00:00:01Z").cause("a:X"),
        E::new("logistics", "L1", "ol:1", "2026-12-20T00:00:02Z"),
    ]);
    inp.gaps = vec![GapMarker { source: "warehouse".into(), partition: "p0".into(), from: "9".into(), to: "12".into(), reason: "lag".into() }];
    inp.cutoff = Some("2026-12-20T01:00:00Z".into());
    let st = |s: CompletenessStatus, w: Option<&str>| Completeness { status: s, watermark: w.map(Into::into), clock_uncertainty_ms: 0, note: None, ..Default::default() };
    inp.completeness = BTreeMap::from([("erp".to_string(), st(CompletenessStatus::Complete, None)), ("warehouse".to_string(), st(CompletenessStatus::Watermark, Some("2026-12-20T00:00:50Z")))]);
    let g = build(&inp);
    let t = timeline(&g);
    let entry = |n: &str| t.iter().find(|e| e.node == n).unwrap_or_else(|| panic!("{n}"));
    assert!(entry("ev:warehouse:W1").conflict_flags.contains(&"clock_conflict".to_string()));
    assert!(entry("ev:erp:E1").conflict_flags.contains(&"clock_conflict".to_string()));
    assert!(entry("ev:warehouse:W1").ordered && entry("ev:erp:E1").ordered);
    for n in ["ev:a:X", "ev:b:Y"] {
        assert!(!entry(n).ordered, "{n} is a cycle member");
        assert!(entry(n).conflict_flags.contains(&"cycle".to_string()));
    }
    assert!(entry("ev:logistics:L1").conflict_flags.is_empty());
    assert_eq!(entry("ev:warehouse:W1").evidence_refs, vec!["sha256:W1".to_string()]);
    assert_eq!(entry("ev:warehouse:W1").positions, vec!["p0/7".to_string()]);

    let cov = |s: &str| g.coverage.iter().find(|c| c.source == s).unwrap_or_else(|| panic!("coverage for {s}: {:?}", g.coverage));
    let erp = cov("erp");
    assert_eq!((erp.status.as_str(), erp.events, erp.absence_is_evidence), ("complete", 1, true));
    assert_eq!(erp.covered_until.as_deref(), Some("2026-12-20T01:00:00Z"));
    let wh = cov("warehouse");
    assert_eq!((wh.status.as_str(), wh.covered_until.as_deref(), wh.absence_is_evidence), ("watermark", Some("2026-12-20T00:00:50Z"), false));
    assert_eq!(wh.gaps, vec!["gap:warehouse:p0:9-12".to_string()]);
    assert_eq!((wh.first_time.as_deref(), wh.last_time.as_deref()), (Some("2026-12-20T00:00:00Z"), Some("2026-12-20T00:00:00Z")));
    let lg = cov("logistics");
    assert_eq!((lg.status.as_str(), lg.absence_is_evidence), ("not_declared", false));

    // Knowledge time (ADR-0004): a complete read whose boundary precedes the cutoff covers
    // the state only up to that boundary; a failed read is never evidence of absence.
    let mut erp_as_of = st(CompletenessStatus::Complete, None);
    erp_as_of.as_of = Some("2026-12-20T00:30:00Z".into());
    inp.completeness = BTreeMap::from([("erp".to_string(), erp_as_of), ("warehouse".to_string(), st(CompletenessStatus::InfraError, None))]);
    let g = build(&inp);
    let cov = |s: &str| g.coverage.iter().find(|c| c.source == s).unwrap_or_else(|| panic!("coverage for {s}: {:?}", g.coverage)).clone();
    let erp = cov("erp");
    assert_eq!((erp.covered_until.as_deref(), erp.absence_is_evidence), (Some("2026-12-20T00:30:00Z"), false));
    let wh = cov("warehouse");
    assert_eq!((wh.covered_until.as_deref(), wh.absence_is_evidence), (None, false));
}

/// SF-FR-24 / SF-T-23: the impact set follows graph linkage (shared failed upstream event or
/// transaction), reports scopes and unknown counts, and leaves unrelated entities out even when
/// they share the rule and category.
#[test]
fn impact_follows_graph_linkage() {
    let mut inp = input(vec![
        E::new("erp", "E1", "order:1", "2026-12-20T00:00:00Z").off("1").status("APPROVED"),
        E::new("warehouse", "W1", "ol:1", "2026-12-20T00:00:05Z").off("7").cause("erp:E1").tx("wtx-1").status("PARTIAL_FAILURE"),
        E::new("warehouse", "W2", "ol:2", "2026-12-20T00:00:05Z").off("8").tx("wtx-1").status("FAILED"),
        E::new("warehouse", "W4", "ol:4", "2026-12-20T00:00:06Z").off("10").cause("erp:E1").status("RESERVED"),
        E::new("erp", "E3", "order:3", "2026-12-20T00:00:00Z").off("3"),
        E::new("warehouse", "W3", "ol:3", "2026-12-20T00:00:05Z").off("30").cause("erp:E3").status("FAILED"),
    ]);
    inp.focus = vec!["ol:1".into()];
    let g = build(&inp);
    let all = vec![finding("ol:1", Category::ConfirmedMismatch, 10, 8), finding("ol:2", Category::ConfirmedMismatch, 5, 4), finding("ol:3", Category::ConfirmedMismatch, 7, 1)];
    let ex = explain_case(&all[0], &g, &[]);
    let s = impact_scope_linked(&all[0], &all, &[], &g, &ex.hypotheses);
    assert_eq!(s.affected_count, 3, "rule-based count is kept");
    assert_eq!(s.scope.rule, "r@1");
    assert_eq!(s.scope.cutoff, "2026-12-20T01:00:00Z");
    assert!(s.scope.sources.contains(&"warehouse".to_string()));
    let l = s.linked.as_ref().expect("graph-linked impact");
    let ids: Vec<&str> = l.sample.iter().map(|e| e.logical_id.as_str()).collect();
    assert!(ids.contains(&"ol:2") && ids.contains(&"ol:4"), "{l:?}");
    assert!(!ids.contains(&"ol:3") && !ids.contains(&"ol:1"), "unrelated and focus entities untouched: {l:?}");
    let ol2 = l.sample.iter().find(|e| e.logical_id == "ol:2").unwrap();
    assert_eq!((ol2.status.as_str(), ol2.category), ("affected", Some(Category::ConfirmedMismatch)));
    assert_eq!(l.sample.iter().find(|e| e.logical_id == "ol:4").unwrap().status, "no_finding");
    assert_eq!((l.linked_count, l.affected_count, l.no_finding_count), (2, 1, 1));
    assert!(l.anchors.iter().any(|a| a.node == "tx:warehouse:wtx-1") && l.anchors.iter().any(|a| a.node == "ev:erp:E1"), "{l:?}");
    assert!(!l.complete, "an entity without a recorded finding leaves the total unknown");
    assert!(l.statement.contains("unknown"), "{}", l.statement);
    assert_eq!(l.sources, vec!["warehouse".to_string()]);
    assert!(l.time_window.is_some());

    let s2 = impact_scope_linked(&all[0], &all, &["warehouse".into()], &g, &ex.hypotheses);
    assert!(!s2.linked.unwrap().complete);
}
