//! Graph construction paths not exercised by the scenario tests: redelivery, declared parent
//! keys, trace parents, transactions, ingestion gaps, clock conflicts, cycles, truncation and
//! focus bounds. Negative cases check that nothing is fabricated from missing evidence.

use proptest::prelude::*;
use sf_canonical::{CanonicalEvent, Classification, Op};
use sf_graph::*;
use std::collections::BTreeMap;

fn ev(source: &str, id: &str, offset: Option<&str>, lid: Option<&str>, t: &str) -> CanonicalEvent {
    CanonicalEvent {
        event_id: id.into(),
        source: source.into(),
        partition: "p0".into(),
        offset: offset.map(Into::into),
        transaction_ref: None,
        op: Op::Update,
        entity_type: "order_line".into(),
        source_key_ref: format!("tok-{id}"),
        source_key: None,
        logical_entity_id: lid.map(Into::into),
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
        digest: format!("sha256:{source}-{id}"),
    }
}

fn input(events: Vec<CanonicalEvent>) -> GraphInput {
    // Start from the serde defaults so new optional inputs do not break these tests.
    let mut g: GraphInput = serde_json::from_value(serde_json::json!({ "events": [] })).expect("default graph input");
    g.events = events;
    g
}

fn node<'a>(g: &'a Graph, id: &str) -> Option<&'a Node> {
    g.nodes.iter().find(|n| n.id == id)
}

fn edges(g: &Graph, kind: EdgeKind) -> Vec<&Edge> {
    g.edges.iter().filter(|e| e.edge_kind == kind).collect()
}

#[test]
fn redeliveries_collapse_into_one_node_and_are_marked() {
    let mut second = ev("bus", "E1", Some("9"), Some("ol:1"), "2026-12-20T00:00:00Z");
    second.partition = "p1".into();
    let g = build(&input(vec![ev("bus", "E1", Some("3"), Some("ol:1"), "2026-12-20T00:00:00Z"), second]));
    let n = node(&g, "ev:bus:E1").expect("event node");
    assert_eq!(g.nodes.iter().filter(|n| n.kind == NodeKind::Event).count(), 1);
    assert_eq!(n.attrs.get("redelivered").map(String::as_str), Some("p0/3,p1/9"));
    // A single delivery is not marked.
    let g = build(&input(vec![ev("bus", "E2", Some("3"), None, "2026-12-20T00:00:00Z")]));
    assert!(!node(&g, "ev:bus:E2").unwrap().attrs.contains_key("redelivered"));
}

#[test]
fn declared_parent_keys_link_observed_children_only() {
    let mut inp = input(vec![ev("erp", "E1", None, Some("ol:1"), "2026-12-20T00:00:00Z")]);
    inp.parents.insert("ol:1".into(), "order:10".into());
    inp.parents.insert("ol:unseen".into(), "order:99".into());
    let g = build(&inp);
    let fk = edges(&g, EdgeKind::EntityFk);
    assert_eq!(fk.len(), 1);
    assert_eq!((fk[0].src.as_str(), fk[0].dst.as_str()), ("ent:ol:1", "ent:order:10"));
    assert_eq!(node(&g, "ent:order:10").unwrap().kind, NodeKind::EntityVersion);
    assert!(node(&g, "ent:order:99").is_none(), "no parent node for an unobserved child");
}

#[test]
fn trace_parents_resolve_or_become_missing_spans() {
    let mut a = ev("api", "A", None, None, "2026-12-20T00:00:00Z");
    a.span_ref = Some("s-a".into());
    let mut b = ev("worker", "B", None, None, "2026-12-20T00:00:01Z");
    b.parent_span_ref = Some("s-a".into());
    let mut c = ev("worker", "C", None, None, "2026-12-20T00:00:02Z");
    c.parent_span_ref = Some("s-gone".into());
    let g = build(&input(vec![a, b, c]));
    let tp = edges(&g, EdgeKind::TraceParent);
    assert!(tp.iter().any(|e| e.src == "ev:api:A" && e.dst == "ev:worker:B" && e.confidence == "observed"));
    let missing = node(&g, "missing-span:s-gone").expect("missing span node");
    assert_eq!(missing.kind, NodeKind::MissingEvent);
    assert!(tp.iter().any(|e| e.src == "missing-span:s-gone" && e.dst == "ev:worker:C" && e.confidence == "unknown"));
}

