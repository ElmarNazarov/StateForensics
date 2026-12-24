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
    SourceState { present: true, fields: f.clone(), last_change: Some(t.into()), history: vec![f], evidence: vec![], order_basis: "offset".into(), ..Default::default() }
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

fn transition_input(order_basis: &str, history: &[&str]) -> ReconcileInput {
    let rules: RuleSpec = serde_json::from_value(json!({
        "invariants": [{"id": "status-transitions", "version": 1, "entityType": "order", "status": "approved",
            "statement": {"op": "transition", "args": [{"field": "status", "source": "erp"}], "allowed": [["NEW", "APPROVED"], ["APPROVED", "SHIPPED"]]},
            "requires": ["erp"]}]
    }))
    .unwrap();
    let mut header = view("order:1", vec![("erp", st(&[("status", Value::str(history.last().copied().unwrap_or("NEW")))], "2026-12-20T00:00:00Z"))]);
    header.entity_type = "order".into();
    let s = header.sources.get_mut("erp").unwrap();
    s.history = history.iter().map(|h| [("status".to_string(), Value::str(*h))].into()).collect();
    s.order_basis = order_basis.into();
    ReconcileInput {
        rules,
        cutoff: "2026-12-21T00:00:00Z".into(),
        entities: vec![header],
        completeness: complete(&["erp"]),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    }
}

/// SF-FR-15 / SF-FR-16: a transition rule is decisive only over a history ordered by offsets
/// of one change feed. Snapshots sampled over time ([NEW, SHIPPED] seen at T1 and T2) or a
/// history ordered by timestamps across partitions can hide intermediate states, so the
/// result is never CONFIRMED_MISMATCH (nor MATCHED when the state changed).
#[test]
fn transition_needs_an_offset_ordered_change_history() {
    let f = &reconcile(&transition_input("offset", &["NEW", "SHIPPED"])).unwrap().findings[0];
    assert_eq!(f.category, Category::ConfirmedMismatch, "{}", f.reason);
    for basis in ["time", "sampled", ""] {
        let f = &reconcile(&transition_input(basis, &["NEW", "SHIPPED"])).unwrap().findings[0];
        assert_eq!(f.category, Category::UnknownRule, "{basis}: {}", f.reason);
        assert!(f.reason.contains("order"), "{basis}: {}", f.reason);
        let f = &reconcile(&transition_input(basis, &["NEW", "APPROVED"])).unwrap().findings[0];
        assert_eq!(f.category, Category::UnknownRule, "{basis}: {}", f.reason);
    }
    // A single observed state has no transition to judge, whatever the order basis.
    assert_eq!(reconcile(&transition_input("time", &["SHIPPED"])).unwrap().findings[0].category, Category::Matched);
    assert_eq!(reconcile(&transition_input("time", &["NEW", "NEW"])).unwrap().findings[0].category, Category::Matched);
}

fn cev(id: &str, partition: &str, offset: Option<&str>, op: sf_canonical::Op, status: &str, t: &str) -> sf_canonical::CanonicalEvent {
    sf_canonical::CanonicalEvent {
        event_id: id.into(),
        source: "erp".into(),
        partition: partition.into(),
        offset: offset.map(Into::into),
        transaction_ref: None,
        op,
        entity_type: "order".into(),
        source_key_ref: "tok-1".into(),
        source_key: None,
        logical_entity_id: Some("order:1".into()),
        schema_version: "v1".into(),
        event_time: Some(t.into()),
        observed_time: t.into(),
        clock_uncertainty_ms: 0,
        causation_ref: None,
        correlation_ref: None,
        trace_ref: None,
        span_ref: None,
        parent_span_ref: None,
        before_ref: None,
        after_ref: None,
        fields: [("status".to_string(), Value::str(status))].into(),
        classification: sf_canonical::Classification::Synthetic,
        digest: format!("sha256:{id}"),
    }
}

/// The projection records how a history was ordered: one partition with offsets is a change
/// feed ("offset"); separate snapshot reads are ordered by time; a snapshot row after the
/// first event of an offset-ordered feed (a re-read) makes the history "sampled".
#[test]
fn projection_marks_sampled_and_time_ordered_histories() {
    use sf_canonical::Op;
    let basis = |evs: Vec<sf_canonical::CanonicalEvent>| sf_diff::project_events(&evs)["order:1"]["erp"].order_basis.clone();
    let t1 = "2026-12-20T00:00:00Z";
    let t2 = "2026-12-20T01:00:00Z";
    assert_eq!(basis(vec![cev("a", "p0", Some("1"), Op::Snapshot, "NEW", t1), cev("b", "p0", Some("2"), Op::Update, "APPROVED", t2)]), "offset");
    assert_eq!(basis(vec![cev("a", "snapshot:1", Some("1"), Op::Snapshot, "NEW", t1), cev("b", "snapshot:2", Some("1"), Op::Snapshot, "SHIPPED", t2)]), "time");
    assert_eq!(basis(vec![cev("a", "p0", Some("1"), Op::Snapshot, "NEW", t1), cev("b", "p0", Some("2"), Op::Snapshot, "SHIPPED", t2)]), "sampled");
}

