//! Plan synthesis (SF-FR-26). Candidates come from the approved catalog and hypotheses;
//! ranking prefers minimal risk (reversible, known idempotency, fewer touches). No claim of
//! global optimality. Bounds: 10 candidates, 100 actions/plan, 1000 entities by default.

use crate::catalog::{ActionDef, ActionKind, Catalog, ProposedAction, validate_action};
use serde::{Deserialize, Serialize};
use sf_canonical::{sha256_hex, sha256_ref};
use sf_diff::Finding;
use sf_graph::Hypothesis;
use std::collections::BTreeMap;

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Constraints {
    #[serde(default = "c10")]
    pub max_candidates: usize,
    #[serde(default = "c100")]
    pub max_actions: usize,
    #[serde(default = "c1000")]
    pub max_entities: usize,
}
fn c10() -> usize {
    10
}
fn c100() -> usize {
    100
}
fn c1000() -> usize {
    1000
}
impl Default for Constraints {
    fn default() -> Self {
        Constraints { max_candidates: 10, max_actions: 100, max_entities: 1000 }
    }
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct PlanRequest {
    pub case_digest: String,
    pub findings: Vec<Finding>,
    #[serde(default)]
    pub hypotheses: Vec<Hypothesis>,
    pub catalog: Catalog,
    #[serde(default)]
    pub precondition_hash: Option<String>,
    #[serde(default)]
    pub constraints: Constraints,
    /// Externally proposed plans (human or AI); validated like generated ones.
    #[serde(default)]
    pub proposals: Vec<Vec<ProposedAction>>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct Candidate {
    pub id: String,
    pub actions: Vec<ProposedAction>,
    pub rationale: String,
    pub touched_entities: usize,
    pub reversible: bool,
    pub idempotency_known: bool,
    pub blocked: bool,
    pub reasons: Vec<String>,
    pub lab_profiles: Vec<String>,
    pub rank: Option<usize>,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct PlanResult {
    pub candidates: Vec<Candidate>,
    pub rejected: Vec<Candidate>,
    pub selected: Option<String>,
    pub digest: String,
    pub note: String,
}

fn idem_key(case: &str, kind: ActionKind, lid: &str, extra: &str) -> String {
    format!("idem-{}", &sha256_hex(format!("{case}|{kind:?}|{lid}|{extra}").as_bytes())[..24])
}

fn kind_pref(k: ActionKind) -> u8 {
    match k {
        ActionKind::ReplayEvent => 0,
        ActionKind::RerunBackfill => 1,
        ActionKind::RegenerateProjection | ActionKind::RecomputeView => 2,
        ActionKind::CompensatingEvent => 3,
        ActionKind::ManualCorrection => 4,
    }
}

fn actions_for(def: &ActionDef, f: &Finding, hyps: &[Hypothesis], case: &str, pre: Option<&str>) -> Vec<ProposedAction> {
    let mut params = BTreeMap::new();
    let mut extra_refs: Vec<String> = Vec::new();
    if def.kind == ActionKind::ReplayEvent {
        // Replay the upstream events named by supporting evidence (explicit refs only).
        for h in hyps.iter().filter(|h| h.intervention_candidates.iter().any(|c| c == "replay_event")) {
            for r in h.supporting_refs.iter().filter(|r| r.starts_with("ev:")) {
                if !extra_refs.contains(r) {
                    extra_refs.push(r.clone());
                }
            }
        }
    }
    if let (Some(e), Some(a)) = (f.expected.as_ref().and_then(|v| v.as_decimal()), f.actual.as_ref().and_then(|v| v.as_decimal())) {
        params.insert("expected".into(), e.0.to_string());
        params.insert("delta".into(), (e.0 - a.0).to_string());
        params.insert("qty".into(), e.0.to_string());
    }
    if extra_refs.is_empty() {
        extra_refs.push(String::new());
    }
    extra_refs
        .into_iter()
        .map(|r| {
            let mut p = params.clone();
            if !r.is_empty() {
                p.insert("event_ref".into(), r.clone());
            }
            p.insert("target_source".into(), def.target_source.clone());
            ProposedAction {
                kind: def.kind,
                adapter: def.adapter.clone(),
                logical_id: f.logical_id.clone(),
                params: p,
                idempotency_key: idem_key(case, def.kind, &f.logical_id, &r),
                precondition_hash: pre.map(str::to_string),
                depends_on: vec![],
            }
        })
        .collect()
}

fn assess(id: String, actions: Vec<ProposedAction>, rationale: String, req: &PlanRequest) -> Candidate {
    let mut reasons = Vec::new();
    let mut reversible = true;
    let mut idem = true;
    let mut profiles = Vec::new();
    let authorities: Vec<&str> = req.findings.iter().filter_map(|f| f.authority.as_deref()).collect();
    for (i, a) in actions.iter().enumerate() {
        match validate_action(a, &req.catalog, req.precondition_hash.as_deref()) {
            Ok(def) => {
                reversible &= def.reversible;
                if def.idempotency == "unknown" {
                    idem = false;
                    reasons.push(format!("action {i}: idempotency unknown → blocked (manual review), never retried automatically"));
                }
                if authorities.contains(&def.target_source.as_str()) {
                    reasons.push(format!("action {i}: would modify authoritative source {} to match a non-authoritative one", def.target_source));
                }
                if let Some(p) = &def.lab_profile
                    && !profiles.contains(p)
                {
                    profiles.push(p.clone());
                }
                for dep in &def.depends_on {
                    if !actions[..i].iter().any(|x| x.kind == *dep) {
                        reasons.push(format!("action {i}: dependency {dep:?} must run first"));
                    }
                }
            }
            Err(e) => reasons.push(format!("action {i}: {e}")),
        }
    }
    let touched = actions.iter().map(|a| a.logical_id.as_str()).collect::<std::collections::BTreeSet<_>>().len();
    if actions.len() > req.constraints.max_actions {
        reasons.push(format!("{} actions exceed limit {}", actions.len(), req.constraints.max_actions));
    }
    if touched > req.constraints.max_entities {
        reasons.push(format!("{touched} entities exceed limit {}", req.constraints.max_entities));
    }
    if actions.is_empty() {
        reasons.push("no applicable approved action".into());
    }
    Candidate { id, actions, rationale, touched_entities: touched, reversible, idempotency_known: idem, blocked: !reasons.is_empty(), reasons, lab_profiles: profiles, rank: None }
}

pub fn synthesize(req: &PlanRequest) -> PlanResult {
    let mut all = Vec::new();
    let mismatched = |f: &Finding| -> Vec<String> { f.evidence.iter().map(|e| e.source.clone()).filter(|s| Some(s) != f.authority.as_ref()).collect() };
    let mut defs: Vec<&ActionDef> = req.catalog.actions.iter().collect();
    defs.sort_by_key(|d| (kind_pref(d.kind), d.adapter.clone()));
    for def in defs {
        let applicable: Vec<&Finding> = req.findings.iter().filter(|f| mismatched(f).contains(&def.target_source) || f.authority.as_deref() == Some(def.target_source.as_str())).collect();
        if applicable.is_empty() {
            continue;
        }
        let mut actions = Vec::new();
        for f in &applicable {
            let hy: Vec<Hypothesis> = req.hypotheses.iter().filter(|h| h.id.contains(&f.finding_id)).cloned().collect();
            actions.extend(actions_for(def, f, &hy, &req.case_digest, req.precondition_hash.as_deref()));
        }
        let supported = req.hypotheses.iter().any(|h| h.intervention_candidates.iter().any(|c| format!("\"{c}\"") == serde_json::to_string(&def.kind).unwrap_or_default()));
        let rationale = format!(
            "{} via {}{}",
            serde_json::to_string(&def.kind).unwrap_or_default().trim_matches('"'),
            def.adapter,
            if supported { " (suggested by supporting hypothesis)" } else { " (catalog alternative)" }
        );
        all.push(assess(format!("cand-{}", &sha256_ref(&actions)[7..19]), actions, rationale, req));
    }
    for (i, p) in req.proposals.iter().enumerate() {
        all.push(assess(format!("proposal-{i}"), p.clone(), "externally proposed plan (validated against catalog)".into(), req));
    }
    let (mut ok, mut rejected): (Vec<Candidate>, Vec<Candidate>) = all.into_iter().partition(|c| !c.blocked);
    ok.sort_by_key(|c| (!c.reversible, !c.idempotency_known, c.lab_profiles.is_empty(), c.touched_entities, c.actions.len(), c.actions.first().map(|a| kind_pref(a.kind)).unwrap_or(9), c.id.clone()));
    if ok.len() > req.constraints.max_candidates {
        for mut c in ok.split_off(req.constraints.max_candidates) {
            c.blocked = true;
            c.reasons.push("candidate bound reached".into());
            rejected.push(c);
        }
    }
    for (i, c) in ok.iter_mut().enumerate() {
        c.rank = Some(i + 1);
    }
    rejected.sort_by(|a, b| a.id.cmp(&b.id));
    let selected = ok.first().map(|c| c.id.clone());
    let digest = sha256_ref(&(&ok.iter().map(|c| (&c.id, &c.actions)).collect::<Vec<_>>(), &rejected.iter().map(|c| (&c.id, &c.reasons)).collect::<Vec<_>>()));
    PlanResult {
        candidates: ok,
        rejected,
        selected,
        digest,
        note: "Ranked by minimal risk heuristics; not a claim of a globally minimal correction. Plans are executable only in a lab or model.".into(),
    }
}