#[test]
fn transactions_group_events_within_one_source() {
    let mut a = ev("erp", "A", None, None, "2026-12-20T00:00:00Z");
    a.transaction_ref = Some("t1".into());
    let mut b = ev("erp", "B", None, None, "2026-12-20T00:00:00Z");
    b.transaction_ref = Some("t1".into());
    // Same transaction id in another source is a different transaction.
    let mut c = ev("wms", "C", None, None, "2026-12-20T00:00:00Z");
    c.transaction_ref = Some("t1".into());
    let g = build(&input(vec![a, b, c]));
    assert_eq!(node(&g, "tx:erp:t1").unwrap().kind, NodeKind::Transaction);
    assert!(node(&g, "tx:wms:t1").is_some());
    let tx = edges(&g, EdgeKind::Transaction);
    assert_eq!(tx.iter().filter(|e| e.src == "tx:erp:t1").count(), 2);
    assert_eq!(tx.iter().filter(|e| e.src == "tx:wms:t1").count(), 1);
}

#[test]
fn gaps_become_nodes_linked_after_the_last_offset_before_them() {
    let mut inp =
        input(vec![ev("bus", "E1", Some("1"), None, "2026-12-20T00:00:00Z"), ev("bus", "E2", Some("2"), None, "2026-12-20T00:00:01Z"), ev("bus", "E6", Some("6"), None, "2026-12-20T00:00:02Z")]);
    inp.gaps.push(GapMarker { source: "bus".into(), partition: "p0".into(), from: "3".into(), to: "5".into(), reason: "retention".into() });
    inp.gaps.push(GapMarker { source: "other".into(), partition: "p0".into(), from: "x".into(), to: "y".into(), reason: "quarantine".into() });
    let g = build(&inp);
    let gap = node(&g, "gap:bus:p0:3-5").expect("gap node");
    assert_eq!(gap.kind, NodeKind::SnapshotGap);
    assert_eq!(gap.attrs.get("reason").map(String::as_str), Some("retention"));
    let oc = edges(&g, EdgeKind::OffsetContiguous);
    assert!(oc.iter().any(|e| e.src == "ev:bus:E2" && e.dst == "gap:bus:p0:3-5" && e.confidence == "unknown"));
    assert!(oc.iter().any(|e| e.src == "ev:bus:E1" && e.dst == "ev:bus:E2"));
    assert!(!oc.iter().any(|e| e.src == "ev:bus:E2" && e.dst == "ev:bus:E6"), "no contiguity across the gap");
    // A gap with unparsable offsets is still recorded, but linked to nothing.
    assert!(node(&g, "gap:other:p0:x-y").is_some());
    assert!(!g.edges.iter().any(|e| e.dst == "gap:other:p0:x-y"));
}

#[test]
fn effect_stamped_before_its_cause_is_a_clock_conflict() {
    let cause = ev("erp", "C", None, None, "2026-12-20T00:00:10Z");
    let mut eff = ev("wms", "W", None, None, "2026-12-20T00:00:00Z");
    eff.causation_ref = Some("erp:C".into());
    let g = build(&input(vec![cause, eff]));
    let ec = edges(&g, EdgeKind::ExplicitCausation);
    assert_eq!(ec.len(), 1);
    assert!(ec[0].conflict_flags.contains(&"clock_conflict".to_string()));
    // Within the combined clock uncertainty (2 s) it is not a conflict.
    let cause = ev("erp", "C", None, None, "2026-12-20T00:00:01Z");
    let mut eff = ev("wms", "W", None, None, "2026-12-20T00:00:00Z");
    eff.causation_ref = Some("erp:C".into());
    let g = build(&input(vec![cause, eff]));
    assert!(edges(&g, EdgeKind::ExplicitCausation)[0].conflict_flags.is_empty());
}

