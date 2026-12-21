use rust_decimal::Decimal;
use serde_json::json;
use sf_canonical::Value;
use sf_diff::reconcile::{Category, Completeness, CompletenessStatus, EntityView, ReconcileInput, reconcile};
use sf_diff::{RuleSpec, SourceState};
use std::collections::{BTreeMap, BTreeSet};
use std::str::FromStr;

fn dec(s: &str) -> Value {
    Value::dec(Decimal::from_str(s).unwrap(), None)
}

fn st(fields: &[(&str, Value)], t: &str) -> SourceState {
    let f: BTreeMap<_, _> = fields.iter().map(|(k, v)| (k.to_string(), v.clone())).collect();
    SourceState { present: true, fields: f.clone(), last_change: Some(t.into()), history: vec![f], evidence: vec![], order_basis: "offset".into() }
}

fn view(lid: &str, sources: Vec<(&str, SourceState)>) -> EntityView {
    EntityView { logical_id: lid.into(), entity_type: "order_line".into(), identity: "resolved".into(), parent: None, sources: sources.into_iter().map(|(s, v)| (s.to_string(), v)).collect() }
}

fn complete(srcs: &[&str]) -> BTreeMap<String, Completeness> {
    srcs.iter().map(|s| (s.to_string(), Completeness { status: CompletenessStatus::Complete, watermark: None, clock_uncertainty_ms: 0, note: None, ..Default::default() })).collect()
}

/// S1: warehouse reserved must equal ERP approved quantity after 120 s when both feeds complete.
fn s1_rules() -> RuleSpec {
    serde_json::from_value(json!({
        "version": 1,
        "authorities": [{"entityType": "order_line", "field": "quantity", "source": "erp", "version": 1, "lifecycle": {"field": "status", "in": ["APPROVED"]}}],
        "invariants": [{
            "id": "warehouse-reserved-eq-erp-qty", "version": 1, "entityType": "order_line", "status": "approved",
            "precondition": {"op": "eq", "args": [{"field": "status", "source": "erp"}, {"lit": {"t": "str", "v": "APPROVED"}}]},
            "statement": {"op": "eq", "args": [{"field": "reserved", "source": "warehouse"}, {"authority": "quantity"}]},
            "lagSeconds": 120, "requires": ["erp", "warehouse"], "severity": "high"
        }]
    }))
    .unwrap()
}

fn s1_input(cutoff: &str, reserved: &str) -> ReconcileInput {
    ReconcileInput {
        rules: s1_rules(),
        cutoff: cutoff.into(),
        entities: vec![view(
            "order_line:10482|1",
            vec![
                ("erp", st(&[("status", Value::str("APPROVED")), ("quantity", dec("10"))], "2026-12-20T00:00:00.000Z")),
                ("warehouse", st(&[("reserved", dec(reserved))], "2026-12-20T00:00:01.000Z")),
            ],
        )],
        completeness: complete(&["erp", "warehouse"]),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    }
}

#[test]
fn s1_pending_within_window_then_confirmed() {
    let early = reconcile(&s1_input("2026-12-20T00:01:00Z", "8")).unwrap();
    assert_eq!(early.findings[0].category, Category::PendingWindow);
    let late_input = ReconcileInput { previous: early.findings.clone(), ..s1_input("2026-12-20T00:05:00Z", "8") };
    let late = reconcile(&late_input).unwrap();
    let f = &late.findings[0];
    assert_eq!(f.category, Category::ConfirmedMismatch);
    assert_eq!(f.expected, Some(dec("10")));
    assert_eq!(f.actual, Some(dec("8")));
    assert_eq!(f.authority.as_deref(), Some("erp"));
    // Revision supersedes the earlier pending finding; the old one is not rewritten.
    assert_eq!(f.revision, 2);
    assert_eq!(f.supersedes.as_deref(), Some(early.findings[0].finding_id.as_str()));
    assert_eq!(late.superseded, vec![early.findings[0].finding_id.clone()]);
}

#[test]
fn s1_matched_when_equal() {
    let out = reconcile(&s1_input("2026-12-20T00:05:00Z", "10")).unwrap();
    assert_eq!(out.findings[0].category, Category::Matched);
}

