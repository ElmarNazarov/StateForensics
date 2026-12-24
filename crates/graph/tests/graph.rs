use sf_canonical::{CanonicalEvent, Classification, Op, Value};
use sf_diff::reconcile::{Category, Finding};
use sf_diff::{EvidenceRef, dsl::Unknown};
use sf_graph::*;
use std::collections::BTreeMap;

fn ev(source: &str, id: &str, offset: Option<&str>, lid: &str, t: &str, cause: Option<&str>, status: Option<&str>) -> CanonicalEvent {
    let mut fields = BTreeMap::new();
    if let Some(s) = status {
        fields.insert("status".to_string(), Value::str(s));
    }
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
        logical_entity_id: Some(lid.into()),
        schema_version: "v1".into(),
        event_time: Some(t.into()),
        observed_time: t.into(),
        clock_uncertainty_ms: 1000,
        causation_ref: cause.map(Into::into),
        correlation_ref: None,
        trace_ref: None,
        span_ref: None,
        parent_span_ref: None,
        before_ref: None,
        after_ref: None,
        fields,
        classification: Classification::Synthetic,
        digest: format!("sha256:{id}"),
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

fn input(events: Vec<CanonicalEvent>, findings: Vec<Finding>) -> GraphInput {
    GraphInput { events, findings, gaps: vec![], parents: BTreeMap::new(), focus: vec![], max_depth: 6, max_nodes: 2000, ..Default::default() }
}

/// T-18: explicit causation, identity and timing edges are distinct kinds; a missing cause
/// becomes an explicit MissingEvent node, never a fabricated edge to an unrelated event.
#[test]
fn edge_kinds_are_separated_and_missing_not_fabricated() {
    let g = build(&input(
        vec![
            ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:00Z", None, None),
            ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:05Z", Some("E1"), None),
            ev("warehouse", "W2", Some("8"), "ol:1", "2026-12-20T00:00:06Z", Some("E-unknown"), None),
        ],
        vec![],
    ));
    let kinds = |s: &str, d: &str| g.edges.iter().filter(|e| e.src == s && e.dst == d).map(|e| e.edge_kind).collect::<Vec<_>>();
    assert_eq!(kinds("ev:erp:E1", "ev:warehouse:W1"), vec![EdgeKind::ExplicitCausation, EdgeKind::ObservedPrecedes]);
    assert!(kinds("ev:erp:E1", "ev:warehouse:W2").iter().all(|k| *k != EdgeKind::ExplicitCausation));
    assert!(g.nodes.iter().any(|n| n.id == "missing:E-unknown" && n.kind == NodeKind::MissingEvent));
    let m = g.edges.iter().find(|e| e.src == "missing:E-unknown").unwrap();
    assert_eq!(m.confidence, "unknown");
    assert!(g.edges.iter().filter(|e| e.edge_kind == EdgeKind::ObservedPrecedes).all(|e| e.confidence == "inferred"));
    assert!(g.edges.iter().any(|e| e.edge_kind == EdgeKind::OffsetContiguous && e.src == "ev:warehouse:W1" && e.dst == "ev:warehouse:W2"));
}

#[test]
fn causal_cycle_is_flagged_not_dropped() {
    let g = build(&input(vec![ev("a", "X", None, "ol:1", "2026-12-20T00:00:00Z", Some("Y"), None), ev("b", "Y", None, "ol:1", "2026-12-20T00:00:01Z", Some("X"), None)], vec![]));
    assert_eq!(g.cycles.len(), 1);
    assert!(g.edges.iter().filter(|e| e.edge_kind == EdgeKind::ExplicitCausation).all(|e| e.conflict_flags.contains(&"cycle".to_string())));
}

/// T-19: skewed clocks — effect stamped before its cause gets a clock_conflict flag; and
/// overlapping timestamps never yield any ordering edge.
#[test]
fn skewed_clocks_never_create_causation() {
    let g = build(&input(vec![ev("erp", "E1", None, "ol:1", "2026-12-20T00:00:10Z", None, None), ev("wms", "W1", None, "ol:1", "2026-12-20T00:00:00Z", Some("E1"), None)], vec![]));
    let c = g.edges.iter().find(|e| e.edge_kind == EdgeKind::ExplicitCausation).unwrap();
    assert!(c.conflict_flags.contains(&"clock_conflict".to_string()));
    let close = build(&input(vec![ev("erp", "E1", None, "ol:1", "2026-12-20T00:00:00.500Z", None, None), ev("wms", "W1", None, "ol:1", "2026-12-20T00:00:01Z", None, None)], vec![]));
    assert!(close.edges.iter().all(|e| e.edge_kind != EdgeKind::ObservedPrecedes && e.edge_kind != EdgeKind::ExplicitCausation));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &close, &[]);
    assert!(h.iter().all(|h| h.evidence_class != EvidenceClass::MechanismSupported));
    // The explanation half with causation: a failure explicitly caused by the upstream change
    // supports a mechanism when the clocks agree, but not when the effect is stamped before
    // its cause (the clock-conflicted edge is not evidence).
    let f = finding("ol:1", Category::ConfirmedMismatch, 10, 8);
    let agree = build(&input(
        vec![ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:00Z", None, Some("APPROVED")), ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:05Z", Some("E1"), Some("PARTIAL_FAILURE"))],
        vec![],
    ));
    assert!(explain(&f, &agree, &[]).iter().any(|h| h.evidence_class == EvidenceClass::MechanismSupported), "control: consistent clocks support the mechanism");
    let skewed = build(&input(
        vec![ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:10Z", None, Some("APPROVED")), ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:00Z", Some("E1"), Some("PARTIAL_FAILURE"))],
        vec![],
    ));
    let e = skewed.edges.iter().find(|e| e.edge_kind == EdgeKind::ExplicitCausation).unwrap();
    assert!(e.conflict_flags.contains(&"clock_conflict".to_string()));
    let h = explain(&f, &skewed, &[]);
    assert!(h.iter().all(|h| h.evidence_class != EvidenceClass::MechanismSupported), "{h:#?}");
}

