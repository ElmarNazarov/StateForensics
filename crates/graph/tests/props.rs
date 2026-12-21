//! Property tests for the evidence graph (§12, SF-NFR-19, SF-T-18, SF-T-19): deterministic
//! build, cycles and clock conflicts flagged (never dropped), a consistent partial order, and
//! no causal edge from timestamps alone.

use proptest::prelude::*;
use sf_canonical::{CanonicalEvent, Classification, Op, Value};
use sf_diff::EvidenceRef;
use sf_diff::reconcile::{Category, Finding};
use sf_graph::*;
use std::collections::{BTreeMap, BTreeSet};

const SOURCES: [&str; 3] = ["erp", "wms", "tms"];

/// One generated event. Ids are unique (`e<i>`), so source-qualified refs resolve to one event.
#[derive(Debug, Clone)]
struct Spec {
    source: usize,
    lid: usize,
    /// Index of the cause (may point at itself or a later event: cycles are allowed), or a
    /// reference to an unobserved event.
    cause: Option<Result<usize, u8>>,
    corr: Option<u8>,
    trace: Option<u8>,
    tx: Option<u8>,
    offset: Option<u8>,
    secs: u16,
    unc_ms: u16,
    failed: bool,
}

fn spec(n: usize) -> impl Strategy<Value = Spec> {
    (
        0..SOURCES.len(),
        0..3usize,
        prop::option::of(prop_oneof![4 => (0..n).prop_map(Ok), 1 => (0u8..3).prop_map(Err)]),
        prop::option::of(0u8..3),
        prop::option::of(0u8..2),
        prop::option::of(0u8..2),
        prop::option::of(0u8..12),
        0u16..120,
        0u16..3000,
        any::<bool>(),
    )
        .prop_map(|(source, lid, cause, corr, trace, tx, offset, secs, unc_ms, failed)| Spec { source, lid, cause, corr, trace, tx, offset, secs, unc_ms, failed })
}

fn specs() -> impl Strategy<Value = Vec<Spec>> {
    (1usize..12).prop_flat_map(|n| prop::collection::vec(spec(n), n))
}

fn t(secs: u16) -> String {
    format!("2026-12-20T00:{:02}:{:02}Z", secs / 60, secs % 60)
}

fn events(specs: &[Spec]) -> Vec<CanonicalEvent> {
    // Offsets are made unique per (source, partition) so no generated input is an offset conflict.
    let mut used: BTreeSet<(usize, u8)> = BTreeSet::new();
    specs
        .iter()
        .enumerate()
        .map(|(i, s)| {
            let mut fields = BTreeMap::new();
            if s.failed {
                fields.insert("status".to_string(), Value::str("FAILED"));
            }
            let offset = s.offset.filter(|o| used.insert((s.source, *o))).map(|o| o.to_string());
            CanonicalEvent {
                event_id: format!("e{i}"),
                source: SOURCES[s.source].into(),
                partition: "p0".into(),
                offset,
                transaction_ref: s.tx.map(|x| format!("tx{x}")),
                op: Op::Update,
                entity_type: "order_line".into(),
                source_key_ref: format!("tok-{i}"),
                source_key: None,
                logical_entity_id: Some(format!("ol:{}", s.lid)),
                schema_version: "v1".into(),
                event_time: Some(t(s.secs)),
                observed_time: t(s.secs),
                clock_uncertainty_ms: s.unc_ms as u64,
                causation_ref: s.cause.map(|c| match c {
                    Ok(j) => format!("{}:e{j}", SOURCES[specs[j].source]),
                    Err(m) => format!("lost-{m}"),
                }),
                correlation_ref: s.corr.map(|c| format!("conv-{c}")),
                trace_ref: s.trace.map(|x| format!("trace-{x}")),
                span_ref: None,
                parent_span_ref: None,
                before_ref: None,
                after_ref: None,
                fields,
                classification: Classification::Synthetic,
                digest: format!("sha256:e{i}"),
            }
        })
        .collect()
}

fn input(events: Vec<CanonicalEvent>) -> GraphInput {
    GraphInput { events, ..Default::default() }
}

fn finding(lid: &str) -> Finding {
    Finding {
        finding_id: format!("f-{lid}"),
        signature: "sha256:x".into(),
        category: Category::ConfirmedMismatch,
        status: "confirmed".into(),
        logical_id: lid.into(),
        entity_type: "order_line".into(),
        rule_id: "r".into(),
        rule_version: 1,
        authority: Some("erp".into()),
        authority_version: Some(1),
        expected: Some(Value::dec(10.into(), None)),
        actual: Some(Value::dec(8.into(), None)),
        severity: "high".into(),
        cutoff: "2026-12-20T01:00:00Z".into(),
        comparable_cutoff: None,
        revision: 1,
        supersedes: None,
        reason: String::new(),
        unknowns: vec![],
        occurrences: vec![],
        evidence: vec![EvidenceRef { source: "wms".into(), event_id: "e0".into(), partition: "p0".into(), offset: None, digest: "d".into() }],
    }
}