/// SF-FR-15: decimal overflow in an aggregate or a comparison is an UNKNOWN result for that
/// entity only; it never aborts the run (no panic) and never rounds or saturates.
#[test]
fn decimal_overflow_is_unknown_for_the_entity_not_a_panic() {
    let max = "79228162514264337593543950335";
    let kids = vec![child("order_line:1|1", "order_line", max, "2026-12-20T00:00:00Z"), child("order_line:1|2", "order_line", max, "2026-12-20T00:00:00Z")];
    let out = reconcile(&header_input("1", header_rules("sum", 0), kids)).unwrap();
    let f = out.findings.iter().find(|f| f.logical_id == "order:1").unwrap();
    assert_eq!(f.category, Category::UnknownRule, "{}", f.reason);
    assert!(f.reason.contains("overflow"), "{}", f.reason);
    // eq of the largest and the smallest value: the difference overflows.
    let rules: RuleSpec = serde_json::from_value(json!({
        "invariants": [
            {"id": "eq", "version": 1, "entityType": "order_line", "status": "approved",
             "statement": {"op": "eq", "args": [{"field": "amount", "source": "a"}, {"field": "amount", "source": "b"}]}, "tolerance": {"abs": "1"}, "requires": ["a", "b"]},
            {"id": "add", "version": 1, "entityType": "order_line", "status": "approved",
             "statement": {"op": "eq", "args": [{"op": "add", "args": [{"field": "amount", "source": "a"}, {"field": "amount", "source": "a"}]}, {"field": "amount", "source": "b"}]}, "requires": ["a", "b"]},
            {"id": "mul", "version": 1, "entityType": "order_line", "status": "approved",
             "statement": {"op": "eq", "args": [{"op": "mul", "args": [{"field": "amount", "source": "a"}, {"lit": {"t": "dec", "v": "2"}}]}, {"field": "amount", "source": "b"}]}, "requires": ["a", "b"]}
        ]
    }))
    .unwrap();
    let mk = |lid: &str, a: &str, b: &str| view(lid, vec![("a", st(&[("amount", dec(a))], "2026-12-20T00:00:00Z")), ("b", st(&[("amount", dec(b))], "2026-12-20T00:00:00Z"))]);
    let input = ReconcileInput {
        rules,
        cutoff: "2026-12-21T00:00:00Z".into(),
        entities: vec![mk("order_line:big", max, &format!("-{max}")), mk("order_line:ok", "1", "2")],
        completeness: complete(&["a", "b"]),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    };
    let out = reconcile(&input).unwrap();
    for rule in ["eq", "add", "mul"] {
        let big = out.findings.iter().find(|f| f.logical_id == "order_line:big" && f.rule_id == rule).unwrap();
        assert_eq!(big.category, Category::UnknownRule, "{rule}: {}", big.reason);
    }
    // The other entity of the same run is still evaluated.
    let ok = out.findings.iter().find(|f| f.logical_id == "order_line:ok" && f.rule_id == "add").unwrap();
    assert_eq!(ok.category, Category::Matched, "{}", ok.reason);
}

fn timed(mut e: sf_canonical::CanonicalEvent, field: &str, v: Value, unc_ms: u64) -> sf_canonical::CanonicalEvent {
    e.fields = [(field.to_string(), v)].into();
    e.clock_uncertainty_ms = unc_ms;
    e
}

/// SF-FR-09 / SF-FR-18 / SF-NFR-06: two changes ordered only by time (different partitions,
/// or a file without offsets) whose clock-uncertainty intervals overlap have no observable
/// order: the fields they disagree on are unknown, never a picked "latest" value. Changes
/// far apart, or ordered by offsets in one partition, keep their order.
#[test]
fn overlapping_changes_without_offset_order_leave_the_state_unknown() {
    use sf_canonical::Op;
    let proj = |evs: Vec<sf_canonical::CanonicalEvent>| sf_diff::project_events(&evs)["order:1"]["erp"].clone();
    let a = |part: &str, off: Option<&str>, id: &str, t: &str, amount: &str| timed(cev(id, part, off, Op::Update, "X", t), "amount", dec(amount), 2000);
    // Two partitions, 1.2 s apart, 2 s uncertainty: incomparable.
    let st = proj(vec![a("p0", Some("0"), "a", "2026-12-20T11:00:01.200Z", "55.00"), a("p1", Some("0"), "b", "2026-12-20T11:00:00Z", "50.00")]);
    assert_eq!(st.order_basis, "time");
    assert!(st.unordered.contains("amount"), "{st:?}");
    // Equal values: nothing is unknown.
    let st = proj(vec![a("p0", Some("0"), "a", "2026-12-20T11:00:01.200Z", "55.00"), a("p1", Some("0"), "b", "2026-12-20T11:00:00Z", "55.00")]);
    assert!(st.unordered.is_empty(), "{st:?}");
    // Ten minutes apart: ordered by time.
    let st = proj(vec![a("p0", Some("0"), "a", "2026-12-20T11:10:00Z", "64.00"), a("p1", Some("0"), "b", "2026-12-20T11:00:00Z", "60.00")]);
    assert!(st.unordered.is_empty(), "{st:?}");
    assert_eq!(st.fields["amount"], dec("64.00"));
    // One partition with offsets: the offset is the order, even inside the uncertainty.
    let st = proj(vec![a("p0", Some("3"), "a", "2026-12-20T11:00:00.200Z", "1"), a("p0", Some("2"), "b", "2026-12-20T11:00:00.800Z", "2")]);
    assert_eq!(st.order_basis, "offset");
    assert!(st.unordered.is_empty());
    assert_eq!(st.fields["amount"], dec("1"));

    // The reconciliation of a rule reading an unknown field is not definitive.
    let rules: RuleSpec = serde_json::from_value(json!({
        "invariants": [{"id": "eq", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "amount", "source": "a"}, {"field": "amount", "source": "b"}]}, "requires": ["a", "b"]}]
    }))
    .unwrap();
    let mut b = st_at(&[("amount", dec("50.00"))]);
    b.unordered = BTreeSet::from(["amount".to_string()]);
    let input = |b: SourceState| ReconcileInput {
        rules: rules.clone(),
        cutoff: "2026-12-21T00:00:00Z".into(),
        entities: vec![view("order_line:1", vec![("a", st_at(&[("amount", dec("55.00"))])), ("b", b)])],
        completeness: complete(&["a", "b"]),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    };
    let f = &reconcile(&input(b.clone())).unwrap().findings[0];
    assert_eq!(f.category, Category::SourceGap, "{}", f.reason);
    assert!(f.reason.contains("order"), "{}", f.reason);
    b.fields.insert("amount".into(), dec("55.00"));
    let f = &reconcile(&input(b)).unwrap().findings[0];
    assert_eq!(f.category, Category::SourceGap, "agreeing with one candidate is not MATCHED: {}", f.reason);
}

fn st_at(fields: &[(&str, Value)]) -> SourceState {
    st(fields, "2026-12-20T00:00:00Z")
}

