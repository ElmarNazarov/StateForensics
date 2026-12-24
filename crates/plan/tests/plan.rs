use rust_decimal::Decimal;
use serde_json::json;
use sf_canonical::Value;
use sf_diff::reconcile::{Category, Completeness, CompletenessStatus, EntityView, ReconcileInput, reconcile};
use sf_diff::{RuleSpec, SourceState};
use sf_graph::{EvidenceClass, Hypothesis};
use sf_plan::verify::{Outbound, Target, Verdict, VerifyInput, verify};
use sf_plan::*;
use std::collections::BTreeMap;

mod common;

fn rules() -> RuleSpec {
    serde_json::from_value(json!({
        "authorities": [{"entityType": "order_line", "field": "quantity", "source": "erp", "version": 1}],
        "invariants": [
            {"id": "reserved-eq-qty", "version": 1, "entityType": "order_line", "status": "approved",
             "statement": {"op": "eq", "args": [{"field": "reserved", "source": "warehouse"}, {"authority": "quantity"}]},
             "requires": ["erp", "warehouse"]},
            {"id": "shipment-le-reserved", "version": 1, "entityType": "order_line", "status": "approved",
             "statement": {"op": "le", "args": [{"field": "planned", "source": "logistics"}, {"field": "quantity", "source": "erp"}]},
             "requires": ["erp", "logistics"]}
        ]
    }))
    .unwrap()
}

fn st(fields: &[(&str, i64)]) -> SourceState {
    let f: BTreeMap<_, _> = fields.iter().map(|(k, v)| (k.to_string(), Value::dec(Decimal::from(*v), None))).collect();
    SourceState { present: true, fields: f.clone(), last_change: Some("2026-12-20T00:00:00Z".into()), history: vec![f], evidence: vec![], order_basis: "offset".into(), ..Default::default() }
}

fn views() -> Vec<EntityView> {
    let mk = |lid: &str, reserved: i64| EntityView {
        logical_id: lid.into(),
        entity_type: "order_line".into(),
        identity: "resolved".into(),
        parent: None,
        sources: [("erp".to_string(), st(&[("quantity", 10)])), ("warehouse".to_string(), st(&[("reserved", reserved)])), ("logistics".to_string(), st(&[("planned", 10)]))].into(),
    };
    vec![mk("ol:1", 8), mk("ol:2", 10)]
}

fn completeness() -> BTreeMap<String, Completeness> {
    ["erp", "warehouse", "logistics"]
        .iter()
        .map(|s| (s.to_string(), Completeness { status: CompletenessStatus::Complete, watermark: None, clock_uncertainty_ms: 0, note: None, ..Default::default() }))
        .collect()
}

fn catalog() -> Catalog {
    serde_json::from_value(json!({
        "version": 1,
        "actions": [
            {"kind": "replay_event", "adapter": "warehouse.replay-reservation@1", "description": "Replay approved ERP order event into warehouse handler (idempotent by key)",
             "status": "approved", "idempotency": "keyed", "reversible": true, "side_effects": ["lab_state_change", "lab_ack_ledger", "mocked_outbound"],
             "max_entities": 1000, "target_source": "warehouse", "lab_profile": "compose-demo@1",
             "effect": {"op": "reconcile_to_authority", "source": "warehouse", "field": "reserved", "authority_source": "erp", "authority_field": "quantity"}},
            {"kind": "compensating_event", "adapter": "warehouse.naive-redelivery@1", "description": "Re-deliver the full order event without idempotency key",
             "status": "approved", "idempotency": "unknown", "reversible": false, "side_effects": ["lab_state_change"],
             "max_entities": 1000, "target_source": "warehouse",
             "effect": {"op": "add_param", "source": "warehouse", "field": "reserved", "param": "qty"}},
            {"kind": "manual_correction", "adapter": "warehouse.direct-set@1", "description": "Directly overwrite reserved quantity",
             "status": "approved", "idempotency": "natural", "reversible": false, "side_effects": ["lab_state_change"], "direct_mutation": true,
             "max_entities": 1000, "target_source": "warehouse",
             "effect": {"op": "set_param", "source": "warehouse", "field": "reserved", "param": "expected"}}
        ]
    }))
    .unwrap()
}