fn parse(s: &str) -> chrono::DateTime<chrono::Utc> {
    chrono::DateTime::parse_from_rfc3339(s).unwrap().with_timezone(&chrono::Utc)
}

/// Causal/order edges as (src, dst, kind), ignoring flags and clock annotations.
fn strong_edges(g: &Graph) -> BTreeSet<(String, String, EdgeKind)> {
    g.edges.iter().filter(|e| e.edge_kind.is_order_strong()).map(|e| (e.src.clone(), e.dst.clone(), e.edge_kind)).collect()
}

proptest! {
    #![proptest_config(ProptestConfig::with_cases(256))]

    /// Same evidence in any input order → identical graph, digest and timeline.
    #[test]
    fn build_is_deterministic_under_input_order(s in specs(), seed in any::<u64>()) {
        let evs = events(&s);
        let mut shuffled = evs.clone();
        // Deterministic Fisher-Yates driven by the generated seed.
        let mut x = seed | 1;
        for i in (1..shuffled.len()).rev() {
            x ^= x << 13; x ^= x >> 7; x ^= x << 17;
            shuffled.swap(i, (x % (i as u64 + 1)) as usize);
        }
        let a = build(&input(evs));
        let b = build(&input(shuffled));
        prop_assert_eq!(&a.digest, &b.digest);
        prop_assert_eq!(&a.nodes, &b.nodes);
        prop_assert_eq!(&a.edges, &b.edges);
        prop_assert_eq!(&a.cycles, &b.cycles);
        prop_assert_eq!(timeline(&a), timeline(&b));
        let again = build(&input(events(&s)));
        prop_assert_eq!(&a.digest, &again.digest);
    }

    /// Every resolvable causation ref yields exactly one causal edge, even inside a cycle; every
    /// ordering edge (causal or partition sequence) inside a strongly connected component is
    /// flagged `cycle`, no other edge is, and cycle members are never presented as ordered.
    #[test]
    fn cycles_are_flagged_never_dropped(s in specs()) {
        let evs = events(&s);
        let g = build(&input(evs.clone()));
        let causal: Vec<&Edge> = g.edges.iter().filter(|e| e.edge_kind == EdgeKind::ExplicitCausation && e.src.starts_with("ev:")).collect();
        let resolvable = s.iter().filter(|x| matches!(x.cause, Some(Ok(_)))).count();
        prop_assert_eq!(causal.len(), resolvable, "no causal edge is dropped");
        let in_cycle: BTreeSet<&str> = g.cycles.iter().flatten().map(String::as_str).collect();
        let same_cycle = |a: &str, b: &str| g.cycles.iter().any(|c| c.iter().any(|x| x == a) && c.iter().any(|x| x == b));
        for e in g.edges.iter().filter(|e| e.edge_kind.is_order_strong() && !e.is_ambiguous()) {
            let flagged = e.conflict_flags.iter().any(|f| f == "cycle");
            prop_assert_eq!(flagged, same_cycle(&e.src, &e.dst), "edge {:?}", e);
        }
        for e in g.edges.iter().filter(|e| !e.edge_kind.is_order_strong()) {
            prop_assert!(!e.conflict_flags.iter().any(|f| f == "cycle"), "only ordering edges carry cycle flags: {:?}", e);
        }
        // A self-cause or mutual cause is always reported as a cycle.
        for (i, x) in s.iter().enumerate() {
            let me = format!("ev:{}:e{i}", SOURCES[x.source]);
            match x.cause {
                Some(Ok(j)) if j == i => prop_assert!(same_cycle(&me, &me), "self-cause {me} is a cycle"),
                Some(Ok(j)) if s[j].cause == Some(Ok(i)) => {
                    let other = format!("ev:{}:e{j}", SOURCES[s[j].source]);
                    prop_assert!(same_cycle(&me, &other), "mutual cause {} <-> {} is a cycle", me, other);
                }
                _ => {}
            }
        }
        for entry in timeline(&g) {
            prop_assert_eq!(entry.ordered, !in_cycle.contains(entry.node.as_str()), "{:?}", entry);
        }
    }

    /// A causal edge is flagged `clock_conflict` exactly when the effect is stamped before its
    /// cause by more than both clock uncertainties; the flag never removes the edge.
    #[test]
    fn clock_conflict_iff_effect_precedes_cause_beyond_uncertainty(s in specs()) {
        let evs = events(&s);
        let by_node: BTreeMap<String, &CanonicalEvent> = evs.iter().map(|e| (format!("ev:{}:{}", e.source, e.event_id), e)).collect();
        let g = build(&input(evs.clone()));
        for e in g.edges.iter().filter(|e| e.edge_kind == EdgeKind::ExplicitCausation) {
            let (Some(c), Some(x)) = (by_node.get(&e.src), by_node.get(&e.dst)) else { continue };
            let slack = chrono::Duration::milliseconds((c.clock_uncertainty_ms + x.clock_uncertainty_ms) as i64);
            let conflict = parse(x.event_time.as_deref().unwrap()) + slack < parse(c.event_time.as_deref().unwrap());
            prop_assert_eq!(e.conflict_flags.iter().any(|f| f == "clock_conflict"), conflict, "{:?}", e);
            prop_assert_eq!(e.clock == Some(ClockValidity::Conflict), conflict, "{:?}", e);
        }
    }

    /// Layers are a valid partial order: every unflagged strong ordering edge between timeline
    /// nodes goes from a lower to a higher layer, strong predecessors are exactly those edges'
    /// sources, and an entry without strong predecessors is on layer 0.
    #[test]
    fn timeline_layers_respect_strong_order(s in specs()) {
        let g = build(&input(events(&s)));
        let tl = timeline(&g);
        let layer: BTreeMap<&str, usize> = tl.iter().map(|e| (e.node.as_str(), e.layer)).collect();
        let mut preds: BTreeMap<&str, BTreeSet<&str>> = BTreeMap::new();
        for e in g.edges.iter().filter(|e| e.edge_kind.is_order_strong() && !e.is_ambiguous() && !e.conflict_flags.iter().any(|f| f == "cycle")) {
            if let (Some(a), Some(b)) = (layer.get(e.src.as_str()), layer.get(e.dst.as_str())) {
                prop_assert!(a < b, "edge {:?} goes from layer {} to {}", e, a, b);
                preds.entry(e.dst.as_str()).or_default().insert(e.src.as_str());
            }
        }
        for entry in &tl {
            let want: Vec<String> = preds.get(entry.node.as_str()).map(|p| p.iter().map(|x| x.to_string()).collect()).unwrap_or_default();
            prop_assert_eq!(&entry.strong_predecessors, &want);
            if want.is_empty() {
                prop_assert_eq!(entry.layer, 0);
            }
        }
    }

    /// Without explicit identifiers, timestamps (however skewed) never produce a causal edge:
    /// only labelled `inferred` timing edges, and no MECHANISM_SUPPORTED or
    /// EXPERIMENT_SUPPORTED hypothesis.
    #[test]
    fn no_causal_edge_from_time_alone(s in specs()) {
        let mut evs = events(&s);
        for e in &mut evs {
            e.causation_ref = None;
            e.correlation_ref = None;
            e.trace_ref = None;
            e.transaction_ref = None;
            e.offset = None;
        }
        let g = build(&input(evs));
        prop_assert!(g.edges.iter().all(|e| !e.edge_kind.is_causal_strong() && !e.edge_kind.is_order_strong()), "{:?}", g.edges);
        for e in g.edges.iter().filter(|e| matches!(e.edge_kind, EdgeKind::ObservedPrecedes | EdgeKind::DependencyHypothesis)) {
            prop_assert_eq!(e.confidence.as_str(), "inferred");
        }
        for lid in 0..3 {
            let ex = explain_case(&finding(&format!("ol:{lid}")), &g, &[]);
            prop_assert!(ex.hypotheses.iter().all(|h| h.evidence_class >= EvidenceClass::ObservedFact), "{:?}", ex.hypotheses);
            prop_assert!(ex.hypotheses.iter().all(|h| h.evidence_class != EvidenceClass::MechanismSupported));
        }
        let t = timeline(&g);
        prop_assert!(t.iter().all(|e| e.layer == 0 && e.strong_predecessors.is_empty()));
    }

    /// Changing only the timestamps never adds, removes or redirects a causal or ordering edge.
    #[test]
    fn strong_edges_do_not_depend_on_timestamps(s in specs(), shift in prop::collection::vec(0u16..3600, 12)) {
        let a = build(&input(events(&s)));
        let mut retimed = events(&s);
        for (i, e) in retimed.iter_mut().enumerate() {
            let ts = t(shift[i % shift.len()] % 3600);
            e.event_time = Some(ts.clone());
            e.observed_time = ts;
        }
        let b = build(&input(retimed));
        prop_assert_eq!(strong_edges(&a), strong_edges(&b));
        prop_assert_eq!(&a.cycles, &b.cycles);
    }
}