#[test]
fn source_gap_never_confirms_missing() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.completeness.insert("warehouse".into(), Completeness { status: CompletenessStatus::Gap, watermark: None, clock_uncertainty_ms: 0, note: None, ..Default::default() });
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::SourceGap);
    // Missing record + gap → SOURCE_GAP, not CONFIRMED.
    input.entities[0].sources.remove("warehouse");
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::SourceGap);
    // Heuristic watermark is not proof of absence either.
    input
        .completeness
        .insert("warehouse".into(), Completeness { status: CompletenessStatus::Heuristic, watermark: Some("2026-12-20T01:00:00Z".into()), clock_uncertainty_ms: 0, note: None, ..Default::default() });
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::SourceGap);
}

#[test]
fn missing_record_in_complete_source_after_window_is_confirmed() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.entities[0].sources.remove("warehouse");
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::ConfirmedMismatch);
    assert!(f.reason.contains("missing"));
}

#[test]
fn watermark_bounds_comparable_cutoff() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    // Warehouse only reliably complete until 00:01:00 → still inside 120 s lag window.
    input.completeness.insert(
        "warehouse".into(),
        Completeness { status: CompletenessStatus::Watermark, watermark: Some("2026-12-20T00:01:00Z".into()), clock_uncertainty_ms: 1000, note: None, ..Default::default() },
    );
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::PendingWindow);
    assert_eq!(f.comparable_cutoff.as_deref(), Some("2026-12-20T00:00:59.000Z"));
}

#[test]
fn ambiguous_identity_blocks_comparison() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.entities[0].identity = "ambiguous".into();
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::AmbiguousIdentity);
}

#[test]
fn unapproved_rule_is_unknown_rule() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.rules.invariants[0].status = "draft".into();
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::UnknownRule);
}

/// T-14 / S4: authority follows lifecycle; ERP draft is not authoritative.
#[test]
fn authority_follows_lifecycle() {
    let rules: RuleSpec = serde_json::from_value(json!({
        "authorities": [
            {"entityType": "order_line", "field": "total", "source": "accounting", "version": 2, "lifecycle": {"field": "state", "in": ["POSTED"]}}
        ],
        "invariants": [{"id": "erp-total-eq-posted", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "total", "source": "erp"}, {"authority": "total"}]},
            "requires": ["erp", "accounting"]}]
    }))
    .unwrap();
    let mk = |state: &str| ReconcileInput {
        rules: rules.clone(),
        cutoff: "2026-12-21T00:00:00Z".into(),
        entities: vec![view(
            "order_line:1",
            vec![
                ("erp", st(&[("total", Value::dec(Decimal::from(100), Some("EUR")))], "2026-12-20T00:00:00Z")),
                ("accounting", st(&[("total", Value::dec(Decimal::from(119), Some("EUR"))), ("state", Value::str(state))], "2026-12-20T00:00:00Z")),
            ],
        )],
        completeness: complete(&["erp", "accounting"]),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    };
    let draft = reconcile(&mk("DRAFT")).unwrap();
    assert_eq!(draft.findings[0].category, Category::UnknownRule, "no applicable authority while not posted");
    let posted = reconcile(&mk("POSTED")).unwrap();
    assert_eq!(posted.findings[0].category, Category::ConfirmedMismatch);
    assert_eq!(posted.findings[0].authority_version, Some(2));
}

/// A record missing downstream is not a confirmed mismatch when no authority applies
/// (e.g. the upstream document is still a draft): the expectation itself is undefined.
#[test]
fn missing_record_without_applicable_authority_is_unknown_rule() {
    let mut rules = s1_rules();
    rules.invariants[0].precondition = None;
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.rules = rules;
    input.entities[0].sources.get_mut("erp").unwrap().fields.insert("status".into(), Value::str("DRAFT"));
    input.entities[0].sources.remove("warehouse");
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::UnknownRule, "{}", f.reason);
}

/// T-13: currency mismatch without approved rate → UNKNOWN_RULE, never a guessed conversion.
#[test]
fn unit_mismatch_without_rate_is_unknown() {
    let rules: RuleSpec = serde_json::from_value(json!({
        "invariants": [{"id": "amount-eq", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "amount", "source": "a"}, {"field": "amount", "source": "b"}]},
            "requires": ["a", "b"]}]
    }))
    .unwrap();
    let mut input = ReconcileInput {
        rules,
        cutoff: "2026-12-21T00:00:00Z".into(),
        entities: vec![view(
            "order_line:1",
            vec![
                ("a", st(&[("amount", Value::dec(Decimal::from(92), Some("EUR")))], "2026-12-20T00:00:00Z")),
                ("b", st(&[("amount", Value::dec(Decimal::from(100), Some("USD")))], "2026-12-20T00:00:00Z")),
            ],
        )],
        completeness: complete(&["a", "b"]),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    };
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::UnknownRule);
    input.rules.conversions = serde_json::from_value(json!([{"from": "USD", "to": "EUR", "rate": "0.92", "version": 1, "status": "approved"}])).unwrap();
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::Matched);
}