/// S1 + T-20/T-21: failure event explicitly caused by the upstream change → mechanism
/// supported; without it → unknown with missing evidence; experiment upgrades class.
#[test]
fn mechanism_vs_unknown_vs_experiment() {
    let with_failure = build(&input(
        vec![ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:00Z", None, Some("APPROVED")), ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:05Z", Some("E1"), Some("PARTIAL_FAILURE"))],
        vec![],
    ));
    let f = finding("ol:1", Category::ConfirmedMismatch, 10, 8);
    let h = explain(&f, &with_failure, &[]);
    assert_eq!(h[0].kind, "downstream_processing_failure");
    assert_eq!(h[0].evidence_class, EvidenceClass::MechanismSupported);
    assert!(h[0].supporting_refs.contains(&"ev:warehouse:W1".to_string()));

    let bare = build(&input(vec![ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:00Z", None, None), ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:00.2Z", None, None)], vec![]));
    let h = explain(&f, &bare, &[]);
    let u = h.iter().find(|h| h.kind == "unknown_cause").unwrap();
    assert_eq!(u.evidence_class, EvidenceClass::Unknown);
    assert!(!u.missing_evidence.is_empty());

    let x = Experiment {
        hypothesis_kind: "downstream_processing_failure".into(),
        trial_id: "t1".into(),
        reproduced: true,
        profile: "compose-demo@1".into(),
        fixture_version: "compose-demo@1+fixture.3".into(),
    };
    let h = explain(&f, &with_failure, &[x]);
    assert_eq!(h[0].evidence_class, EvidenceClass::ExperimentSupported);
    assert!(h[0].statement.contains("not a historical fact"));
    // The result is scoped to the fixture version the experiment ran on.
    assert!(h[0].statement.contains("compose-demo@1+fixture.3"), "{}", h[0].statement);
}

