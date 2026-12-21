//! Deterministic reference state model (SF-FR-27). Results are labelled MODEL_ONLY: a model
//! is an approximation, never proof of what a real system would do.

use crate::catalog::{ActionDef, Catalog, ModelEffect, ProposedAction, validate_action};
use crate::verify::{Outbound, Target, Verdict, VerifyInput, VerifyOutput, verify};
use rust_decimal::Decimal;
use serde::{Deserialize, Serialize};
use sf_canonical::{Value, sha256_ref};
use sf_diff::RuleSpec;
use sf_diff::reconcile::{Completeness, EntityView};
use std::collections::BTreeMap;
use std::str::FromStr;

#[derive(Debug, Clone, Serialize, Deserialize, Default)]
pub struct LabState {
    pub entities: BTreeMap<String, EntityView>,
    /// idempotency key → accepted effect count (must stay ≤ 1).
    pub ledger: BTreeMap<String, u32>,
    pub deduplicated: Vec<String>,
    pub outbound: Vec<Outbound>,
}

impl LabState {
    pub fn from_views(views: &[EntityView]) -> Self {
        LabState { entities: views.iter().map(|v| (v.logical_id.clone(), v.clone())).collect(), ..Default::default() }
    }
    pub fn views(&self) -> Vec<EntityView> {
        self.entities.values().cloned().collect()
    }
    pub fn digest(&self) -> String {
        let fields: BTreeMap<&String, BTreeMap<&String, &BTreeMap<String, Value>>> = self.entities.iter().map(|(k, v)| (k, v.sources.iter().map(|(s, st)| (s, &st.fields)).collect())).collect();
        sha256_ref(&(fields, &self.ledger))
    }
}

fn dec_of(v: Option<&Value>) -> Decimal {
    v.and_then(|v| v.as_decimal()).map(|d| d.0).unwrap_or_default()
}