#[test]
fn expected_difference_and_tolerance() {
    let rules: RuleSpec = serde_json::from_value(json!({
        "invariants": [{"id": "amount-close", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "amount", "source": "a"}, {"field": "amount", "source": "b"}]},
            "tolerance": {"abs": "0.01"},
            "expectedDifference": {"op": "eq", "args": [{"field": "kind", "source": "b"}, {"lit": {"t": "str", "v": "GIFT"}}]},
            "requires": ["a", "b"]}]
    }))
    .unwrap();
    let mk = |b: &str, kind: &str| ReconcileInput {
        rules: rules.clone(),
        cutoff: "2026-12-21T00:00:00Z".into(),
        entities: vec![view(
            "order_line:1",
            vec![("a", st(&[("amount", dec("10.00"))], "2026-12-20T00:00:00Z")), ("b", st(&[("amount", dec(b)), ("kind", Value::str(kind))], "2026-12-20T00:00:00Z"))],
        )],
        completeness: complete(&["a", "b"]),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    };
    assert_eq!(reconcile(&mk("10.01", "SALE")).unwrap().findings[0].category, Category::Matched);
    assert_eq!(reconcile(&mk("10.02", "SALE")).unwrap().findings[0].category, Category::ConfirmedMismatch);
    assert_eq!(reconcile(&mk("0", "GIFT")).unwrap().findings[0].category, Category::ExpectedDifference);
}

#[test]
fn children_sum_and_transition() {
    let rules: RuleSpec = serde_json::from_value(json!({
        "invariants": [
            {"id": "header-total-eq-lines", "version": 1, "entityType": "order", "status": "approved",
             "statement": {"op": "eq", "args": [{"field": "total", "source": "erp"}, {"children": {"entityType": "order_line", "field": "amount", "source": "erp"}, "agg": "sum"}]},
             "requires": ["erp"]},
            {"id": "status-transitions", "version": 1, "entityType": "order", "status": "approved",
             "statement": {"op": "transition", "args": [{"field": "status", "source": "erp"}], "allowed": [["NEW", "APPROVED"], ["APPROVED", "SHIPPED"]]},
             "requires": ["erp"]}
        ]
    }))
    .unwrap();
    let mut header = view("order:1", vec![("erp", st(&[("total", dec("30")), ("status", Value::str("SHIPPED"))], "2026-12-20T00:00:00Z"))]);
    header.entity_type = "order".into();
    header.sources.get_mut("erp").unwrap().history = vec![[("status".to_string(), Value::str("NEW"))].into(), [("status".to_string(), Value::str("SHIPPED"))].into()];
    let mut l1 = view("order_line:1|1", vec![("erp", st(&[("amount", dec("10"))], "2026-12-20T00:00:00Z"))]);
    l1.parent = Some("order:1".into());
    let mut l2 = view("order_line:1|2", vec![("erp", st(&[("amount", dec("20"))], "2026-12-20T00:00:00Z"))]);
    l2.parent = Some("order:1".into());
    let input = ReconcileInput {
        rules,
        cutoff: "2026-12-21T00:00:00Z".into(),
        entities: vec![header, l1, l2],
        completeness: complete(&["erp"]),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    };
    let out = reconcile(&input).unwrap();
    let by_rule: BTreeMap<_, _> = out.findings.iter().map(|f| (f.rule_id.as_str(), f.category)).collect();
    assert_eq!(by_rule["header-total-eq-lines"], Category::Matched);
    assert_eq!(by_rule["status-transitions"], Category::ConfirmedMismatch, "NEW→SHIPPED skips APPROVED");
}

/// T-16: same immutable input + rules → identical digest.
#[test]
fn deterministic_digest() {
    let a = reconcile(&s1_input("2026-12-20T00:05:00Z", "8")).unwrap();
    let b = reconcile(&s1_input("2026-12-20T00:05:00Z", "8")).unwrap();
    assert_eq!(a.digest, b.digest);
    assert_eq!(serde_json::to_string(&a.findings).unwrap(), serde_json::to_string(&b.findings).unwrap());
}

