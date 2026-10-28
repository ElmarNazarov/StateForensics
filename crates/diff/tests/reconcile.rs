use rust_decimal::Decimal;
use serde_json::json;
use sf_canonical::Value;
use sf_diff::reconcile::{Category, Completeness, CompletenessStatus, EntityView, ReconcileInput, reconcile};
use sf_diff::{RuleSpec, SourceState};
use std::collections::BTreeMap;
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
    srcs.iter().map(|s| (s.to_string(), Completeness { status: CompletenessStatus::Complete, watermark: None, clock_uncertainty_ms: 0, note: None })).collect()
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
    input.completeness.insert("warehouse".into(), Completeness { status: CompletenessStatus::Gap, watermark: None, clock_uncertainty_ms: 0, note: None });
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::SourceGap);
    // Missing record + gap → SOURCE_GAP, not CONFIRMED.
    input.entities[0].sources.remove("warehouse");
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::SourceGap);
    // Heuristic watermark is not proof of absence either.
    input.completeness.insert("warehouse".into(), Completeness { status: CompletenessStatus::Heuristic, watermark: Some("2026-12-20T01:00:00Z".into()), clock_uncertainty_ms: 0, note: None });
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
    input.completeness.insert("warehouse".into(), Completeness { status: CompletenessStatus::Watermark, watermark: Some("2026-12-20T00:01:00Z".into()), clock_uncertainty_ms: 1000, note: None });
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
    let input = ReconcileInput { rules, cutoff: "2026-12-21T00:00:00Z".into(), entities: vec![header, l1, l2], completeness: complete(&["erp"]), previous: vec![], include_matched: true };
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
        input.completeness.insert("warehouse".into(), Completeness { status: statuses[status_idx].clone(), watermark: None, clock_uncertainty_ms: 0, note: None });
        for f in reconcile(&input).unwrap().findings {
            proptest::prop_assert_ne!(f.category, Category::ConfirmedMismatch);
        }
    }
}
