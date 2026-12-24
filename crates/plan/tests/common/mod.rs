//! Shared synthetic fixtures for the plan crate tests (ERP/warehouse order lines).
#![allow(dead_code)]

use rust_decimal::Decimal;
use serde_json::{Value as J, json};
use sf_canonical::Value;
use sf_diff::reconcile::{Category, Completeness, CompletenessStatus, EntityView, ReconcileInput, reconcile};
use sf_diff::{RuleSpec, SourceState};
use sf_graph::{EvidenceClass, Hypothesis};
use sf_plan::*;
use std::collections::BTreeMap;

pub const CUTOFF: &str = "2026-12-21T00:00:00Z";

pub fn rules() -> RuleSpec {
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

pub fn st(fields: &[(&str, i64)]) -> SourceState {
    let f: BTreeMap<_, _> = fields.iter().map(|(k, v)| (k.to_string(), Value::dec(Decimal::from(*v), None))).collect();
    SourceState { present: true, fields: f.clone(), last_change: Some("2026-12-20T00:00:00Z".into()), history: vec![f], evidence: vec![], order_basis: "offset".into(), ..Default::default() }
}

pub fn line(lid: &str, qty: i64, reserved: i64) -> EntityView {
    EntityView {
        logical_id: lid.into(),
        entity_type: "order_line".into(),
        identity: "resolved".into(),
        parent: None,
        sources: [("erp".to_string(), st(&[("quantity", qty)])), ("warehouse".to_string(), st(&[("reserved", reserved)])), ("logistics".to_string(), st(&[("planned", qty)]))].into(),
    }
}

/// ol:1 is mismatched (reserved 8 of 10); ol:2 matches.
pub fn views() -> Vec<EntityView> {
    vec![line("ol:1", 10, 8), line("ol:2", 10, 10)]
}

pub fn set(v: &mut [EntityView], lid: &str, source: &str, field: &str, value: i64) {
    let e = v.iter_mut().find(|e| e.logical_id == lid).unwrap();
    e.sources.get_mut(source).unwrap().fields.insert(field.into(), Value::dec(Decimal::from(value), None));
}

pub fn completeness() -> BTreeMap<String, Completeness> {
    ["erp", "warehouse", "logistics", "planning"]
        .iter()
        .map(|s| (s.to_string(), Completeness { status: CompletenessStatus::Complete, watermark: None, clock_uncertainty_ms: 0, note: None, ..Default::default() }))
        .collect()
}

pub fn replay_def() -> J {
    json!({"kind": "replay_event", "adapter": "warehouse.replay-reservation@1", "description": "Replay approved ERP order event into warehouse handler (idempotent by key)",
           "status": "approved", "idempotency": "keyed", "reversible": true, "side_effects": ["lab_state_change", "lab_ack_ledger", "mocked_outbound"],
           "max_entities": 1000, "target_source": "warehouse", "lab_profile": "compose-demo@1",
           "effect": {"op": "reconcile_to_authority", "source": "warehouse", "field": "reserved", "authority_source": "erp", "authority_field": "quantity"}})
}

pub fn naive_def() -> J {
    json!({"kind": "compensating_event", "adapter": "warehouse.naive-redelivery@1", "description": "Re-deliver the full order event without idempotency key",
           "status": "approved", "idempotency": "unknown", "reversible": false, "side_effects": ["lab_state_change"],
           "max_entities": 1000, "target_source": "warehouse",
           "effect": {"op": "add_param", "source": "warehouse", "field": "reserved", "param": "qty"}})
}

pub fn direct_def() -> J {
    json!({"kind": "manual_correction", "adapter": "warehouse.direct-set@1", "description": "Directly overwrite reserved quantity",
           "status": "approved", "idempotency": "natural", "reversible": false, "side_effects": ["lab_state_change"], "direct_mutation": true,
           "max_entities": 1000, "target_source": "warehouse",
           "effect": {"op": "set_param", "source": "warehouse", "field": "reserved", "param": "expected"}})
}

pub fn catalog_of(defs: Vec<J>) -> Catalog {
    serde_json::from_value(json!({"version": 1, "actions": defs})).unwrap()
}

pub fn catalog() -> Catalog {
    catalog_of(vec![replay_def(), naive_def(), direct_def()])
}

pub fn findings_for(v: &[EntityView]) -> Vec<sf_diff::Finding> {
    let out = reconcile(&ReconcileInput {
        rules: rules(),
        cutoff: CUTOFF.into(),
        entities: v.to_vec(),
        completeness: completeness(),
        previous: vec![],
        include_matched: false,
        unresolved: Default::default(),
        orphaned: Default::default(),
        unknown_at_cutoff: Default::default(),
    })
    .unwrap();
    out.findings
        .into_iter()
        .filter(|f| f.category == Category::ConfirmedMismatch)
        .map(|mut f| {
            f.evidence = vec![
                sf_diff::EvidenceRef { source: "erp".into(), event_id: format!("E-{}", f.logical_id), partition: "p0".into(), offset: None, digest: "d".into() },
                sf_diff::EvidenceRef { source: "warehouse".into(), event_id: format!("W-{}", f.logical_id), partition: "p0".into(), offset: None, digest: "d".into() },
            ];
            f
        })
        .collect()
}

pub fn finding() -> sf_diff::Finding {
    let mut f = findings_for(&views()).into_iter().next().unwrap();
    f.evidence = vec![
        sf_diff::EvidenceRef { source: "erp".into(), event_id: "E1".into(), partition: "p0".into(), offset: None, digest: "d".into() },
        sf_diff::EvidenceRef { source: "warehouse".into(), event_id: "W1".into(), partition: "p0".into(), offset: None, digest: "d".into() },
    ];
    f
}

pub fn hypothesis(f: &sf_diff::Finding) -> Hypothesis {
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

pub fn request(findings: Vec<sf_diff::Finding>, catalog: Catalog) -> PlanRequest {
    PlanRequest { case_digest: "case-1".into(), findings, hypotheses: vec![], catalog, precondition_hash: None, constraints: Default::default(), proposals: vec![], before: views() }
}

fn qty_of(v: &EntityView) -> Decimal {
    v.sources.get("erp").and_then(|s| s.fields.get("quantity")).and_then(|x| x.as_decimal()).map(|d| d.0).unwrap_or_default()
}

/// Complete a lab-mode verify input with every lab run of a well-behaved, idempotent,
/// restart-safe adapter: the lab read-back equals the provisioned state, restart and
/// reverse-order runs reach the same after-state, and after a newer upstream version
/// (authority + 1) the plan converges to the newer value. Unaffected controls are every
/// non-target entity.
pub fn with_lab_runs(mut v: sf_plan::VerifyInput) -> sf_plan::VerifyInput {
    v.lab_before = Some(v.before.clone());
    v.restart_after = Some(v.after.clone());
    v.restart_ledger = Some(v.ledger.clone());
    v.reorder_after = Some(v.after.clone());
    let targets: Vec<String> = v.targets.iter().map(|t| t.logical_id.clone()).collect();
    let (mut cb, mut ca) = (v.before.clone(), v.after.clone());
    for lid in &targets {
        for (state, converge) in [(&mut cb, false), (&mut ca, true)] {
            if let Some(e) = state.iter_mut().find(|e| &e.logical_id == lid) {
                let q = qty_of(e) + Decimal::ONE;
                e.sources.get_mut("erp").unwrap().fields.insert("quantity".into(), Value::dec(q, None));
                if converge {
                    e.sources.get_mut("warehouse").unwrap().fields.insert("reserved".into(), Value::dec(q, None));
                }
            }
        }
    }
    v.conflict_base = Some(cb);
    v.conflict_after = Some(ca);
    if v.controls.is_empty() {
        v.controls = v.before.iter().map(|e| e.logical_id.clone()).filter(|id| !targets.contains(id)).collect();
    }
    if v.negative_ledger.is_none() && v.negative_after.is_some() {
        v.negative_ledger = Some([("neg-1".to_string(), 1)].into());
    }
    if v.actions_planned.is_none() {
        let n = v.ledger.len().max(1) as u32;
        v.actions_planned = Some(n);
        v.actions_acknowledged = Some(n);
    }
    v
}

/// A lab-verified baseline input for ol:1 (reserved 8 → 10).
pub fn lab_input() -> sf_plan::VerifyInput {
    let mut after = views();
    set(&mut after, "ol:1", "warehouse", "reserved", 10);
    let mut neg = views();
    set(&mut neg, "ol:1", "warehouse", "reserved", 18);
    with_lab_runs(sf_plan::VerifyInput {
        mode: "lab".into(),
        rules: rules(),
        cutoff: CUTOFF.into(),
        completeness: completeness(),
        before: views(),
        after: after.clone(),
        idempotent_after: Some(after.clone()),
        fresh_after: Some(after),
        negative_after: Some(neg),
        targets: vec![sf_plan::verify::Target { logical_id: "ol:1".into(), rule_id: "reserved-eq-qty".into() }],
        ledger: [("k1".to_string(), 1)].into(),
        outbound: vec![sf_plan::verify::Outbound { channel: "c".into(), target: "mock://outbox".into(), mocked: true }],
        lab_profile: Some("compose-demo@1".into()),
        ..Default::default()
    })
}