#[test]
fn null_value_is_possible_not_confirmed() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.entities[0].sources.get_mut("warehouse").unwrap().fields.insert("reserved".into(), Value::Null);
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::PossibleMismatch);
}

proptest::proptest! {
    /// Never CONFIRMED when any required source is incomplete (SF-NFR-09).
    #[test]
    fn no_confirmed_on_incomplete(reserved in 0u32..20, status_idx in 0usize..5) {
        let statuses = [CompletenessStatus::Partial, CompletenessStatus::Gap, CompletenessStatus::Unavailable, CompletenessStatus::Unknown, CompletenessStatus::Heuristic];
        let mut input = s1_input("2026-12-22T00:00:00Z", &reserved.to_string());
        input.completeness.insert("warehouse".into(), Completeness { status: statuses[status_idx].clone(), watermark: None, clock_uncertainty_ms: 0, note: None, ..Default::default() });
        for f in reconcile(&input).unwrap().findings {
            proptest::prop_assert_ne!(f.category, Category::ConfirmedMismatch);
        }
    }
}

fn gap() -> Completeness {
    Completeness { status: CompletenessStatus::Gap, watermark: None, clock_uncertainty_ms: 0, note: None, ..Default::default() }
}

fn ev(source: &str, id: &str) -> sf_diff::EvidenceRef {
    sf_diff::EvidenceRef { source: source.into(), event_id: id.into(), partition: "p0".into(), offset: None, digest: format!("sha256:{id}") }
}

/// A record of the counterpart source whose identity is unresolved could be the
/// "missing" record, so absence is not confirmed.
#[test]
fn unresolved_counterpart_blocks_confirmed_missing() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.entities[0].sources.remove("warehouse");
    input.unresolved = [("order_line".to_string(), BTreeSet::from(["warehouse".to_string()]))].into();
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::AmbiguousIdentity, "{}", f.reason);
    // Unresolved records of another entity type or source do not matter.
    input.unresolved = [("order".to_string(), BTreeSet::from(["warehouse".to_string()])), ("order_line".to_string(), BTreeSet::from(["crm".to_string()]))].into();
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::ConfirmedMismatch);
}

fn header_rules(agg: &str, lag: u64) -> RuleSpec {
    serde_json::from_value(json!({
        "invariants": [{"id": "header-eq-lines", "version": 1, "entityType": "order", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "total", "source": "erp"}, {"children": {"entityType": "order_line", "field": "amount", "source": "erp"}, "agg": agg}]},
            "lagSeconds": lag, "requires": ["erp"]}]
    }))
    .unwrap()
}

fn child(lid: &str, et: &str, amount: &str, t: &str) -> EntityView {
    let mut v = view(lid, vec![("erp", st(&[("amount", dec(amount))], t))]);
    v.entity_type = et.into();
    v.parent = Some("order:1".into());
    v
}

fn header_input(total: &str, rules: RuleSpec, kids: Vec<EntityView>) -> ReconcileInput {
    let mut header = view("order:1", vec![("erp", st(&[("total", dec(total))], "2026-12-20T00:00:00Z"))]);
    header.entity_type = "order".into();
    let mut entities = vec![header];
    entities.extend(kids);
    ReconcileInput {
        rules,
        cutoff: "2026-12-21T00:00:00Z".into(),
        entities,
        completeness: complete(&["erp"]),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    }
}

/// Aggregates read only children of the declared entity type.
#[test]
fn children_aggregate_filters_by_entity_type() {
    let kids = || {
        vec![
            child("order_line:1|1", "order_line", "10", "2026-12-20T00:00:00Z"),
            child("order_line:1|2", "order_line", "20", "2026-12-20T00:00:00Z"),
            child("shipment:1", "shipment", "30", "2026-12-20T00:00:00Z"),
        ]
    };
    let out = reconcile(&header_input("30", header_rules("sum", 0), kids())).unwrap();
    assert_eq!(out.findings[0].category, Category::Matched, "{}", out.findings[0].reason);
    let out = reconcile(&header_input("2", header_rules("count", 0), kids())).unwrap();
    assert_eq!(out.findings[0].category, Category::Matched, "{}", out.findings[0].reason);
    // A child of the aggregated type with unresolved identity makes the aggregate undecidable.
    let mut k = kids();
    k[1].identity = "ambiguous".into();
    let out = reconcile(&header_input("99", header_rules("sum", 0), k)).unwrap();
    assert_eq!(out.findings[0].category, Category::AmbiguousIdentity, "{}", out.findings[0].reason);
}