#[test]
fn duplicate_processing_detected_from_fanout() {
    let g = build(&input(
        vec![
            ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:00Z", None, None),
            ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:05Z", Some("E1"), None),
            ev("warehouse", "W2", Some("9"), "ol:1", "2026-12-20T00:00:07Z", Some("E1"), None),
        ],
        vec![],
    ));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 20), &g, &[]);
    assert!(h.iter().any(|h| h.kind == "duplicate_processing" && h.evidence_class == EvidenceClass::MechanismSupported));
}

/// SF-FR-21 / SF-T-19: a cause with two effects is duplicate processing only when the
/// effects repeat one effect (same operation, status and handler) over unflagged edges. A
/// clock-conflict edge, or two different effects (RESERVED then SHIPPED), is no mechanism.
#[test]
fn duplicate_processing_needs_unflagged_edges_and_repeated_effects() {
    // Effects stamped 30 s before their cause: both causation edges carry clock_conflict.
    let skewed = build(&input(
        vec![
            ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:30Z", None, None),
            ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:00Z", Some("E1"), None),
            ev("warehouse", "W2", Some("9"), "ol:1", "2026-12-20T00:00:01Z", Some("E1"), None),
        ],
        vec![],
    ));
    assert!(skewed.edges.iter().filter(|e| e.edge_kind == EdgeKind::ExplicitCausation).all(|e| e.conflict_flags.contains(&"clock_conflict".to_string())));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 20), &skewed, &[]);
    assert!(h.iter().all(|h| !(h.kind == "duplicate_processing" && h.evidence_class == EvidenceClass::MechanismSupported)), "{h:?}");
    // Two distinct state changes caused by one event are a workflow, not a duplicate.
    let workflow = build(&input(
        vec![
            ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:00Z", None, None),
            ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:05Z", Some("E1"), Some("RESERVED")),
            ev("warehouse", "W2", Some("9"), "ol:1", "2026-12-20T00:00:07Z", Some("E1"), Some("SHIPPED")),
        ],
        vec![],
    ));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 20), &workflow, &[]);
    assert!(h.iter().all(|h| h.kind != "duplicate_processing"), "{h:?}");
    // The same effect twice is still detected.
    let repeated = build(&input(
        vec![
            ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:00Z", None, None),
            ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:05Z", Some("E1"), Some("RESERVED")),
            ev("warehouse", "W2", Some("9"), "ol:1", "2026-12-20T00:00:07Z", Some("E1"), Some("RESERVED")),
        ],
        vec![],
    ));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 20), &repeated, &[]);
    let d = h.iter().find(|h| h.kind == "duplicate_processing").unwrap_or_else(|| panic!("{h:?}"));
    assert_eq!(d.evidence_class, EvidenceClass::MechanismSupported);
    assert_eq!(d.supporting_refs, vec!["ev:erp:E1", "ev:warehouse:W1", "ev:warehouse:W2"]);
}

/// SF-FR-21 / SF-T-19: an edge leaving the failure (a retry whose causation ref is the failed
/// event) is no evidence that the upstream change caused the failure.
#[test]
fn edge_out_of_failure_is_not_upstream_cause() {
    let g = build(&input(
        vec![
            ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:00Z", None, Some("APPROVED")),
            ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:05Z", None, Some("FAILED")),
            ev("warehouse", "W2", Some("8"), "ol:1", "2026-12-20T00:00:09Z", Some("W1"), Some("RETRYING")),
        ],
        vec![],
    ));
    assert!(g.edges.iter().any(|e| e.edge_kind == EdgeKind::ExplicitCausation && e.src == "ev:warehouse:W1" && e.dst == "ev:warehouse:W2"));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g, &[]);
    let d = h.iter().find(|h| h.kind == "downstream_processing_failure").unwrap_or_else(|| panic!("{h:?}"));
    assert_eq!(d.evidence_class, EvidenceClass::Correlated, "{}", d.statement);
    assert!(!d.statement.contains("explicitly caused"), "{}", d.statement);
}