/// SF-FR-09: a file has no offsets; its row number is a position, not an order. Rows of one
/// entity with event times are ordered by event time (a correction written before the original
/// row is still the latest by time).
#[test]
fn file_rows_are_ordered_by_event_time_not_row_number() {
    use sf_canonical::Op;
    let evs = vec![cev("pos-31", "file:abc", Some("1"), Op::Snapshot, "SIX", "2026-12-20T17:30:00Z"), cev("pos-30", "file:abc", Some("2"), Op::Snapshot, "FIVE", "2026-12-20T17:00:00Z")];
    let st = &sf_diff::project_events(&evs)["order:1"]["erp"];
    assert_eq!(st.order_basis, "time");
    assert_eq!(st.fields["status"], Value::str("SIX"));
    // Without event times the row order is kept (nothing better is known).
    let mut evs = evs;
    for e in &mut evs {
        e.event_time = None;
    }
    assert_eq!(sf_diff::project_events(&evs)["order:1"]["erp"].fields["status"], Value::str("FIVE"));
}

fn gapped(gaps: &[(&str, &str, &str)]) -> Completeness {
    let mut c: Completeness = serde_json::from_value(json!({
        "status": "gap",
        "offset_gaps": gaps.iter().map(|(p, f, t)| json!({"partition": p, "from": f, "to": t})).collect::<Vec<_>>(),
        "beyond_gaps": {"status": "watermark", "watermark": "2026-12-20T23:00:00Z"}
    }))
    .unwrap();
    c.note = Some("1 unresolved gap(s)".into());
    c
}

fn at_offset(fields: &[(&str, Value)], partition: &str, offset: &str) -> SourceState {
    let mut s = st_at(fields);
    s.evidence = vec![sf_diff::EvidenceRef { source: "warehouse".into(), event_id: format!("e{offset}"), partition: partition.into(), offset: Some(offset.into()), digest: "d".into() }];
    s
}

/// SF-FR-09 / SF-FR-16 / SF-NFR-06: an offset gap (lost offsets, or a change missing inside a
/// CDC transaction) can hide a later change of any entity whose last observed change in that
/// partition precedes the gap: such an entity is SOURCE_GAP, never MATCHED. An entity with a
/// change at or after the end of every gap of the partition has a known state.
#[test]
fn offset_gap_blocks_only_entities_whose_last_change_precedes_it() {
    let base = |wh: SourceState| {
        let mut i = s1_input("2026-12-21T00:00:00Z", "10");
        i.entities[0].sources.insert("warehouse".into(), wh);
        i.completeness.insert("warehouse".into(), gapped(&[("p0", "4", "5")]));
        i
    };
    // Changed after the gap: decisive both ways.
    let f = &reconcile(&base(at_offset(&[("reserved", dec("10"))], "p0", "5"))).unwrap().findings[0];
    assert_eq!(f.category, Category::Matched, "{}", f.reason);
    let f = &reconcile(&base(at_offset(&[("reserved", dec("8"))], "p0", "7"))).unwrap().findings[0];
    assert_eq!(f.category, Category::ConfirmedMismatch, "{}", f.reason);
    // Last change before the gap: the gap may hide a later change.
    let f = &reconcile(&base(at_offset(&[("reserved", dec("10"))], "p0", "3"))).unwrap().findings[0];
    assert_eq!(f.category, Category::SourceGap, "{}", f.reason);
    let f = &reconcile(&base(at_offset(&[("reserved", dec("8"))], "p0", "3"))).unwrap().findings[0];
    assert_eq!(f.category, Category::SourceGap, "{}", f.reason);
    // A change in another partition says nothing about the gapped one.
    let f = &reconcile(&base(at_offset(&[("reserved", dec("10"))], "p1", "9"))).unwrap().findings[0];
    assert_eq!(f.category, Category::SourceGap, "{}", f.reason);
    // Missing record: absence is never proven by a gapped source.
    let mut i = base(at_offset(&[("reserved", dec("10"))], "p0", "9"));
    i.entities[0].sources.remove("warehouse");
    assert_eq!(reconcile(&i).unwrap().findings[0].category, Category::SourceGap);
    // A gap without a known later bound (no beyond-gap completeness) keeps the whole source gapped.
    let mut i = base(at_offset(&[("reserved", dec("10"))], "p0", "9"));
    i.completeness.get_mut("warehouse").unwrap().beyond_gaps = None;
    assert_eq!(reconcile(&i).unwrap().findings[0].category, Category::SourceGap);
    // Two gaps in the partition: the entity must have a change after both.
    let mut i = base(at_offset(&[("reserved", dec("10"))], "p0", "6"));
    i.completeness.insert("warehouse".into(), gapped(&[("p0", "4", "5"), ("p0", "8", "9")]));
    assert_eq!(reconcile(&i).unwrap().findings[0].category, Category::SourceGap);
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
        let out = reconcile(&input).unwrap();
        // The invariant applies (ERP status APPROVED): exactly one finding, never decisive.
        proptest::prop_assert_eq!(out.findings.len(), 1);
        for f in out.findings {
            proptest::prop_assert_ne!(f.category, Category::ConfirmedMismatch);
            proptest::prop_assert_ne!(f.category, Category::Matched, "values that agree in an incomplete source prove nothing: {}", f.reason);
            proptest::prop_assert_eq!(f.category, Category::SourceGap);
            proptest::prop_assert_eq!(f.comparable_cutoff, None);
        }
    }
}