/// A recent child change keeps the aggregate rule inside its lag window, and the
/// children's evidence is part of the finding.
#[test]
fn child_change_keeps_window_open_and_adds_evidence() {
    let mut l1 = child("order_line:1|1", "order_line", "10", "2026-12-20T00:00:00Z");
    let mut l2 = child("order_line:1|2", "order_line", "25", "2026-12-20T23:59:50Z");
    l1.sources.get_mut("erp").unwrap().evidence = vec![ev("erp", "L1")];
    l2.sources.get_mut("erp").unwrap().evidence = vec![ev("erp", "L2")];
    let out = reconcile(&header_input("30", header_rules("sum", 300), vec![l1, l2])).unwrap();
    let f = out.findings.iter().find(|f| f.logical_id == "order:1").unwrap();
    assert_eq!(f.category, Category::PendingWindow, "{}", f.reason);
    let ids: Vec<&str> = f.evidence.iter().map(|e| e.event_id.as_str()).collect();
    assert!(ids.contains(&"L1") && ids.contains(&"L2"), "{ids:?}");
}

/// A source read by the statement is checked for completeness even when the rule
/// does not list it in `requires`.
#[test]
fn referenced_source_outside_requires_is_checked_for_completeness() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.rules.invariants[0].requires = vec!["erp".into()];
    input.completeness.insert("warehouse".into(), gap());
    input.entities[0].sources.remove("warehouse");
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::SourceGap, "{}", f.reason);
    assert_eq!(sf_diff::reconcile::referenced_sources(&input.rules.invariants[0], &input.rules), BTreeSet::from(["erp".to_string(), "warehouse".to_string()]));
}

/// When the precondition stops holding, the earlier finding is superseded by a
/// non-mismatch revision instead of staying live.
#[test]
fn finding_superseded_when_invariant_stops_applying() {
    let first = reconcile(&s1_input("2026-12-20T00:05:00Z", "8")).unwrap();
    assert_eq!(first.findings[0].category, Category::ConfirmedMismatch);
    let mut input = s1_input("2026-12-20T00:10:00Z", "8");
    input.previous = first.findings.clone();
    input.entities[0].sources.get_mut("erp").unwrap().fields.insert("status".into(), Value::str("CANCELLED"));
    let out = reconcile(&input).unwrap();
    assert_eq!(out.findings.len(), 1);
    let f = &out.findings[0];
    assert_eq!(f.category, Category::Matched);
    assert!(f.reason.contains("not applicable"), "{}", f.reason);
    assert_eq!(f.supersedes.as_deref(), Some(first.findings[0].finding_id.as_str()));
    assert_eq!(out.superseded, vec![first.findings[0].finding_id.clone()]);
    assert_eq!(out.summary.not_applicable, 1);
    // A later run with the same state keeps that revision (no churn).
    let mut again = s1_input("2026-12-20T00:15:00Z", "8");
    again.previous = out.findings.clone();
    again.entities[0].sources.get_mut("erp").unwrap().fields.insert("status".into(), Value::str("CANCELLED"));
    let out2 = reconcile(&again).unwrap();
    assert_eq!(out2.findings[0].finding_id, f.finding_id);
    assert!(out2.superseded.is_empty());
    // Without a previous finding nothing is emitted for a non-applicable rule.
    let mut fresh = s1_input("2026-12-20T00:10:00Z", "8");
    fresh.entities[0].sources.get_mut("erp").unwrap().fields.insert("status".into(), Value::str("CANCELLED"));
    assert!(reconcile(&fresh).unwrap().findings.is_empty());
}

/// A precondition that reads a record missing from an incomplete source is a
/// SOURCE_GAP, not "not applicable".
#[test]
fn precondition_missing_record_in_gapped_source_is_source_gap() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.entities[0].sources.remove("erp");
    input.completeness.insert("erp".into(), gap());
    let out = reconcile(&input).unwrap();
    assert_eq!(out.findings.len(), 1);
    assert_eq!(out.findings[0].category, Category::SourceGap, "{}", out.findings[0].reason);
    // With complete sources the closed-world reading holds: no ERP record → not applicable.
    input.completeness = complete(&["erp", "warehouse"]);
    assert!(reconcile(&input).unwrap().findings.is_empty());
}