fn finding() -> sf_diff::Finding {
    let out = reconcile(&ReconcileInput {
        rules: rules(),
        cutoff: "2026-12-21T00:00:00Z".into(),
        entities: views(),
        completeness: completeness(),
        previous: vec![],
        include_matched: false,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    })
    .unwrap();
    let mut f = out.findings.into_iter().find(|f| f.category == Category::ConfirmedMismatch).unwrap();
    f.evidence = vec![
        sf_diff::EvidenceRef { source: "erp".into(), event_id: "E1".into(), partition: "p0".into(), offset: None, digest: "d".into() },
        sf_diff::EvidenceRef { source: "warehouse".into(), event_id: "W1".into(), partition: "p0".into(), offset: None, digest: "d".into() },
    ];
    f
}

fn hypothesis(f: &sf_diff::Finding) -> Hypothesis {
    Hypothesis {
        id: format!("h-{}-downstream_processing_failure", f.finding_id),
        kind: "downstream_processing_failure".into(),
        statement: "x".into(),
        evidence_class: EvidenceClass::MechanismSupported,
        supporting_refs: vec!["ev:erp:E1".into(), "ev:warehouse:W1".into()],
        conflicting_refs: vec![],
        missing_evidence: vec![],
        next_observations: vec![],
        origin: "rule".into(),
        intervention_candidates: vec!["replay_event".into()],
    }
}

/// T-24: arbitrary SQL / live endpoints and stale preconditions are rejected.
#[test]
fn invalid_actions_rejected() {
    let cat = catalog();
    let mut a = ProposedAction {
        kind: ActionKind::ReplayEvent,
        adapter: "warehouse.replay-reservation@1".into(),
        logical_id: "ol:1".into(),
        params: BTreeMap::new(),
        idempotency_key: "k".into(),
        precondition_hash: Some("h1".into()),
        depends_on: vec![],
    };
    assert!(validate_action(&a, &cat, Some("h1")).is_ok());
    assert!(validate_action(&a, &cat, Some("h2")).unwrap_err().contains("stale"));
    a.params.insert("sql".into(), "UPDATE reservation SET qty=10".into());
    assert!(validate_action(&a, &cat, Some("h1")).unwrap_err().contains("forbidden"));
    a.params.clear();
    a.params.insert("note".into(), "https://prod.example/api".into());
    assert!(validate_action(&a, &cat, Some("h1")).is_err());
    let unknown = ProposedAction { adapter: "prod.executor@1".into(), ..a.clone() };
    assert!(validate_action(&unknown, &cat, None).unwrap_err().contains("not in the approved catalog"));
}

/// T-25: bad authority / unknown idempotency / direct mutation candidates excluded; ranked alternatives.
#[test]
fn synthesis_ranks_and_rejects() {
    let f = finding();
    let req = PlanRequest {
        case_digest: "case-1".into(),
        findings: vec![f.clone()],
        hypotheses: vec![hypothesis(&f)],
        catalog: catalog(),
        precondition_hash: None,
        constraints: Default::default(),
        proposals: vec![],
        before: views(),
    };
    let r = synthesize(&req);
    assert_eq!(r.candidates.len(), 1);
    let best = &r.candidates[0];
    assert_eq!(best.actions[0].kind, ActionKind::ReplayEvent);
    assert_eq!(best.actions[0].params.get("event_ref").map(String::as_str), Some("ev:erp:E1"));
    assert_eq!(r.rejected.len(), 2);
    assert!(r.rejected.iter().any(|c| c.reasons.iter().any(|x| x.contains("direct mutation is forbidden"))));
    assert!(r.rejected.iter().any(|c| c.reasons.iter().any(|x| x.contains("idempotency unknown"))));
    assert_eq!(synthesize(&req).digest, r.digest);
}