/// SF-FR-16 / SF-T-15: completeness and the window are checked before values that agree are
/// classified. Agreeing values in a gapped source, inside the lag window or after a stale
/// snapshot boundary are SOURCE_GAP / PENDING_WINDOW, never MATCHED.
#[test]
fn agreeing_values_are_not_matched_when_incomplete_or_in_window() {
    // Coverage gap on the warehouse: the agreeing value may be stale.
    let mut input = s1_input("2026-12-20T00:05:00Z", "10");
    input.completeness.insert("warehouse".into(), gap());
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::SourceGap, "{}", f.reason);
    assert!(f.reason.contains("warehouse"), "{}", f.reason);
    assert_eq!(f.comparable_cutoff, None);
    // A failed read (infrastructure error) is INFRA_ERROR, still not MATCHED.
    input.completeness.insert("warehouse".into(), Completeness { status: CompletenessStatus::InfraError, ..Default::default() });
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::InfraError);
    // Lag window still open (cutoff 60 s after the change, lag 120 s).
    let f = &reconcile(&s1_input("2026-12-20T00:01:00Z", "10")).unwrap().findings[0];
    assert_eq!(f.category, Category::PendingWindow, "{}", f.reason);
    // Stale snapshot: complete only as of 00:00:30, before the change plus the lag.
    let mut input = s1_input("2026-12-20T00:05:00Z", "10");
    input.completeness.insert("warehouse".into(), bounded(CompletenessStatus::Complete, Some("2026-12-20T00:00:30Z"), None, 0));
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::PendingWindow, "{}", f.reason);
    assert_eq!(f.comparable_cutoff.as_deref(), Some("2026-12-20T00:00:30.000Z"));
    // Complete, read after the window: definitive MATCHED.
    input.completeness.insert("warehouse".into(), bounded(CompletenessStatus::Complete, Some("2026-12-20T00:06:00Z"), None, 0));
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::Matched);
}

/// A precondition that does not hold on values read from an incomplete source is not proof
/// that the invariant stopped applying: an open finding is not closed as "not applicable".
#[test]
fn false_precondition_in_incomplete_source_does_not_close_finding() {
    let first = reconcile(&s1_input("2026-12-20T00:05:00Z", "8")).unwrap();
    assert_eq!(first.findings[0].category, Category::ConfirmedMismatch);
    let cancelled = |cutoff: &str| {
        let mut input = s1_input(cutoff, "8");
        input.previous = first.findings.clone();
        input.entities[0].sources.get_mut("erp").unwrap().fields.insert("status".into(), Value::str("CANCELLED"));
        input
    };
    // ERP (which the precondition reads) has a gap.
    let mut input = cancelled("2026-12-20T00:10:00Z");
    input.completeness.insert("erp".into(), gap());
    let out = reconcile(&input).unwrap();
    assert_eq!(out.findings.len(), 1);
    let f = &out.findings[0];
    assert_eq!(f.category, Category::SourceGap, "{}", f.reason);
    assert!(!f.reason.contains("not applicable"), "{}", f.reason);
    assert_eq!(out.summary.not_applicable, 0);
    // Without an earlier finding the gap is reported too, never silently skipped.
    input.previous.clear();
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::SourceGap);
    // Precondition change inside the lag window: pending, not closed.
    let mut input = cancelled("2026-12-20T00:10:00Z");
    input.entities[0].sources.get_mut("erp").unwrap().last_change = Some("2026-12-20T00:09:30.000Z".into());
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::PendingWindow, "{}", f.reason);
    // Complete sources, window passed: closed as not applicable (unchanged behaviour).
    let f = &reconcile(&cancelled("2026-12-20T00:10:00Z")).unwrap().findings[0];
    assert_eq!(f.category, Category::Matched);
    assert!(f.reason.contains("not applicable"), "{}", f.reason);
}

/// Expected differences are classified only after completeness: an approved explanation of a
/// difference read from a gapped source is not decisive either.
#[test]
fn expected_difference_needs_complete_sources() {
    let rules: RuleSpec = serde_json::from_value(json!({
        "invariants": [{"id": "amount-close", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "amount", "source": "a"}, {"field": "amount", "source": "b"}]},
            "expectedDifference": {"op": "eq", "args": [{"field": "kind", "source": "b"}, {"lit": {"t": "str", "v": "GIFT"}}]},
            "requires": ["a", "b"]}]
    }))
    .unwrap();
    let mut input = ReconcileInput {
        rules,
        cutoff: "2026-12-21T00:00:00Z".into(),
        entities: vec![view(
            "order_line:1",
            vec![("a", st(&[("amount", dec("10"))], "2026-12-20T00:00:00Z")), ("b", st(&[("amount", dec("0")), ("kind", Value::str("GIFT"))], "2026-12-20T00:00:00Z"))],
        )],
        completeness: complete(&["a", "b"]),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    };
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::ExpectedDifference);
    input.completeness.insert("b".into(), gap());
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::SourceGap);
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
    input.unknown_at_cutoff = [(
        "order_line:1|2".to_string(),
        sf_diff::reconcile::UnknownAtCutoff { entity_type: "order_line".into(), parent: Some("order:1".into()), sources: BTreeSet::from(["erp".to_string()]), ..Default::default() },
    )]
    .into();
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

fn ab_input(rules: RuleSpec, a: Vec<(&str, Value)>, b: Vec<(&str, Value)>) -> ReconcileInput {
    ReconcileInput {
        rules,
        cutoff: "2026-12-21T00:00:00Z".into(),
        entities: vec![view("order_line:1", vec![("a", st(&a, "2026-12-20T00:00:00Z")), ("b", st(&b, "2026-12-20T00:00:00Z"))])],
        completeness: complete(&["a", "b"]),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    }
}

/// SF-FR-14 / SF-T-14 / S4: two authorities that both apply make the expectation undefined:
/// UNKNOWN_RULE naming both, never a confirmed mismatch against whichever is listed first.
#[test]
fn two_applicable_authorities_is_unknown_rule() {
    let mut input = s1_input("2026-12-20T00:05:00Z", "8");
    input.rules.authorities.push(serde_json::from_value(json!({"entityType": "order_line", "field": "quantity", "source": "warehouse", "version": 1})).unwrap());
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::UnknownRule, "{}", f.reason);
    assert!(f.reason.contains("ambiguous authority") && f.reason.contains("erp@1") && f.reason.contains("warehouse@1"), "{}", f.reason);
    assert!(matches!(&f.unknowns[0], sf_diff::dsl::Unknown::AmbiguousAuthority { sources, .. } if sources.len() == 2));
    // Exclusive lifecycles (the second only while not APPROVED): exactly one applies.
    input.rules.authorities[1] =
        serde_json::from_value(json!({"entityType": "order_line", "field": "quantity", "source": "erp", "version": 2, "lifecycle": {"field": "status", "in": ["DRAFT"]}})).unwrap();
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::ConfirmedMismatch, "{}", f.reason);
    assert_eq!((f.authority.as_deref(), f.authority_version), (Some("erp"), Some(1)));
}