/// Authority validity compares instants, not strings.
#[test]
fn authority_validity_compares_instants() {
    let mut input = s1_input("2026-05-31T23:00:00Z", "10");
    // validFrom 2026-06-01T00:00+02:00 == 2026-05-31T22:00Z, before the cutoff.
    input.rules.authorities[0].valid_from = Some("2026-06-01T00:00:00+02:00".into());
    for s in input.entities[0].sources.values_mut() {
        s.last_change = Some("2026-05-31T20:00:00Z".into());
    }
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::Matched, "{}", f.reason);
    // A date-only validTo means midnight UTC; the authority is no longer valid at the cutoff.
    input.rules.authorities[0].valid_from = None;
    input.rules.authorities[0].valid_to = Some("2026-05-31".into());
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::UnknownRule);
    // An unparsable bound never makes an authority applicable.
    input.rules.authorities[0].valid_to = Some("someday".into());
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::UnknownRule);
}

/// A statement that holds only because a record is absent from an incomplete
/// source is not MATCHED.
#[test]
fn holding_statement_based_on_absence_in_gapped_source_is_not_matched() {
    let rules: RuleSpec = serde_json::from_value(json!({
        "invariants": [{"id": "no-reservation", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "absent", "args": [{"field": "reserved", "source": "warehouse"}]},
            "requires": ["erp", "warehouse"]}]
    }))
    .unwrap();
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.rules = rules;
    input.entities[0].sources.remove("warehouse");
    input.completeness.insert("warehouse".into(), gap());
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::SourceGap, "{}", f.reason);
    // Unresolved warehouse records could be the absent one.
    input.completeness = complete(&["erp", "warehouse"]);
    input.unresolved = [("order_line".to_string(), BTreeSet::from(["warehouse".to_string()]))].into();
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::AmbiguousIdentity);
    // Complete and resolved: absence is proven.
    input.unresolved = Default::default();
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::Matched);
    // An empty child aggregate over a gapped source is not MATCHED either.
    let mut h = header_input("0", header_rules("count", 0), vec![]);
    h.completeness.insert("erp".into(), gap());
    assert_eq!(reconcile(&h).unwrap().findings[0].category, Category::SourceGap);
}

/// Several versions of one invariant id produce one finding chain (the latest
/// approved version), so revisions do not flip between versions on every run.
#[test]
fn one_finding_chain_per_rule_id_across_versions() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    let mut v2 = input.rules.invariants[0].clone();
    v2.version = 2;
    v2.lag_seconds = 60;
    input.rules.invariants.push(v2);
    let out = reconcile(&input).unwrap();
    assert_eq!(out.findings.len(), 1);
    assert_eq!(out.findings[0].rule_version, 2);
    let again = ReconcileInput { previous: out.findings.clone(), ..input.clone() };
    let out2 = reconcile(&again).unwrap();
    assert_eq!(out2.findings.len(), 1);
    assert_eq!(out2.findings[0].finding_id, out.findings[0].finding_id);
    assert!(out2.superseded.is_empty());
    // A draft newer version does not displace the approved one.
    input.rules.invariants[1].status = "draft".into();
    let out3 = reconcile(&input).unwrap();
    assert_eq!(out3.findings.len(), 1);
    assert_eq!(out3.findings[0].rule_version, 1);
}

/// An approved authority that is not valid at the cutoff is not read,
/// so its source does not gate completeness; it still does at cutoffs inside its validity.
#[test]
fn expired_authority_source_does_not_gate_coverage() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    let mut legacy = input.rules.authorities[0].clone();
    legacy.source = "legacy".into();
    legacy.valid_to = Some("2025-01-01".into());
    input.rules.authorities[0].valid_from = Some("2025-01-01".into());
    input.rules.authorities.insert(0, legacy);
    input.completeness.insert("legacy".into(), Completeness { status: CompletenessStatus::Unavailable, watermark: None, clock_uncertainty_ms: 0, note: None, ..Default::default() });
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::ConfirmedMismatch, "{}", f.reason);
    // The static view (no cutoff) does not require a bounded authority's source.
    assert_eq!(sf_diff::reconcile::referenced_sources(&input.rules.invariants[0], &input.rules), BTreeSet::from(["erp".to_string(), "warehouse".to_string()]));
    // At a cutoff where the legacy authority applies, its unavailable source is a gap.
    let mut old = input.clone();
    old.cutoff = "2024-06-01T00:00:00Z".into();
    for s in old.entities[0].sources.values_mut() {
        s.last_change = Some("2024-05-01T00:00:00Z".into());
    }
    old.entities[0].sources.insert("legacy".into(), st(&[("status", Value::str("APPROVED")), ("quantity", dec("10"))], "2024-05-01T00:00:00Z"));
    let f = &reconcile(&old).unwrap().findings[0];
    assert_eq!(f.category, Category::SourceGap, "{}", f.reason);
}