#[test]
fn causal_cycles_are_flagged_not_dropped() {
    let mut a = ev("s1", "A", None, None, "2026-12-20T00:00:00Z");
    a.causation_ref = Some("s2:B".into());
    let mut b = ev("s2", "B", None, None, "2026-12-20T00:00:00Z");
    b.causation_ref = Some("s1:A".into());
    let g = build(&input(vec![a, b]));
    assert_eq!(g.cycles, vec![vec!["ev:s1:A".to_string(), "ev:s2:B".to_string()]]);
    let ec = edges(&g, EdgeKind::ExplicitCausation);
    assert_eq!(ec.len(), 2);
    assert!(ec.iter().all(|e| e.conflict_flags == vec!["cycle".to_string()]));
}

#[test]
fn oversized_graph_is_truncated_and_says_so() {
    let events: Vec<_> = (0..10).map(|i| ev("bus", &format!("E{i}"), Some(&i.to_string()), None, "2026-12-20T00:00:00Z")).collect();
    let mut inp = input(events);
    inp.max_nodes = 4;
    let g = build(&inp);
    assert!(g.truncated);
    assert_eq!(g.nodes.len(), 4);
    let ids: Vec<&str> = g.nodes.iter().map(|n| n.id.as_str()).collect();
    assert!(g.edges.iter().all(|e| ids.contains(&e.src.as_str()) && ids.contains(&e.dst.as_str())), "no dangling edges");
    assert!(g.digest.starts_with("sha256:"));
}

#[test]
fn focus_subgraph_respects_depth_and_node_budget() {
    // Chain ol:1 <- E0 -> E1 -> E2 ... via contiguous offsets.
    let mut events: Vec<_> = (0..8).map(|i| ev("bus", &format!("E{i}"), Some(&i.to_string()), None, "2026-12-20T00:00:00Z")).collect();
    events[0].logical_entity_id = Some("ol:1".into());
    let mut inp = input(events.clone());
    inp.focus = vec!["ol:1".into()];
    inp.max_depth = 2;
    let g = build(&inp);
    let ids: Vec<&str> = g.nodes.iter().map(|n| n.id.as_str()).collect();
    assert_eq!(ids, vec!["ent:ol:1", "ev:bus:E0", "ev:bus:E1"]);
    assert!(!g.truncated, "depth limit alone is not truncation");

    let mut inp = input(events);
    inp.focus = vec!["ol:1".into(), "ol:unknown".into()];
    inp.max_depth = 100;
    inp.max_nodes = 3;
    let g = build(&inp);
    assert!(g.truncated);
    assert_eq!(g.nodes.len(), 3);
}

fn sample_events() -> Vec<CanonicalEvent> {
    let mut v = vec![
        ev("erp", "E1", Some("1"), Some("ol:1"), "2026-12-20T00:00:00Z"),
        ev("erp", "E2", Some("2"), Some("ol:1"), "2026-12-20T00:00:03Z"),
        ev("wms", "W1", Some("7"), Some("ol:1"), "2026-12-20T00:00:09Z"),
        ev("wms", "W2", Some("8"), Some("ol:2"), "2026-12-20T00:00:10Z"),
        ev("bus", "B1", None, None, "2026-12-20T00:00:11Z"),
    ];
    v[2].causation_ref = Some("E2".into());
    v[3].causation_ref = Some("erp:missing".into());
    v[3].transaction_ref = Some("t".into());
    v[4].span_ref = Some("sp".into());
    v[1].parent_span_ref = Some("sp".into());
    v
}

proptest! {
    /// The graph and its digest do not depend on the order events arrive in.
    #[test]
    fn graph_is_independent_of_event_order(perm in Just(sample_events()).prop_shuffle()) {
        let reference = build(&input(sample_events()));
        let g = build(&input(perm));
        prop_assert_eq!(&g.digest, &reference.digest);
        prop_assert_eq!(g.nodes, reference.nodes);
        prop_assert_eq!(g.edges, reference.edges);
        prop_assert_eq!(g.cycles, reference.cycles);
    }
}