/// SF-FR-23: the signature covers the authority version; a new authority version is a new
/// revision even when the category and values are unchanged.
#[test]
fn authority_version_change_is_a_new_revision() {
    let first = reconcile(&s1_input("2026-12-20T00:05:00Z", "8")).unwrap();
    let mut input = s1_input("2026-12-20T00:10:00Z", "8");
    input.rules.authorities[0].version = 2;
    input.previous = first.findings.clone();
    let out = reconcile(&input).unwrap();
    let f = &out.findings[0];
    assert_eq!(f.category, Category::ConfirmedMismatch);
    assert_eq!(f.authority_version, Some(2));
    assert_ne!(f.signature, first.findings[0].signature);
    assert_eq!(f.revision, 2);
    assert_eq!(f.supersedes.as_deref(), Some(first.findings[0].finding_id.as_str()));
    // Same authority version: same signature, same revision.
    let mut same = s1_input("2026-12-20T00:10:00Z", "8");
    same.previous = first.findings.clone();
    assert_eq!(reconcile(&same).unwrap().findings[0].finding_id, first.findings[0].finding_id);
}

/// SF-T-13: the conversion rate valid at the cutoff applies; outside its validity there is
/// no rate (UNKNOWN_RULE), never the latest rate by default.
#[test]
fn currency_rate_validity_follows_the_cutoff() {
    let rules: RuleSpec = serde_json::from_value(json!({
        "conversions": [
            {"from": "USD", "to": "EUR", "rate": "0.90", "version": 1, "status": "approved", "validFrom": "2026-01-01", "validTo": "2026-07-01"},
            {"from": "USD", "to": "EUR", "rate": "0.80", "version": 2, "status": "approved", "validFrom": "2026-07-01"}
        ],
        "invariants": [{"id": "amount-eq", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "amount", "source": "a"}, {"field": "amount", "source": "b"}]},
            "requires": ["a", "b"]}]
    }))
    .unwrap();
    let mut input = ab_input(rules, vec![("amount", Value::dec(Decimal::from(90), Some("EUR")))], vec![("amount", Value::dec(Decimal::from(100), Some("USD")))]);
    input.cutoff = "2026-03-01T00:00:00Z".into();
    for s in input.entities[0].sources.values_mut() {
        s.last_change = Some("2026-02-01T00:00:00Z".into());
    }
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::Matched, "historical rate 0.90 applies: {}", f.reason);
    input.cutoff = "2026-08-01T00:00:00Z".into();
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::ConfirmedMismatch, "current rate 0.80 applies");
    input.cutoff = "2025-06-01T00:00:00Z".into();
    for s in input.entities[0].sources.values_mut() {
        s.last_change = Some("2025-05-01T00:00:00Z".into());
    }
    let f = &reconcile(&input).unwrap().findings[0];
    assert_eq!(f.category, Category::UnknownRule, "no rate valid before 2026: {}", f.reason);
}

/// SF-FR-15: tolerance.scale rounds both operands (half to even) before comparing; the
/// reported values stay exact.
#[test]
fn tolerance_scale_rounds_before_comparing() {
    let rules = |scale: Option<u32>| -> RuleSpec {
        let mut tol = json!({});
        if let Some(s) = scale {
            tol["scale"] = json!(s);
        }
        serde_json::from_value(json!({
            "invariants": [{"id": "amount-eq", "version": 1, "entityType": "order_line", "status": "approved",
                "statement": {"op": "eq", "args": [{"field": "amount", "source": "a"}, {"field": "amount", "source": "b"}]},
                "tolerance": tol, "requires": ["a", "b"]}]
        }))
        .unwrap()
    };
    let run = |scale, a: &str, b: &str| reconcile(&ab_input(rules(scale), vec![("amount", dec(a))], vec![("amount", dec(b))])).unwrap().findings[0].clone();
    assert_eq!(run(None, "10.004", "10.00").category, Category::ConfirmedMismatch);
    let f = run(Some(2), "10.004", "10.00");
    assert_eq!(f.category, Category::Matched);
    // Half to even: 10.005 -> 10.00, 10.015 -> 10.02.
    assert_eq!(run(Some(2), "10.005", "10.00").category, Category::Matched);
    assert_eq!(run(Some(2), "10.015", "10.02").category, Category::Matched);
    let f = run(Some(2), "10.006", "10.00");
    assert_eq!(f.category, Category::ConfirmedMismatch);
    assert_eq!((f.expected, f.actual), (Some(dec("10.00")), Some(dec("10.006"))), "reported values are not rounded");
}

/// SF-FR-15: RuleSpec fields the engine does not model are refused, not silently dropped.
#[test]
fn unknown_rule_fields_are_rejected() {
    let base = json!({"id": "x", "version": 1, "entityType": "order_line", "status": "approved",
        "statement": {"op": "present", "args": [{"field": "a", "source": "a"}]}, "requires": ["a"]});
    assert!(serde_json::from_value::<RuleSpec>(json!({"invariants": [base.clone()]})).is_ok());
    for (path, bad) in [
        ("invariant", json!({"invariants": [{"lagSecond": 5, "id": "x", "version": 1, "entityType": "order_line", "status": "approved", "statement": base["statement"], "requires": ["a"]}]})),
        (
            "tolerance",
            json!({"invariants": [{"tolerance": {"relative": "0.1"}, "id": "x", "version": 1, "entityType": "order_line", "status": "approved", "statement": base["statement"], "requires": ["a"]}]}),
        ),
        (
            "expr",
            json!({"invariants": [{"id": "x", "version": 1, "entityType": "order_line", "status": "approved", "statement": {"op": "present", "args": [{"field": "a", "source": "a", "default": 0}]}, "requires": ["a"]}]}),
        ),
        ("authority", json!({"authorities": [{"entityType": "order_line", "field": "q", "source": "a", "version": 1, "priority": 1}]})),
        ("conversion", json!({"conversions": [{"from": "A", "to": "B", "rate": "1", "version": 1, "status": "approved", "rounding": "up"}]})),
        ("top level", json!({"invariant": []})),
    ] {
        assert!(serde_json::from_value::<RuleSpec>(bad).is_err(), "{path}: unknown field accepted");
    }
}