/// An earlier finding of an entity that is not evaluated in this run (no records
/// at the cutoff, re-keyed, filtered) gets a closing or stale revision instead of staying live.
#[test]
fn finding_of_entity_absent_from_run_gets_stale_revision() {
    let first = reconcile(&s1_input("2026-12-20T00:05:00Z", "8")).unwrap();
    assert_eq!(first.findings[0].category, Category::ConfirmedMismatch);
    let mut input = s1_input("2026-12-20T00:10:00Z", "8");
    input.entities.clear();
    input.completeness.insert("warehouse".into(), gap());
    let mut foreign = first.findings[0].clone();
    foreign.rule_id = "not-in-this-rule-set".into();
    foreign.finding_id = "f-foreign-r1".into();
    input.previous = vec![first.findings[0].clone(), foreign];
    let out = reconcile(&input).unwrap();
    assert_eq!(out.findings.len(), 1, "{:?}", out.findings);
    let f = &out.findings[0];
    assert_eq!(f.category, Category::SourceGap, "{}", f.reason);
    assert!(f.reason.contains("stale"), "{}", f.reason);
    assert_eq!(f.supersedes.as_deref(), Some(first.findings[0].finding_id.as_str()));
    assert_eq!(out.superseded, vec![first.findings[0].finding_id.clone()]);
    // Stable on re-runs.
    let mut again = input.clone();
    again.cutoff = "2026-12-20T00:15:00Z".into();
    again.previous = out.findings.clone();
    let out2 = reconcile(&again).unwrap();
    assert_eq!(out2.findings[0].finding_id, f.finding_id);
    assert!(out2.superseded.is_empty());
    // Unresolved records in a read source: the entity may exist under another identity.
    let mut unres = input.clone();
    unres.completeness = complete(&["erp", "warehouse"]);
    unres.unresolved = [("order_line".to_string(), BTreeSet::from(["warehouse".to_string()]))].into();
    assert_eq!(reconcile(&unres).unwrap().findings[0].category, Category::AmbiguousIdentity);
    // Gone from every complete source: the claim is closed (non-mismatch revision).
    let mut gone = input.clone();
    gone.completeness = complete(&["erp", "warehouse"]);
    let closed = reconcile(&gone).unwrap();
    assert_eq!(closed.findings[0].category, Category::Matched, "{}", closed.findings[0].reason);
    assert_eq!(closed.superseded, vec![first.findings[0].finding_id.clone()]);
    // When the entity is back, its evaluation supersedes the stale revision.
    let mut back = s1_input("2026-12-20T00:15:00Z", "10");
    back.previous = out.findings.clone();
    let out3 = reconcile(&back).unwrap();
    assert_eq!(out3.findings[0].category, Category::Matched);
    assert_eq!(out3.superseded, vec![f.finding_id.clone()]);
}

/// A MATCHED earlier result of an entity missing from the run is not turned into a gap.
#[test]
fn matched_finding_of_absent_entity_is_left_alone() {
    let first = reconcile(&s1_input("2026-12-20T00:05:00Z", "10")).unwrap();
    assert_eq!(first.findings[0].category, Category::Matched);
    let mut input = s1_input("2026-12-20T00:10:00Z", "10");
    input.entities.clear();
    input.previous = first.findings.clone();
    let out = reconcile(&input).unwrap();
    assert!(out.findings.is_empty() && out.superseded.is_empty(), "{:?}", out.findings);
}

/// A child observed only after the cutoff makes the parent's
/// aggregate over that source unknown at the cutoff (not an under-count).
#[test]
fn child_observed_only_after_cutoff_makes_aggregate_a_gap() {
    let kids = vec![child("order_line:1|1", "order_line", "10", "2026-12-20T00:00:00Z")];
    let mut input = header_input("30", header_rules("sum", 0), kids);
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::ConfirmedMismatch);
    input.unknown_at_cutoff =
        [("order_line:1|2".to_string(), sf_diff::reconcile::UnknownAtCutoff { entity_type: "order_line".into(), parent: Some("order:1".into()), sources: BTreeSet::from(["erp".to_string()]) })].into();
    let f = reconcile(&input).unwrap().findings.into_iter().find(|f| f.logical_id == "order:1").unwrap();
    assert_eq!(f.category, Category::SourceGap, "{}", f.reason);
}