pub fn apply(state: &mut LabState, a: &ProposedAction, def: &ActionDef) {
    if def.idempotency == "keyed" && state.ledger.contains_key(&a.idempotency_key) {
        state.deduplicated.push(a.idempotency_key.clone());
        return;
    }
    let Some(view) = state.entities.get_mut(&a.logical_id) else { return };
    let mut changed = true;
    match &def.effect {
        ModelEffect::ReconcileToAuthority { source, field, authority_source, authority_field } => {
            let auth = view.sources.get(authority_source).and_then(|s| s.fields.get(authority_field)).cloned();
            if let (Some(v), Some(st)) = (auth, view.sources.get_mut(source)) {
                changed = !st.present || st.fields.get(field) != Some(&v);
                st.present = true;
                st.fields.insert(field.clone(), v);
                let f = st.fields.clone();
                st.history.push(f);
            }
        }
        ModelEffect::CopyField { source, field, from_source, from_field } => {
            let from = view.sources.get(from_source).and_then(|s| s.fields.get(from_field)).cloned();
            if let (Some(v), Some(st)) = (from, view.sources.get_mut(source)) {
                changed = st.fields.get(field) != Some(&v);
                st.fields.insert(field.clone(), v);
                let f = st.fields.clone();
                st.history.push(f);
            }
        }
        ModelEffect::AddParam { source, field, param } => {
            let delta = a.params.get(param).and_then(|p| Decimal::from_str(p).ok()).unwrap_or_default();
            if let Some(st) = view.sources.get_mut(source) {
                let cur = st.fields.get(field).cloned();
                let unit = cur.as_ref().and_then(|v| v.as_decimal()).and_then(|d| d.1.map(str::to_string));
                st.fields.insert(field.clone(), Value::Dec { v: dec_of(cur.as_ref()) + delta, unit });
                let f = st.fields.clone();
                st.history.push(f);
            }
        }
        ModelEffect::SetParam { source, field, param } => {
            if let (Some(st), Some(p)) = (view.sources.get_mut(source), a.params.get(param).and_then(|p| Decimal::from_str(p).ok())) {
                st.fields.insert(field.clone(), Value::dec(p, None));
                let f = st.fields.clone();
                st.history.push(f);
            }
        }
        ModelEffect::None => {}
    }
    // Naturally idempotent actions record an effect only when they change state.
    if def.idempotency == "natural" && !changed {
        state.deduplicated.push(a.idempotency_key.clone());
        return;
    }
    *state.ledger.entry(a.idempotency_key.clone()).or_default() += 1;
    if def.side_effects.iter().any(|s| s == "mocked_outbound") {
        state.outbound.push(Outbound { channel: format!("{}-notification", def.target_source), target: "mock://lab-outbox".into(), mocked: true });
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SimInput {
    pub before: Vec<EntityView>,
    pub actions: Vec<ProposedAction>,
    pub catalog: Catalog,
    pub rules: RuleSpec,
    pub cutoff: String,
    #[serde(default)]
    pub completeness: BTreeMap<String, Completeness>,
    pub targets: Vec<Target>,
    #[serde(default)]
    pub negative_control: Option<Vec<ProposedAction>>,
    #[serde(default)]
    pub precondition_hash: Option<String>,
    /// Unaffected control entities simulated with the case (must not change).
    #[serde(default)]
    pub controls: Vec<EntityView>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct SimOutput {
    pub after: Vec<EntityView>,
    pub ledger: BTreeMap<String, u32>,
    pub deduplicated: Vec<String>,
    pub rejected: Vec<(usize, String)>,
    pub verify: VerifyOutput,
    pub after_digest: String,
    /// Refusals of the negative-control plan (it never ran when every action was refused).
    #[serde(default)]
    pub negative_rejected: Vec<(usize, String)>,
}

fn run_plan(before: &[EntityView], actions: &[ProposedAction], cat: &Catalog, pre: Option<&str>) -> (LabState, Vec<(usize, String)>) {
    let mut st = LabState::from_views(before);
    let mut rejected = Vec::new();
    for (i, a) in actions.iter().enumerate() {
        match validate_action(a, cat, pre) {
            Ok(def) => apply(&mut st, a, def),
            Err(e) => rejected.push((i, e)),
        }
    }
    (st, rejected)
}

pub fn simulate(input: &SimInput) -> SimOutput {
    let pre = input.precondition_hash.as_deref();
    let mut start = input.before.clone();
    for c in &input.controls {
        if !start.iter().any(|v| v.logical_id == c.logical_id) {
            start.push(c.clone());
        }
    }
    let (first, rejected) = run_plan(&start, &input.actions, &input.catalog, pre);
    let (fresh, _) = run_plan(&start, &input.actions, &input.catalog, pre);
    // Idempotence: apply the same plan again on the resulting state.
    let mut again = first.clone();
    for a in &input.actions {
        if let Ok(def) = validate_action(a, &input.catalog, pre) {
            apply(&mut again, a, def);
        }
    }
    // The negative control is a known-bad plan; its refusals are kept, so a plan that never
    // ran cannot pass as a detected failure.
    let negative = input.negative_control.as_ref().map(|n| run_plan(&start, n, &input.catalog, None));
    let v = verify(&VerifyInput {
        mode: "model".into(),
        rules: input.rules.clone(),
        cutoff: input.cutoff.clone(),
        completeness: input.completeness.clone(),
        before: start.clone(),
        after: first.views(),
        idempotent_after: Some(again.views()),
        fresh_after: Some(fresh.views()),
        negative_after: negative.as_ref().map(|n| n.0.views()),
        negative_ledger: negative.as_ref().map(|n| n.0.ledger.clone()),
        negative_rejections: negative.as_ref().map(|n| n.1.iter().map(|(i, e)| format!("action {i}: {e}")).collect()).unwrap_or_default(),
        targets: input.targets.clone(),
        ledger: first.ledger.clone(),
        outbound: first.outbound.clone(),
        lab_profile: None,
        policy_rejections: rejected.iter().map(|(i, e)| format!("action {i}: {e}")).collect(),
        authority_ambiguous: false,
        controls: input.controls.iter().map(|c| c.logical_id.clone()).collect(),
        ..Default::default()
    });
    debug_assert!(v.verdict != Verdict::LabVerified);
    SimOutput {
        after_digest: first.digest(),
        after: first.views(),
        ledger: first.ledger,
        deduplicated: again.deduplicated,
        rejected,
        verify: v,
        negative_rejected: negative.map(|n| n.1).unwrap_or_default(),
    }
}