/// SF-FR-15: temporal predicate: `within` over two instants takes a tolerance in seconds.
#[test]
fn within_compares_instants_in_seconds() {
    let rules: RuleSpec = serde_json::from_value(json!({
        "invariants": [{"id": "shipped-near-invoiced", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "within", "args": [{"field": "at", "source": "a"}, {"field": "at", "source": "b"}, {"lit": {"t": "dec", "v": "3600", "unit": "s"}}]},
            "requires": ["a", "b"]}]
    }))
    .unwrap();
    let t = |s: &str| Value::Time { v: sf_canonical::parse_instant(s).unwrap() };
    let mk = |b: &str| ab_input(rules.clone(), vec![("at", t("2026-12-20T10:00:00Z"))], vec![("at", t(b))]);
    assert_eq!(reconcile(&mk("2026-12-20T10:59:59Z")).unwrap().findings[0].category, Category::Matched);
    assert_eq!(reconcile(&mk("2026-12-20T09:00:00Z")).unwrap().findings[0].category, Category::Matched);
    assert_eq!(reconcile(&mk("2026-12-20T11:00:01Z")).unwrap().findings[0].category, Category::ConfirmedMismatch);
    // A tolerance in another unit is a rule error.
    let mut wrong = mk("2026-12-20T10:30:00Z");
    wrong.rules.invariants[0].statement =
        serde_json::from_value(json!({"op": "within", "args": [{"field": "at", "source": "a"}, {"field": "at", "source": "b"}, {"lit": {"t": "dec", "v": "1", "unit": "h"}}]})).unwrap();
    assert_eq!(reconcile(&wrong).unwrap().findings[0].category, Category::UnknownRule);
}