fn bounded(status: CompletenessStatus, as_of: Option<&str>, watermark: Option<&str>, late_ms: u64) -> Completeness {
    Completeness { status, watermark: watermark.map(Into::into), as_of: as_of.map(Into::into), allowed_late_ms: late_ms, ..Default::default() }
}

/// A snapshot is complete only as of its boundary.
/// The warehouse was read at 00:00:30; the ERP row changed at 00:00:00 and the cutoff (00:05)
/// lies well after the window, but the warehouse state after 00:00:30 is unknown: a change in
/// the window after the boundary keeps the finding pending, a missing row is never confirmed.
#[test]
fn stale_snapshot_never_confirms() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.completeness.insert("warehouse".into(), bounded(CompletenessStatus::Complete, Some("2026-12-20T00:00:30Z"), None, 0));
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::PendingWindow, "{}", f.reason);
    assert_eq!(f.comparable_cutoff.as_deref(), Some("2026-12-20T00:00:30.000Z"));
    input.entities[0].sources.remove("warehouse");
    assert_ne!(reconcile(&input).unwrap().findings[0].category, Category::ConfirmedMismatch);
    // Read after cutoff + window: the snapshot covers the cutoff and the result is definitive.
    input.completeness.insert("warehouse".into(), bounded(CompletenessStatus::Complete, Some("2026-12-20T00:06:00Z"), None, 0));
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::ConfirmedMismatch);
}

/// Allowed lateness alone (lagSeconds 0) lowers the comparable
/// cutoff below the watermark, so an event inside the lateness keeps the finding pending.
#[test]
fn allowed_lateness_alone_keeps_finding_pending() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.rules.invariants[0].lag_seconds = 0;
    input.entities[0].sources.get_mut("warehouse").unwrap().last_change = Some("2026-12-20T00:04:00.000Z".into());
    input.completeness.insert("warehouse".into(), bounded(CompletenessStatus::Watermark, None, Some("2026-12-20T00:05:00Z"), 0));
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::ConfirmedMismatch);
    input.completeness.insert("warehouse".into(), bounded(CompletenessStatus::Watermark, None, Some("2026-12-20T00:05:00Z"), 120_000));
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::PendingWindow, "{}", f.reason);
    assert_eq!(f.comparable_cutoff.as_deref(), Some("2026-12-20T00:03:00.000Z"));
    // The same holds for a complete snapshot read exactly at the cutoff.
    input.completeness.insert("warehouse".into(), bounded(CompletenessStatus::Complete, Some("2026-12-20T00:05:00Z"), None, 120_000));
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::PendingWindow);
}

/// A source whose last read failed for infrastructure
/// reasons yields INFRA_ERROR, distinct from SOURCE_GAP, and never a confirmed result.
#[test]
fn infra_error_source_yields_infra_error_not_source_gap() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.completeness.insert("warehouse".into(), Completeness { status: CompletenessStatus::InfraError, note: Some("network".into()), ..Default::default() });
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::InfraError, "{}", f.reason);
    assert_eq!(f.status, "unknown");
    input.entities[0].sources.remove("warehouse");
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::InfraError);
    // A data gap in another source the rule reads stays SOURCE_GAP.
    input.completeness.insert("erp".into(), gap());
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::SourceGap);
}

/// Quarantine gaps are scoped per (source, entity type): a gap on an entity type the rule does
/// not read from that source leaves the rule decidable; one on the type it reads does not.
#[test]
fn entity_type_scoped_gap_affects_only_rules_reading_that_type() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.rules.entity_types.insert("order_line".into(), json!({"key": ["order_no", "line"], "sources": {"erp": {"entityType": "order_line"}, "warehouse": {"entityType": "reservation"}}}));
    let mut wh = Completeness { status: CompletenessStatus::Complete, ..Default::default() };
    wh.by_entity_type.insert("shipment".into(), gap());
    input.completeness.insert("warehouse".into(), wh.clone());
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::ConfirmedMismatch);
    wh.by_entity_type.insert("reservation".into(), gap());
    input.completeness.insert("warehouse".into(), wh);
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::SourceGap);
}