/// T-26 / T-28 (model part): model-only never yields LAB_VERIFIED; idempotent replay passes;
/// the naive duplicate-delivery alternative fails the oracle.
#[test]
fn model_simulation_verdicts() {
    let f = finding();
    let r = synthesize(&PlanRequest {
        case_digest: "case-1".into(),
        findings: vec![f.clone()],
        hypotheses: vec![hypothesis(&f)],
        catalog: catalog(),
        precondition_hash: None,
        constraints: Default::default(),
        proposals: vec![],
        before: views(),
    });
    let mut neg = r.rejected.iter().find(|c| c.actions[0].kind == ActionKind::CompensatingEvent).unwrap().actions.clone();
    neg[0].params.insert("qty".into(), "10".into());
    let mut cat = catalog();
    let sim = simulate(&SimInput {
        before: views(),
        actions: r.candidates[0].actions.clone(),
        catalog: cat.clone(),
        rules: rules(),
        cutoff: "2026-12-21T00:00:00Z".into(),
        completeness: completeness(),
        targets: vec![Target { logical_id: "ol:1".into(), rule_id: "reserved-eq-qty".into() }],
        negative_control: Some(neg.clone()),
        precondition_hash: None,
        controls: vec![],
    });
    assert_eq!(sim.verify.verdict, Verdict::ModelOnly, "{:#?}", sim.verify.checks);
    assert!(sim.verify.checks.iter().find(|c| c.name == "negative_control_fails").unwrap().passed);

    // Naive plan as the primary plan → FAILED (duplicates break the invariant on repeat).
    cat.actions[1].idempotency = "natural".into();
    let bad = simulate(&SimInput {
        before: views(),
        actions: neg,
        catalog: cat,
        rules: rules(),
        cutoff: "2026-12-21T00:00:00Z".into(),
        completeness: completeness(),
        targets: vec![Target { logical_id: "ol:1".into(), rule_id: "reserved-eq-qty".into() }],
        negative_control: None,
        precondition_hash: None,
        controls: vec![],
    });
    assert_eq!(bad.verify.verdict, Verdict::Failed);
}

#[test]
fn lab_verdict_requires_every_guard() {
    let mut after = views();
    after[0].sources.get_mut("warehouse").unwrap().fields.insert("reserved".into(), Value::dec(Decimal::from(10), None));
    let mut neg = views();
    neg[0].sources.get_mut("warehouse").unwrap().fields.insert("reserved".into(), Value::dec(Decimal::from(18), None));
    let base = VerifyInput {
        mode: "lab".into(),
        rules: rules(),
        cutoff: "2026-12-21T00:00:00Z".into(),
        completeness: completeness(),
        before: views(),
        after: after.clone(),
        idempotent_after: Some(after.clone()),
        fresh_after: Some(after.clone()),
        negative_after: Some(neg),
        targets: vec![Target { logical_id: "ol:1".into(), rule_id: "reserved-eq-qty".into() }],
        ledger: [("k1".to_string(), 1)].into(),
        outbound: vec![Outbound { channel: "c".into(), target: "mock://outbox".into(), mocked: true }],
        lab_profile: Some("compose-demo@1".into()),
        policy_rejections: vec![],
        authority_ambiguous: false,
        ..Default::default()
    };
    // Every lab run (read-back baseline, controls, restart, reorder, newer version) is
    // required for LAB_VERIFIED; with_lab_runs supplies a well-behaved adapter's runs.
    assert_eq!(verify(&base).verdict, Verdict::Unknown, "lab mode without lab read-back and robustness runs");
    let base = common::with_lab_runs(base);
    assert_eq!(verify(&base).verdict, Verdict::LabVerified);
    // Each missing guard prevents LAB_VERIFIED (SF-NFR-06: zero false LAB_VERIFIED).
    let variants: Vec<(VerifyInput, Verdict)> = vec![
        (VerifyInput { negative_after: None, ..base.clone() }, Verdict::Unknown),
        (VerifyInput { fresh_after: None, ..base.clone() }, Verdict::Unknown),
        (VerifyInput { lab_profile: None, ..base.clone() }, Verdict::ModelOnly),
        (VerifyInput { ledger: [("k1".to_string(), 2)].into(), ..base.clone() }, Verdict::Failed),
        (VerifyInput { outbound: vec![Outbound { channel: "c".into(), target: "https://smtp.example".into(), mocked: false }], ..base.clone() }, Verdict::Failed),
        (VerifyInput { idempotent_after: Some(views()), ..base.clone() }, Verdict::Failed),
        (VerifyInput { before: after.clone(), ..base.clone() }, Verdict::Unknown),
        (VerifyInput { lab_before: Some(after.clone()), ..base.clone() }, Verdict::Unknown),
        (VerifyInput { policy_rejections: vec!["x".into()], ..base.clone() }, Verdict::PolicyDenied),
        (VerifyInput { authority_ambiguous: true, ..base.clone() }, Verdict::NeedsReview),
    ];
    for (i, (v, want)) in variants.into_iter().enumerate() {
        assert_eq!(verify(&v).verdict, want, "variant {i}");
    }
    // A fix that breaks another invariant (S8) fails.
    let mut cross = after.clone();
    cross[1].sources.get_mut("logistics").unwrap().fields.insert("planned".into(), Value::dec(Decimal::from(11), None));
    assert_eq!(verify(&VerifyInput { after: cross.clone(), idempotent_after: Some(cross.clone()), fresh_after: Some(cross), ..base }).verdict, Verdict::Failed);
}