/// SF-FR-13 / §8.2: sets compare without order, lists in order; `in` over a set is a subset
/// test and `contains` tests membership. A list never equals a set.
#[test]
fn set_and_list_values_follow_the_contract() {
    let rules = |stmt: serde_json::Value| -> RuleSpec {
        serde_json::from_value(json!({"invariants": [{"id": "tags", "version": 1, "entityType": "order_line", "status": "approved", "statement": stmt, "requires": ["a", "b"]}]})).unwrap()
    };
    let eq = json!({"op": "eq", "args": [{"field": "tags", "source": "a"}, {"field": "tags", "source": "b"}]});
    let set = |xs: &[&str]| Value::set_of(xs.iter().map(|x| Value::str(*x)).collect());
    let list = |xs: &[&str]| Value::List { v: xs.iter().map(|x| Value::str(*x)).collect() };
    let cat = |r: RuleSpec, a: Value, b: Value| reconcile(&ab_input(r, vec![("tags", a)], vec![("tags", b)])).unwrap().findings[0].category;
    assert_eq!(cat(rules(eq.clone()), set(&["b", "a"]), set(&["a", "b", "a"])), Category::Matched);
    assert_eq!(cat(rules(eq.clone()), set(&["a"]), set(&["a", "b"])), Category::ConfirmedMismatch);
    assert_eq!(cat(rules(eq.clone()), list(&["a", "b"]), list(&["a", "b"])), Category::Matched);
    assert_eq!(cat(rules(eq.clone()), list(&["a", "b"]), list(&["b", "a"])), Category::ConfirmedMismatch);
    assert_eq!(cat(rules(eq.clone()), list(&["a", "b"]), set(&["a", "b"])), Category::UnknownRule, "list vs set is a contract error");
    // Text that happens to look like a set is not one.
    assert_eq!(cat(rules(eq), set(&["a", "b"]), Value::str(r#"["a","b"]"#)), Category::UnknownRule);
    // A set literal written out of order and with duplicates is the same set.
    let lit = json!({"op": "eq", "args": [{"field": "tags", "source": "a"}, {"lit": {"t": "set", "v": [{"t": "str", "v": "b"}, {"t": "str", "v": "a"}, {"t": "str", "v": "b"}]}}]});
    assert_eq!(cat(rules(lit), set(&["a", "b"]), set(&[])), Category::Matched);
    let subset = json!({"op": "in", "args": [{"field": "tags", "source": "a"}], "set": [{"t": "str", "v": "a"}, {"t": "str", "v": "b"}, {"t": "str", "v": "c"}]});
    assert_eq!(cat(rules(subset.clone()), set(&["a", "c"]), set(&[])), Category::Matched);
    assert_eq!(cat(rules(subset), set(&["a", "z"]), set(&[])), Category::ConfirmedMismatch);
    let contains = json!({"op": "contains", "args": [{"field": "tags", "source": "a"}, {"field": "tag", "source": "b"}]});
    let c = |a: Value, b: &str| reconcile(&ab_input(rules(contains.clone()), vec![("tags", a)], vec![("tag", Value::str(b))])).unwrap().findings[0].category;
    assert_eq!(c(set(&["a", "b"]), "b"), Category::Matched);
    assert_eq!(c(set(&["a", "b"]), "z"), Category::ConfirmedMismatch);
    assert_eq!(c(Value::str("a"), "a"), Category::UnknownRule, "contains over a scalar is a type error");
    let lt = json!({"op": "lt", "args": [{"field": "tags", "source": "a"}, {"field": "tags", "source": "b"}]});
    assert_eq!(cat(rules(lt), set(&["a"]), set(&["b"])), Category::UnknownRule, "sets are not ordered");
}

/// SF-FR-17 / SF-NFR-05: finding ids are keyed by the finding scope (rule set), so two
/// scopes never share or revise a chain; the empty scope keeps the established ids.
#[test]
fn finding_scope_separates_chains() {
    use sf_diff::reconcile::{ReconcileOptions, reconcile_with};
    let input = s1_input("2026-12-20T00:05:00Z", "8");
    let legacy = reconcile(&input).unwrap();
    let a = reconcile_with(&input, &ReconcileOptions { finding_scope: "rules-a".into() }).unwrap();
    let b = reconcile_with(&input, &ReconcileOptions { finding_scope: "rules-b".into() }).unwrap();
    assert_eq!(reconcile_with(&input, &ReconcileOptions::default()).unwrap().findings[0].finding_id, legacy.findings[0].finding_id);
    assert_ne!(a.findings[0].finding_id, b.findings[0].finding_id);
    assert_ne!(a.findings[0].finding_id, legacy.findings[0].finding_id);
    // Same evaluation, same result digest whatever the scope; ids differ only in lineage.
    assert_eq!(a.digest, b.digest);
    assert_ne!(a.lineage_digest, b.lineage_digest);
    // A finding of another scope passed as previous is re-keyed: a new revision of this
    // scope's chain that records what it supersedes.
    let mut moved = input.clone();
    moved.previous = legacy.findings.clone();
    let out = reconcile_with(&moved, &ReconcileOptions { finding_scope: "rules-a".into() }).unwrap();
    assert_eq!(out.findings[0].supersedes.as_deref(), Some(legacy.findings[0].finding_id.as_str()));
    assert!(out.findings[0].finding_id.starts_with(&a.findings[0].finding_id[..a.findings[0].finding_id.len() - 3]));
}

/// SF-NFR-05 / SF-T-16: the result digest does not depend on history (earlier findings,
/// revision numbers) or on whether MATCHED results are emitted.
#[test]
fn result_digest_is_independent_of_history_and_emission() {
    let fresh = reconcile(&s1_input("2026-12-20T00:05:00Z", "8")).unwrap();
    let pending = reconcile(&s1_input("2026-12-20T00:01:00Z", "8")).unwrap();
    let mut with_history = s1_input("2026-12-20T00:05:00Z", "8");
    with_history.previous = pending.findings.clone();
    let revised = reconcile(&with_history).unwrap();
    assert_eq!(revised.findings[0].revision, 2);
    assert_ne!(revised.findings[0].finding_id, fresh.findings[0].finding_id);
    assert_eq!(revised.digest, fresh.digest, "same evaluation, same digest");
    assert_ne!(revised.lineage_digest, fresh.lineage_digest);
    assert_ne!(revised.previous_digest, fresh.previous_digest);
    let mut matched = s1_input("2026-12-20T00:05:00Z", "10");
    let all = reconcile(&matched).unwrap();
    matched.include_matched = false;
    let none = reconcile(&matched).unwrap();
    assert!(none.findings.is_empty());
    assert_eq!(all.digest, none.digest);
    // A different evaluation is a different digest.
    assert_ne!(all.digest, fresh.digest);
}

fn with_evidence(mut input: ReconcileInput, ids: &[&str]) -> ReconcileInput {
    for (s, st) in input.entities[0].sources.iter_mut() {
        st.evidence = ids.iter().map(|id| ev(s, id)).collect();
    }
    input
}

/// SF-T-22 / SF-FR-23: re-observing the same evidence adds no occurrence; new evidence for
/// the same signature appends one; two rules or two entities with the same evidence stay
/// separate findings.
#[test]
fn occurrences_dedup_and_distinct_findings_are_kept() {
    let first = reconcile(&with_evidence(s1_input("2026-12-20T00:05:00Z", "8"), &["e1"])).unwrap();
    assert_eq!(first.findings[0].occurrences.len(), 1);
    let mut again = with_evidence(s1_input("2026-12-20T00:06:00Z", "8"), &["e1"]);
    again.previous = first.findings.clone();
    let same = reconcile(&again).unwrap();
    assert_eq!(same.findings[0].finding_id, first.findings[0].finding_id);
    assert_eq!(same.findings[0].occurrences, first.findings[0].occurrences, "same evidence: no new occurrence");
    let mut newer = with_evidence(s1_input("2026-12-20T00:07:00Z", "8"), &["e1", "e2"]);
    newer.previous = same.findings.clone();
    let grown = reconcile(&newer).unwrap();
    assert_eq!(grown.findings[0].finding_id, first.findings[0].finding_id);
    assert_eq!(grown.findings[0].occurrences.len(), 2);
    assert_eq!(grown.findings[0].occurrences[0], first.findings[0].occurrences[0], "earlier occurrence kept as is");
    assert_eq!(grown.findings[0].occurrences[1].cutoff, "2026-12-20T00:07:00.000Z");
    // Two rules over the same entity and evidence: two findings.
    let mut two_rules = with_evidence(s1_input("2026-12-20T00:05:00Z", "8"), &["e1"]);
    let mut other = two_rules.rules.invariants[0].clone();
    other.id = "warehouse-reserved-eq-erp-qty-copy".into();
    two_rules.rules.invariants.push(other);
    let out = reconcile(&two_rules).unwrap();
    assert_eq!(out.findings.len(), 2);
    assert_ne!(out.findings[0].finding_id, out.findings[1].finding_id);
    // Two entities with identical payloads and evidence: two findings.
    let mut two_entities = with_evidence(s1_input("2026-12-20T00:05:00Z", "8"), &["e1"]);
    let mut twin = two_entities.entities[0].clone();
    twin.logical_id = "order_line:10482|2".into();
    two_entities.entities.push(twin);
    let out = reconcile(&two_entities).unwrap();
    assert_eq!(out.findings.len(), 2);
    assert_ne!(out.findings[0].finding_id, out.findings[1].finding_id);
    assert_eq!(out.findings[0].occurrences[0].evidence_digest, out.findings[1].occurrences[0].evidence_digest);
}

proptest::proptest! {
    /// SF-NFR-19 (equality/hash): the digest, signatures and finding ids do not depend on the
    /// order of entities in the input or on field insertion order.
    #[test]
    fn digest_stable_under_input_order(n in 1usize..6, rot in 0usize..6, reserved in 0u32..12) {
        let mut input = s1_input("2026-12-20T00:05:00Z", &reserved.to_string());
        let base = input.entities[0].clone();
        input.entities = (0..n).map(|i| { let mut v = base.clone(); v.logical_id = format!("order_line:{i}|1"); v }).collect();
        let a = reconcile(&input).unwrap();
        let mut shuffled = input.clone();
        shuffled.entities.rotate_left(rot % n);
        shuffled.entities.reverse();
        // Rebuild every field map in reverse insertion order.
        for v in &mut shuffled.entities {
            for st in v.sources.values_mut() {
                let rev: Vec<(String, Value)> = st.fields.clone().into_iter().rev().collect();
                st.fields = rev.into_iter().collect();
            }
        }
        let b = reconcile(&shuffled).unwrap();
        proptest::prop_assert_eq!(&a.digest, &b.digest);
        proptest::prop_assert_eq!(serde_json::to_string(&a.findings).unwrap(), serde_json::to_string(&b.findings).unwrap());
    }
}

fn cents_rules(tolerance: serde_json::Value) -> RuleSpec {
    serde_json::from_value(json!({
        "version": 1,
        "authorities": [{"entityType": "order_line", "field": "amount", "source": "billing", "version": 1}],
        "invariants": [{
            "id": "settled-eq-amount", "version": 1, "entityType": "order_line", "status": "approved",
            "statement": {"op": "eq", "args": [{"field": "settled", "source": "payments"}, {"authority": "amount"}]},
            "tolerance": tolerance, "lagSeconds": 0, "requires": ["billing", "payments"], "severity": "high"
        }],
        "conversions": [{"from": "EUR_cent", "to": "EUR", "rate": "0.01", "version": 1, "status": "approved", "validFrom": "2026-01-01"}]
    }))
    .unwrap()
}

fn cents_input(rules: RuleSpec, settled_cents: &str) -> ReconcileInput {
    let eur = Value::dec(Decimal::from_str("99.00").unwrap(), Some("EUR"));
    let cents = Value::dec(Decimal::from_str(settled_cents).unwrap(), Some("EUR_cent"));
    ReconcileInput {
        rules,
        cutoff: "2026-12-21T00:00:00Z".into(),
        entities: vec![view("order_line:1", vec![("billing", st(&[("amount", eur)], "2026-12-20T00:00:00Z")), ("payments", st(&[("settled", cents)], "2026-12-20T00:00:00Z"))])],
        completeness: complete(&["billing", "payments"]),
        previous: vec![],
        include_matched: true,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    }
}

/// SF-FR-13 / SF-T-13: an approved conversion applies whichever operand carries its source
/// unit. The observed side is in cents and the approved rate is EUR_cent -> EUR, so the
/// observed side is converted (the rate is used as approved, never inverted).
#[test]
fn approved_conversion_applies_to_either_operand() {
    let f = &reconcile(&cents_input(cents_rules(json!({})), "9900")).unwrap().findings[0];
    assert_eq!(f.category, Category::Matched, "{}", f.reason);
    let f = &reconcile(&cents_input(cents_rules(json!({})), "9899")).unwrap().findings[0];
    assert_eq!(f.category, Category::ConfirmedMismatch, "{}", f.reason);
    // No approved rate in either direction: still UNKNOWN_RULE, nothing guessed.
    let mut rules = cents_rules(json!({}));
    rules.conversions.clear();
    assert_eq!(reconcile(&cents_input(rules, "9900")).unwrap().findings[0].category, Category::UnknownRule);
}

/// A tolerance or comparison scale is stated in the observed operand's unit. When only the
/// observed operand can be converted, that unit is gone, so the comparison is undefined
/// (UNKNOWN_RULE) instead of applying the tolerance in the wrong unit.
#[test]
fn reverse_conversion_with_a_tolerance_is_unknown_rule() {
    for tol in [json!({"abs": "1"}), json!({"scale": 0})] {
        let f = &reconcile(&cents_input(cents_rules(tol.clone()), "9899")).unwrap().findings[0];
        assert_eq!(f.category, Category::UnknownRule, "{tol} {}", f.reason);
    }
    // A zero tolerance is no tolerance.
    let f = &reconcile(&cents_input(cents_rules(json!({"abs": "0"})), "9900")).unwrap().findings[0];
    assert_eq!(f.category, Category::Matched, "{}", f.reason);
}

/// A newer record of the entity was quarantined in a source the rule reads: that source's
/// state of the entity is unknown, so agreeing values are SOURCE_GAP, not MATCHED (and
/// disagreeing ones are not CONFIRMED either).
#[test]
fn quarantined_record_of_the_entity_is_a_source_gap_even_when_values_agree() {
    for reserved in ["10", "8"] {
        let mut input = s1_input("2026-12-20T00:05:00Z", reserved);
        input.unknown_at_cutoff.insert(
            "order_line:10482|1".into(),
            sf_diff::reconcile::UnknownAtCutoff {
                entity_type: "order_line".into(),
                parent: None,
                sources: BTreeSet::from(["warehouse".to_string()]),
                quarantined: BTreeSet::from(["warehouse".to_string()]),
            },
        );
        let f = &reconcile(&input).unwrap().findings[0];
        assert_eq!(f.category, Category::SourceGap, "{reserved}: {}", f.reason);
        assert!(f.reason.contains("quarantined"), "{}", f.reason);
    }
    // A quarantine in a source the rule does not read changes nothing.
    let mut input = s1_input("2026-12-20T00:05:00Z", "10");
    input.unknown_at_cutoff.insert(
        "order_line:10482|1".into(),
        sf_diff::reconcile::UnknownAtCutoff { entity_type: "order_line".into(), parent: None, sources: BTreeSet::from(["crm".to_string()]), quarantined: BTreeSet::from(["crm".to_string()]) },
    );
    assert_eq!(reconcile(&input).unwrap().findings[0].category, Category::Matched);
}