/// SF-FR-22: a reproduced experiment upgrades only a hypothesis that claims the mechanism it
/// tested, never one that argues against it (redelivery "alone does not explain").
#[test]
fn experiment_never_upgrades_a_hypothesis_arguing_against_it() {
    let mut w1 = ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:05Z", None, None);
    let mut w1b = w1.clone();
    w1b.offset = Some("9".into());
    w1.offset = Some("7".into());
    let g = build(&input(vec![ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:00Z", None, None), w1, w1b], vec![]));
    let f = finding("ol:1", Category::ConfirmedMismatch, 10, 20);
    let before = explain(&f, &g, &[]);
    let r = before.iter().find(|h| h.kind == "redelivery").unwrap_or_else(|| panic!("{before:?}"));
    assert_eq!(r.evidence_class, EvidenceClass::ObservedFact);
    let x = Experiment { hypothesis_kind: "redelivery".into(), trial_id: "t9".into(), reproduced: true, profile: "compose-demo@1".into(), fixture_version: "compose-demo@1+fixture.3".into() };
    let after = explain(&f, &g, &[x]);
    let r = after.iter().find(|h| h.kind == "redelivery").unwrap();
    assert_eq!(r.evidence_class, EvidenceClass::ObservedFact, "{}", r.statement);
    assert!(!r.statement.contains("reproduced by controlled lab intervention"), "{}", r.statement);
    // The trial is recorded as evidence that conflicts with the hypothesis.
    assert!(r.conflicting_refs.contains(&"trial:t9".to_string()), "{r:?}");
}

/// SF-FR-21: a graph cut at its bound may miss conflicting evidence, so no rule-based
/// hypothesis on it is definitive (MECHANISM_SUPPORTED); the truncation is stated.
#[test]
fn truncated_graph_gives_no_definitive_mechanism() {
    let mut g = build(&input(
        vec![ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:00Z", None, Some("APPROVED")), ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:05Z", Some("E1"), Some("FAILED"))],
        vec![],
    ));
    let f = finding("ol:1", Category::ConfirmedMismatch, 10, 8);
    assert_eq!(explain(&f, &g, &[])[0].evidence_class, EvidenceClass::MechanismSupported);
    g.truncated = true;
    let h = explain(&f, &g, &[]);
    assert!(h.iter().all(|h| h.evidence_class != EvidenceClass::MechanismSupported), "{h:?}");
    let d = h.iter().find(|h| h.kind == "downstream_processing_failure").unwrap();
    assert_eq!(d.evidence_class, EvidenceClass::Correlated);
    assert!(d.missing_evidence.iter().any(|m| m.contains("truncated")), "{:?}", d.missing_evidence);
}

/// SF-FR-24 / SF-T-23: an entity of the same rule that is UNKNOWN_RULE or INFRA_ERROR is
/// undetermined, so the rule-based impact is not complete.
#[test]
fn impact_scope_counts_unknown_rule_and_infra_error_as_uncertain() {
    for cat in [Category::UnknownRule, Category::InfraError] {
        let all = vec![finding("ol:1", Category::ConfirmedMismatch, 10, 8), finding("ol:2", cat, 1, 1), finding("ol:3", Category::Matched, 1, 1)];
        let s = impact_scope(&all[0], &all, &[]);
        assert_eq!(s.affected_count, 1);
        assert_eq!(s.uncertain_count, 1, "{cat:?}");
        assert!(!s.complete, "{cat:?}");
    }
    let all = vec![finding("ol:1", Category::ConfirmedMismatch, 10, 8), finding("ol:3", Category::ExpectedDifference, 1, 1), finding("ol:4", Category::Matched, 1, 1)];
    assert!(impact_scope(&all[0], &all, &[]).complete);
}

#[test]
fn ai_proposals_are_grounded_and_capped() {
    let g = build(&input(vec![ev("erp", "E1", None, "ol:1", "2026-12-20T00:00:00Z", None, None)], vec![]));
    let p = |id: &str, refs: &[&str]| Hypothesis {
        id: id.into(),
        kind: "ai".into(),
        statement: "s".into(),
        evidence_class: EvidenceClass::MechanismSupported,
        supporting_refs: refs.iter().map(|s| s.to_string()).collect(),
        conflicting_refs: vec![],
        missing_evidence: vec![],
        next_observations: vec![],
        origin: "ai".into(),
        intervention_candidates: vec!["replay_event".into(), "DROP TABLE".into()],
    };
    let (ok, rej) = ground_proposals(vec![p("a", &["ev:erp:E1"]), p("b", &["ev:erp:NOPE"]), p("c", &[])], &g);
    assert_eq!(ok.len(), 1);
    assert_eq!(ok[0].evidence_class, EvidenceClass::Correlated);
    assert_eq!(ok[0].intervention_candidates, vec!["replay_event".to_string()]);
    assert_eq!(rej.len(), 2);
}

#[test]
fn timeline_is_partial_order() {
    let g = build(&input(
        vec![
            ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:09Z", None, None),
            ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:05Z", Some("E1"), None),
            ev("logistics", "L1", None, "ol:1", "2026-12-20T00:00:00Z", None, None),
        ],
        vec![],
    ));
    let t = timeline(&g);
    let layer = |n: &str| t.iter().find(|e| e.node == n).unwrap().layer;
    assert_eq!(layer("ev:erp:E1"), 0);
    assert_eq!(layer("ev:warehouse:W1"), 1, "explicit causation orders W1 after E1 despite its earlier timestamp");
    assert_eq!(layer("ev:logistics:L1"), 0, "unrelated event is incomparable (no strong predecessor)");
}

/// T-22/T-23: impact count is partial when sources are incomplete; unrelated rules untouched.
#[test]
fn impact_scope_reports_incompleteness() {
    let mut all = vec![finding("ol:1", Category::ConfirmedMismatch, 10, 8), finding("ol:2", Category::ConfirmedMismatch, 5, 4), finding("ol:3", Category::SourceGap, 1, 1)];
    let mut other = finding("ol:4", Category::ConfirmedMismatch, 1, 2);
    other.rule_id = "other".into();
    all.push(other);
    let s = impact_scope(&all[0], &all, &["warehouse".into()]);
    assert_eq!(s.affected_count, 2);
    assert_eq!(s.uncertain_count, 1);
    assert!(!s.complete);
    assert!(s.statement.contains("unknown"));
    let s2 = impact_scope(&all[0], &all[..2], &[]);
    assert!(s2.complete);
    let _ = Unknown::NoAuthority { field: "x".into() };
}

#[test]
fn bounded_subgraph() {
    let mut events = vec![];
    for i in 0..50 {
        events.push(ev("erp", &format!("E{i}"), Some(&i.to_string()), &format!("ol:{i}"), "2026-12-20T00:00:00Z", None, None));
    }
    let mut inp = input(events, vec![]);
    inp.focus = vec!["ol:0".into()];
    inp.max_depth = 2;
    let g = build(&inp);
    assert!(g.nodes.len() < 10, "got {}", g.nodes.len());
}

/// A bare causation ref that names event ids in several sources is ambiguous; it
/// never becomes an observed causal edge. A source-qualified ref resolves to one event.
#[test]
fn causation_ref_is_resolved_per_source() {
    let g = build(&input(
        vec![
            ev("erp", "1001", None, "order:9", "2026-12-20T00:00:00Z", None, None),
            ev("wms", "1001", None, "ol:2", "2026-12-20T00:00:01Z", None, None),
            ev("wms", "W5", None, "ol:1", "2026-12-20T00:00:02Z", Some("1001"), None),
            ev("wms", "W6", None, "ol:1", "2026-12-20T00:00:03Z", Some("erp:1001"), None),
        ],
        vec![],
    ));
    let into = |d: &str| g.edges.iter().filter(|e| e.dst == d && e.edge_kind == EdgeKind::ExplicitCausation).collect::<Vec<_>>();
    let w5 = into("ev:wms:W5");
    assert_eq!(w5.len(), 2);
    assert!(w5.iter().all(|e| e.confidence == "unknown" && e.conflict_flags.contains(&"ambiguous_causation_ref".to_string())), "{w5:?}");
    let w6 = into("ev:wms:W6");
    assert_eq!(w6.len(), 1);
    assert_eq!((w6[0].src.as_str(), w6[0].confidence.as_str()), ("ev:erp:1001", "observed"));
}

/// A causation ref that is both a literal event id containing ':' and a '<source>:<id>' pair
/// names two different events: ambiguous, never one observed edge.
#[test]
fn causation_ref_with_colon_is_ambiguous_when_it_also_splits() {
    let g = build(&input(
        vec![
            ev("kafka", "wms:77", None, "ol:9", "2026-12-20T00:00:00Z", None, None),
            ev("wms", "77", None, "ol:2", "2026-12-20T00:00:01Z", None, None),
            ev("erp", "E1", None, "ol:1", "2026-12-20T00:00:02Z", Some("wms:77"), None),
            ev("kafka", "k:1", None, "ol:9", "2026-12-20T00:00:00Z", None, None),
            ev("erp", "E2", None, "ol:1", "2026-12-20T00:00:03Z", Some("k:1"), None),
        ],
        vec![],
    ));
    let into = |d: &str| g.edges.iter().filter(|e| e.dst == d && e.edge_kind == EdgeKind::ExplicitCausation).collect::<Vec<_>>();
    let e1 = into("ev:erp:E1");
    assert_eq!(e1.len(), 2, "{e1:?}");
    assert!(e1.iter().all(|e| e.confidence == "unknown" && e.conflict_flags.contains(&"ambiguous_causation_ref".to_string())), "{e1:?}");
    // A literal id with ':' whose split names no event resolves to that event alone.
    let e2 = into("ev:erp:E2");
    assert_eq!(e2.len(), 1);
    assert_eq!((e2[0].src.as_str(), e2[0].confidence.as_str()), ("ev:kafka:k:1", "observed"));
}

/// A failure of a sibling entity that shares the upstream cause is not evidence of
/// the mechanism for this entity.
#[test]
fn sibling_failure_is_not_mechanism_for_this_entity() {
    let g = build(&input(
        vec![
            ev("erp", "E1", Some("1"), "order:1", "2026-12-20T00:00:00Z", None, Some("APPROVED")),
            ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:05Z", Some("E1"), Some("RESERVED")),
            ev("warehouse", "W2", Some("8"), "ol:2", "2026-12-20T00:00:06Z", Some("E1"), Some("FAILED")),
        ],
        vec![],
    ));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g, &[]);
    assert!(h.iter().all(|h| h.kind != "downstream_processing_failure"), "{h:?}");
    // The sibling's own finding still gets the mechanism.
    let h2 = explain(&finding("ol:2", Category::ConfirmedMismatch, 10, 8), &g, &[]);
    assert!(h2.iter().any(|h| h.kind == "downstream_processing_failure" && h.evidence_class == EvidenceClass::MechanismSupported));
}

/// A causal edge flagged as a clock conflict or cycle does not support a mechanism.
#[test]
fn flagged_causal_edge_is_not_mechanism() {
    let g = build(&input(
        vec![ev("erp", "E1", Some("1"), "ol:1", "2026-12-20T00:00:30Z", None, Some("APPROVED")), ev("warehouse", "W1", Some("7"), "ol:1", "2026-12-20T00:00:00Z", Some("E1"), Some("FAILED"))],
        vec![],
    ));
    let h = explain(&finding("ol:1", Category::ConfirmedMismatch, 10, 8), &g, &[]);
    let d = h.iter().find(|h| h.kind == "downstream_processing_failure").unwrap();
    assert_eq!(d.evidence_class, EvidenceClass::Correlated);
}