/// Several approved, valid authorities from different sources apply to the target's
/// authority field: verify derives the ambiguity itself and refuses LAB_VERIFIED.
#[test]
fn ambiguous_authority_needs_review() {
    let mut rules = rules();
    rules.authorities.push(serde_json::from_value(json!({"entityType": "order_line", "field": "quantity", "source": "planning", "version": 2})).unwrap());
    let with_planning = |mut v: Vec<EntityView>| {
        for e in &mut v {
            e.sources.insert("planning".into(), st(&[("quantity", 10)]));
        }
        v
    };
    let mut after = views();
    after[0].sources.get_mut("warehouse").unwrap().fields.insert("reserved".into(), Value::dec(Decimal::from(10), None));
    let mut neg = views();
    neg[0].sources.get_mut("warehouse").unwrap().fields.insert("reserved".into(), Value::dec(Decimal::from(18), None));
    let (after, neg) = (with_planning(after), with_planning(neg));
    let input = VerifyInput {
        mode: "lab".into(),
        rules,
        cutoff: "2026-12-21T00:00:00Z".into(),
        // Every source an authority of a target field may come from must have known
        // completeness; otherwise the baseline is a source gap, not a mismatch.
        completeness: {
            let mut c = completeness();
            c.insert("planning".into(), Completeness { status: CompletenessStatus::Complete, watermark: None, clock_uncertainty_ms: 0, note: None, ..Default::default() });
            c
        },
        before: with_planning(views()),
        after: after.clone(),
        idempotent_after: Some(after.clone()),
        fresh_after: Some(after),
        negative_after: Some(neg),
        targets: vec![Target { logical_id: "ol:1".into(), rule_id: "reserved-eq-qty".into() }],
        ledger: [("k1".to_string(), 1)].into(),
        outbound: vec![],
        lab_profile: Some("compose-demo@1".into()),
        policy_rejections: vec![],
        authority_ambiguous: false,
        ..Default::default()
    };
    let input = common::with_lab_runs(input);
    assert_eq!(verify(&input).verdict, Verdict::NeedsReview);
    // A second authority whose source has no record for the entity does not apply.
    let mut single = input.clone();
    single.before = views();
    for v in [&mut single.after, single.idempotent_after.as_mut().unwrap(), single.fresh_after.as_mut().unwrap(), single.negative_after.as_mut().unwrap()] {
        for e in v.iter_mut() {
            e.sources.remove("planning");
        }
    }
    let single = common::with_lab_runs(single);
    assert_eq!(verify(&single).verdict, Verdict::LabVerified);
}
